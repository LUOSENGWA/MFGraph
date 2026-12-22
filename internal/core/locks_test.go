package core_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LUOSENGWA/MFGraph/internal/core"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/ports/memory"
)

func proof(p ports.Principal, l ports.Lease) ports.Principal {
	p.Proof = ports.LockProof{ID: l.ID, Token: l.Token}
	return p
}

func TestLockLifecycle(t *testing.T) {
	e := newModuleEnv(t, core.Config{})
	v, err := e.svc.CreateWorkspace(ctx, managerP, core.CreateWorkspaceRequest{ProjectID: projP}, "")
	e.must(err)
	ws := v.Workspace.ID
	acquire := func(prefix, mode, instance string) ports.Lease {
		l, err := e.svc.Acquire(ctx, managerP, ws, core.LeaseRequest{Prefix: prefix, Mode: mode, Instance: instance, TTL: 60}, "")
		e.must(err)
		return l
	}
	first := acquire("art/cafe\u0301", "shared", "one")
	second := acquire("art/café/sub", "shared", "two")
	acquire("art/caféteria", "exclusive", "three")
	for _, path := range []string{"art", "art/café", "art/café/child"} {
		_, err = e.svc.Acquire(ctx, managerP, ws, core.LeaseRequest{Prefix: path, Mode: "exclusive"}, "")
		wantCode(t, "overlap", err, "lock_conflict")
	}
	r := core.CommitRequest{BranchID: v.MainBranchID, ExpectedGeneration: 1, Changes: []core.Change{put("art/café/x", e.upload(managerP, ws, "data"))}}
	commit := func(p ports.Principal) error { _, err := e.svc.Commit(ctx, p, ws, r, ""); return err }
	wantCode(t, "uncredentialed", commit(managerP), "lock_conflict")
	wantCode(t, "another instance", commit(proof(managerP, second)), "lock_conflict")
	wantCode(t, "other actor", commit(proof(workerP, first)), "stale_fencing")
	renewed, err := e.svc.UpdateLease(ctx, proof(managerP, first), first.ID, "renew", core.LeaseRequest{TTL: 90}, "")
	e.must(err)
	if renewed.Token != first.Token || renewed.Expires <= first.Expires {
		t.Fatal("renewal")
	}
	admin := workerP
	admin.Grants |= ports.Admin
	args := core.LeaseRequest{Reason: "offline editor"}
	_, err = e.svc.UpdateLease(ctx, managerP, first.ID, "takeover", args, "")
	wantCode(t, "ordinary actor", err, "capability_denied")
	_, err = e.svc.UpdateLease(ctx, managerQ, first.ID, "takeover", args, "")
	wantCode(t, "foreign project", err, "not_found")
	owned, err := e.svc.UpdateLease(ctx, admin, first.ID, "takeover", args, "")
	e.must(err)
	wantCode(t, "old credential", commit(proof(managerP, first)), "stale_fencing")
	e.must(commit(proof(workerP, owned)))
	_, err = e.svc.UpdateLease(ctx, admin, owned.ID, "break-glass", args, "")
	e.must(err)
	e.clock.Advance(2 * time.Minute)
	_, err = e.svc.UpdateLease(ctx, proof(managerP, second), second.ID, "renew", core.LeaseRequest{}, "")
	wantCode(t, "expired", err, "lock_expired")
	e.must(e.svc.SweepLeases(ctx))
	e.must(e.svc.SweepLeases(ctx))
	active, err := e.svc.ListLocks(ctx, managerP, ws, "")
	e.must(err)
	if len(active) != 0 {
		t.Fatal("stale active lease")
	}
	events, _ := e.store.Events(ctx)
	exp := 0
	for _, ev := range events {
		if !strings.HasPrefix(ev.Type, "mfgraph.lock_") {
			continue
		}
		if ev.Type == ports.EventLockExpired {
			exp++
		}
		for _, secret := range []string{"fencing_token", "path_prefix", "offline editor", "reason", "holder_instance_id"} {
			if strings.Contains(string(ev.Payload), secret) {
				t.Errorf("leaked %s", secret)
			}
		}
	}
	if exp != 2 {
		t.Fatal("wrong expiration count", exp)
	}
}

