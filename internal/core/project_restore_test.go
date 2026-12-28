package core_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/LUOSENGWA/MFGraph/internal/core"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/ports/memory"
	"github.com/LUOSENGWA/MFGraph/internal/storagekey"
)

func (e *env) projectTarget() (seeded, ports.ProjectCommit) {
	e.t.Helper()
	s := e.seed(alice)
	ws := s.ws.Workspace
	r, err := e.svc.CreateProjectCommit(ctx, alice, ws.ProjectID, core.ProjectRequest{Auto: true}, "")
	e.must(err)
	e.commit(alice, ws.ID, s.branch, 2, del("a.txt"))
	return s, r.Commit
}

func TestProjectRestoreMissingObject(t *testing.T) {
	e := newEnv(t, core.Config{SmallFileBytes: -1})
	s, c := e.projectTarget()
	f, err := e.svc.GetFile(ctx, alice, s.first.SnapshotID, "a.txt")
	e.must(err)
	e.must(e.objs.Delete(ctx, storagekey.Join(s.ws.Workspace.StoragePrefix, storagekey.ObjectKey(f.Entry.Hash))))
	op, err := e.svc.RestoreProject(ctx, alice, c.ProjectID, c.ID, nil, "")
	e.must(err)
	b, err := e.store.GetBranch(ctx, nil, s.branch)
	e.must(err)
	if op.Status != "failed" || op.Entries[0].Code != core.CodeBlobMissing || b.Generation != 3 || op.Entries[0].Before != "" {
		t.Fatal("restored missing content", op, b.Generation)
	}
}

func TestProjectRestoreFencedAtPublication(t *testing.T) {
	e, store := newPackEnv(t)
	s, c := e.projectTarget()
	ws := s.ws.Workspace.ID
	l, err := e.svc.Acquire(ctx, alice, ws, core.LeaseRequest{Mode: "exclusive", Prefix: "a.txt", TTL: 1}, "")
	e.must(err)
	// Start the operation, then check the lease and diff, then publish.
	store.beforeTx = func() { store.beforeTx = func() { store.beforeTx = func() { e.clock.Advance(time.Second) } } }
	op, err := e.svc.RestoreProject(ctx, proof(alice, l), c.ProjectID, c.ID, nil, "")
	e.must(err)
	if op.Status != "failed" || op.Entries[0].Code != "lock_expired" {
		t.Fatal("expired proof moved the branch", op)
	}
	b, err := e.store.GetBranch(ctx, nil, s.branch)
	e.must(err)
	if b.Generation != 3 {
		t.Fatal(b)
	}
}

func TestProjectRestoreLosesBranchRace(t *testing.T) {
	e, store := newPackEnv(t)
	s, c := e.projectTarget()
	ws := s.ws.Workspace.ID
	body := e.upload(alice, ws, "winner")
	var winner string
	store.beforeTx = func() {
		store.beforeTx = func() { winner = e.commit(alice, ws, s.branch, 3, put("winner", body)).SnapshotID }
	}
	op, err := e.svc.RestoreProject(ctx, alice, c.ProjectID, c.ID, nil, "")
	e.must(err)
	if op.Status != "failed" || op.Entries[0].Code != core.CodeConflict {
		t.Fatal(op)
	}
	b, err := e.store.GetBranch(ctx, nil, s.branch)
	e.must(err)
	if b.HeadSnapshotID != winner {
		t.Fatal("winning commit lost")
	}
	op, err = e.svc.RetryProjectRestore(ctx, alice, c.ProjectID, op.ID, "retry")
	e.must(err)
	pre, err := e.svc.GetSnapshot(ctx, alice, op.Entries[0].Before)
	e.must(err)
	if op.Status != "completed" || len(pre.ParentIDs) != 1 || pre.ParentIDs[0] != winner || e.read(alice, pre.ID, "winner") != "winner" {
		t.Fatal(op, pre)
	}
}

type restoreStore struct {
	*memory.Store
	fail     string
	inserted int
}

func (s *restoreStore) InsertOperation(ctx context.Context, x ports.Tx, op ports.Operation) error {
	s.inserted++
	return s.Store.InsertOperation(ctx, x, op)
}
func (s *restoreStore) Append(ctx context.Context, x ports.Tx, ev ports.Event) error {
	if ev.Type == s.fail {
		return errors.New("private storage detail")
	}
	return s.Store.Append(ctx, x, ev)
}

