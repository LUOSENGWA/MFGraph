// Package layout translates logical content into workspace-local physical ranges.
// The snapshot stores only the whole-file digest.
package layout

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/storagekey"
)

const MaxChunk = 16 << 20
const MinChunk = 4 << 20

func PackKey(h contenthash.Hash) string  { return "packs/" + h.Hex() + ".pack" }
func ChunkKey(h contenthash.Hash) string { return "chunks/" + h.Hex() }

func validPackKey(key string) bool {
	hex := strings.TrimSuffix(strings.TrimPrefix(key, "packs/"), ".pack")
	h, err := contenthash.ParseHex(contenthash.AlgoSHA256, hex)
	return err == nil && PackKey(h) == key
}

// Resolve translates only pre-0.1.1 rows without a layout into implicit
// whole files. A damaged explicit layout must never fall back to a stale key.
func Resolve(ctx context.Context, db ports.ExtentRepo, b ports.Blob) ([]ports.Extent, error) {
	if b.Chunking == "" {
		if b.StorageKey != storagekey.ObjectKey(b.Hash) || b.Size < 0 {
			return nil, ports.ErrInvalidLayout
		}
		return []ports.Extent{{Key: b.StorageKey, Length: b.Size}}, nil
	}
	es, err := db.Extents(ctx, nil, b.WorkspaceID, b.Hash)
	if err != nil {
		return nil, err
	}
	if err := ports.ValidateExtents(b.Chunking, b.Size, es); err != nil {
		return nil, err
	}
	for _, e := range es {
		switch b.Chunking {
		case ports.LayoutWhole:
			if e.Key != storagekey.ObjectKey(b.Hash) {
				return nil, ports.ErrInvalidLayout
			}
		case ports.LayoutPack:
			if !validPackKey(e.Key) || e.Length > MaxChunk || (!e.ChunkHash.IsZero() && e.ChunkHash != b.Hash) {
				return nil, ports.ErrInvalidLayout
			}
		case ports.LayoutFixed:
			if e.Key != ChunkKey(e.ChunkHash) || e.Length > MaxChunk {
				return nil, ports.ErrInvalidLayout
			}
		}
	}
	return es, nil
}

type Source struct {
	DB      ports.ExtentRepo
	Objects ports.BlobStore
	Prefix  string
	Logger  *slog.Logger
}

func Missing(err error) bool {
	return errors.Is(err, ports.ErrNotFound) || errors.Is(err, ports.ErrInvalidLayout) || errors.Is(err, ports.ErrHashMismatch)
}

// Check establishes physical coverage before changing a branch or sending a
// success header. For a pack, the object can extend beyond the file on both sides.
func (s Source) Check(ctx context.Context, b ports.Blob) ([]ports.Extent, error) {
	es, err := Resolve(ctx, s.DB, b)
	if err != nil {
		return nil, err
	}
	for _, e := range es {
		info, err := s.stat(ctx, e)
		if err != nil {
			return nil, err
		}
		if info.Size < e.Offset+e.Length || b.Chunking != ports.LayoutPack && info.Size != e.Length {
			if s.Logger != nil {
				s.Logger.Warn("stored object has unexpected size", "workspace_id", b.WorkspaceID, "hash", b.Hash.String(), "size", info.Size, "expected_size", e.Length)
			}
			return nil, ports.ErrInvalidLayout
		}
	}
	return es, nil
}

// Open keeps the whole-file path streaming. Fixed chunks and packed slices
// are verified individually before exposing any bytes, including a Range.
func (s Source) Open(ctx context.Context, b ports.Blob, start, length int64) (io.ReadCloser, error) {
	if start < 0 || start > b.Size {
		return nil, ports.ErrInvalidRange
	}
	es, err := s.Check(ctx, b)
	if err != nil {
		return nil, err
	}
	if length < 0 || length > b.Size-start {
		length = b.Size - start
	}
	if length == 0 {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	if b.Chunking == "" || b.Chunking == ports.LayoutWhole {
		return s.get(ctx, es[0], start, length)
	}
	if b.Chunking == ports.LayoutPack {
		es[0].ChunkHash = b.Hash
	}
	for start >= es[0].Length {
		start -= es[0].Length
		es = es[1:]
	}
	r := &reader{ctx: ctx, src: s, es: es, skip: start, left: length}
	if err := r.next(); err != nil {
		return nil, err
	}
	return r, nil
}

type reader struct {
	ctx        context.Context
	src        Source
	es         []ports.Extent
	skip, left int64
	buf        []byte
}

func (r *reader) next() error {
	if r.left == 0 {
		return io.EOF
	}
	if len(r.es) == 0 {
		return io.ErrUnexpectedEOF
	}
	e := r.es[0]
	rc, err := r.src.get(r.ctx, e, e.Offset, e.Length)
	if err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(rc, e.Length+1))
	if err = errors.Join(err, rc.Close()); err != nil {
		return err
	}
	if int64(len(data)) != e.Length || contenthash.SumBytes(data) != e.ChunkHash {
		return ports.ErrHashMismatch
	}
	n := min(r.left, e.Length-r.skip)
	r.buf = data[r.skip : r.skip+n]
	r.skip = 0
	r.left -= n
	r.es = r.es[1:]
	return nil
}
func (r *reader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if len(r.buf) == 0 {
		if err := r.next(); err != nil {
			return 0, err
		}
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}
func (r *reader) Close() error { r.es = nil; r.buf = nil; r.left = 0; return nil }

func (s Source) stat(ctx context.Context, e ports.Extent) (ports.ObjectInfo, error) {
	key := storagekey.Join(s.Prefix, e.Key)
	if e.Version == "" {
		return s.Objects.Stat(ctx, key)
	}
	store, ok := s.Objects.(ports.VersionedStore)
	if !ok {
		return ports.ObjectInfo{}, ports.ErrInvalidLayout
	}
	return store.StatVersion(ctx, key, e.Version)
}

func (s Source) get(ctx context.Context, e ports.Extent, offset, length int64) (io.ReadCloser, error) {
	key := storagekey.Join(s.Prefix, e.Key)
	if e.Version == "" {
		return s.Objects.Get(ctx, key, offset, length)
	}
	store, ok := s.Objects.(ports.VersionedStore)
	if !ok {
		return nil, ports.ErrInvalidLayout
	}
	return store.GetVersion(ctx, key, e.Version, offset, length)
}
