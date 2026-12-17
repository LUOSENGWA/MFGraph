package core_test

import (
	"context"
	"errors"
	"testing"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/core"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/ports/memory"
	"github.com/LUOSENGWA/MFGraph/internal/storagekey"
)

type packStore struct {
	*memory.Store
	beforeTx  func()
	records   []ports.PackWrite
	recordErr error
}

func (s *packStore) WithTx(ctx context.Context, fn func(context.Context, ports.Tx) error) error {
	if f := s.beforeTx; f != nil {
		s.beforeTx = nil
		f()
	}
	return s.Store.WithTx(ctx, fn)
}

func (s *packStore) RecordPack(ctx context.Context, tx ports.Tx, ws string, w ports.PackWrite, at int64) error {
	if err := s.Store.RecordPack(ctx, tx, ws, w, at); err != nil {
		return err
	}
	s.records = append(s.records, w)
	return s.recordErr
}

func newPackEnv(t *testing.T) (*env, *packStore) {
	store := &packStore{}
	e := newEnvStore(t, core.Config{}, func(m *memory.Store) ports.Store {
		store.Store = m
		return store
	})
	return e, store
}

func TestPackPublicationAfterConcurrentCommit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mixed bool
	}{{"all live", false}, {"partly live", true}} {
		t.Run(tc.name, func(t *testing.T) {
			e, store := newPackEnv(t)
			ws := e.workspace(alice)
			id := ws.Workspace.ID
			// Separate branch heads let both commits pass the generation check.
			other, err := store.GetBranch(ctx, nil, ws.MainBranchID)
			e.must(err)
			other.ID, other.Name, other.RefName = "01JD3X5Q8Z9W2V4T6R8P0N2MB1", "other", "refs/heads/other"
			e.must(store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
				return store.InsertBranch(ctx, tx, other)
			}))
			x := e.upload(alice, id, "x")
			z := e.upload(alice, id, "z")
			changes := []core.Change{put("shared", x)}
			if tc.mixed {
				// In digest order x precedes y. Skipping x must leave y at byte 1.
				changes = append(changes, put("new", e.upload(alice, id, "y")))
			}
			// The main writer has already built its pack. Publish x in a
			// different pack just before the main transaction begins.
			var winnerKey string
			store.beforeTx = func() {
				e.commit(alice, id, other.ID, 1, put("shared", x), put("other", z))
				if len(store.records) != 1 {
					t.Fatalf("competing writer recorded %d packs, want one", len(store.records))
				}
				winnerKey = store.records[0].Pack.Key
				store.records = nil
			}
			snap := e.commit(alice, id, ws.MainBranchID, 1, changes...)
			es, err := store.Extents(ctx, nil, id, contenthash.SumBytes([]byte("x")))
			e.must(err)
			if len(es) != 1 || es[0].Key != winnerKey {
				t.Fatalf("shared file lost its original pack %q: %+v", winnerKey, es)
			}
			if got := e.read(alice, snap.SnapshotID, "shared"); got != "x" {
				t.Fatalf("shared file = %q", got)
			}
			if !tc.mixed {
				if len(store.records) != 0 {
					t.Fatalf("recorded %d unused packs", len(store.records))
				}
				return
			}
			if len(store.records) != 1 {
				t.Fatalf("recorded %d packs, want one", len(store.records))
			}
			w := store.records[0]
			want := ports.PackChunk{Hash: contenthash.SumBytes([]byte("y")), Offset: 1, Length: 1}
			if w.Pack.Size != 2 || w.Pack.Hash != contenthash.SumBytes([]byte("xy")) || len(w.Chunks) != 1 || w.Chunks[0] != want {
				t.Fatalf("expected only y in the index of the original xy pack, got %+v", w)
			}
			if got := e.read(alice, snap.SnapshotID, "new"); got != "y" {
				t.Fatalf("new file = %q", got)
			}
		})
	}
}

func TestPackIndexFailureRollsBackExtents(t *testing.T) {
	e, store := newPackEnv(t)
	ws := e.workspace(alice)
	id := ws.Workspace.ID
	hash := e.upload(alice, id, "staged")
	h, err := contenthash.Parse(hash)
	e.must(err)
	store.recordErr = errors.New("pack index unavailable")
	req := core.CommitRequest{BranchID: ws.MainBranchID, ExpectedGeneration: 1, Changes: []core.Change{put("file", hash)}}
	if _, err := e.svc.Commit(ctx, alice, id, req, ""); !errors.Is(err, store.recordErr) {
		t.Fatalf("commit error = %v, want pack index error", err)
	}
	b, err := store.GetBlob(ctx, nil, id, h)
	e.must(err)
	es, err := store.Extents(ctx, nil, id, h)
	e.must(err)
	if b.Status != ports.BlobStaged || b.Chunking != ports.LayoutWhole || len(es) != 1 || es[0].Key != storagekey.ObjectKey(h) {
		t.Fatalf("failed commit changed staged layout: %+v %+v", b, es)
	}
	store.recordErr = nil
	snap := e.commit(alice, id, ws.MainBranchID, 1, req.Changes...)
	if got := e.read(alice, snap.SnapshotID, "file"); got != "staged" {
		t.Fatalf("retry read = %q", got)
	}
}
