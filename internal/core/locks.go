package core

import (
	"context"
	"strings"
	"time"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/pathx"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/tree"
)

type LeaseRequest struct {
	Prefix, Mode, Instance, Reason string
	TTL                            int64
}

func containsPath(prefix, path string) bool {
	return prefix == "" || prefix == path || strings.HasPrefix(path, prefix+"/")
}
func overlaps(a, b string) bool { return containsPath(a, b) || containsPath(b, a) }
func lockConflict(l ports.Lease) error {
	return newError("lock_conflict", "overlapping workspace lease", map[string]any{"lock_id": l.ID, "path_prefix": l.Prefix})
}
func stale() error        { return newError("stale_fencing", "this lease credential is no longer valid", nil) }
func expiredLease() error { return newError("lock_expired", "this lease has expired", nil) }

func leaseEvent(l ports.Lease, kind string) eventSpec {
	data := lockReleasedData{LockID: l.ID, WorkspaceID: l.WorkspaceID, Mode: l.Mode}
	e := eventSpec{kind: kind, workspaceID: l.WorkspaceID, key: l.ID, version: l.Token, data: data}
	switch kind {
	case ports.EventLockAcquired:
		e.data = lockAcquiredData{data, l.Expires}
	case ports.EventLockExpired:
		e.data = lockExpiredData{l.ID, l.WorkspaceID, l.Expires}
	}
	return e
}

// fenced obtains the workspace row before any lease lookup. Only the
// database clock decides expiry on durable backends.
func (s *Service) fenced(ctx context.Context, tx ports.Tx, ws ports.Workspace) (ports.Fence, []ports.Lease, error) {
	f, err := s.d.Store.Fence(ctx, tx, ws.ID, s.nowUs())
	if err != nil {
		return f, nil, err
	}
	all, err := s.d.Store.ActiveLeases(ctx, tx, ws.ID)
	if err != nil {
		return f, nil, err
	}
	active := all[:0]
	for _, l := range all {
		if l.Expires > f.Now {
			active = append(active, l)
			continue
		}
		l.Status, l.Released = "expired", f.Now
		if err = s.d.Store.SaveLease(ctx, tx, l, false); err != nil {
			return f, nil, err
		}
		owner := ports.Principal{Ref: l.Owner, ActorType: l.OwnerType}
		ev, err := s.events(owner, ws.ProjectID, f.Now, leaseEvent(l, ports.EventLockExpired))
		if err != nil {
			return f, nil, err
		}
		if err = s.appendEvents(ctx, tx, ev); err != nil {
			return f, nil, err
		}
	}
	return f, active, nil
}

func (s *Service) SweepLeases(ctx context.Context) error {
	ids, err := s.d.Store.ExpiredWorkspaces(ctx, s.nowUs(), 128)
	if err != nil {
		return err
	}
	for _, id := range ids {
		ws, err := s.d.Store.GetWorkspace(ctx, nil, id)
		if err != nil {
			return err
		}
		if err = s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error { _, _, err := s.fenced(ctx, tx, ws); return err }); err != nil {
			return err
		}
	}
	if len(ids) > 0 {
		s.eventsCommitted()
	}
	return nil
}

func validLeaseRequest(r *LeaseRequest) error {
	if r.TTL < 0 || r.TTL > 4294967295 {
		return invalid("ttl_seconds out of range")
	}
	if len(r.Instance) > 64 {
		return invalid("holder_instance_id exceeds 64 bytes")
	}
	if err := checkLength("reason", r.Reason, 1024); err != nil {
		return err
	}
	if r.Prefix != "" {
		n, err := pathx.Normalize(r.Prefix)
		if err != nil {
			return err
		}
		r.Prefix = n
	}
	return nil
}

