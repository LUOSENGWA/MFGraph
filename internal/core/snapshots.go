package core

import (
	"context"
	"math"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/tree"
)

type ManifestEntry struct {
	Path, Hash string
	Mode       *int
	Size       *int64
}

type SnapshotRequest struct {
	BranchID, Message, Trigger, ExpectedRoot string
	Parents                                  []string
	Files                                    []ManifestEntry // nil checkpoints the current head, empty imports an empty tree
	Move                                     bool
	Generation                               int64
}

func snapshotSpec(snap ports.Snapshot, kind, restoredFrom string) eventSpec {
	d := commitData{WorkspaceID: snap.WorkspaceID, SnapshotID: snap.ID, RefName: snap.RefName, RootTreeHash: snap.RootTreeHash.String(), ParentIDs: snap.ParentIDs, TriggerKind: snap.TriggerKind, EntryCount: snap.EntryCount, TotalBytes: snap.TotalBytes}
	if snap.BranchID != "" {
		d.BranchID = &snap.BranchID
	}
	if snap.OnBehalfOfRef != "" {
		a := actorOf(snap.OnBehalfOfRef, snap.OnBehalfOfType)
		d.OnBehalfOf = &a
	}
	e := eventSpec{kind: kind, workspaceID: snap.WorkspaceID, key: snap.ID, version: 1, data: d}
	if restoredFrom != "" {
		e.data = restoreData{commitData: d, RestoredFrom: restoredFrom}
	}
	return e
}

func headEvent(b ports.Branch, snapshot, reason string) eventSpec {
	var prev *string
	if b.HeadSnapshotID != "" {
		prev = &b.HeadSnapshotID
	}
	return eventSpec{kind: ports.EventBranchUpdated, workspaceID: b.WorkspaceID, key: b.ID, version: b.Generation + 1, data: branchUpdatedData{WorkspaceID: b.WorkspaceID, BranchID: b.ID, RefName: b.RefName, PreviousHeadSnapshotID: prev, HeadSnapshotID: snapshot, Generation: b.Generation + 1, Reason: reason}}
}

func (s *Service) newSnapshot(p ports.Principal, ws ports.Workspace, b ports.Branch, now int64, trigger, msg string, root contenthash.Hash, stats tree.Stats, parents []string) ports.Snapshot {
	return ports.Snapshot{ID: s.d.IDs.NewID(), WorkspaceID: ws.ID, ProjectID: ws.ProjectID, BranchID: b.ID, RefName: b.RefName, AuthorRef: p.Ref, AuthorType: p.ActorType, AuthorPrincipalUID: p.PrincipalUID, OnBehalfOfRef: p.OnBehalfOfRef, OnBehalfOfType: p.OnBehalfOfType, Message: msg, TriggerKind: trigger, RootTreeHash: root, TreeFormatVersion: tree.FormatVersion, ParentIDs: append([]string{}, parents...), EntryCount: stats.Files, TotalBytes: stats.Bytes, CreatedAtUs: now}
}

func (s *Service) importFiles(ctx context.Context, ws ports.Workspace, r SnapshotRequest) (contenthash.Hash, tree.Stats, []contenthash.Hash, error) {
	var zero contenthash.Hash
	var stats tree.Stats
	// A manifest may reference one object under many paths. Check its
	// layout and promote it once but count every file in the tree.
	hashes := make([]contenthash.Hash, len(r.Files))
	seen := make(map[contenthash.Hash]bool)
	var unique []contenthash.Hash
	for i, f := range r.Files {
		h, err := contenthash.Parse(f.Hash)
		if err != nil {
			return zero, stats, nil, invalid("invalid manifest digest")
		}
		hashes[i] = h
		if !seen[h] {
			unique = append(unique, h)
			seen[h] = true
		}
	}
	blobs, err := s.checkBlobs(ctx, ws, unique)
	if err != nil {
		return zero, stats, nil, err
	}
	files := make([]tree.FileEntry, len(hashes))
	for i, h := range hashes {
		f := r.Files[i]
		size := blobs[h].Size
		if (f.Size != nil && *f.Size != size) || size > math.MaxInt64-stats.Bytes {
			return zero, stats, nil, invalid("invalid manifest size")
		}
		mode := uint32(tree.ModeRegular)
		if f.Mode != nil {
			if *f.Mode != int(tree.ModeRegular) && *f.Mode != int(tree.ModeExecutable) {
				return zero, stats, nil, invalid("invalid manifest mode")
			}
			mode = uint32(*f.Mode)
		}
		files[i] = tree.FileEntry{Path: f.Path, Hash: h, Mode: mode, Size: size}
		stats.Files++
		stats.Bytes += size
	}
	root, nodes, err := tree.Build(files)
	if err != nil {
		return zero, stats, nil, treeError(err)
	}
	if r.ExpectedRoot != "" && root.String() != r.ExpectedRoot {
		return zero, stats, nil, invalidReason(ReasonChecksumMismatch, "root manifest digest mismatch")
	}
	return root, stats, unique, s.putNodes(ctx, ws, nodes)
}

