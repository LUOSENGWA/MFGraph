package core

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/storagekey"
)

// PutObjectRequest is an upload of one whole file.
type PutObjectRequest struct {
	WorkspaceID string
	Body        io.Reader
	// ContentLength is the announced size, or -1 when unknown; a size above
	// the limit is refused before the body is read.
	ContentLength int64
	// Expected is the hash the client announced (X-Content-SHA256), or "".
	Expected string
}

// PutObject streams a file into the workspace: it is hashed while it is
// written to a temporary file next to its final place and then moved
// there once (memory use does not grow with the size), and only after the
// object is durable is it recorded as a staged blob. created is false when
// the workspace already had the content (the blob keeps its status).
func (s *Service) PutObject(ctx context.Context, p ports.Principal, req PutObjectRequest) (blob ports.Blob, created bool, err error) {
	if err := checkID("workspace_id", req.WorkspaceID); err != nil {
		return ports.Blob{}, false, err
	}
	var expected contenthash.Hash
	if req.Expected != "" {
		if expected, err = contenthash.Parse(req.Expected); err != nil {
			return ports.Blob{}, false, invalid("X-Content-SHA256 must be sha256: followed by 64 lowercase hex digits")
		}
	}
	ws, _, err := s.access(ctx, p, req.WorkspaceID, ports.ActionWorkspaceWrite)
	if err != nil {
		return ports.Blob{}, false, err
	}
	if req.ContentLength > s.cfg.MaxUploadBytes {
		return ports.Blob{}, false, s.tooLarge()
	}
	keyOf := func(h contenthash.Hash) string { return storagekey.Join(ws.StoragePrefix, storagekey.ObjectKey(h)) }
	tmpDir := storagekey.Join(ws.StoragePrefix, "objects")
	info, _, err := s.backend(ws).Objects.PutStream(ctx, tmpDir, req.Body, s.cfg.MaxUploadBytes, expected, keyOf)
	switch {
	case errors.Is(err, ports.ErrTooLarge):
		return ports.Blob{}, false, s.tooLarge()
	case errors.Is(err, ports.ErrHashMismatch):
		return ports.Blob{}, false, &Error{Code: CodeInvalidRequest, Message: "the content does not match X-Content-SHA256",
			Details: map[string]any{"reason": ReasonChecksumMismatch}, Err: err}
	case err != nil:
		return ports.Blob{}, false, mapErr(err, "object")
	}

	err = s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
		var err error
		blob, created, err = s.recordUpload(ctx, tx, ws.ID, info.Hash, info.Size, ports.LayoutWhole, []ports.Extent{{Key: storagekey.ObjectKey(info.Hash), Length: info.Size, Version: info.VersionID}}, 0, p.Quota)
		return err
	})
	return blob, created, mapErr(err, "blob")
}

// recordUpload settles new and duplicate content with the same transaction
// that releases the session reservation. Live layouts are immutable.
func (s *Service) recordUpload(ctx context.Context, tx ports.Tx, ws string, h contenthash.Hash, size int64, kind string, es []ports.Extent, release int64, q ports.Quota) (ports.Blob, bool, error) {
	b := ports.Blob{WorkspaceID: ws, Hash: h, Size: size, StorageKey: storagekey.ObjectKey(h), Status: ports.BlobStaged, CreatedAtUs: s.nowUs()}
	err := s.d.Store.InsertBlob(ctx, tx, b)
	created := err == nil
	if errors.Is(err, ports.ErrAlreadyExists) {
		b, err = s.d.Store.GetBlob(ctx, tx, ws, h)
		if err == nil && b.Size != size {
			err = ports.ErrSizeMismatch
		}
	}
	if err != nil {
		return b, false, err
	}
	if created {
		ok, err := s.d.Store.SetExtents(ctx, tx, ws, h, kind, es, b.CreatedAtUs)
		if err != nil {
			return b, false, err
		}
		if !ok {
			return b, false, ports.ErrInvalidLayout
		}
		b.Chunking, b.StorageKey = kind, ""
	}
	claimed, err := s.d.Store.ClaimBlobUsage(ctx, tx, ws, h, s.nowUs())
	if err != nil {
		return b, false, ledgerError(err)
	}
	var used int64
	if claimed {
		used = size
	}
	return b, created, s.adjustUsage(ctx, tx, ws, -release, used, q)
}

func ledgerError(err error) error {
	return &Error{Code: CodeDBUnavailable, Message: "workspace usage unavailable", Err: err}
}

func (s *Service) adjustUsage(ctx context.Context, tx ports.Tx, ws string, reserve, used int64, q ports.Quota) error {
	current, err := s.d.Store.GetUsage(ctx, tx, ws)
	if err != nil {
		return ledgerError(err)
	}
	next, err := current.Add(reserve, used)
	if err != nil {
		return ledgerError(err)
	}
	if q.Limited && (reserve > 0 || used > 0) && (next.Used > q.Bytes || next.Reserved > q.Bytes-next.Used) {
		return newError("quota_exceeded", "workspace quota exceeded", map[string]any{"limit_bytes": q.Bytes})
	}
	if err = s.d.Store.SetUsage(ctx, tx, ws, next, s.nowUs()); err != nil {
		return ledgerError(err)
	}
	return nil
}

func (s *Service) tooLarge() *Error {
	return newError(CodeFileTooLarge, fmt.Sprintf("the file is larger than the limit of %d bytes", s.cfg.MaxUploadBytes),
		map[string]any{"max_bytes": s.cfg.MaxUploadBytes})
}
