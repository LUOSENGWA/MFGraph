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

// CheckedBlob carries a file's logical size and, for a staged whole file,
// its verified storage location including the object version.
type CheckedBlob struct {
	Size        int64
	StagedWhole *ports.Extent
}

// SmallPacks groups newly referenced whole files at commit time. A durable
// staging object makes each upload independently usable before the commit.
// Each small file then has a single logical chunk with its original hash.
func (s Source) SmallPacks(ctx context.Context, newID func() string, threshold, capacity int64, blobs map[contenthash.Hash]CheckedBlob) ([]ports.PackWrite, error) {
	if threshold == 0 {
		return nil, nil
	}
	if threshold < 0 || threshold > MaxChunk || capacity < threshold {
		return nil, ports.ErrInvalidLayout
	}
	var files []contenthash.Hash
	for hash, b := range blobs {
		if b.StagedWhole != nil && b.Size > 0 && b.Size <= threshold {
			files = append(files, hash)
		}
	}
	if len(files) == 0 {
		return nil, nil
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Hex() < files[j].Hex() })
	tmp, clean, err := scratchfile.New("mfgraph-pack-*")
	if err != nil {
		return nil, err
	}
	defer clean()
	var packs []ports.PackWrite
	for len(files) > 0 {
		var chunks []ports.PackChunk
		var used int64
		for len(files) > 0 && used+blobs[files[0]].Size <= capacity {
			hash := files[0]
			b := blobs[hash]
			reader, err := s.get(ctx, *b.StagedWhole, 0, -1)
			if err != nil {
				return nil, err
			}
			h := contenthash.NewHasher()
			n, over, readErr := ports.ReadLimited(reader, io.MultiWriter(tmp, h), b.Size)
			if err := errors.Join(readErr, reader.Close()); err != nil {
				return nil, err
			}
			if over || n != b.Size || h.Sum() != hash {
				return nil, ports.ErrHashMismatch
			}
			chunks = append(chunks, ports.PackChunk{Hash: hash, Length: n, Offset: used})
			used += n
			files = files[1:]
		}
		pack, err := flush(ctx, s.Objects, s.Prefix, tmp, chunks, newID(), used)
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