func TestConcurrentExclusiveAndComplete(t *testing.T) {
	e := newEnv(t, core.Config{})
	ws := e.workspace(alice).Workspace.ID
	ticket, err := e.svc.InitUpload(ctx, alice, core.InitUploadRequest{WorkspaceID: ws, Path: "docs/file", Size: 1}, "")
	e.must(err)
	part, err := e.svc.PutPart(ctx, alice, ticket.ID, 1, strings.NewReader("x"), 1)
	e.must(err)
	var wg sync.WaitGroup
	wins := make(chan ports.Lease, 8)
	for range 8 {
		wg.Go(func() {
			l, err := e.svc.Acquire(ctx, alice, ws, core.LeaseRequest{Prefix: "docs", Mode: "exclusive"}, "")
			if err == nil {
				wins <- l
			} else if core.CodeOf(err) != "lock_conflict" {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(wins) != 1 {
		t.Fatal("winners", len(wins))
	}
	l := <-wins
	_, err = e.svc.CompleteUpload(ctx, alice, ticket.ID, []ports.Part{part}, "")
	wantCode(t, "late lease", err, "lock_conflict")
	_, err = e.svc.CompleteUpload(ctx, proof(alice, l), ticket.ID, []ports.Part{part}, "")
	e.must(err)
	for range 2 {
		_, err = e.svc.UpdateLease(ctx, proof(alice, l), l.ID, "release", core.LeaseRequest{}, "")
		e.must(err)
	}
}

// The first non-transactional read after the manifest freezes is the start
// of assembly. Replace the lease there to exercise the final transaction.
type leaseDuringAssembly struct {
	*memory.Store
	afterFreeze func()
}

func (s *leaseDuringAssembly) UploadParts(ctx context.Context, tx ports.Tx, id string) ([]ports.Part, error) {
	if tx == nil && s.afterFreeze != nil {
		u, err := s.GetUpload(ctx, nil, id)
		if err != nil {
			return nil, err
		}
		if u.Status == ports.UploadCompleting {
			fn := s.afterFreeze
			s.afterFreeze = nil
			fn()
		}
	}
	return s.Store.UploadParts(ctx, tx, id)
}

func TestUploadFencingAndSettlement(t *testing.T) {
	wrapper := new(leaseDuringAssembly)
	e := newEnvStore(t, core.Config{}, func(s *memory.Store) ports.Store { wrapper.Store = s; return wrapper })
	ws := e.workspace(alice).Workspace.ID
	ticket, err := e.svc.InitUpload(ctx, alice, core.InitUploadRequest{WorkspaceID: ws, Path: "media/file", Size: 1}, "")
	e.must(err)
	part, err := e.svc.PutPart(ctx, alice, ticket.ID, 1, strings.NewReader("x"), 1)
	e.must(err)
	l, err := e.svc.Acquire(ctx, alice, ws, core.LeaseRequest{Prefix: "media", Mode: "exclusive"}, "")
	e.must(err)
	check := func(status string, usage ports.Usage) {
		t.Helper()
		v, err := e.store.GetUpload(ctx, nil, ticket.ID)
		e.must(err)
		got, err := e.svc.WorkspaceUsage(ctx, alice, ws)
		e.must(err)
		if v.Status != status || got != usage {
			t.Fatalf("session=%s usage=%+v, want %s %+v", v.Status, got, status, usage)
		}
	}
	complete := func(p ports.Principal) error {
		_, err := e.svc.CompleteUpload(ctx, p, ticket.ID, []ports.Part{part}, "settle")
		return err
	}
	wantCode(t, "locked before freeze", complete(alice), "lock_conflict")
	check(ports.Uploading, ports.Usage{Reserved: 1})
	// A refused completion must still permit part replacement.
	part, err = e.svc.PutPart(ctx, alice, ticket.ID, 1, strings.NewReader("y"), 1)
	e.must(err)
	var next ports.Lease
	wrapper.afterFreeze = func() {
		admin := alice
		admin.Grants |= ports.Admin
		next, err = e.svc.UpdateLease(ctx, admin, l.ID, "takeover", core.LeaseRequest{Reason: "client disconnected"}, "")
		e.must(err)
	}
	wantCode(t, "takeover during assembly", complete(proof(alice, l)), "stale_fencing")
	check(ports.UploadCompleting, ports.Usage{Reserved: 1})
	e.must(complete(proof(alice, next)))
	check(ports.UploadCompleted, ports.Usage{Used: 1})
	// Replaying a completed manifest is a read, even after the lease changes.
	_, err = e.svc.CompleteUpload(ctx, alice, ticket.ID, []ports.Part{part}, "")
	e.must(err)
	check(ports.UploadCompleted, ports.Usage{Used: 1})
}

type failTakeoverStore struct {
	*memory.Store
	reject bool
}

func (s *failTakeoverStore) Append(ctx context.Context, tx ports.Tx, ev ports.Event) error {
	// Fail only after the original lease was released and its event appended.
	if s.reject && ev.Type == ports.EventLockAcquired {
		return ports.ErrLockTimeout
	}
	return s.Store.Append(ctx, tx, ev)
}

func TestTakeoverAtomicityAndReplay(t *testing.T) {
	db := new(failTakeoverStore)
	e := newEnvStore(t, core.Config{}, func(s *memory.Store) ports.Store { db.Store = s; return db })
	ws := e.workspace(alice).Workspace.ID
	original, err := e.svc.Acquire(ctx, alice, ws, core.LeaseRequest{Mode: "exclusive"}, "")
	e.must(err)
	before, err := db.Events(ctx)
	e.must(err)
	admin := alice
	admin.Grants |= ports.Admin
	replace := func(reason string) (ports.Lease, error) {
		return e.svc.UpdateLease(ctx, admin, original.ID, "takeover", core.LeaseRequest{Reason: reason}, "recover")
	}
	_, err = replace("  ")
	wantCode(t, "missing reason", err, core.CodeInvalidRequest)
	db.reject = true
	_, err = replace("editor unavailable")
	wantCode(t, "interrupted takeover", err, core.CodeDBUnavailable)
	after, err := db.Events(ctx)
	e.must(err)
	stillHeld, err := db.GetLease(ctx, nil, original.ID)
	e.must(err)
	if len(after) != len(before) || stillHeld.Status != "active" || stillHeld.Reason != "" {
		t.Fatal("partial takeover or audit record survived rollback")
	}
	_, err = e.svc.UpdateLease(ctx, proof(alice, original), original.ID, "renew", core.LeaseRequest{}, "")
	e.must(err)
	db.reject = false
	next, err := replace("editor unavailable")
	e.must(err)
	replay, err := replace("editor unavailable")
	e.must(err)
	if next.ID == original.ID || next.Token != original.Token+1 || replay.ID != next.ID || replay.Token != next.Token {
		t.Fatal("takeover must bump the fence exactly once")
	}
	_, err = replace("different request")
	wantCode(t, "changed reason", err, "idempotency_key_reuse")
	after, err = db.Events(ctx)
	e.must(err)
	tail := after[len(before):]
	if len(tail) != 2 || tail[0].Type != ports.EventLockReleased || tail[0].AggregateID != original.ID || tail[1].Type != ports.EventLockAcquired || tail[1].AggregateID != next.ID {
		t.Fatal("expected one release followed by one acquisition")
	}
	if strings.Contains(e.logs.String(), "editor unavailable") {
		t.Fatal("audit reason leaked into service logs")
	}
}
