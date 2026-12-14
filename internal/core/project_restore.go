package core

import (
	"context"
	"fmt"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/tree"
)

// The idempotency record points at a durable attempt. A lost HTTP response can
// resume pending entries, but replaying an old request never starts a retry.
type attempt struct {
	ID     string
	Number int64
}

func (s *Service) restoreAccess(ctx context.Context, p ports.Principal, project string) error {
	if err := s.projectAccess(ctx, p, project, ports.ActionProjectWrite); err != nil {
		return err
	}
	return s.projectAccess(ctx, p, project, ports.ActionProjectRead)
}

func (s *Service) RestoreProject(ctx context.Context, p ports.Principal, project, id string, selected []string, key string) (ports.Operation, error) {
	var zero ports.Operation
	if err := s.restoreAccess(ctx, p, project); err != nil {
		return zero, err
	}
	if selected != nil && len(selected) == 0 {
		return zero, invalid("select at least one workspace")
	}
	a, err := idempotent(ctx, s, p, "POST /projects/{project_id}/restore", key, struct {
		Project, Commit string
		Workspaces      []string
	}{project, id, selected}, func(ctx context.Context, done completer) (attempt, error) {
		c, err := s.d.Store.ProjectCommit(ctx, project, id)
		if err != nil {
			return attempt{}, mapErr(err, "project commit")
		}
		wanted := map[string]bool{}
		for _, ws := range selected {
			if wanted[ws] {
				return attempt{}, invalid("duplicate workspace")
			}
			wanted[ws] = true
		}
		now := s.nowUs()
		op := ports.Operation{ID: s.d.IDs.NewID(), ProjectID: project, CommitID: id, Actor: p.Ref, ActorType: p.ActorType, ActorUID: p.PrincipalUID, Created: now, Updated: now, Status: "pending", Attempt: 1}
		for _, entry := range c.Entries {
			if selected != nil && !wanted[entry.WorkspaceID] {
				continue
			}
			delete(wanted, entry.WorkspaceID)
			if _, err = s.member(ctx, p, project, entry.WorkspaceID, ports.ActionWorkspaceWrite); err != nil {
				return attempt{}, err
			}
			if _, err = s.member(ctx, p, project, entry.WorkspaceID, ports.ActionWorkspaceRead); err != nil {
				return attempt{}, err
			}
			var b ports.Branch
			if entry.BranchID != "" {
				b, err = s.branchOf(ctx, entry.WorkspaceID, entry.BranchID)
			} else {
				ref := entry.RefName
				if ref == "" {
					ref = ports.MainRefName
				}
				b, err = s.d.Store.GetBranchByRef(ctx, nil, entry.WorkspaceID, ref)
			}
			if err != nil {
				return attempt{}, mapErr(err, "branch")
			}
			op.Entries = append(op.Entries, ports.RestoreEntry{WorkspaceID: entry.WorkspaceID, BranchID: b.ID, Generation: b.Generation, Target: entry.SnapshotID, Status: "pending", Updated: now})
		}
		if len(wanted) > 0 || len(op.Entries) == 0 {
			return attempt{}, notFound("workspace")
		}
		a := attempt{op.ID, op.Attempt}
		err = s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
			if err := s.d.Store.InsertOperation(ctx, tx, op); err != nil {
				return err
			}
			return completeIf(ctx, done, tx, a)
		})
		return a, mapErr(err, "operation")
	})
	if err != nil {
		return zero, err
	}
	return s.runAttempt(ctx, p, project, a)
}

func (s *Service) ProjectRestore(ctx context.Context, p ports.Principal, project, id string) (ports.Operation, error) {
	var zero ports.Operation
	if err := s.projectAccess(ctx, p, project, ports.ActionProjectRead); err != nil {
		return zero, err
	}
	op, err := s.d.Store.Operation(ctx, nil, project, id)
	if err != nil {
		return zero, mapErr(err, "operation")
	}
	for _, e := range op.Entries {
		if _, err = s.member(ctx, p, project, e.WorkspaceID, ports.ActionWorkspaceRead); err != nil {
			return zero, err
		}
	}
	return op, nil
}

