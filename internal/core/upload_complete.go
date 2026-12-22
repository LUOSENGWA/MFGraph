package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

func receipt(u ports.Upload) UploadReceipt {
	return UploadReceipt{ID: u.ID, Path: u.Path, Size: u.Size, Hash: "sha256:" + u.Result}
}

// Reject conflicts before freezing a repairable upload. Assembly runs outside
// this transaction, so the final settlement must check again under the fence.
// Completed receipts can be replayed without changing any protected state.
func (s *Service) checkCompletion(ctx context.Context, tx ports.Tx, p ports.Principal, ws ports.Workspace, u ports.Upload) error {
	guard, err := s.guardWrite(ctx, tx, p, ws)
	if err != nil {
		return err
	}
	if err := guard.check(u.Path); err != nil {
		return err
	}
	if u.Expires <= s.nowUs() {
		return uploadExpired()
	}
	return nil
}

// Freeze an ordered manifest and its exact part versions. Retrying a
// crash uses this durable set even after a signed URL has been reused.
func (s *Service) freezeUpload(ctx context.Context, p ports.Principal, ws ports.Workspace, u ports.Upload, want []ports.Part, digest string) (ports.Upload, error) {
	var present []ports.Part
	var listErr error
	if !u.Terminal() && u.Status != ports.UploadCompleting {
		present, _, listErr = s.currentParts(ctx, ws, u)
		if listErr == nil && u.NativeID != "" {
			if len(present) != u.Total {
				listErr = uploadConflict("missing upload parts")
			} else {
				u, present, listErr = s.verifyPrefix(ctx, ws, u, present, maxParts)
			}
		}
	}
	expectedState := u.HashState
	err := s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
		var err error
		u, err = s.d.Store.GetUpload(ctx, tx, u.ID)
		if err != nil {
			return err
		}
		if !u.Terminal() && u.Expires <= s.nowUs() || u.Status == ports.UploadExpired {
			return uploadExpired()
		}
		if u.Status == ports.UploadCompleting || u.Status == ports.UploadCompleted {
			if u.Manifest != digest {
				return uploadConflict("a different completion manifest was already accepted")
			}
			if u.Status == ports.UploadCompleted {
				return nil
			}
			return s.checkCompletion(ctx, tx, p, ws, u)
		}
		if err := s.activeUpload(u); err != nil {
			return err
		}
		if listErr != nil {
			return listErr
		}
		if err := verifyManifest(u, want, present); err != nil {
			return err
		}
		stored, err := s.d.Store.UploadParts(ctx, tx, u.ID)
		if err != nil {
			return err
		}
		if err = verifyManifest(u, want, stored); err != nil {
			return err
		}
		if u.NativeID != "" {
			if u.HashState != expectedState || u.Verified != u.Size {
				return uploadConflict("part verification changed")
			}
			for i := range present {
				if stored[i].Version != present[i].Version {
					return uploadConflict("part version changed")
				}
			}
		}
		if err := s.checkCompletion(ctx, tx, p, ws, u); err != nil {
			return err
		}
		u.Status, u.Manifest = ports.UploadCompleting, digest
		return s.d.Store.UpdateUpload(ctx, tx, u)
	})
	return u, mapErr(err, "upload")
}

func (s *Service) copyParts(ctx context.Context, ws ports.Workspace, u ports.Upload, parts []ports.Part, out io.Writer) error {
	for _, part := range parts {
		if err := s.copyPart(ctx, ws, u, part, out); err != nil {
			return err
		}
	}
	return nil
}

type lostPart struct{ part ports.Part }

func (e *lostPart) Error() string {
	return fmt.Sprintf("stored part %d needs to be uploaded again", e.part.Number)
}

func (s *Service) copyPart(ctx context.Context, ws ports.Workspace, u ports.Upload, part ports.Part, out io.Writer) error {
	r, err := s.backend(ws).Objects.Get(ctx, sessionPartKey(ws, u.ID, part.ETag), 0, -1)
	if errors.Is(err, ports.ErrNotFound) {
		return &lostPart{part}
	}
	if err != nil {
		return err
	}
	h := contenthash.NewHasher()
	n, over, copyErr := ports.ReadLimited(r, io.MultiWriter(out, h), expectedPartSize(u, part.Number))
	if err := errors.Join(copyErr, r.Close()); err != nil {
		return err
	}
	if over || n != expectedPartSize(u, part.Number) || h.Sum().Hex() != part.ETag {
		return &lostPart{part}
	}
	return nil
}

