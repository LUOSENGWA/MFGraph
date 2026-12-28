package core

import (
	"context"
	"errors"
	"strings"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/pathx"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/tree"
)

func ownsLease(p ports.Principal, l ports.Lease) bool {
	return l.Token == p.Proof.Token && l.Owner == p.Ref && l.OwnerType == p.ActorType
}

type writeGuard struct {
	active []ports.Lease
	held   ports.Lease
}

// guardWrite validates an explicit proof even when no active lease remains.
// The caller must keep the same transaction through publication.
func (s *Service) guardWrite(ctx context.Context, tx ports.Tx, p ports.Principal, ws ports.Workspace) (writeGuard, error) {
	_, active, err := s.fenced(ctx, tx, ws)
	g := writeGuard{active: active}
	if err != nil || p.Proof == (ports.LockProof{}) {
		return g, err
	}
	if !isULID(p.Proof.ID) || p.Proof.Token <= 0 {
		return g, stale()
	}
	for _, l := range active {
		if l.ID == p.Proof.ID {
			if !ownsLease(p, l) {
				return g, stale()
			}
			g.held = l
			return g, nil
		}
	}
	l, err := s.d.Store.GetLease(ctx, tx, p.Proof.ID)
	if err != nil && !errors.Is(err, ports.ErrNotFound) {
		return g, err
	}
	if err == nil && l.WorkspaceID == ws.ID && ownsLease(p, l) && l.Status == "expired" {
		return g, expiredLease()
	}
	return g, stale()
}

func (g writeGuard) check(path string) error {
	if len(g.active) == 0 {
		return nil
	}
	n, _, err := pathx.NormalizeLookup(path)
	if err != nil {
		return err
	}
	if g.held.ID != "" && containsPath(g.held.Prefix, n) {
		return nil
	}
	for _, l := range g.active {
		if overlaps(l.Prefix, n) {
			return lockConflict(l)
		}
	}
	return nil
}

// A commit or selective restore has explicit paths. A root replacement may
// touch millions of files. Compare its immutable trees outside the transaction
// so object reads never hold up acquisition, renewal or another writer.
// A lease ID fixes its prefix for life. Recheck the proof and any new leases
// under the fence before running publish, which also verifies the branch CAS.
func (s *Service) withSnapshotWrite(ctx context.Context, p ports.Principal, ws ports.Workspace, paths []string, from, to contenthash.Hash, publish func(context.Context, ports.Tx) error) error {
	needDiff := errors.New("unchecked lease on root replacement")
	var checked map[string]bool
	for {
		var pending writeGuard
		err := s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
			guard, err := s.guardWrite(ctx, tx, p, ws)
			if err != nil {
				return err
			}
			if paths == nil && from != to {
				for _, l := range guard.active {
					if !checked[l.ID] {
						pending = guard
						return needDiff
					}
				}
			}
			for _, path := range paths {
				if err := guard.check(path); err != nil {
					return err
				}
			}
			return publish(ctx, tx)
		})
		if !errors.Is(err, needDiff) {
			return err
		}
		if err := pending.checkDiff(ctx, s.getter(ws), from, to); err != nil {
			return err
		}
		checked = make(map[string]bool, len(pending.active))
		for _, l := range pending.active {
			checked[l.ID] = true
		}
	}
}

func (g writeGuard) checkDiff(ctx context.Context, get tree.Getter, from, to contenthash.Hash) error {
	var after []string
	for {
		items, more, err := tree.Diff(ctx, get, from, to, after, 256)
		if err != nil {
			return treeError(err)
		}
		for _, item := range items {
			if err := g.check(item.Path); err != nil {
				return err
			}
		}
		if !more {
			return nil
		}
		after = strings.Split(items[len(items)-1].Path, "/")
	}
}
