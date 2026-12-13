package ports

import (
	"context"
	"errors"
	"io/fs"
	"math"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
)

const (
	LayoutWhole = "whole"
	LayoutFixed = "fixed"
	LayoutPack  = "pack"
)

// Extent is a slice of an immutable object relative to the workspace.
// Its position in the ordered slice gives its place in the logical file.
type Extent struct {
	Key, Version   string
	Offset, Length int64
	ChunkHash      contenthash.Hash
}

var ErrInvalidLayout = errors.New("invalid blob layout")

// ValidateExtents requires full coverage, even for an empty file. An empty
// result can only mean an implicit legacy layout, resolved by the caller.
func ValidateExtents(layout string, size int64, extents []Extent) error {
	if len(extents) == 0 || size < 0 {
		return ErrInvalidLayout
	}
	switch layout {
	case LayoutWhole, LayoutPack:
		if len(extents) != 1 {
			return ErrInvalidLayout
		}
	case LayoutFixed:
	default:
		return ErrInvalidLayout
	}
	left := size
	for _, e := range extents {
		if !fs.ValidPath(e.Key) || e.Key == "." || len(e.Key) > 1024 || len(e.Version) > 1024 ||
			e.Offset < 0 || e.Length < 0 || e.Length > left || e.Length > math.MaxInt64-e.Offset ||
			e.Length == 0 && (size != 0 || len(extents) > 1) ||
			layout != LayoutPack && e.Offset != 0 || layout == LayoutFixed && e.ChunkHash.IsZero() {
			return ErrInvalidLayout
		}
		left -= e.Length
	}
	if left != 0 {
		return ErrInvalidLayout
	}
	return nil
}

type ExtentRepo interface {
	// SetExtents atomically switches a staged blob to the new layout. A
	// concurrent commit that already made the blob live wins (false, nil).
	SetExtents(ctx context.Context, tx Tx, workspaceID string, hash contenthash.Hash, layout string, extents []Extent, at int64) (bool, error)
	// Extents returns explicit rows in file order. Legacy rows have none.
	Extents(ctx context.Context, tx Tx, workspaceID string, hash contenthash.Hash) ([]Extent, error)
}