// Reopen only the rejected manifest. A whole-file checksum mismatch allows
// the client to replace parts. For a lost relay part, confirm the loss and
// remove only the damaged bytes. Transient errors leave the manifest frozen.
func (s *Service) reopenUpload(ctx context.Context, ws ports.Workspace, u ports.Upload, part *ports.Part) (ports.Upload, error) {
	manifest := u.Manifest
	if part != nil && u.NativeID != "" {
		// Confirm the exact version is gone before changing the manifest.
		// A failed listing or an unavailable backend is not proof of loss.
		store, ok := s.backend(ws).Objects.(ports.VersionedStore)
		if !ok {
			return u, ports.ErrStorageUnavailable
		}
		_, err := store.StatVersion(ctx, directKey(ws, u.ID, part.Number), part.Version)
		if err == nil {
			return u, uploadConflict("part listing changed during verification")
		}
		if !errors.Is(err, ports.ErrNotFound) {
			return u, err
		}
	}
	err := s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
		var err error
		u, err = s.d.Store.GetUpload(ctx, tx, u.ID)
		if err != nil || u.Status != ports.UploadCompleting || u.Manifest != manifest {
			return err
		}
		if part != nil && u.NativeID != "" {
			// The same ETags may have been frozen again with new versions.
			parts, err := s.d.Store.UploadParts(ctx, tx, u.ID)
			if err != nil {
				return err
			}
			if len(parts) < part.Number || parts[part.Number-1].Version != part.Version {
				return nil
			}
		} else if part != nil {
			var lost *lostPart
			if err := s.copyPart(ctx, ws, u, *part, io.Discard); !errors.As(err, &lost) {
				return err
			}
			if err := s.backend(ws).Objects.Delete(ctx, sessionPartKey(ws, u.ID, part.ETag)); err != nil {
				return err
			}
		}
		u.Status, u.Manifest = ports.Uploading, ""
		u.Verified, u.HashState = 0, ""
		return s.d.Store.UpdateUpload(ctx, tx, u)
	})
	return u, err
}

func (s *Service) CompleteUpload(ctx context.Context, p ports.Principal, id string, parts []ports.Part, key string) (UploadReceipt, error) {
	var zero UploadReceipt
	u, ws, err := s.uploadAccess(ctx, p, id)
	if err != nil {
		return zero, err
	}
	want, digest, err := manifestFor(parts, u.Total)
	if err != nil {
		return zero, err
	}
	return idempotent(ctx, s, p, "POST /uploads/{upload_id}/complete", key, struct{ ID, Manifest string }{id, digest}, func(ctx context.Context, complete completer) (UploadReceipt, error) {
		frozen, err := s.freezeUpload(ctx, p, ws, u, want, digest)
		if err != nil {
			return zero, err
		}
		var result UploadReceipt
		// Replays, including after an ambiguous commit acknowledgement, do
		// not need any temporary bytes.
		repeat := func(ctx context.Context, u ports.Upload) (UploadReceipt, error) {
			v := receipt(u)
			if complete == nil {
				return v, nil
			}
			return v, s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error { return complete(ctx, tx, v) })
		}
		if frozen.Status == ports.UploadCompleted {
			return repeat(ctx, frozen)
		}
		stored, err := s.d.Store.UploadParts(ctx, nil, id)
		if err != nil {
			return zero, mapErr(err, "upload")
		}
		h, es, err := s.materialize(ctx, ws, frozen, stored)
		if errors.Is(err, ports.ErrHashMismatch) {
			if _, err := s.reopenUpload(ctx, ws, frozen, nil); err != nil {
				return zero, mapErr(err, "upload")
			}
			return zero, invalidReason(ReasonChecksumMismatch, "the completed bytes differ from the declared SHA-256")
		}
		if err == nil {
			err = s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
				v, err := s.d.Store.GetUpload(ctx, tx, id)
				if err != nil {
					return err
				}
				if v.Manifest != digest {
					return uploadConflict("completion manifest changed")
				}
				switch v.Status {
				case ports.UploadCompleted:
				case ports.UploadCompleting:
					if err = s.checkCompletion(ctx, tx, p, ws, v); err != nil {
						return err
					}
					if _, _, err = s.recordUpload(ctx, tx, ws.ID, h, v.Size, v.Chunking, es, v.Size, p.Quota); err != nil {
						return err
					}
					v.Status, v.Completed, v.Result = ports.UploadCompleted, s.nowUs(), h.Hex()
					v.HashState = ""
					if err := s.d.Store.UpdateUpload(ctx, tx, v); err != nil {
						return err
					}
				case ports.UploadExpired:
					return uploadExpired()
				default:
					return uploadConflict("upload was aborted during assembly")
				}
				result = receipt(v)
				return completeIf(ctx, complete, tx, result)
			})
		}
		if err != nil {
			// A simultaneous completion may already have cleaned the parts.
			if v, readErr := s.d.Store.GetUpload(ctx, nil, id); readErr == nil && v.Status == ports.UploadCompleted && v.Manifest == digest {
				return repeat(ctx, v)
			}
			var lost *lostPart
			if frozen.NativeID != "" && ctx.Err() == nil {
				if _, missing, checkErr := s.directParts(ctx, ws, frozen); checkErr == nil && missing != nil {
					lost = &lostPart{*missing}
				}
			}
			if lost != nil || errors.As(err, &lost) {
				v, recoverErr := s.reopenUpload(ctx, ws, frozen, &lost.part)
				if recoverErr != nil {
					return zero, mapErr(recoverErr, "upload part")
				}
				if v.Status == ports.UploadCompleted && v.Manifest == digest {
					return repeat(ctx, v)
				}
				return zero, uploadConflict(lost.Error())
			}
			return zero, mapErr(err, "upload assembly")
		}
		s.tryCleanup(ctx, ws, id)
		return result, nil
	})
}

