package api

import (
	"context"

	"github.com/LUOSENGWA/MFGraph/internal/api/gen"
	"github.com/LUOSENGWA/MFGraph/internal/core"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

func projectCommitJSON(c ports.ProjectCommit) gen.ProjectCommit {
	v := gen.ProjectCommit{Author: c.Author, ProjectId: c.ProjectID, ProjectCommitId: c.ID, ParentCommitId: nullable(c.Parent), Message: c.Message, Consistency: c.Consistency, CreatedAt: ts(c.Created), Entries: make([]gen.ProjectEntry, len(c.Entries))}
	if c.Consistency == "observed" {
		v.AsOfEventSeq = &c.Sequence
	}
	for i, e := range c.Entries {
		v.Entries[i] = gen.ProjectEntry{WorkspaceId: e.WorkspaceID, SnapshotId: nullable(e.SnapshotID), BranchId: nullable(e.BranchID), RefName: nullable(e.RefName), ProjectNodeId: nullable(e.NodeID)}
		if e.Observed != 0 {
			at := ts(e.Observed)
			v.Entries[i].ObservedAt = &at
		}
	}
	return v
}

func (h *handlers) CreateProjectCommit(ctx context.Context, req gen.CreateProjectCommitRequestObject) (gen.CreateProjectCommitResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if b == nil {
		return nil, NewError(CodeInvalidRequest, "expected project commit", nil)
	}
	r := core.ProjectRequest{Message: b.Message, Auto: b.AutoHeads != nil && *b.AutoHeads, Parent: str(b.ParentCommitId), Expected: b.ExpectedGeneration}
	if b.Entries != nil {
		r.Entries = make([]ports.ProjectEntry, 0, len(*b.Entries))
		for _, v := range *b.Entries {
			r.Entries = append(r.Entries, ports.ProjectEntry{WorkspaceID: v.WorkspaceId, BranchID: str(v.BranchId), SnapshotID: str(v.SnapshotId), RefName: str(v.RefName), NodeID: str(v.ProjectNodeId)})
		}
	}
	res, err := s.CreateProjectCommit(ctx, p, req.ProjectId, r, str(req.Params.IdempotencyKey))
	if err != nil {
		return nil, err
	}
	out := projectCommitJSON(res.Commit)
	out.Generation = &res.Generation
	return gen.CreateProjectCommit201JSONResponse(out), nil
}

func (h *handlers) GetProjectCommit(ctx context.Context, req gen.GetProjectCommitRequestObject) (gen.GetProjectCommitResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.GetProjectCommit(ctx, p, req.ProjectId, req.CommitId)
	return gen.GetProjectCommit200JSONResponse(projectCommitJSON(v)), err
}

func (h *handlers) projectTimeline(ctx context.Context, project string, pg core.Page) (gen.ProjectTimeline, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return gen.ProjectTimeline{}, err
	}
	all, ref, cursor, err := s.ProjectTimeline(ctx, p, project, pg)
	out := gen.ProjectTimeline{Items: make([]gen.ProjectCommit, len(all)), HeadCommitId: nullable(ref.ID), Generation: ref.Generation, NextCursor: next(cursor)}
	for i, v := range all {
		out.Items[i] = projectCommitJSON(v)
	}
	return out, err
}

func (h *handlers) ListProjectCommits(ctx context.Context, req gen.ListProjectCommitsRequestObject) (gen.ListProjectCommitsResponseObject, error) {
	v, err := h.projectTimeline(ctx, req.ProjectId, page(req.Params.Limit, req.Params.Cursor))
	return gen.ListProjectCommits200JSONResponse(v), err
}

func (h *handlers) GetProjectTimeline(ctx context.Context, req gen.GetProjectTimelineRequestObject) (gen.GetProjectTimelineResponseObject, error) {
	v, err := h.projectTimeline(ctx, req.ProjectId, page(req.Params.Limit, req.Params.Cursor))
	return gen.GetProjectTimeline200JSONResponse(v), err
}

