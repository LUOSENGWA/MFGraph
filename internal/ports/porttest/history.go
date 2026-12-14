package porttest

import (
	"context"
	"errors"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"reflect"
	"testing"
)

func testHistory(t *testing.T, s Store) {
	c := ports.ProjectCommit{ID: brA, ProjectID: "project", Message: "音", Consistency: "observed", Created: 100, Author: "creator", Entries: []ports.ProjectEntry{{WorkspaceID: wsA, SnapshotID: "snap", RefName: "main", Observed: 100}}}
	pin := ports.Pin{ID: "retained", WorkspaceID: wsA, SnapshotID: "snap", Owner: "owner", Created: 1, Expires: 9, Reason: "keep"}
	op := ports.Operation{ID: "operation", ProjectID: c.ProjectID, CommitID: c.ID, Actor: "creator", Status: "pending", Attempt: 1, Created: 2, Updated: 2, Entries: []ports.RestoreEntry{{WorkspaceID: wsA, BranchID: brA, Target: "snap", Generation: 1, Status: "pending", Updated: 2}}}
	tx(t, s, func(x ports.Tx) error {
		if ok, e := s.SaveCommit(ctx, x, c, ports.ProjectHead{}); !ok || e != nil {
			t.Fatal(ok, e)
		}
		if e := s.SavePin(ctx, x, pin); e != nil {
			return e
		}
		return s.InsertOperation(ctx, x, op)
	})
	head, err := s.ProjectHead(ctx, c.ProjectID)
	if err != nil || head.Generation != 1 || head.ID != c.ID {
		t.Fatal(head, err)
	}
	got, err := s.ProjectCommit(ctx, c.ProjectID, c.ID)
	if err != nil || !reflect.DeepEqual(got, c) {
		t.Fatal(got, err)
	}
	timeline, err := s.ProjectTimeline(ctx, c.ProjectID, ports.TimelineCursor{}, 1)
	if err != nil || len(timeline) != 1 || !reflect.DeepEqual(timeline[0], c) {
		t.Fatal(timeline, err)
	}
	pins, err := s.Pins(ctx, "snap", 8)
	if err != nil || len(pins) != 1 || pins[0] != pin {
		t.Fatal(pins, err)
	}
	pins, err = s.Pins(ctx, "snap", 9)
	if err != nil || len(pins) != 0 {
		t.Fatal("expiry", pins, err)
	}
	stop := errors.New("interruption")
	err = s.WithTx(ctx, func(ctx context.Context, x ports.Tx) error {
		before, e := s.Operation(ctx, x, c.ProjectID, op.ID)
		if e != nil || !reflect.DeepEqual(before, op) {
			t.Fatal(before, e)
		}
		before.Status = "completed"
		before.Entries[0].Status = "completed"
		if err := s.UpdateOperation(ctx, x, before); err != nil {
			return err
		}
		if err := s.SaveRestoreEntry(ctx, x, op.ID, before.Entries[0]); err != nil {
			return err
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	after, err := s.Operation(ctx, nil, c.ProjectID, op.ID)
	if err != nil || !reflect.DeepEqual(after, op) {
		t.Fatal("incomplete rollback", after, err)
	}
}
