package layout

import (
	"bytes"
	"context"
	"errors"
	"io"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/storagekey"
)

// WriteFixed stores each part as an independent immutable object. Publication
// of the ordered list and the verified file digest belongs to one transaction.
func WriteFixed(ctx context.Context, objects ports.BlobStore, prefix string, src io.Reader, chunkSize, limit int64, expected contenthash.Hash) (contenthash.Hash, []ports.Extent, error) {
	var empty contenthash.Hash
	if chunkSize < MinChunk || chunkSize > MaxChunk || limit < 0 {
		return empty, nil, ports.ErrInvalidLayout
	}
	buf := make([]byte, chunkSize)
	file := contenthash.NewHasher()
	var es []ports.Extent
	for {
		if err := ctx.Err(); err != nil {
			return empty, nil, err
		}
		nmax := chunkSize
		if limit < nmax {
			nmax = limit + 1
		}
		n, err := io.ReadFull(src, buf[:nmax])
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return empty, nil, err
		}
		if int64(n) > limit {
			return empty, nil, ports.ErrTooLarge
		}
		if n == 0 && len(es) > 0 {
			break
		}
		file.Write(buf[:n])
		h := contenthash.SumBytes(buf[:n])
		key := ChunkKey(h)
		if _, e := objects.PutIfAbsent(ctx, storagekey.Join(prefix, key), bytes.NewReader(buf[:n]), int64(n), h); e != nil {
			return empty, nil, e
		}
		var version string
		if v, ok := objects.(ports.VersionedStore); ok {
			info, err := v.StatVersion(ctx, storagekey.Join(prefix, key), "")
			if err != nil {
				return empty, nil, err
			}
			version = info.VersionID
		}
		es = append(es, ports.Extent{Key: key, Version: version, Length: int64(n), ChunkHash: h})
		limit -= int64(n)
		if err != nil {
			break
		}
	}
	h := file.Sum()
	if !expected.IsZero() && expected != h {
		return empty, nil, ports.ErrHashMismatch
	}
	return h, es, nil
}