func TestProjectRestoreRollsBackAndResumes(t *testing.T) {
	db := new(restoreStore)
	e := newEnvStore(t, core.Config{}, func(m *memory.Store) ports.Store { db.Store = m; return db })
	s, c := e.projectTarget()
	before, err := db.Events(ctx)
	e.must(err)
	db.fail = ports.EventSnapshotRestored
	op, err := e.svc.RestoreProject(ctx, alice, c.ProjectID, c.ID, nil, "initial")
	e.must(err)
	b, err := db.GetBranch(ctx, nil, s.branch)
	e.must(err)
	after, err := db.Events(ctx)
	e.must(err)
	if b.Generation != 3 || op.Status != "failed" || op.Entries[0].Message != "workspace restore failed" || op.Entries[0].Before != "" || len(after) != len(before)+1 || after[len(before)].Type != ports.EventProjectRestoreCompleted {
		t.Fatal(op, b.Generation, len(after)-len(before))
	}
	// The workspace transaction commits but finalization is interrupted.
	db.fail = ports.EventProjectRestoreCompleted
	_, err = e.svc.RetryProjectRestore(ctx, alice, c.ProjectID, op.ID, "retry")
	if err == nil {
		t.Fatal("missing finalization error")
	}
	pending, err := e.svc.ProjectRestore(ctx, alice, c.ProjectID, op.ID)
	e.must(err)
	if pending.Status != "pending" || pending.Entries[0].Status != "completed" {
		t.Fatal(pending)
	}
	db.fail = ""
	done, err := e.svc.RetryProjectRestore(ctx, alice, c.ProjectID, op.ID, "retry")
	e.must(err)
	again, err := e.svc.RestoreProject(ctx, alice, c.ProjectID, c.ID, nil, "initial")
	e.must(err)
	if done.Attempt != 2 || done.Status != "completed" || done.Entries[0] != pending.Entries[0] || again.Entries[0] != done.Entries[0] || db.inserted != 1 {
		t.Fatal(done, again)
	}
	rows, err := db.Events(ctx)
	e.must(err)
	tail := rows[len(after):]
	if len(tail) != 4 {
		t.Fatal("unexpected event count", len(tail))
	}
	for i, kind := range []string{ports.EventSnapshotCreated, ports.EventSnapshotRestored, ports.EventBranchUpdated, ports.EventProjectRestoreCompleted} {
		if tail[i].Type != kind || i > 0 && tail[i].CreatedAtUs <= tail[i-1].CreatedAtUs {
			t.Errorf("out of order at %d: %s %d", i, tail[i].Type, tail[i].CreatedAtUs)
		}
	}
	events := decodeEvents(t, tail)
	if events[0].Data["trigger_kind"] != "pre_restore" || events[1].Data["restored_from"] != s.first.SnapshotID || events[2].Data["head_snapshot_id"] != done.Entries[0].Restored || events[3].Data["operation_id"] != op.ID {
		t.Fatal(events)
	}
}

func TestProjectRestoreRejectsUnscopedProofBeforeCreation(t *testing.T) {
	db := new(restoreStore)
	e := newEnvStore(t, core.Config{}, func(m *memory.Store) ports.Store { db.Store = m; return db })
	s, c := e.projectTarget()
	for _, pr := range []ports.LockProof{{Token: 1}, {ID: s.branch, Token: 1}} {
		p := alice
		p.Proof = pr
		_, err := e.svc.RestoreProject(ctx, p, c.ProjectID, c.ID, nil, "")
		wantCode(t, "invalid proof", err, "stale_fencing")
	}
	if db.inserted != 0 {
		t.Fatal("unreachable operation persisted")
	}
}

func TestProjectRestoreConcurrentResume(t *testing.T) {
	e, store := newPackEnv(t)
	s, c := e.projectTarget()
	// Simulate disconnection after the idempotency key and the pending
	// operation have committed but before a workspace can be changed.
	req, cancel := context.WithCancel(ctx)
	defer cancel()
	store.beforeTx = func() { store.beforeTx = func() { store.beforeTx = cancel } }
	_, err := e.svc.RestoreProject(req, alice, c.ProjectID, c.ID, nil, "disconnect")
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	const workers = 8
	type result struct {
		op  ports.Operation
		err error
	}
	results := make(chan result, workers)
	for range workers {
		go func() {
			op, err := e.svc.RestoreProject(ctx, alice, c.ProjectID, c.ID, nil, "disconnect")
			results <- result{op, err}
		}()
	}
	var id string
	for range workers {
		r := <-results
		e.must(r.err)
		if r.op.Status != "completed" || r.op.Attempt != 1 || id != "" && r.op.ID != id {
			t.Fatal(r.op)
		}
		id = r.op.ID
	}
	b, err := e.store.GetBranch(ctx, nil, s.branch)
	e.must(err)
	rows, err := e.store.Events(ctx)
	e.must(err)
	var moves, finished int
	for _, v := range rows {
		switch v.Type {
		case ports.EventSnapshotRestored:
			moves++
		case ports.EventProjectRestoreCompleted:
			finished++
		}
	}
	if b.Generation != 4 || moves != 1 || finished != 1 {
		t.Fatal(b.Generation, moves, finished)
	}
}

func TestProjectRestoreProofLookupFailure(t *testing.T) {
	e := newEnvStore(t, core.Config{}, func(s *memory.Store) ports.Store { return unavailableLease{s} })
	s, c := e.projectTarget()
	p := proof(alice, ports.Lease{ID: s.branch, Token: 1})
	_, err := e.svc.RestoreProject(ctx, p, c.ProjectID, c.ID, nil, "")
	wantCode(t, "verify lease", err, core.CodeDBUnavailable, "reason", core.ReasonLockTimeout)
}
