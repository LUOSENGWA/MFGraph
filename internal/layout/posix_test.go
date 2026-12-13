package layout_test

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/LUOSENGWA/MFGraph/internal/blob/posix"
	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/layout"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/ports/memory"
)

type pattern struct{ pos int64 }

func (p *pattern) Read(b []byte) (int, error) {
	for i := range b {
		b[i] = byte(p.pos >> 23)
		p.pos++
	}
	return len(b), nil
}

func TestFixedPOSIX128MiB(t *testing.T) {
	if testing.Short() {
		t.Skip("128 MiB storage regression")
	}
	const size = 128 << 20
	const n = 8 << 20
	store, err := posix.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	h, _, err := contenthash.Sum(io.LimitReader(&pattern{}, size))
	if err != nil {
		t.Fatal(err)
	}
	got, es, err := layout.WriteFixed(ctx, store, "test", io.LimitReader(&pattern{}, size), n, size, h)
	if err != nil || got != h || len(es) != 16 {
		t.Fatalf("digest %s, extents %d: %v", got, len(es), err)
	}
	keys := map[string]bool{}
	for _, e := range es {
		if keys[e.Key] || e.Length != n || e.Offset != 0 {
			t.Fatalf("not a distinct whole chunk: %+v", e)
		}
		keys[e.Key] = true
	}
	db := memory.NewStore()
	b := ports.Blob{WorkspaceID: "ws", Hash: h, Size: size, Status: ports.BlobStaged}
	if err := db.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
		if err := db.InsertBlob(ctx, tx, b); err != nil {
			return err
		}
		_, err := db.SetExtents(ctx, tx, b.WorkspaceID, h, ports.LayoutFixed, es, 1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b, err = db.GetBlob(ctx, nil, b.WorkspaceID, h)
	if err != nil {
		t.Fatal(err)
	}
	src := layout.Source{DB: db, Objects: store, Prefix: "test"}
	r, err := src.Open(ctx, b, 8*n-2, 4)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(r)
	r.Close()
	if err != nil || !bytes.Equal(data, []byte{7, 7, 8, 8}) {
		t.Fatal(data, err)
	}
	r, err = src.Open(ctx, b, 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	actual, l, err := contenthash.Sum(r)
	if err != nil || l != size || actual != h {
		t.Fatal(actual, l, err)
	}
}
