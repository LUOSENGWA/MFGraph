package core

import (
	"context"
	"errors"

	"github.com/LUOSENGWA/MFGraph/internal/pathx"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

type BranchRequest struct{ Name, FromSnapshotID, WorkstreamID string }

type StreamRequest struct{ Name, ScopeNodeID string }

type StreamResult struct {
	Stream ports.Workstream
	Branch ports.Branch
}

// The workspace fence protects both case-folded name checks and archival.
// Names stay reserved for archived references so history remains unambiguous.
func (s *Service) eachBranch(ctx context.Context, tx ports.Tx, ws string, fn func(ports.Branch) error) error {
	var after string
	for {
		bs, err := s.d.Store.ListBranches(ctx, tx, ws, after, 128)
		if err != nil {
			return err
		}
		for _, b := range bs {
			if err := fn(b); err != nil {
				return err
			}
			after = b.RefName
		}
		if len(bs) < 128 {
			return nil
		}
	}
}

func (s *Service) insertBranch(ctx context.Context, tx ports.Tx, p ports.Principal, ws ports.Workspace, r BranchRequest, now int64) (ports.Branch, error) {
	b := ports.Branch{
		ID: s.d.IDs.NewID(), WorkspaceID: ws.ID, ProjectID: ws.ProjectID, WorkstreamID: r.WorkstreamID,
		Name: r.Name, RefName: r.Name, Type: "workstream", Generation: 1, Status: ports.StatusActive,
		CreatedAtUs: now, UpdatedAtUs: now, CreatedByRef: p.Ref, CreatedByPrincipalUID: p.PrincipalUID,
	}
	if r.WorkstreamID != "" {
		w, err := s.d.Store.GetWorkstream(ctx, tx, r.WorkstreamID)
		if err != nil {
			return b, mapErr(err, "workstream")
		}
		if w.WorkspaceID != ws.ID {
			return b, notFound("workstream")
		}
		if w.Status != ports.StatusActive {
			return b, newError(CodeConflict, "workstream is archived", nil)
		}
		b.RefName = "workstreams/" + w.ID + "/" + r.Name
	}
	name := pathx.FoldKey(r.Name)
	err := s.eachBranch(ctx, tx, ws.ID, func(old ports.Branch) error {
		if old.WorkstreamID == r.WorkstreamID && pathx.FoldKey(old.Name) == name {
			return newError(CodeConflict, "branch name already exists", nil)
		}
		if old.RefName == ports.MainRefName {
			b.HeadSnapshotID = old.HeadSnapshotID
		}
		return nil
	})
	if err != nil {
		return b, err
	}
	if r.FromSnapshotID != "" {
		snap, err := s.d.Store.GetSnapshot(ctx, tx, r.FromSnapshotID)
		if err != nil {
			return b, mapErr(err, "snapshot")
		}
		if snap.WorkspaceID != ws.ID {
			return b, notFound("snapshot")
		}
		b.HeadSnapshotID = snap.ID
	}
	if err = s.d.Store.InsertBranch(ctx, tx, b); err != nil {
		if errors.Is(err, ports.ErrAlreadyExists) {
			return b, newError(CodeConflict, "branch already exists", nil)
		}
		return b, err
	}
	events, err := s.events(p, ws.ProjectID, now, eventSpec{kind: ports.EventBranchCreated, workspaceID: ws.ID, key: b.ID, version: 1, data: branchCreatedData{ws.ID, b.ID, b.RefName, 1}})
	if err != nil {
		return b, err
	}
	return b, s.appendEvents(ctx, tx, events)
}

func (s *Service) CreateBranch(ctx context.Context, p ports.Principal, id string, r BranchRequest, key string) (ports.Branch, error) {
	ws, _, err := s.access(ctx, p, id, ports.ActionWorkspaceWrite)
	if err != nil {
		return ports.Branch{}, err
	}
	if r.Name, err = pathx.NormalizeBranchName(r.Name); err != nil {
		return ports.Branch{}, err
	}
	for _, v := range []string{r.FromSnapshotID, r.WorkstreamID} {
		if v != "" && !isULID(v) {
			return ports.Branch{}, invalid("invalid branch source")
		}
	}
	return idempotent(ctx, s, p, "POST /workspaces/{workspace_id}/branches", key, struct {
		WS string
		R  BranchRequest
	}{id, r}, func(ctx context.Context, done completer) (ports.Branch, error) {
		var b ports.Branch
		err := s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
			f, err := s.d.Store.Fence(ctx, tx, id, s.nowUs())
			if err != nil {
				return err
			}
			b, err = s.insertBranch(ctx, tx, p, ws, r, f.Now)
			if err != nil {
				return err
			}
			return completeIf(ctx, done, tx, b)
		})
		if err == nil {
			s.eventsCommitted()
		}
		return b, mapErr(err, "branch")
	})
}

