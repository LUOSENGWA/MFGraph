package core_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/core"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/ports/memory"
)

type manifestStore struct {
	*memory.Store
	hideAtPublication  bool
	checked, published int
}

func (s *manifestStore) GetBlobs(ctx context.Context, tx ports.Tx, ws string, hashes []contenthash.Hash) (map[contenthash.Hash]ports.Blob, error) {
	got, err := s.Store.GetBlobs(ctx, tx, ws, hashes)
	if tx == nil {
		s.checked += len(hashes)
	} else {
		s.published += len(hashes)
		if s.hideAtPublication && len(hashes) > 0 {
			delete(got, hashes[0])
		}
	}
	return got, err
}

func TestManifestPublicationAndRollback(t *testing.T) {
	db := new(manifestStore)
	e := newEnvStore(t, core.Config{}, func(m *memory.Store) ports.Store { db.Store = m; return db })
	w := e.workspace(alice)
	ws := w.Workspace.ID
	hash := e.upload(alice, ws, "abc")
	req := core.SnapshotRequest{BranchID: w.MainBranchID, Generation: 1, Move: true}
	for i := range 300 {
		req.Files = append(req.Files, core.ManifestEntry{Path: fmt.Sprintf("files/%03d", i), Hash: hash})
	}
	events, err := db.Events(ctx)
	e.must(err)
	db.hideAtPublication = true
	_, err = e.svc.CreateSnapshot(ctx, alice, ws, req, "publish")
	wantCode(t, "lost staged content", err, core.CodeBlobMissing)
	head, err := db.GetBranch(ctx, nil, w.MainBranchID)
	e.must(err)
	h, err := contenthash.Parse(hash)
	e.must(err)
	b, err := db.GetBlob(ctx, nil, ws, h)
	e.must(err)
	after, err := db.Events(ctx)
	e.must(err)
	snaps, _, err := e.svc.Timeline(ctx, alice, ws, "", core.Page{})
	e.must(err)
	if head.Generation != 1 || head.HeadSnapshotID != "" || b.Status != ports.BlobStaged || len(events) != len(after) || len(snaps) != 0 {
		t.Fatal("partial publication")
	}
	db.hideAtPublication = false
	db.checked, db.published = 0, 0
	e.clock.Advance(-time.Minute)
	v, err := e.svc.CreateSnapshot(ctx, alice, ws, req, "publish")
	e.must(err)
	replay, err := e.svc.CreateSnapshot(ctx, alice, ws, req, "publish")
	e.must(err)
	if replay.ID != v.ID || v.EntryCount != 300 || v.TotalBytes != 900 || v.CreatedAtUs < head.UpdatedAtUs+2 || db.checked != 1 || db.published != 1 {
		t.Fatalf("snapshot=%+v replay=%s checks=%d published=%d", v, replay.ID, db.checked, db.published)
	}
	after, err = db.Events(ctx)
	e.must(err)
	n := len(events)
	if len(after) != n+2 || after[n].Type != ports.EventSnapshotCreated || after[n+1].Type != ports.EventBranchUpdated {
		t.Fatal("incorrect event order or repeated event")
	}
	if got := e.read(alice, v.ID, "files/299"); got != "abc" {
		t.Fatal("wrong imported file")
	}
}

func TestManifestValidationAndCheckpoint(t *testing.T) {
	e := newEnv(t, core.Config{})
	seed := e.seed(alice)
	ws := seed.ws.Workspace.ID
	hash := e.upload(alice, ws, "hello")
	badSize := int64(1)
	badMode := 0
	for _, r := range []core.SnapshotRequest{
		{Move: true, Files: []core.ManifestEntry{}},
		{BranchID: seed.branch, Move: true},
		{BranchID: seed.branch, Trigger: "pre_restore"},
		{BranchID: seed.branch, Parents: []string{seed.first.SnapshotID, seed.first.SnapshotID}},
		{BranchID: seed.branch, Move: true, Generation: 2, Parents: []string{}},
		{Files: []core.ManifestEntry{{Path: "x", Hash: hash, Size: &badSize}}},
		{Files: []core.ManifestEntry{{Path: "x", Hash: hash, Mode: &badMode}}},
		{Files: []core.ManifestEntry{{Path: "x", Hash: hash}}, ExpectedRoot: hash},
	} {
		_, err := e.svc.CreateSnapshot(ctx, alice, ws, r, "")
		wantCode(t, "invalid manifest or parents", err, core.CodeInvalidRequest)
	}
	_, err := e.svc.CreateSnapshot(ctx, alice, ws, core.SnapshotRequest{Files: []core.ManifestEntry{{Path: "x", Hash: hash}, {Path: "X", Hash: hash}}}, "")
	if err == nil {
		t.Fatal("case conflict accepted")
	}
	v, err := e.svc.CreateSnapshot(ctx, alice, ws, core.SnapshotRequest{Files: []core.ManifestEntry{{Path: "x", Hash: hash}}}, "")
	e.must(err)
	if v.BranchID != "" || len(v.ParentIDs) != 0 || e.read(alice, v.ID, "x") != "hello" {
		t.Fatal("invalid detached snapshot")
	}
	events, err := e.store.Events(ctx)
	e.must(err)
	ev := events[len(events)-1]
	data := decodeEvents(t, []ports.Event{ev})[0].Data
	branch, present := data["branch_id"]
	if ev.Type != ports.EventSnapshotCreated || data["snapshot_id"] != v.ID || !present || branch != nil || data["ref_name"] != "" {
		t.Fatal("detached snapshot event must match the API representation")
	}
	cp, err := e.svc.CreateSnapshot(ctx, alice, ws, core.SnapshotRequest{BranchID: seed.branch, Trigger: "checkpoint"}, "")
	e.must(err)
	b, err := e.store.GetBranch(ctx, nil, seed.branch)
	e.must(err)
	if b.HeadSnapshotID != seed.first.SnapshotID || cp.RootTreeHash.String() != seed.first.RootTreeHash || len(cp.ParentIDs) != 1 || cp.ParentIDs[0] != seed.first.SnapshotID {
		t.Fatal("wrong checkpoint or head")
	}
}
