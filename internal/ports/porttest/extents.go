package porttest

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

func testExtents(t *testing.T, s Store) {
	h := hashOf("abcd")
	tx(t, s, func(tx ports.Tx) error {
		return s.InsertBlob(ctx, tx, ports.Blob{WorkspaceID: wsA, Hash: h, Size: 4, StorageKey: "legacy", Status: ports.BlobStaged})
	})
	es := []ports.Extent{{Key: "a", Length: 1, ChunkHash: hashOf("a")}, {Key: "b", Length: 3, ChunkHash: hashOf("bcd"), Version: "v2"}}
	set := func(tx ports.Tx) error {
		ok, err := s.SetExtents(ctx, tx, wsA, h, ports.LayoutFixed, es, 3)
		if err == nil && !ok {
			t.Fatal("staged layout not recorded")
		}
		return err
	}
	rollback := errors.New("rollback")
	err := s.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
		if err := set(tx); err != nil {
			return err
		}
		return rollback
	})
	wantErr(t, "rollback", err, rollback)
	if got, err := s.Extents(ctx, nil, wsA, h); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	tx(t, s, set)
	b, err := s.GetBlob(ctx, nil, wsA, h)
	if err != nil || b.Chunking != ports.LayoutFixed || b.StorageKey != "" {
		t.Fatal(b, err)
	}
	if got, err := s.Extents(ctx, nil, wsB, h); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	tx(t, s, func(tx ports.Tx) error {
		_, err := s.SetExtents(ctx, tx, wsA, h, ports.LayoutFixed, es[:1], 4)
		wantErr(t, "incomplete layout", err, ports.ErrInvalidLayout)
		return s.MarkBlobsLive(ctx, tx, wsA, []contenthash.Hash{h})
	})
	tx(t, s, func(tx ports.Tx) error {
		ok, err := s.SetExtents(ctx, tx, wsA, h, ports.LayoutPack, []ports.Extent{{Key: "p", Length: 4}}, 5)
		if ok {
			t.Fatal("live blob moved")
		}
		return err
	})
	got, err := s.Extents(ctx, nil, wsA, h)
	if err != nil || !slices.Equal(got, es) {
		t.Fatal(got, err)
	}
	got[0].Key = "alias"
	again, err := s.Extents(ctx, nil, wsA, h)
	if err != nil || !slices.Equal(again, es) {
		t.Fatal(again, err)
	}
}