func (s *Service) CreateWorkstream(ctx context.Context, p ports.Principal, id string, r StreamRequest, key string) (StreamResult, error) {
	ws, _, err := s.access(ctx, p, id, ports.ActionWorkspaceWrite)
	if err != nil {
		return StreamResult{}, err
	}
	if err = checkLabel("display_name", r.Name, true); err != nil {
		return StreamResult{}, err
	}
	if r.ScopeNodeID != "" && !isULID(r.ScopeNodeID) {
		return StreamResult{}, invalid("invalid scope_node_id")
	}
	return idempotent(ctx, s, p, "POST /workspaces/{workspace_id}/workstreams", key, struct {
		WS string
		R  StreamRequest
	}{id, r}, func(ctx context.Context, done completer) (StreamResult, error) {
		var out StreamResult
		err := s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
			f, err := s.d.Store.Fence(ctx, tx, id, s.nowUs())
			if err != nil {
				return err
			}
			w := ports.Workstream{ID: s.d.IDs.NewID(), WorkspaceID: ws.ID, ProjectID: ws.ProjectID, Name: r.Name, Owner: p.Ref, OwnerUID: p.PrincipalUID, ScopeNodeID: r.ScopeNodeID, Created: f.Now, Updated: f.Now, Status: ports.StatusActive}
			if err = s.d.Store.InsertWorkstream(ctx, tx, w); err != nil {
				return err
			}
			out.Stream = w
			out.Branch, err = s.insertBranch(ctx, tx, p, ws, BranchRequest{Name: "main", WorkstreamID: w.ID}, f.Now)
			if err != nil {
				return err
			}
			return completeIf(ctx, done, tx, out)
		})
		if err == nil {
			s.eventsCommitted()
		}
		return out, mapErr(err, "workstream")
	})
}

func (s *Service) ListWorkstreams(ctx context.Context, p ports.Principal, id string, pg Page) ([]ports.Workstream, string, error) {
	if _, _, err := s.access(ctx, p, id, ports.ActionWorkspaceRead); err != nil {
		return nil, "", err
	}
	lim, err := pg.limit()
	if err != nil {
		return nil, "", err
	}
	scope := cursorScope('w', id, "")
	after, err := scope.position(pg.Cursor)
	if err != nil {
		return nil, "", err
	}
	list, err := s.d.Store.Workstreams(ctx, nil, id, after, lim+1)
	if err != nil {
		return nil, "", mapErr(err, "workstream")
	}
	if len(list) > lim {
		return list[:lim], scope.encode(list[lim-1].ID), nil
	}
	return list, "", nil
}

func (s *Service) DeleteBranch(ctx context.Context, p ports.Principal, id, branch string) error {
	ws, _, err := s.access(ctx, p, id, ports.ActionWorkspaceWrite)
	if err != nil {
		return err
	}
	if err = checkID("branch_id", branch); err != nil {
		return err
	}
	return s.archive(ctx, p, ws, branch, "", nil)
}

func (s *Service) ArchiveWorkstream(ctx context.Context, p ports.Principal, id, key string) error {
	if err := checkID("workstream_id", id); err != nil {
		return err
	}
	w, err := s.d.Store.GetWorkstream(ctx, nil, id)
	if err != nil {
		return mapErr(err, "workstream")
	}
	ws, _, err := s.access(ctx, p, w.WorkspaceID, ports.ActionWorkspaceWrite)
	if CodeOf(err) == CodeNotFound {
		return notFound("workstream")
	}
	if err != nil {
		return err
	}
	_, err = idempotent(ctx, s, p, "POST /workstreams/{workstream_id}/archive", key, id, func(ctx context.Context, done completer) (bool, error) {
		return true, s.archive(ctx, p, ws, "", id, done)
	})
	return err
}

func (s *Service) archive(ctx context.Context, p ports.Principal, ws ports.Workspace, branch, stream string, done completer) error {
	err := s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
		f, err := s.d.Store.Fence(ctx, tx, ws.ID, s.nowUs())
		if err != nil {
			return err
		}
		var specs []eventSpec
		found := false
		err = s.eachBranch(ctx, tx, ws.ID, func(b ports.Branch) error {
			if branch != "" && b.ID != branch || stream != "" && b.WorkstreamID != stream {
				return nil
			}
			found = true
			if branch != "" && b.Name == ports.MainRefName {
				return newError(CodeConflict, "main cannot be deleted", nil)
			}
			if b.Status != ports.StatusActive {
				return nil
			}
			// A head move has two ordered events. Even with clock skew,
			// deletion cannot precede either of them.
			f.Now = max(f.Now, b.UpdatedAtUs+2)
			if err := s.d.Store.ArchiveBranch(ctx, tx, b.ID, f.Now); err != nil {
				return err
			}
			specs = append(specs, eventSpec{kind: ports.EventBranchDeleted, workspaceID: ws.ID, key: b.ID, version: b.Generation + 1, data: branchDeletedData{ws.ID, b.ID, b.RefName}})
			return nil
		})
		if err != nil {
			return err
		}
		if !found {
			return notFound("branch")
		}
		if stream != "" {
			if err = s.d.Store.ArchiveWorkstream(ctx, tx, stream, f.Now); err != nil {
				return err
			}
		}
		ev, err := s.events(p, ws.ProjectID, f.Now, specs...)
		if err != nil {
			return err
		}
		if err = s.appendEvents(ctx, tx, ev); err != nil {
			return err
		}
		return completeIf(ctx, done, tx, true)
	})
	if err == nil {
		s.eventsCommitted()
	}
	return mapErr(err, "branch")
}