func (s *Service) ListLocks(ctx context.Context, p ports.Principal, workspace, prefix string) ([]ports.Lease, error) {
	ws, _, err := s.access(ctx, p, workspace, ports.ActionWorkspaceRead)
	if err != nil {
		return nil, err
	}
	r := LeaseRequest{Prefix: prefix}
	if err = validLeaseRequest(&r); err != nil {
		return nil, err
	}
	var out []ports.Lease
	err = s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
		_, all, err := s.fenced(ctx, tx, ws)
		if err != nil {
			return err
		}
		for _, l := range all {
			if overlaps(l.Prefix, r.Prefix) {
				l.Token, l.Reason, l.Instance = 0, "", ""
				out = append(out, l)
			}
		}
		return nil
	})
	return out, mapErr(err, "lock")
}

func (s *Service) Acquire(ctx context.Context, p ports.Principal, workspace string, r LeaseRequest, key string) (ports.Lease, error) {
	ws, _, err := s.access(ctx, p, workspace, ports.ActionWorkspaceWrite)
	if err != nil {
		return ports.Lease{}, err
	}
	if err = validLeaseRequest(&r); err != nil {
		return ports.Lease{}, err
	}
	if r.Mode != "shared" && r.Mode != "exclusive" {
		return ports.Lease{}, invalid("mode must be shared or exclusive")
	}
	return s.changeLease(ctx, p, ws, "", "acquire", r, key)
}

// UpdateLease resolves the workspace from the durable lease before
// checking the requested action. Even administrators stay project-scoped.
func (s *Service) UpdateLease(ctx context.Context, p ports.Principal, id, op string, r LeaseRequest, key string) (ports.Lease, error) {
	var zero ports.Lease
	if err := checkID("lock_id", id); err != nil {
		return zero, err
	}
	l, err := s.d.Store.GetLease(ctx, nil, id)
	if err != nil {
		return zero, mapErr(err, "lock")
	}
	action := ports.ActionWorkspaceWrite
	switch op {
	case "break-glass", "takeover":
		action = ports.ActionWorkspaceAdmin
	case "renew", "release":
	default:
		return zero, invalid("invalid lock operation")
	}
	ws, _, err := s.access(ctx, p, l.WorkspaceID, action)
	if err != nil {
		return zero, err
	}
	if err = validLeaseRequest(&r); err != nil {
		return zero, err
	}
	if action == ports.ActionWorkspaceAdmin {
		if strings.TrimSpace(r.Reason) == "" {
			return zero, invalid("an administrative action requires a reason")
		}
	} else if (p.Proof.ID != "" && p.Proof.ID != id) || p.Proof.Token != l.Token || p.Ref != l.Owner || p.ActorType != l.OwnerType {
		return zero, stale()
	}
	return s.changeLease(ctx, p, ws, id, op, r, key)
}