func (s *Service) RetryProjectRestore(ctx context.Context, p ports.Principal, project, id, key string) (ports.Operation, error) {
	var zero ports.Operation
	if err := s.restoreAccess(ctx, p, project); err != nil {
		return zero, err
	}
	op, err := s.ProjectRestore(ctx, p, project, id)
	if err != nil {
		return zero, err
	}
	for _, e := range op.Entries {
		if _, err = s.member(ctx, p, project, e.WorkspaceID, ports.ActionWorkspaceWrite); err != nil {
			return zero, err
		}
	}
	a, err := idempotent(ctx, s, p, "POST /projects/{project_id}/restore-operations/{operation_id}/retry", key, []string{project, id}, func(ctx context.Context, done completer) (attempt, error) {
		var a attempt
		err := s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
			current, err := s.d.Store.Operation(ctx, tx, project, id)
			if err != nil {
				return err
			}
			if current.Attempt == op.Attempt && current.Status == op.Status && (op.Status == "partial" || op.Status == "failed") {
				current.Attempt++
				current.Status = "pending"
				current.Updated = s.nowUs()
				for _, e := range current.Entries {
					if e.Status != "failed" {
						continue
					}
					b, err := s.d.Store.GetBranch(ctx, tx, e.BranchID)
					if err != nil {
						return err
					}
					e.Generation, e.Updated = b.Generation, current.Updated
					e.Status, e.Code, e.Message = "pending", "", ""
					if err = s.d.Store.SaveRestoreEntry(ctx, tx, id, e); err != nil {
						return err
					}
				}
				if err = s.d.Store.UpdateOperation(ctx, tx, current); err != nil {
					return err
				}
			}
			a = attempt{id, current.Attempt}
			return completeIf(ctx, done, tx, a)
		})
		return a, mapErr(err, "operation")
	})
	if err != nil {
		return zero, err
	}
	return s.runAttempt(ctx, p, project, a)
}

func (s *Service) runAttempt(ctx context.Context, p ports.Principal, project string, a attempt) (ports.Operation, error) {
	op, err := s.ProjectRestore(ctx, p, project, a.ID)
	if err != nil || op.Attempt != a.Number || op.Status != "pending" {
		return op, err
	}
	members := map[string]ports.Workspace{}
	for _, e := range op.Entries {
		ws, err := s.member(ctx, p, project, e.WorkspaceID, ports.ActionWorkspaceWrite)
		if err != nil {
			return ports.Operation{}, err
		}
		members[ws.ID] = ws
	}
	// Proofs are workspace scoped. Apply a valid proof only to its own
	// workspace. Other members still have to pass their own lock checks.
	proofWS := ""
	if p.Proof.ID != "" {
		l, err := s.d.Store.GetLease(ctx, nil, p.Proof.ID)
		if err != nil || members[l.WorkspaceID].ID == "" {
			return ports.Operation{}, stale()
		}
		proofWS = l.WorkspaceID
	}
	for _, e := range op.Entries {
		if e.Status != "pending" {
			continue
		}
		actor := p
		if proofWS != e.WorkspaceID {
			actor.Proof = ports.LockProof{}
		}
		ws := members[e.WorkspaceID]
		err := s.recordEntry(ctx, actor, ws, a, nil)
		if err != nil {
			if err = s.recordEntry(ctx, actor, ws, a, mapErr(err, "restore")); err != nil {
				return ports.Operation{}, mapErr(err, "operation")
			}
		} else {
			s.eventsCommitted()
		}
	}
	return s.finishAttempt(ctx, p, project, a)
}