// endUpload releases the reservation exactly once. Expiry racing with a
// successful completion or another janitor observes the terminal state.
func (s *Service) endUpload(ctx context.Context, id, status string) error {
	return s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
		u, err := s.d.Store.GetUpload(ctx, tx, id)
		if err != nil {
			return err
		}
		if u.Terminal() {
			if status == ports.UploadAborted && u.Status == ports.UploadCompleted {
				return uploadConflict("the upload was already completed")
			}
			return nil
		}
		if status == ports.UploadExpired && u.Expires > s.nowUs() {
			return nil
		}
		return s.releaseUpload(ctx, tx, u, status)
	})
}

func (s *Service) releaseUpload(ctx context.Context, tx ports.Tx, u ports.Upload, status string) error {
	if err := s.adjustUsage(ctx, tx, u.WorkspaceID, -u.Size, 0, ports.Quota{}); err != nil {
		return err
	}
	u.HashState = ""
	u.Status = status
	return s.d.Store.UpdateUpload(ctx, tx, u)
}

func (s *Service) AbortUpload(ctx context.Context, p ports.Principal, id string) error {
	_, ws, err := s.uploadAccess(ctx, p, id)
	if err != nil {
		return err
	}
	if err := s.endUpload(ctx, id, ports.UploadAborted); err != nil {
		return err
	}
	return s.cleanupUpload(ctx, ws, id)
}

func (s *Service) cleanupUpload(ctx context.Context, ws ports.Workspace, id string) error {
	u, err := s.d.Store.GetUpload(ctx, nil, id)
	if err != nil {
		return err
	}
	if !u.Terminal() || u.Cleaned != 0 {
		return nil
	}
	// Late signed PUTs remain possible. Sweep once immediately, and
	// again after all signatures for this session are guaranteed to expire.
	if err := s.deleteSessionBytes(ctx, ws, id); err != nil {
		return err
	}
	return s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
		u, err := s.d.Store.GetUpload(ctx, tx, id)
		if err != nil {
			return err
		}
		if u.Cleaned != 0 {
			return nil
		}
		if u.NativeID != "" && s.nowUs() < u.Expires {
			return nil
		}
		u.Cleaned = s.nowUs()
		return s.d.Store.UpdateUpload(ctx, tx, u)
	})
}

func (s *Service) deleteSessionBytes(ctx context.Context, ws ports.Workspace, id string) error {
	dir := sessionDir(ws, id)
	if store, ok := s.backend(ws).Objects.(ports.DirectoryVersionCleaner); ok {
		return store.DeleteDirectoryVersions(ctx, dir)
	}
	return s.backend(ws).Objects.Walk(ctx, dir, func(i ports.ObjectInfo) error { return s.backend(ws).Objects.Delete(ctx, i.Key) })
}

func (s *Service) tryCleanup(ctx context.Context, ws ports.Workspace, id string) {
	cleanup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.cleanupUpload(cleanup, ws, id); err != nil {
		s.d.Logger.Warn("upload cleanup deferred", "upload_id", id, "err", err)
	}
}

// ReapUploads retries unfinished private cleanup and releases expired
// reservations, including sessions whose clients never returned.
func (s *Service) ReapUploads(ctx context.Context) error {
	if err := s.reapBackend(ctx, s.cfg.StorageBackendID); err != nil {
		return err
	}
	for id := range s.d.OtherBackends {
		if err := s.reapBackend(ctx, id); err != nil {
			return err
		}
	}
	return nil
}
func (s *Service) reapBackend(ctx context.Context, backend string) error {
	var after string
	for {
		ids, err := s.d.Store.PendingUploadCleanup(ctx, backend, s.nowUs(), after, 32)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := s.endUpload(ctx, id, ports.UploadExpired); err != nil {
				return err
			}
			u, err := s.d.Store.GetUpload(ctx, nil, id)
			if err != nil {
				return err
			}
			ws, err := s.d.Store.GetWorkspace(ctx, nil, u.WorkspaceID)
			if err != nil {
				return err
			}
			if err := s.cleanupUpload(ctx, ws, id); err != nil {
				s.d.Logger.Warn("upload cleanup deferred", "upload_id", id, "err", err)
			}
		}
		if len(ids) < 32 {
			return nil
		}
		after = ids[len(ids)-1]
	}
}
