package memory

import (
	"context"
	"slices"
	"testing"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

func TestRecordPackReusesObjectWithDifferentSlices(t *testing.T) {
	ctx := context.Background()
	s := NewStore()
	// One file "xy" and two files "x", "y" produce identical pack bytes.
	xy := ports.PackChunk{Hash: contenthash.SumBytes([]byte("xy")), Length: 2}
	x := ports.PackChunk{Hash: contenthash.SumBytes([]byte("x")), Length: 1}
	y := ports.PackChunk{Hash: contenthash.SumBytes([]byte("y")), Offset: 1, Length: 1}
	record := func(id string, chunks ...ports.PackChunk) {
		t.Helper()
		p := ports.Pack{ID: id, Hash: xy.Hash, Size: 2}
		if err := s.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
			return s.RecordPack(ctx, tx, "ws", ports.PackWrite{Pack: p, Chunks: chunks}, 1)
		}); err != nil {
			t.Fatal(err)
		}
	}
	record("first", xy)
	record("second", x, y)
	record("retry", x, y)
	got := s.cur.packs[blobKey{"ws", xy.Hash}]
	if got.Pack.ID != "first" || !slices.Equal(got.Chunks, []ports.PackChunk{xy, x, y}) {
		t.Fatalf("expected all three slices of the original pack exactly once, got %+v", got)
	}
}
