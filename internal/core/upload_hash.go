package core

import (
	"context"
	"crypto/sha256"
	"encoding"
	"errors"
	"hash"
	"io"
	"strconv"
	"strings"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/layout"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/storagekey"
)

// Hash state is internal, binary and sensitive. It can include part of
// the last SHA-256 block. Never accept it from or return it to a client.
func resumeDigest(u ports.Upload) (hash.Hash, error) {
	h := sha256.New()
	if u.Verified == 0 {
		return h, nil
	}
	if err := h.(encoding.BinaryUnmarshaler).UnmarshalBinary([]byte(u.HashState)); err != nil {
		return nil, err
	}
	return h, nil
}
func saveDigest(u *ports.Upload, h hash.Hash, n int64) error {
	b, err := h.(encoding.BinaryMarshaler).MarshalBinary()
	if err != nil {
		return err
	}
	u.HashState = string(b)
	u.Verified += n
	return nil
}

// A live session follows current versions, even if a replacement has the
// same ETag. Once frozen, a newer PUT or delete marker cannot change the
// accepted bytes. Only a missing pinned version permits another upload.
func (s *Service) directParts(ctx context.Context, ws ports.Workspace, u ports.Upload) ([]ports.Part, *ports.Part, error) {
	store, ok := s.backend(ws).Objects.(ports.StagingStore)
	if !ok {
		return nil, nil, ports.ErrStorageUnavailable
	}
	dir := sessionDir(ws, u.ID)
	frozen := u.Status == ports.UploadCompleting
	var pinned []ports.Part
	if frozen {
		var err error
		pinned, err = s.d.Store.UploadParts(ctx, nil, u.ID)
		if err != nil {
			return nil, nil, err
		}
		if len(pinned) != u.Total {
			return nil, nil, ports.ErrDBUnavailable
		}
	}
	seen := make([]ports.Part, u.Total)
	err := store.WalkStageVersions(ctx, dir, func(info ports.ObjectInfo, current bool) error {
		n, err := strconv.Atoi(strings.TrimPrefix(info.Key, dir+"/"))
		if err != nil || n < 1 || n > u.Total || info.Key != directKey(ws, u.ID, n) || info.Size != expectedPartSize(u, n) {
			return nil
		}
		if frozen {
			if info.VersionID == pinned[n-1].Version {
				seen[n-1] = pinned[n-1]
			}
		} else if current {
			if info.VersionID == "" || info.VersionID == "null" {
				return ports.ErrStorageUnavailable
			}
			seen[n-1] = ports.Part{Number: n, ETag: info.ETag, Size: info.Size, Version: info.VersionID}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	parts := seen[:0]
	for i, part := range seen {
		if part.Number != 0 {
			parts = append(parts, part)
		} else if frozen {
			return nil, &pinned[i], nil
		}
	}
	return parts, nil, nil
}

// verifyPrefix reads only the contiguous, previously unverified prefix of
// immutable staged objects. A replaced or missing part invalidates the
// digest from that part onward. DB transactions never span object reads.
func (s *Service) verifyPrefix(ctx context.Context, ws ports.Workspace, u ports.Upload, parts []ports.Part, budget int) (ports.Upload, []ports.Part, error) {
	v, ok := s.backend(ws).Objects.(ports.StagingStore)
	if !ok {
		return u, nil, ports.ErrStorageUnavailable
	}
	old, err := s.d.Store.UploadParts(ctx, nil, u.ID)
	if err != nil {
		return u, nil, err
	}
	previous := u
	start := 0
	var offset int64
	for i, p := range parts {
		if i >= len(old) || p.Number != i+1 || old[i].Number != p.Number || p.Version != old[i].Version || p.ETag != old[i].ETag || old[i].Checksum == "" || offset+p.Size > u.Verified {
			break
		}
		parts[i].Checksum = old[i].Checksum
		offset += p.Size
		start++
	}
	if offset != u.Verified {
		u.Verified, u.HashState, start = 0, "", 0
	}
	h, err := resumeDigest(u)
	if err != nil {
		return u, nil, err
	}
	for i := start; i < len(parts) && budget > 0; i++ {
		p := &parts[i]
		if p.Number != i+1 {
			break
		}
		rc, err := v.GetVersion(ctx, directKey(ws, u.ID, p.Number), p.Version, 0, -1)
		if err != nil {
			return u, nil, err
		}
		chunk := contenthash.NewHasher()
		n, err := io.Copy(io.MultiWriter(h, chunk), io.LimitReader(rc, p.Size+1))
		if err = errors.Join(err, rc.Close()); err != nil {
			return u, nil, err
		}
		if n != p.Size {
			return u, nil, uploadConflict("staged part length changed")
		}
		p.Checksum = chunk.Sum().Hex()
		if err = saveDigest(&u, h, n); err != nil {
			return u, nil, err
		}
		budget--
		if (i-start+1)%8 == 0 || i+1 == len(parts) || parts[i+1].Number != i+2 || budget == 0 {
			err = s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
				cur, err := s.d.Store.GetUpload(ctx, tx, u.ID)
				if err != nil {
					return err
				}
				if err = s.activeUpload(cur); err != nil {
					return err
				}
				if cur.Verified != previous.Verified || cur.HashState != previous.HashState {
					return uploadConflict("another request updated the verified prefix")
				}
				for j := start; j <= i; j++ {
					if err = s.d.Store.SaveUploadPart(ctx, tx, u.ID, parts[j], s.nowUs()); err != nil {
						return err
					}
				}
				u.Status = ports.Uploading
				return s.d.Store.UpdateUpload(ctx, tx, u)
			})
			if err != nil {
				return u, nil, err
			}
			previous = u
			start = i + 1
		}
	}
	return u, parts, nil
}

func (s *Service) materialize(ctx context.Context, ws ports.Workspace, u ports.Upload, parts []ports.Part) (contenthash.Hash, []ports.Extent, error) {
	var h, expected contenthash.Hash
	var err error
	if u.Checksum != "" {
		expected, err = contenthash.ParseHex(contenthash.AlgoSHA256, u.Checksum)
		if err != nil {
			return h, nil, err
		}
	}
	store := s.backend(ws).Objects
	var info ports.ObjectInfo
	if u.NativeID != "" {
		direct, ok := store.(ports.StagingStore)
		if !ok || u.Verified != u.Size {
			return h, nil, ports.ErrStorageUnavailable
		}
		digest, err := resumeDigest(u)
		if err != nil {
			return h, nil, err
		}
		h = contenthash.FromDigest([32]byte(digest.Sum(nil)))
		if !expected.IsZero() && h != expected {
			return h, nil, ports.ErrHashMismatch
		}
		src := make([]ports.ObjectInfo, len(parts))
		for i, p := range parts {
			src[i] = ports.ObjectInfo{Key: directKey(ws, u.ID, p.Number), Size: p.Size, VersionID: p.Version, ETag: p.ETag}
		}
		if u.Chunking == ports.LayoutFixed {
			es := make([]ports.Extent, len(parts))
			for i, p := range parts {
				ch, err := contenthash.ParseHex(contenthash.AlgoSHA256, p.Checksum)
				if err != nil {
					return h, nil, err
				}
				key := layout.ChunkKey(ch)
				obj, err := direct.Assemble(ctx, storagekey.Join(ws.StoragePrefix, key), src[i:i+1])
				if err != nil {
					return h, nil, err
				}
				es[i] = ports.Extent{Key: key, Length: p.Size, ChunkHash: ch, Version: obj.VersionID}
			}
			return h, es, nil
		}
		info, err = direct.Assemble(ctx, storagekey.Join(ws.StoragePrefix, storagekey.ObjectKey(h)), src)
		if err != nil {
			return h, nil, err
		}
	} else if u.Chunking == ports.LayoutFixed {
		return writeFixedRelay(ctx, store, ws, u, parts, expected)
	} else {
		// Stream relay bytes once while assembling, verifying each ETag and
		// the whole-file digest. Never re-read the finished object.
		r, w := io.Pipe()
		go func() { w.CloseWithError(s.copyParts(ctx, ws, u, parts, w)) }()
		defer r.Close()
		info, _, err = store.PutStream(ctx, sessionDir(ws, u.ID), r, u.Size, expected, func(h contenthash.Hash) string { return storagekey.Join(ws.StoragePrefix, storagekey.ObjectKey(h)) })
		if err != nil {
			return h, nil, err
		}
		h = info.Hash
	}
	if info.Size != u.Size {
		return h, nil, ports.ErrSizeMismatch
	}
	return h, []ports.Extent{{Key: storagekey.ObjectKey(h), Length: u.Size, Version: info.VersionID}}, nil
}

// Relay parts already have the fixed layout's boundaries. PutStream reads
// even on a dedup hit and verifies the part against its server-generated
// SHA-256 while the tee computes the ordered whole-file digest.
func writeFixedRelay(ctx context.Context, store ports.BlobStore, ws ports.Workspace, u ports.Upload, parts []ports.Part, expected contenthash.Hash) (contenthash.Hash, []ports.Extent, error) {
	var zero contenthash.Hash
	if len(parts) != u.Total || u.PartSize < layout.MinChunk || u.PartSize > layout.MaxChunk {
		return zero, nil, ports.ErrInvalidLayout
	}
	file := contenthash.NewHasher()
	es := make([]ports.Extent, len(parts))
	for i, p := range parts {
		if p.Number != i+1 || p.Size <= 0 || p.Size > u.PartSize || p.Size != expectedPartSize(u, p.Number) {
			return zero, nil, ports.ErrInvalidLayout
		}
		ch, err := contenthash.ParseHex(contenthash.AlgoSHA256, p.ETag)
		if err != nil {
			return zero, nil, err
		}
		src, err := store.Get(ctx, sessionPartKey(ws, u.ID, p.ETag), 0, -1)
		if errors.Is(err, ports.ErrNotFound) {
			return zero, nil, &lostPart{p}
		}
		if err != nil {
			return zero, nil, err
		}
		info, _, err := store.PutStream(ctx, sessionDir(ws, u.ID), io.TeeReader(src, file), p.Size, ch,
			func(sum contenthash.Hash) string { return storagekey.Join(ws.StoragePrefix, layout.ChunkKey(sum)) })
		err = errors.Join(err, src.Close())
		if errors.Is(err, ports.ErrHashMismatch) || errors.Is(err, ports.ErrTooLarge) || errors.Is(err, ports.ErrSizeMismatch) || (err == nil && info.Size != p.Size) {
			return zero, nil, &lostPart{p}
		}
		if err != nil {
			return zero, nil, err
		}
		es[i] = ports.Extent{Key: layout.ChunkKey(ch), Length: p.Size, ChunkHash: ch, Version: info.VersionID}
	}
	h := file.Sum()
	if !expected.IsZero() && expected != h {
		return zero, nil, ports.ErrHashMismatch
	}
	return h, es, nil
}
