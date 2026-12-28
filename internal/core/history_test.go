package core_test

import (
	"context"
	"testing"
	"time"

	"github.com/LUOSENGWA/MFGraph/internal/core"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/ports/memory"
)

func TestProjectHistorySelectionAndCursor(t *testing.T) {
	e := newEnv(t, core.Config{})
	a := e.seed(alice)
	project := a.ws.Workspace.ProjectID
	b, err := e.svc.CreateWorkspace(ctx, alice, core.CreateWorkspaceRequest{ProjectID: project}, "")
	e.must(err)
	second := e.commit(alice, b.Workspace.ID, b.MainBranchID, 1, put("second", e.upload(alice, b.Workspace.ID, "body")))
	one := ports.ProjectEntry{WorkspaceID: a.ws.Workspace.ID, SnapshotID: a.first.SnapshotID}
	two := ports.ProjectEntry{WorkspaceID: b.Workspace.ID, SnapshotID: second.SnapshotID}
	first := core.ProjectRequest{Entries: []ports.ProjectEntry{one}, Message: "initial"}
	before := len(e.objs.Keys())
	c1, err := e.svc.CreateProjectCommit(ctx, alice, project, first, "first")
	e.must(err)
	c2, err := e.svc.CreateProjectCommit(ctx, alice, project, core.ProjectRequest{Parent: c1.Commit.ID, Entries: []ports.ProjectEntry{two}}, "")
	e.must(err)
	replay, err := e.svc.CreateProjectCommit(ctx, alice, project, first, "first")
	e.must(err)
	if replay.Commit.ID != c1.Commit.ID || len(e.objs.Keys()) != before {
		t.Fatal("replay created a commit or copied a file")
	}
	items, h, next, err := e.svc.ProjectTimeline(ctx, alice, project, core.Page{Limit: 1})
	e.must(err)
	if h.ID != c2.Commit.ID || h.Generation != 2 || len(items) != 1 || items[0].ID != h.ID || items[0].Entries[0] != two || next == "" {
		t.Fatal(items, h, next)
	}
	items, _, end, err := e.svc.ProjectTimeline(ctx, alice, project, core.Page{Cursor: next})
	e.must(err)
	if len(items) != 1 || items[0].ID != c1.Commit.ID || end != "" {
		t.Fatal(items, end)
	}
	other := e.seed(alice)
	_, _, _, err = e.svc.ProjectTimeline(ctx, alice, other.ws.Workspace.ProjectID, core.Page{Cursor: next})
	wantCode(t, "project-scoped cursor", err, core.CodeInvalidRequest, "reason", core.ReasonInvalidCursor)
	diff, err := e.svc.ProjectDiff(ctx, alice, project, c1.Commit.ID, c2.Commit.ID, 1)
	e.must(err)
	if diff.Added != 1 || diff.Removed != 1 || diff.Changed != 0 || !diff.Truncated || len(diff.Items) != 2 || len(diff.Items[0].Files)+len(diff.Items[1].Files) != 1 {
		t.Fatal(diff)
	}
	for _, tc := range []struct {
		r    core.ProjectRequest
		code string
	}{
		{core.ProjectRequest{Auto: true, Entries: []ports.ProjectEntry{}}, core.CodeInvalidRequest},
		{core.ProjectRequest{Entries: []ports.ProjectEntry{one, one}}, core.CodeInvalidRequest},
		{core.ProjectRequest{Entries: []ports.ProjectEntry{{WorkspaceID: one.WorkspaceID, SnapshotID: two.SnapshotID}}}, core.CodeNotFound},
		{core.ProjectRequest{Entries: []ports.ProjectEntry{{WorkspaceID: one.WorkspaceID, SnapshotID: other.first.SnapshotID}}}, core.CodeNotFound},
		{core.ProjectRequest{Entries: []ports.ProjectEntry{{WorkspaceID: one.WorkspaceID, SnapshotID: project}}}, "snapshot_missing"},
		{core.ProjectRequest{Auto: true, Parent: c1.Commit.ID}, "project_ref_conflict"},
	} {
		_, err = e.svc.CreateProjectCommit(ctx, alice, project, tc.r, "")
		wantCode(t, "rejected set", err, tc.code)
	}
	_, err = e.svc.GetProjectCommit(ctx, bob, project, c1.Commit.ID)
	wantCode(t, "foreign commit", err, core.CodeNotFound)
	_, err = e.svc.GetProjectCommit(ctx, alice, project, c1.Commit.ID+" ")
	wantCode(t, "padded id", err, core.CodeInvalidRequest)
	h, err = e.store.ProjectHead(ctx, project)
	e.must(err)
	if h.Generation != 2 {
		t.Fatal(h)
	}
}

