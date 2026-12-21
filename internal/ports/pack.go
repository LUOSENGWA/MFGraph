package ports

import (
	"context"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
)

// Pack is an immutable physical object. Key is relative to one workspace.
type Pack struct {
	ID, Key, Version string
	Hash             contenthash.Hash
	Size             int64
}

type PackChunk struct {
	Hash           contenthash.Hash
	Offset, Length int64
}

type PackWrite struct {
	Pack   Pack
	Chunks []PackChunk // published slices at their original offsets, possibly with gaps
}

// PackRepo records the physical index. The commit transaction also replaces
// each staged blob's extents before marking the corresponding blobs live.
type PackRepo interface {
	RecordPack(context.Context, Tx, string, PackWrite, int64) error
}