func (s *Service) changeLease(ctx context.Context, p ports.Principal, ws ports.Workspace, id, op string, r LeaseRequest, key string) (ports.Lease, error) {
	request := struct {
		Workspace, ID string
		Args          LeaseRequest
	}{ws.ID, id, r}
	return idempotent(ctx, s, p, "lock."+op, key, request, func(ctx context.Context, done completer) (ports.Lease, error) {
		var result ports.Lease
		err := s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
			f, active, err := s.fenced(ctx, tx, ws)
			if err != nil {
				return err
			}
			var specs []eventSpec
			if op != "acquire" {
				l, err := s.d.Store.GetLease(ctx, tx, id)
				if err != nil {
					return err
				}
				if l.Status == "expired" {
					return expiredLease()
				}
				if l.Status == "released" && op == "release" {
					result = l
					return completeIf(ctx, done, tx, result)
				}
				if l.Status != "active" {
					return stale()
				}
				if op == "renew" {
					if r.TTL != 0 {
						l.TTL = r.TTL
					}
					l.Heartbeat, l.Expires = f.Now, f.Now+l.TTL*1000000
				} else {
					l.Status, l.Released = "released", f.Now
					if op != "release" {
						l.Status, l.Reason = op, r.Reason
					}
					specs = append(specs, leaseEvent(l, ports.EventLockReleased))
				}
				if err = s.d.Store.SaveLease(ctx, tx, l, false); err != nil {
					return err
				}
				result = l
				if op == "takeover" {
					r.Prefix, r.Mode = l.Prefix, l.Mode
				}
			}
			if op == "acquire" || op == "takeover" || op == "break-glass" {
				if err = s.d.Store.BumpFence(ctx, tx, ws.ID, f); err != nil {
					return err
				}
			}
			if op == "acquire" || op == "takeover" {
				for _, other := range active {
					if other.ID != id && (other.Mode == "exclusive" || r.Mode == "exclusive") && overlaps(r.Prefix, other.Prefix) {
						return lockConflict(other)
					}
				}
				if r.TTL == 0 {
					r.TTL = int64(30 * time.Minute / time.Second)
				}
				result = ports.Lease{ID: s.d.IDs.NewID(), WorkspaceID: ws.ID, Prefix: r.Prefix, Mode: r.Mode, Owner: p.Ref, OwnerType: p.ActorType, OwnerUID: p.PrincipalUID, Instance: r.Instance, Reason: r.Reason, Token: f.Token + 1, TTL: r.TTL, Acquired: f.Now, Heartbeat: f.Now, Expires: f.Now + r.TTL*1000000, Status: "active"}
				if err = s.d.Store.SaveLease(ctx, tx, result, true); err != nil {
					return err
				}
				specs = append(specs, leaseEvent(result, ports.EventLockAcquired))
			}
			events, err := s.events(p, ws.ProjectID, f.Now, specs...)
			if err != nil {
				return err
			}
			if err = s.appendEvents(ctx, tx, events); err != nil {
				return err
			}
			return completeIf(ctx, done, tx, result)
		})
		if err == nil {
			s.eventsCommitted()
		}
		s.d.Logger.Info("lease action", "operation", op, "workspace_id", ws.ID, "lock_id", result.ID, "mode", result.Mode, "success", err == nil)
		return result, mapErr(err, "lock")
	})
}

// preflight holds the fence until the caller commits. A nil path list
// means a complete root replacement. Diff only when locks are present.
func (s *Service) preflight(ctx context.Context, tx ports.Tx, p ports.Principal, ws ports.Workspace, paths []string, from, to contenthash.Hash) error {
	_, active, err := s.fenced(ctx, tx, ws)
	if err != nil {
		return err
	}
	var held ports.Lease
	if p.Proof != (ports.LockProof{}) {
		for _, l := range active {
			if l.ID == p.Proof.ID {
				held = l
				break
			}
		}
		if held.ID == "" {
			l, err := s.d.Store.GetLease(ctx, tx, p.Proof.ID)
			if err == nil && l.WorkspaceID == ws.ID && l.Status == "expired" && l.Token == p.Proof.Token {
				return expiredLease()
			}
			return stale()
		}
		if held.Token != p.Proof.Token || held.Owner != p.Ref || held.OwnerType != p.ActorType {
			return stale()
		}
	}
	if len(active) == 0 {
		return nil
	}
	check := func(path string) error {
		n, _, err := pathx.NormalizeLookup(path)
		if err != nil {
			return err
		}
		for _, other := range active {
			if overlaps(other.Prefix, n) && (held.ID == "" || !containsPath(held.Prefix, n)) {
				return lockConflict(other)
			}
		}
		return nil
	}
	if paths != nil {
		for _, path := range paths {
			if err := check(path); err != nil {
				return err
			}
		}
		return nil
	}
	var after []string
	for {
		items, more, err := tree.Diff(ctx, s.getter(ws), from, to, after, 256)
		if err != nil {
			return err
		}
		for _, item := range items {
			if err := check(item.Path); err != nil {
				return err
			}
		}
		if !more {
			return nil
		}
		after = strings.Split(items[len(items)-1].Path, "/")
	}
}