func TestSnapshotPinScopeAndExpiry(t *testing.T) {
	e := newEnv(t, core.Config{})
	s := e.seed(alice)
	snap := s.first.SnapshotID
	at := e.clock.Now().Add(time.Second).UnixMicro()
	pin, err := e.svc.Pin(ctx, alice, snap, "export", at, "pin")
	e.must(err)
	again, err := e.svc.Pin(ctx, alice, snap, "export", at, "pin")
	e.must(err)
	if again != pin {
		t.Fatal("pin replay changed identity")
	}
	_, err = e.svc.Pins(ctx, bob, snap)
	wantCode(t, "private pins", err, core.CodeNotFound)
	wantCode(t, "other project", e.svc.Unpin(ctx, bob, pin.ID), core.CodeNotFound)
	wantCode(t, "padded id", e.svc.Unpin(ctx, alice, pin.ID+" "), core.CodeInvalidRequest)
	pins, err := e.svc.Pins(ctx, alice, snap)
	e.must(err)
	if len(pins) != 1 {
		t.Fatal(pins)
	}
	e.clock.Advance(time.Second)
	pins, err = e.svc.Pins(ctx, alice, snap)
	e.must(err)
	if len(pins) != 0 {
		t.Fatal("expired pin returned")
	}
	_, err = e.svc.Pin(ctx, alice, snap, "past", at, "")
	wantCode(t, "expiry", err, core.CodeInvalidRequest)
	for _, reason := range []string{"  ", "bad\x00label"} {
		_, err = e.svc.Pin(ctx, alice, snap, reason, 0, "")
		wantCode(t, "reason", err, core.CodeInvalidRequest)
	}
	e.must(e.svc.Unpin(ctx, alice, pin.ID))
	e.must(e.svc.Unpin(ctx, alice, pin.ID))
}

type timelineRace struct {
	*memory.Store
	afterHead func()
}

func (db *timelineRace) ProjectHead(ctx context.Context, project string) (ports.ProjectHead, error) {
	h, err := db.Store.ProjectHead(ctx, project)
	if f := db.afterHead; f != nil {
		db.afterHead = nil
		f()
	}
	return h, err
}

func TestProjectTimelineUsesObservedHead(t *testing.T) {
	db := new(timelineRace)
	e := newEnvStore(t, core.Config{}, func(s *memory.Store) ports.Store { db.Store = s; return db })
	seed := e.seed(alice)
	project := seed.ws.Workspace.ProjectID
	create := func() {
		_, err := e.svc.CreateProjectCommit(ctx, alice, project, core.ProjectRequest{Auto: true}, "")
		e.must(err)
	}
	for gen := int64(0); gen < 2; gen++ {
		db.afterHead = create
		items, h, next, err := e.svc.ProjectTimeline(ctx, alice, project, core.Page{Limit: 1})
		e.must(err)
		if h.Generation != gen || next != "" || int64(len(items)) != gen || len(items) > 0 && items[0].ID != h.ID {
			t.Fatal("page and ref disagree", h, len(items), next)
		}
	}
	items, h, _, err := e.svc.ProjectTimeline(ctx, alice, project, core.Page{})
	e.must(err)
	if h.Generation != 2 || len(items) != 2 || items[0].ID != h.ID {
		t.Fatal(items, h)
	}
}
