package memory

import (
	"context"
	"slices"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

func (s *Store) SetExtents(_ context.Context, tx ports.Tx, ws string, h contenthash.Hash, layout string, es []ports.Extent, _ int64) (bool, error) {
	st, err := s.write(tx)
	if err != nil {
		return false, err
	}
	k := blobKey{ws, h}
	b, ok := st.blobs[k]
	if !ok {
		return false, ports.ErrNotFound
	}
	if b.Status != ports.BlobStaged {
		return false, nil
	}
	if err := ports.ValidateExtents(layout, b.Size, es); err != nil {
		return false, err
	}
	b.StorageKey, b.Chunking = "", layout
	st.blobs[k] = b
	st.extents[k] = slices.Clone(es)
	return true, nil
}
func (s *Store) Extents(_ context.Context, tx ports.Tx, ws string, h contenthash.Hash) ([]ports.Extent, error) {
	st, release, err := s.read(tx)
	if err != nil {
		return nil, err
	}
	defer release()
	return slices.Clone(st.extents[blobKey{ws, h}]), nil
}

func (s *Store) RecordPack(_ context.Context, tx ports.Tx, ws string, w ports.PackWrite, _ int64) error {
	st, err := s.write(tx)
	if err != nil {
		return err
	}
	k := blobKey{ws, w.Pack.Hash}
	existing, ok := st.packs[k]
	if !ok {
		w.Chunks = slices.Clone(w.Chunks)
		st.packs[k] = w
		return nil
	}
	// Identical pack bytes can have different file boundaries. Keep the
	// original pack ID and add new slices, as the SQL adapter does.
	seen := make(map[ports.PackChunk]bool, len(existing.Chunks))
	for _, c := range existing.Chunks {
		seen[c] = true
	}
	// The transaction shares the prior slice with the committed state.
	existing.Chunks = slices.Clip(existing.Chunks)
	for _, c := range w.Chunks {
		if !seen[c] {
			existing.Chunks = append(existing.Chunks, c)
			seen[c] = true
		}
	}
	st.packs[k] = existing
	return nil
}