// An entry's snapshots, CAS, events and completed flag commit together. On
// failure the transaction rolls back before recording a sanitized error.
func (s *Service) recordEntry(ctx context.Context, p ports.Principal, ws ports.Workspace, a attempt, failure error) error {
	return s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
		op, err := s.d.Store.Operation(ctx, tx, ws.ProjectID, a.ID)
		if err != nil {
			return err
		}
		if op.Attempt != a.Number || op.Status != "pending" {
			return nil
		}
		for _, e := range op.Entries {
			if e.WorkspaceID != ws.ID || e.Status != "pending" {
				continue
			}
			if failure != nil {
				e.Status, e.Code, e.Message, e.Updated = "failed", CodeOf(failure), "workspace restore failed", s.nowUs()
				if e.Code == "" {
					e.Code = "internal_error"
				}
			} else if err = s.restoreMember(ctx, tx, p, ws, &e); err != nil {
				return err
			}
			return s.d.Store.SaveRestoreEntry(ctx, tx, a.ID, e)
		}
		return nil
	})
}
func (s *Service) restoreMember(ctx context.Context, tx ports.Tx, p ports.Principal, ws ports.Workspace, e *ports.RestoreEntry) error {
	b, err := s.d.Store.GetBranch(ctx, tx, e.BranchID)
	if err != nil {
		return err
	}
	if b.WorkspaceID != ws.ID {
		return notFound("branch")
	}
	if b.Generation != e.Generation || b.Status != ports.StatusActive {
		return generationConflict(b.Generation)
	}
	target, err := s.d.Store.GetSnapshot(ctx, tx, e.Target)
	if err != nil {
		return err
	}
	if target.WorkspaceID != ws.ID || target.ProjectID != ws.ProjectID {
		return notFound("snapshot")
	}
	var head ports.Snapshot
	head.RootTreeHash = tree.EmptyRoot
	var parents []string
	if b.HeadSnapshotID != "" {
		head, err = s.d.Store.GetSnapshot(ctx, tx, b.HeadSnapshotID)
		if err != nil {
			return err
		}
		if head.WorkspaceID != ws.ID {
			return notFound("snapshot")
		}
		parents = []string{head.ID}
	}
	guard, err := s.guardWrite(ctx, tx, p, ws)
	if err != nil {
		return err
	}
	if len(guard.active) > 0 && head.RootTreeHash != target.RootTreeHash {
		if err = guard.checkDiff(ctx, s.getter(ws), head.RootTreeHash, target.RootTreeHash); err != nil {
			return err
		}
	}
	at := max(s.nowUs(), head.CreatedAtUs+2, target.CreatedAtUs+2)
	pre := s.newSnapshot(p, ws, b, at, "pre_restore", "Before project restore", head.RootTreeHash, tree.Stats{Files: head.EntryCount, Bytes: head.TotalBytes}, parents)
	post := s.newSnapshot(p, ws, b, at+1, "restore", "Project restore", target.RootTreeHash, tree.Stats{Files: target.EntryCount, Bytes: target.TotalBytes}, parents)
	ok, err := s.d.Store.UpdateBranchHead(ctx, tx, b.ID, ws.ID, b.Generation, post.ID, at+1)
	if err != nil {
		return err
	}
	if !ok {
		return generationConflict(b.Generation)
	}
	if err = s.d.Store.InsertSnapshot(ctx, tx, pre); err != nil {
		return err
	}
	if err = s.d.Store.InsertSnapshot(ctx, tx, post); err != nil {
		return err
	}
	events, err := s.events(p, ws.ProjectID, at+1, snapshotSpec(pre, ports.EventSnapshotCreated, ""), snapshotSpec(post, ports.EventSnapshotRestored, target.ID), headEvent(b, post.ID, ReasonRestore))
	if err != nil {
		return err
	}
	if err = s.appendEvents(ctx, tx, events); err != nil {
		return err
	}
	e.Status, e.Before, e.Restored, e.Updated = "completed", pre.ID, post.ID, at+1
	return nil
}
func (s *Service) finishAttempt(ctx context.Context, p ports.Principal, project string, a attempt) (ports.Operation, error) {
	var op ports.Operation
	err := s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
		var err error
		op, err = s.d.Store.Operation(ctx, tx, project, a.ID)
		if err != nil {
			return err
		}
		if op.Attempt != a.Number || op.Status != "pending" {
			return nil
		}
		var c restoreCounts
		for _, e := range op.Entries {
			switch e.Status {
			case "completed":
				c.Completed++
			case "failed":
				c.Failed++
			default:
				return nil
			}
		}
		op.Status = "completed"
		if c.Completed == 0 {
			op.Status = "failed"
		} else if c.Failed > 0 {
			op.Status = "partial"
		}
		op.Updated = s.nowUs()
		if err = s.d.Store.UpdateOperation(ctx, tx, op); err != nil {
			return err
		}
		key := fmt.Sprintf("%s:%s:%d:%d:%d", op.ID, op.Status, c.Completed, c.Failed, c.Skipped)
		ev, err := s.events(p, project, op.Updated, eventSpec{kind: ports.EventProjectRestoreCompleted, key: key, version: 1, data: operationData{op.ID, op.CommitID, op.Status, c}})
		if err != nil {
			return err
		}
		ev[0].AggregateID = op.ID
		return s.appendEvents(ctx, tx, ev)
	})
	if err == nil {
		s.eventsCommitted()
	}
	return op, mapErr(err, "operation")
}
