package core_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/LUOSENGWA/MFGraph/internal/core"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/ports/memory"
)

func TestCrossBranchRestoreFencing(t *testing.T) {
	e, store := newPackEnv(t)
	seed := e.seed(alice)
	ws := seed.ws.Workspace.ID
	side, err := e.svc.CreateBranch(ctx, alice, ws, core.BranchRequest{Name: "review"}, "")
	e.must(err)
	hash := e.upload(alice, ws, "new")
	changes := make([]core.Change, 300)
	for i := range changes {
		changes[i] = put(fmt.Sprintf("files/%03d", i), hash)
	}
	e.commit(alice, ws, side.ID, 1, changes...)
	// An unrelated lease forces a paged tree comparison. A new lease
	// appears after that check, just before publication.
	_, err = e.svc.Acquire(ctx, alice, ws, core.LeaseRequest{Mode: "exclusive", Prefix: "docs"}, "")
	e.must(err)
	var late ports.Lease
	store.beforeTx = func() {
		store.beforeTx = func() {
			late, err = e.svc.Acquire(ctx, alice, ws, core.LeaseRequest{Mode: "exclusive", Prefix: "files/299"}, "")
			e.must(err)
		}
	}
	restore := func(p ports.Principal, path *string) error {
		_, err := e.svc.Restore(ctx, p, seed.first.SnapshotID, core.RestoreRequest{BranchID: side.ID, ExpectedGeneration: 2, Path: path}, "")
		return err
	}
	err = restore(alice, nil)
	wantCode(t, "new lock on page two", err, "lock_conflict", "lock_id", late.ID)
	path := "files"
	wantCode(t, "parent of a locked file", restore(alice, &path), "lock_conflict")
	change := core.CommitRequest{BranchID: seed.branch, ExpectedGeneration: 2, Changes: []core.Change{put("files/299", hash)}}
	_, err = e.svc.Commit(ctx, alice, ws, change, "")
	wantCode(t, "another branch", err, "lock_conflict")
	e.must(restore(proof(alice, late), nil))
	b, err := e.store.GetBranch(ctx, nil, side.ID)
	e.must(err)
	snap, err := e.svc.GetSnapshot(ctx, alice, b.HeadSnapshotID)
	e.must(err)
	if b.Generation != 3 || snap.RootTreeHash.String() != seed.first.RootTreeHash {
		t.Fatal("restore published a different tree or moved the head twice")
	}
}

func TestLeaseExpiresDuringSnapshotDiff(t *testing.T) {
	e, store := newPackEnv(t)
	s := e.seed(alice)
	ws := s.ws.Workspace.ID
	l, err := e.svc.Acquire(ctx, alice, ws, core.LeaseRequest{Mode: "exclusive", Prefix: "docs", TTL: 1}, "")
	e.must(err)
	store.beforeTx = func() { store.beforeTx = func() { e.clock.Advance(time.Second) } }
	request := core.SnapshotRequest{BranchID: s.branch, Files: []core.ManifestEntry{}, Move: true, Generation: 2}
	_, err = e.svc.CreateSnapshot(ctx, proof(alice, l), ws, request, "")
	wantCode(t, "expired during diff", err, "lock_expired")
	b, err := e.store.GetBranch(ctx, nil, s.branch)
	e.must(err)
	if b.HeadSnapshotID != s.first.SnapshotID {
		t.Fatal("expired proof moved the branch")
	}
	// A legacy caller can write once the lease has actually expired.
	_, err = e.svc.CreateSnapshot(ctx, alice, ws, request, "")
	e.must(err)
}

type unavailableLease struct{ *memory.Store }

func (s unavailableLease) GetLease(context.Context, ports.Tx, string) (ports.Lease, error) {
	return ports.Lease{}, ports.ErrLockTimeout
}

func TestLeaseLookupFailureIsRetryable(t *testing.T) {
	e := newEnvStore(t, core.Config{}, func(s *memory.Store) ports.Store { return unavailableLease{s} })
	s := e.seed(alice)
	p := proof(alice, ports.Lease{ID: s.first.SnapshotID, Token: 1})
	_, err := e.svc.Commit(ctx, p, s.ws.Workspace.ID, core.CommitRequest{BranchID: s.branch, ExpectedGeneration: 2, Changes: []core.Change{del("a.txt")}}, "")
	wantCode(t, "cannot verify proof", err, core.CodeDBUnavailable, "reason", core.ReasonLockTimeout)
}
