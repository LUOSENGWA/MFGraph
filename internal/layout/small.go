package layout

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/scratchfile"
	"github.com/LUOSENGWA/MFGraph/internal/storagekey"
)

const (
	DefaultSmallFile = 1 << 20
	DefaultPack      = 64 << 20
)

// SmallPacks groups newly referenced whole files at commit time. A durable
// staging object makes each upload independently usable before the commit.
// Each small file then has a single logical chunk with its original hash.
func SmallPacks(ctx context.Context, objects ports.BlobStore, newID func() string, prefix string, threshold, capacity int64, blobs map[contenthash.Hash]ports.Blob) ([]ports.PackWrite, error) {
	if threshold == 0 {
		return nil, nil
	}
	if threshold < 0 || threshold > MaxChunk || capacity < threshold {
		return nil, ports.ErrInvalidLayout
	}
	var files []ports.Blob
	for _, b := range blobs {
		if b.Status == ports.BlobStaged && b.Chunking == ports.LayoutWhole && b.Size > 0 && b.Size <= threshold {
			files = append(files, b)
		}
	}
	if len(files) == 0 {
		return nil, nil
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Hash.Hex() < files[j].Hash.Hex() })
	tmp, clean, err := scratchfile.New("mfgraph-pack-*")
	if err != nil {
		return nil, err
	}
	defer clean()
	var packs []ports.PackWrite
	for len(files) > 0 {
		var chunks []ports.PackChunk
		var used int64
		for len(files) > 0 && used+files[0].Size <= capacity {
			b := files[0]
			reader, err := objects.Get(ctx, storagekey.Join(prefix, storagekey.ObjectKey(b.Hash)), 0, -1)
			if err != nil {
				return nil, err
			}
			h := contenthash.NewHasher()
			n, over, readErr := ports.ReadLimited(reader, io.MultiWriter(tmp, h), b.Size)
			if err := errors.Join(readErr, reader.Close()); err != nil {
				return nil, err
			}
			if over || n != b.Size || h.Sum() != b.Hash {
				return nil, ports.ErrHashMismatch
			}
			chunks = append(chunks, ports.PackChunk{Hash: b.Hash, Length: n, Offset: used})
			used += n
			files = files[1:]
		}
		pack, err := flush(ctx, objects, prefix, tmp, chunks, newID(), used)
		if err != nil {
			return nil, err
		}
		packs = append(packs, pack)
		if err := tmp.Truncate(0); err != nil {
			return nil, err
		}
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return packs, nil
}

func flush(ctx context.Context, objects ports.BlobStore, prefix string, tmp *os.File, chunks []ports.PackChunk, id string, size int64) (ports.PackWrite, error) {
	info, _, err := objects.PutStream(ctx, storagekey.Join(prefix, "packs"), io.NewSectionReader(tmp, 0, size), size, contenthash.Hash{}, func(h contenthash.Hash) string { return storagekey.Join(prefix, PackKey(h)) })
	if err != nil {
		return ports.PackWrite{}, err
	}
	if info.Size != size {
		return ports.PackWrite{}, fmt.Errorf("pack length %d, expected %d", info.Size, size)
	}
	return ports.PackWrite{Pack: ports.Pack{ID: id, Version: info.VersionID, Hash: info.Hash, Key: PackKey(info.Hash), Size: size}, Chunks: chunks}, nil
}
