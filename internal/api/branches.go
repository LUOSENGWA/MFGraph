package api

import (
	"context"

	"github.com/LUOSENGWA/MFGraph/internal/api/gen"
	"github.com/LUOSENGWA/MFGraph/internal/core"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

func (h *handlers) CreateBranch(ctx context.Context, req gen.CreateBranchRequestObject) (gen.CreateBranchResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if b == nil {
		return nil, NewError(CodeInvalidRequest, "expected branch", nil)
	}
	v, err := s.CreateBranch(ctx, p, req.WorkspaceId, core.BranchRequest{Name: b.BranchName, WorkstreamID: str(b.WorkstreamId), FromSnapshotID: str(b.FromSnapshotId)}, str(req.Params.IdempotencyKey))
	return gen.CreateBranch201JSONResponse(branchJSON(v)), err
}

func (h *handlers) DeleteBranch(ctx context.Context, req gen.DeleteBranchRequestObject) (gen.DeleteBranchResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	return gen.DeleteBranch204Response{}, s.DeleteBranch(ctx, p, req.WorkspaceId, req.BranchId)
}

func streamJSON(w ports.Workstream) gen.Workstream {
	return gen.Workstream{WorkstreamId: w.ID, WorkspaceId: w.WorkspaceID, DisplayName: w.Name, ScopeNodeId: nullable(w.ScopeNodeID), Status: w.Status, DefaultRefName: "workstreams/" + w.ID + "/main", CreatedAt: ts(w.Created), UpdatedAt: ts(w.Updated)}
}

func (h *handlers) CreateWorkstream(ctx context.Context, req gen.CreateWorkstreamRequestObject) (gen.CreateWorkstreamResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if b == nil {
		return nil, NewError(CodeInvalidRequest, "expected workstream", nil)
	}
	v, err := s.CreateWorkstream(ctx, p, req.WorkspaceId, core.StreamRequest{Name: b.DisplayName, ScopeNodeID: str(b.ScopeNodeId)}, str(req.Params.IdempotencyKey))
	return gen.CreateWorkstream201JSONResponse{Workstream: streamJSON(v.Stream), Branch: branchJSON(v.Branch)}, err
}

func (h *handlers) ListWorkstreams(ctx context.Context, req gen.ListWorkstreamsRequestObject) (gen.ListWorkstreamsResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	all, cursor, err := s.ListWorkstreams(ctx, p, req.WorkspaceId, page(req.Params.Limit, req.Params.Cursor))
	if err != nil {
		return nil, err
	}
	out := gen.WorkstreamList{Items: make([]gen.Workstream, len(all)), NextCursor: next(cursor)}
	for i, w := range all {
		out.Items[i] = streamJSON(w)
	}
	return gen.ListWorkstreams200JSONResponse(out), nil
}

func (h *handlers) ArchiveWorkstream(ctx context.Context, req gen.ArchiveWorkstreamRequestObject) (gen.ArchiveWorkstreamResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ArchiveWorkstream204Response{}, s.ArchiveWorkstream(ctx, p, req.WorkstreamId, str(req.Params.IdempotencyKey))
}

func (h *handlers) CreateSnapshot(ctx context.Context, req gen.CreateSnapshotRequestObject) (gen.CreateSnapshotResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if b == nil {
		return nil, NewError(CodeInvalidRequest, "expected snapshot", nil)
	}
	r := core.SnapshotRequest{BranchID: str(b.BranchId), Message: str(b.Message), Trigger: str(b.TriggerKind), Move: b.MoveBranch != nil && *b.MoveBranch, Generation: number(b.ExpectedGeneration)}
	if b.ParentIds != nil {
		r.Parents = *b.ParentIds
	}
	if m := b.RootManifest; m != nil {
		if m.Files == nil {
			return nil, NewError(CodeInvalidRequest, "manifest files must be an array", nil)
		}
		r.ExpectedRoot = str(m.RootTreeHash)
		r.Files = make([]core.ManifestEntry, len(m.Files))
		for i, f := range m.Files {
			r.Files[i] = core.ManifestEntry{Path: f.Path, Hash: f.Hash, Size: f.SizeBytes, Mode: f.Mode}
		}
	}
	v, err := s.CreateSnapshot(ctx, p, req.WorkspaceId, r, str(req.Params.IdempotencyKey))
	return gen.CreateSnapshot201JSONResponse(snapshotJSON(v)), err
}
