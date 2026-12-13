package core_test

import (
	"github.com/LUOSENGWA/MFGraph/internal/core"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"strings"
	"sync"
	"testing"
	"time"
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