func (h *handlers) GetProjectDiff(ctx context.Context, req gen.GetProjectDiffRequestObject) (gen.GetProjectDiffResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.ProjectDiff(ctx, p, req.ProjectId, req.Params.From, req.Params.To, page(req.Params.Limit, nil).Limit)
	if err != nil {
		return nil, err
	}
	out := gen.ProjectDiff{Items: make([]gen.WorkspaceDiff, len(v.Items)), Added: v.Added, Removed: v.Removed, Changed: v.Changed, Truncated: v.Truncated}
	for i, e := range v.Items {
		w := gen.WorkspaceDiff{WorkspaceId: e.WorkspaceID, Change: e.Change, FromSnapshotId: nullable(e.From), ToSnapshotId: nullable(e.To), Items: make([]gen.DiffEntry, len(e.Files)), Truncated: e.Truncated}
		for j, x := range e.Files {
			w.Items[j] = gen.DiffEntry{Path: x.Path, Change: gen.DiffEntryChange(x.Kind), Old: fileVersion(x.Old), New: fileVersion(x.New)}
		}
		out.Items[i] = w
	}
	return gen.GetProjectDiff200JSONResponse(out), nil
}

func operationJSON(op ports.Operation) gen.RestoreOperation {
	out := gen.RestoreOperation{ProjectId: op.ProjectID, ProjectCommitId: op.CommitID, OperationId: op.ID, Attempt: op.Attempt, Status: op.Status, CreatedAt: ts(op.Created), UpdatedAt: ts(op.Updated), Entries: make([]gen.RestoreEntry, len(op.Entries))}
	for i, e := range op.Entries {
		out.Entries[i] = gen.RestoreEntry{WorkspaceId: e.WorkspaceID, BranchId: e.BranchID, TargetSnapshotId: e.Target, PreRestoreSnapshotId: nullable(e.Before), RestoredSnapshotId: nullable(e.Restored), Status: e.Status, ErrorCode: nullable(e.Code), ErrorMessage: nullable(e.Message)}
	}
	return out
}

func (h *handlers) RestoreProject(ctx context.Context, req gen.RestoreProjectRequestObject) (gen.RestoreProjectResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if b == nil {
		return nil, NewError(CodeInvalidRequest, "expected project restore", nil)
	}
	var list []string
	if b.Workspaces != nil {
		list = *b.Workspaces
	}
	v, err := s.RestoreProject(ctx, p, req.ProjectId, b.ProjectCommitId, list, str(req.Params.IdempotencyKey))
	return gen.RestoreProject200JSONResponse(operationJSON(v)), err
}

func (h *handlers) GetProjectRestore(ctx context.Context, req gen.GetProjectRestoreRequestObject) (gen.GetProjectRestoreResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.ProjectRestore(ctx, p, req.ProjectId, req.OperationId)
	return gen.GetProjectRestore200JSONResponse(operationJSON(v)), err
}

func (h *handlers) RetryProjectRestore(ctx context.Context, req gen.RetryProjectRestoreRequestObject) (gen.RetryProjectRestoreResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.RetryProjectRestore(ctx, p, req.ProjectId, req.OperationId, str(req.Params.IdempotencyKey))
	return gen.RetryProjectRestore200JSONResponse(operationJSON(v)), err
}

func pinJSON(v ports.Pin) gen.Pin {
	r := gen.Pin{PinId: v.ID, SnapshotId: v.SnapshotID, WorkspaceId: v.WorkspaceID, Owner: v.Owner, Reason: v.Reason, CreatedAt: ts(v.Created)}
	if v.Expires != 0 {
		t := ts(v.Expires)
		r.ExpiresAt = &t
	}
	return r
}

func (h *handlers) PinSnapshot(ctx context.Context, req gen.PinSnapshotRequestObject) (gen.PinSnapshotResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, NewError(CodeInvalidRequest, "expected pin", nil)
	}
	var expires int64
	if req.Body.ExpiresAt != nil {
		expires = req.Body.ExpiresAt.UnixMicro()
		if expires <= 0 {
			return nil, NewError(CodeInvalidRequest, "invalid expiration", nil)
		}
	}
	v, err := s.Pin(ctx, p, req.SnapshotId, req.Body.Reason, expires, str(req.Params.IdempotencyKey))
	return gen.PinSnapshot201JSONResponse(pinJSON(v)), err
}

func (h *handlers) ListPins(ctx context.Context, req gen.ListPinsRequestObject) (gen.ListPinsResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	all, err := s.Pins(ctx, p, req.SnapshotId)
	out := gen.PinList{Items: make([]gen.Pin, len(all))}
	for i, v := range all {
		out.Items[i] = pinJSON(v)
	}
	return gen.ListPins200JSONResponse(out), err
}

func (h *handlers) DeletePin(ctx context.Context, req gen.DeletePinRequestObject) (gen.DeletePinResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	return gen.DeletePin204Response{}, s.Unpin(ctx, p, req.PinId)
}
