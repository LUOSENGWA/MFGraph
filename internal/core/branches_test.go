package core_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/LUOSENGWA/MFGraph/internal/core"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

func TestCollaborationContainment(t *testing.T) {
	e := newModuleEnv(t, core.Config{})
	a, b := e.moduleSeed(managerP), e.moduleSeed(managerQ)
	ws := a.ws.Workspace.ID
	w, err := e.svc.CreateWorkstream(ctx, managerP, ws, core.StreamRequest{Name: "Review"}, "")
	e.must(err)
	l, err := e.svc.Acquire(ctx, managerP, ws, core.LeaseRequest{Mode: "exclusive"}, "")
	e.must(err)
	const missing = "01JD3X5Q8Z9W2V4T6R8P0N2MZZ"
	for _, tc := range []struct {
		name, id string
		call     func(string) error
	}{
		{"admin", l.ID, func(id string) error {
			_, err := e.svc.UpdateLease(ctx, managerQ, id, "takeover", core.LeaseRequest{Reason: "lost"}, "")
			return err
		}},
		{"archive", w.Stream.ID, func(id string) error { return e.svc.ArchiveWorkstream(ctx, managerQ, id, "") }},
		{"join", w.Stream.ID, func(id string) error {
			_, err := e.svc.CreateBranch(ctx, managerQ, b.ws.Workspace.ID, core.BranchRequest{Name: "other", WorkstreamID: id}, "")
			return err
		}},
		{"fork", a.first.SnapshotID, func(id string) error {
			_, err := e.svc.CreateBranch(ctx, managerQ, b.ws.Workspace.ID, core.BranchRequest{Name: "other", FromSnapshotID: id}, "")
			return err
		}},
		{"parent", a.first.SnapshotID, func(id string) error {
			_, err := e.svc.CreateSnapshot(ctx, managerQ, b.ws.Workspace.ID, core.SnapshotRequest{BranchID: b.branch, Parents: []string{id}}, "")
			return err
		}},
	} {
		var foreign, absent *core.Error
		if !errorAs(tc.call(tc.id), &foreign) || !errorAs(tc.call(missing), &absent) || foreign.Code != core.CodeNotFound || absent.Code != foreign.Code || foreign.Message != absent.Message || len(foreign.Details)+len(absent.Details) != 0 {
			t.Errorf("%s: foreign=%v missing=%v", tc.name, foreign, absent)
		}
	}
	reader := managerP
	reader.Grants = ports.Read
	_, err = e.svc.CreateWorkstream(ctx, reader, ws, core.StreamRequest{Name: "test"}, "")
	wantCode(t, "reader", err, "capability_denied")
	_, err = e.svc.Acquire(ctx, reader, ws, core.LeaseRequest{Mode: "exclusive"}, "")
	wantCode(t, "reader", err, "capability_denied")
	_, err = e.svc.ListLocks(ctx, reader, ws+" ", "")
	wantCode(t, "noncanonical workspace ID", err, core.CodeInvalidRequest)
	err = e.svc.ArchiveWorkstream(ctx, managerP, w.Stream.ID+" ", "")
	wantCode(t, "noncanonical workstream ID", err, core.CodeInvalidRequest)
}

func TestArchiveAcrossPagesAndReplay(t *testing.T) {
	e := newEnv(t, core.Config{})
	seed := e.seed(alice)
	ws := seed.ws.Workspace.ID
	create := func(name string) core.StreamResult {
		w, err := e.svc.CreateWorkstream(ctx, alice, ws, core.StreamRequest{Name: name}, "")
		e.must(err)
		return w
	}
	first, other := create("first"), create("other")
	list, next, err := e.svc.ListWorkstreams(ctx, alice, ws, core.Page{Limit: 1})
	e.must(err)
	if len(list) != 1 || list[0].ID != first.Stream.ID || next == "" {
		t.Fatal("first page")
	}
	list, next, err = e.svc.ListWorkstreams(ctx, alice, ws, core.Page{Limit: 1, Cursor: next})
	e.must(err)
	if len(list) != 1 || list[0].ID != other.Stream.ID || next != "" {
		t.Fatal("second page")
	}
	add := func(stream, name string) (ports.Branch, error) {
		return e.svc.CreateBranch(ctx, alice, ws, core.BranchRequest{WorkstreamID: stream, Name: name}, "")
	}
	for i := range 130 {
		_, err := add(first.Stream.ID, fmt.Sprintf("a%03d", i))
		e.must(err)
	}
	side, err := add(first.Stream.ID, "Straße")
	e.must(err)
	_, err = add(first.Stream.ID, "STRASSE")
	wantCode(t, "folded duplicate after first page", err, core.CodeConflict)
	_, err = add(other.Stream.ID, "STRASSE")
	e.must(err)
	r := e.commit(alice, ws, side.ID, 1, del("a.txt"))
	e.clock.Advance(-time.Minute)
	for _, key := range []string{"archive", "archive", ""} {
		e.must(e.svc.ArchiveWorkstream(ctx, alice, first.Stream.ID, key))
	}
	all, _, err := e.svc.ListBranches(ctx, alice, ws, core.Page{Limit: 500})
	e.must(err)
	archived := 0
	for _, b := range all {
		if b.WorkstreamID == first.Stream.ID {
			if b.Status != "archived" {
				t.Fatal("missed archive", b.RefName)
			}
			archived++
		} else if b.Status != ports.StatusActive {
			t.Fatal("archived unrelated branch")
		}
		if b.ID == side.ID && (b.HeadSnapshotID != r.SnapshotID || b.Generation != 3 || b.UpdatedAtUs <= r.CreatedAtUs+1) {
			t.Fatal("invalid archived head", b)
		}
	}
	ev, err := e.store.Events(ctx)
	e.must(err)
	deleted := 0
	for _, v := range ev {
		if v.Type == ports.EventBranchDeleted {
			deleted++
		}
	}
	if archived != 132 || deleted != archived {
		t.Fatalf("archived %d branches with %d events", archived, deleted)
	}
	_, err = e.svc.Restore(ctx, alice, seed.first.SnapshotID, core.RestoreRequest{BranchID: side.ID, ExpectedGeneration: 3}, "")
	wantCode(t, "archived restore", err, core.CodeConflict)
	_, err = e.svc.CreateSnapshot(ctx, alice, ws, core.SnapshotRequest{BranchID: side.ID}, "")
	wantCode(t, "archived snapshot", err, core.CodeConflict)
	if got := e.read(alice, r.SnapshotID, "docs/b.txt"); got != "second file\n" {
		t.Fatal("history lost")
	}
}
