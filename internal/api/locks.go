package api

import (
	"context"

	"github.com/LUOSENGWA/MFGraph/internal/api/gen"
	"github.com/LUOSENGWA/MFGraph/internal/core"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

func number(i *int64) int64 {
	if i == nil {
		return 0
	}
	return *i
}

func credential(l ports.Lease) gen.LeaseCredential {
	return gen.LeaseCredential{LockId: l.ID, FencingToken: l.Token, ExpiresAtUs: l.Expires, Mode: l.Mode}
}

func (h *handlers) AcquireLock(ctx context.Context, req gen.AcquireLockRequestObject) (gen.AcquireLockResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if b == nil || b.PathPrefix == nil || b.TtlSeconds != nil && *b.TtlSeconds <= 0 {
		return nil, NewError(CodeInvalidRequest, "expected path_prefix, mode and a positive TTL when supplied", nil)
	}
	l, err := s.Acquire(ctx, p, req.WorkspaceId, core.LeaseRequest{Prefix: *b.PathPrefix, Mode: b.Mode, Instance: str(b.HolderInstanceId), Reason: str(b.Reason), TTL: number(b.TtlSeconds)}, str(req.Params.IdempotencyKey))
	return gen.AcquireLock201JSONResponse(credential(l)), err
}

func (h *handlers) ListLocks(ctx context.Context, req gen.ListLocksRequestObject) (gen.ListLocksResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	all, err := s.ListLocks(ctx, p, req.WorkspaceId, str(req.Params.PathPrefix))
	if err != nil {
		return nil, err
	}
	out := gen.LeaseList{Items: make([]gen.LeaseSummary, len(all))}
	for i, l := range all {
		out.Items[i] = gen.LeaseSummary{LockId: l.ID, WorkspaceId: l.WorkspaceID, PathPrefix: l.Prefix, Mode: l.Mode, OwnerRef: l.Owner, OwnerPrincipalUid: nullable(l.OwnerUID), OwnerType: nullable(l.OwnerType), ExpiresAtUs: l.Expires}
	}
	return gen.ListLocks200JSONResponse(out), nil
}

func (h *handlers) RenewLock(ctx context.Context, req gen.RenewLockRequestObject) (gen.RenewLockResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if b == nil || b.TtlSeconds != nil && *b.TtlSeconds <= 0 {
		return nil, NewError(CodeInvalidRequest, "expected renewal and positive TTL", nil)
	}
	if b.FencingToken != nil {
		if *b.FencingToken <= 0 {
			return nil, NewError(CodeInvalidRequest, "invalid fencing credential", nil)
		}
		if p.Proof.Token != 0 && p.Proof.Token != *b.FencingToken {
			return nil, NewError(CodeInvalidRequest, "inconsistent lock credentials", nil)
		}
		p.Proof.Token = *b.FencingToken
	}
	l, err := s.UpdateLease(ctx, p, req.LockId, "renew", core.LeaseRequest{TTL: number(b.TtlSeconds)}, str(req.Params.IdempotencyKey))
	return gen.RenewLock200JSONResponse(credential(l)), err
}

func (h *handlers) ReleaseLock(ctx context.Context, req gen.ReleaseLockRequestObject) (gen.ReleaseLockResponseObject, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return nil, err
	}
	_, err = s.UpdateLease(ctx, p, req.LockId, "release", core.LeaseRequest{}, "")
	return gen.ReleaseLock204Response{}, err
}

func (h *handlers) adminLock(ctx context.Context, id, op string, b *gen.AdminLease, key string) (ports.Lease, error) {
	s, p, err := h.service(ctx)
	if err != nil {
		return ports.Lease{}, err
	}
	if b == nil || b.TtlSeconds != nil && *b.TtlSeconds <= 0 {
		return ports.Lease{}, NewError(CodeInvalidRequest, "expected an audit reason and positive TTL", nil)
	}
	return s.UpdateLease(ctx, p, id, op, core.LeaseRequest{Reason: b.Reason, Instance: str(b.HolderInstanceId), TTL: number(b.TtlSeconds)}, key)
}

func (h *handlers) TakeoverLock(ctx context.Context, req gen.TakeoverLockRequestObject) (gen.TakeoverLockResponseObject, error) {
	l, err := h.adminLock(ctx, req.LockId, "takeover", req.Body, str(req.Params.IdempotencyKey))
	return gen.TakeoverLock200JSONResponse(credential(l)), err
}

func (h *handlers) BreakLock(ctx context.Context, req gen.BreakLockRequestObject) (gen.BreakLockResponseObject, error) {
	_, err := h.adminLock(ctx, req.LockId, "break-glass", req.Body, str(req.Params.IdempotencyKey))
	return gen.BreakLock204Response{}, err
}