// MarkBlobsLive skips rows that no longer exist. Verify the final state
// under the fence so a lost staging row rolls back the entire publication.
func (s *Service) publishBlobs(ctx context.Context, tx ports.Tx, workspace string, hashes []contenthash.Hash) error {
	if err := s.d.Store.MarkBlobsLive(ctx, tx, workspace, hashes); err != nil {
		return err
	}
	current, err := s.d.Store.GetBlobs(ctx, tx, workspace, hashes)
	if err != nil {
		return err
	}
	var missing []string
	for _, h := range hashes {
		if current[h].Status != ports.BlobLive {
			missing = append(missing, h.String())
		}
	}
	if len(missing) != 0 {
		return blobMissing(ReasonNotUploaded, "content no longer available in this workspace", missing)
	}
	return nil
}

func (s *Service) CreateSnapshot(ctx context.Context, p ports.Principal, id string, r SnapshotRequest, key string) (ports.Snapshot, error) {
	var zero ports.Snapshot
	ws, _, err := s.access(ctx, p, id, ports.ActionWorkspaceWrite)
	if err != nil {
		return zero, err
	}
	if r.Trigger == "" {
		r.Trigger = "manual"
	}
	if r.Trigger != "manual" && r.Trigger != "checkpoint" {
		return zero, invalid("expected manual or checkpoint")
	}
	if r.BranchID == "" && (r.Files == nil || r.Move) {
		return zero, invalid("branch_id is required for a checkpoint or move")
	}
	if r.Move && r.Generation < 1 {
		return zero, invalid("expected_generation is required to move a branch")
	}
	if err := checkLength("message", r.Message, maxMessage); err != nil {
		return zero, err
	}
	if len(r.Parents) > 255 {
		return zero, invalid("too many parents")
	}
	return idempotent(ctx, s, p, "POST /workspaces/{workspace_id}/snapshots", key, struct {
		Workspace string
		Request   SnapshotRequest
	}{id, r}, func(ctx context.Context, done completer) (ports.Snapshot, error) {
		var b ports.Branch
		var head base
		head.root = tree.EmptyRoot
		if r.BranchID != "" {
			b, err = s.branchOf(ctx, id, r.BranchID)
			if err != nil {
				return zero, err
			}
			if b.Status != ports.StatusActive {
				return zero, newError(CodeConflict, "archived branch", nil)
			}
			if r.Move && b.Generation != r.Generation {
				return zero, generationConflict(b.Generation)
			}
			head, err = s.headOf(ctx, b)
			if err != nil {
				return zero, err
			}
			if r.Parents == nil && head.snap.ID != "" {
				r.Parents = []string{head.snap.ID}
			}
		}
		now := max(s.nowUs(), b.UpdatedAtUs+2, head.snap.CreatedAtUs+2)
		seen := map[string]bool{}
		for _, id := range r.Parents {
			if !isULID(id) || seen[id] {
				return zero, invalid("invalid or repeated parent")
			}
			seen[id] = true
			parent, err := s.d.Store.GetSnapshot(ctx, nil, id)
			if err != nil {
				return zero, mapErr(err, "snapshot")
			}
			if parent.WorkspaceID != ws.ID {
				return zero, notFound("snapshot")
			}
			now = max(now, parent.CreatedAtUs+2)
		}
		if r.Move && b.HeadSnapshotID != "" && (len(r.Parents) == 0 || r.Parents[0] != b.HeadSnapshotID) {
			return zero, invalid("the first parent must be the branch head")
		}
		root, stats := head.root, tree.Stats{Files: head.snap.EntryCount, Bytes: head.snap.TotalBytes}
		var live []contenthash.Hash
		if r.Files != nil {
			root, stats, live, err = s.importFiles(ctx, ws, r)
			if err != nil {
				return zero, err
			}
		} else if head.snap.ID == "" {
			return zero, invalid("cannot checkpoint an empty branch")
		}
		snap := s.newSnapshot(p, ws, b, now, r.Trigger, r.Message, root, stats, r.Parents)
		specs := []eventSpec{snapshotSpec(snap, ports.EventSnapshotCreated, "")}
		if r.Move {
			specs = append(specs, headEvent(b, snap.ID, "snapshot"))
		}
		events, err := s.events(p, ws.ProjectID, now, specs...)
		if err != nil {
			return zero, err
		}
		err = s.withSnapshotWrite(ctx, p, ws, nil, head.root, root, func(ctx context.Context, tx ports.Tx) error {
			if b.ID != "" {
				current, err := s.d.Store.GetBranch(ctx, tx, b.ID)
				if err != nil {
					return err
				}
				if current.Status != ports.StatusActive || current.Generation != b.Generation || current.HeadSnapshotID != b.HeadSnapshotID {
					return generationConflict(current.Generation)
				}
			}
			if r.Move {
				ok, err := s.d.Store.UpdateBranchHead(ctx, tx, b.ID, ws.ID, b.Generation, snap.ID, now)
				if err != nil {
					return err
				}
				if !ok {
					return generationConflict(b.Generation)
				}
			}
			if err := s.d.Store.InsertSnapshot(ctx, tx, snap); err != nil {
				return err
			}
			if len(live) > 0 {
				if err := s.publishBlobs(ctx, tx, ws.ID, live); err != nil {
					return err
				}
			}
			if err := s.appendEvents(ctx, tx, events); err != nil {
				return err
			}
			return completeIf(ctx, done, tx, snap)
		})
		if err == nil {
			s.eventsCommitted()
		}
		return snap, mapErr(err, "snapshot")
	})
}
