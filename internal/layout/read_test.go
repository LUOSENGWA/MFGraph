package layout_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"testing/iotest"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/layout"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/ports/memory"
	"github.com/LUOSENGWA/MFGraph/internal/storagekey"
)

func TestFixedRanges(t *testing.T) {
	ctx := context.Background()
	db := memory.NewStore()
	objects := memory.NewBlobStore()
	s := layout.Source{DB: db, Objects: objects, Prefix: "p"}
	const n = layout.MinChunk
	data := append(bytes.Repeat([]byte("a"), n), []byte("bcde")...)
	h, es, err := layout.WriteFixed(ctx, objects, "p", bytes.NewReader(data), n, int64(len(data)), contenthash.SumBytes(data))
	if err != nil || len(es) != 2 {
		t.Fatal(es, err)
	}
	b := ports.Blob{WorkspaceID: "w", Hash: h, Size: int64(len(data)), Status: ports.BlobStaged}
	err = db.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
		if err := db.InsertBlob(ctx, tx, b); err != nil {
			return err
		}
		_, err := db.SetExtents(ctx, tx, "w", h, ports.LayoutFixed, es, 1)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	b.Chunking = ports.LayoutFixed
	for _, tc := range []struct {
		start, length int64
		want          string
	}{{n - 1, 3, "abc"}, {n, 30, "bcde"}, {n + 1, -1, "cde"}, {0, 0, ""}, {n + 4, -1, ""}} {
		rc, err := s.Open(ctx, b, tc.start, tc.length)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(rc)
		rc.Close()
		if err != nil || string(got) != tc.want {
			t.Fatal(tc, string(got), err)
		}
	}
	if _, err := s.Open(ctx, b, n+5, 1); !errors.Is(err, ports.ErrInvalidRange) {
		t.Fatal(err)
	}
	objects.Corrupt("p/"+es[1].Key, []byte("BAD!"))
	if _, err := s.Open(ctx, b, n, 1); !errors.Is(err, ports.ErrHashMismatch) {
		t.Fatal("corruption not detected", err)
	}
	if err := objects.Delete(ctx, "p/"+es[1].Key); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(ctx, b, 0, -1); !layout.Missing(err) {
		t.Fatal(err)
	}
	b.StorageKey = storagekey.ObjectKey(h)
	b.WorkspaceID = "elsewhere"
	if _, err := layout.Resolve(ctx, db, b); !errors.Is(err, ports.ErrInvalidLayout) {
		t.Fatal("fell back from missing extents", err)
	}
	b.Chunking = ""
	legacy, err := layout.Resolve(ctx, db, b)
	if err != nil || len(legacy) != 1 || legacy[0].Length != b.Size {
		t.Fatal(legacy, err)
	}
}

func TestFixedInterruptedSource(t *testing.T) {
	for _, size := range []int{0, 7, layout.MinChunk + 7} {
		src := io.MultiReader(bytes.NewReader(make([]byte, size)), iotest.ErrReader(io.ErrUnexpectedEOF))
		h, es, err := layout.WriteFixed(t.Context(), memory.NewBlobStore(), "p", src, layout.MinChunk, int64(size), contenthash.Hash{})
		if !errors.Is(err, io.ErrUnexpectedEOF) || !h.IsZero() || len(es) != 0 {
			t.Fatalf("interrupted after %d bytes: hash %v, %d extents, error %v", size, h, len(es), err)
		}
	}
}

func TestFixedLimits(t *testing.T) {
	for _, tc := range []struct {
		size, limit int64
		want        error
	}{
		{layout.MinChunk - 1, 10, ports.ErrInvalidLayout}, {layout.MaxChunk + 1, 10, ports.ErrInvalidLayout}, {layout.MinChunk, 2, ports.ErrTooLarge}, {layout.MinChunk, 3, ports.ErrHashMismatch}} {
		_, _, err := layout.WriteFixed(context.Background(), memory.NewBlobStore(), "p", bytes.NewBufferString("abc"), tc.size, tc.limit, contenthash.SumBytes(nil))
		if !errors.Is(err, tc.want) {
			t.Fatal(tc, err)
		}
	}
}
