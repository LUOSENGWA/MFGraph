package core

import (
	"context"
	"errors"
	"sort"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/tree"
)

type ProjectRequest struct {
	Message, Parent string
	Expected        *int64
	Auto            bool
	Entries         []ports.ProjectEntry
}

type HistoryResult struct {
	Commit     ports.ProjectCommit
	Generation int64
}

func (s *Service) projectAccess(ctx context.Context, p ports.Principal, id string, action ports.Action) error {
	if err := checkID("project_id", id); err != nil {
		return err
	}
	proj := ports.Project{ID: id, TenantID: s.cfg.TenantID}
	if !s.cfg.HostOwnsProjects {
		v, err := s.d.Store.GetProject(ctx, nil, id)
		if err != nil {
			return mapErr(err, "project")
		}
		proj = v
	}
	return s.checkProject(ctx, p, action, proj)
}

func (s *Service) member(ctx context.Context, p ports.Principal, project, ws string, action ports.Action) (ports.Workspace, error) {
	v, _, err := s.authorizeWorkspace(ctx, p, ws, action)
	if err != nil {
		return v, err
	}
	if v.ProjectID != project {
		return v, notFound("workspace")
	}
	return v, nil
}

func (s *Service) resolveEntries(ctx context.Context, p ports.Principal, project string, r ProjectRequest) ([]ports.ProjectEntry, error) {
	list := append([]ports.ProjectEntry(nil), r.Entries...)
	if r.Entries == nil && r.Auto {
		ids, err := s.d.Store.ProjectWorkspaces(ctx, project)
		if err != nil {
			return nil, mapErr(err, "workspaces")
		}
		for _, ws := range ids {
			list = append(list, ports.ProjectEntry{WorkspaceID: ws})
		}
	}
	if len(list) == 0 {
		return nil, invalid("at least one project entry is required")
	}
	sort.Slice(list, func(i, j int) bool { return list[i].WorkspaceID < list[j].WorkspaceID })
	for i := range list {
		e := &list[i]
		if i > 0 && list[i-1].WorkspaceID == e.WorkspaceID {
			return nil, invalid("duplicate workspace")
		}
		if e.NodeID != "" && !isULID(e.NodeID) {
			return nil, invalid("invalid project_node_id")
		}
		if _, err := s.member(ctx, p, project, e.WorkspaceID, ports.ActionWorkspaceRead); err != nil {
			return nil, err
		}
		var b ports.Branch
		var err error
		if e.BranchID != "" {
			b, err = s.branchOf(ctx, e.WorkspaceID, e.BranchID)
		} else if e.RefName != "" || r.Auto {
			if e.RefName == "" {
				e.RefName = ports.MainRefName
			}
			b, err = s.d.Store.GetBranchByRef(ctx, nil, e.WorkspaceID, e.RefName)
		}
		if err != nil {
			return nil, mapErr(err, "branch")
		}
		if b.ID != "" && (b.WorkspaceID != e.WorkspaceID || e.RefName != "" && b.RefName != e.RefName || r.Auto && b.Status != ports.StatusActive) {
			return nil, notFound("branch")
		}
		if r.Auto {
			if e.SnapshotID != "" && e.SnapshotID != b.HeadSnapshotID {
				return nil, invalid("explicit snapshot differs from observed head")
			}
			e.SnapshotID = b.HeadSnapshotID
			if e.SnapshotID == "" {
				return nil, newError("snapshot_missing", "branch has no head", nil)
			}
		}
		if !isULID(e.SnapshotID) {
			return nil, invalid("a snapshot_id is required for every entry")
		}
		snap, err := s.projectSnapshot(ctx, nil, project, e.WorkspaceID, e.SnapshotID)
		if err != nil {
			return nil, err
		}
		if b.ID == "" {
			e.BranchID, e.RefName = snap.BranchID, snap.RefName
		} else {
			e.BranchID, e.RefName = b.ID, b.RefName
		}
		e.Observed = s.nowUs()
	}
	return list, nil
}

func refConflict() error { return newError("project_ref_conflict", "the project head changed", nil) }

func (s *Service) CreateProjectCommit(ctx context.Context, p ports.Principal, project string, r ProjectRequest, key string) (HistoryResult, error) {
	var zero HistoryResult
	if err := s.projectAccess(ctx, p, project, ports.ActionProjectWrite); err != nil {
		return zero, err
	}
	if err := s.projectAccess(ctx, p, project, ports.ActionProjectRead); err != nil {
		return zero, err
	}
	if r.Parent != "" {
		if err := checkID("parent_commit_id", r.Parent); err != nil {
			return zero, err
		}
	}
	if err := checkLength("message", r.Message, maxMessage); err != nil {
		return zero, err
	}
	if r.Expected != nil && *r.Expected < 0 {
		return zero, invalid("invalid expected_generation")
	}
	return idempotent(ctx, s, p, "POST /projects/{project_id}/commits", key, struct {
		ID string
		R  ProjectRequest
	}{project, r}, func(ctx context.Context, done completer) (HistoryResult, error) {
		base, err := s.d.Store.ProjectHead(ctx, project)
		if err != nil {
			return zero, mapErr(err, "project head")
		}
		if r.Expected != nil && *r.Expected != base.Generation || r.Parent != "" && base.ID != r.Parent {
			return zero, refConflict()
		}
		entries, err := s.resolveEntries(ctx, p, project, r)
		if err != nil {
			return zero, err
		}
		at := s.nowUs()
		c := ports.ProjectCommit{ID: s.d.IDs.NewID(), ProjectID: project, Parent: base.ID, Author: p.Ref, AuthorUID: p.PrincipalUID, AuthorType: p.ActorType, Message: r.Message, Consistency: "explicit", Created: at, Entries: entries}
		if r.Auto {
			c.Consistency = "observed"
			c.Sequence, err = s.d.Store.ObservedSequence(ctx)
			if err != nil {
				return zero, mapErr(err, "event sequence")
			}
		}
		ids := make([]string, len(entries))
		for i, e := range entries {
			ids[i] = e.WorkspaceID
			c.Created = max(c.Created, e.Observed)
		}
		var parent *string
		if c.Parent != "" {
			parent = &c.Parent
			c.Created = max(c.Created, base.CreatedAtUs+1)
		}
		ev, err := s.events(p, project, c.Created, eventSpec{kind: ports.EventProjectCommitCreated, key: c.ID, version: int64(len(entries)), data: projectCreatedData{c.ID, parent, len(ids), ids}})
		if errors.Is(err, errEventTooLarge) {
			return zero, invalid("project event cannot contain this many workspaces")
		}
		if err != nil {
			return zero, err
		}
		out := HistoryResult{c, base.Generation + 1}
		err = s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
			ok, err := s.d.Store.SaveCommit(ctx, tx, c, base)
			if err != nil {
				return err
			}
			if !ok {
				return refConflict()
			}
			if err = s.appendEvents(ctx, tx, ev); err != nil {
				return err
			}
			return completeIf(ctx, done, tx, out)
		})
		if err == nil {
			s.eventsCommitted()
		}
		return out, mapErr(err, "project commit")
	})
}

func (s *Service) GetProjectCommit(ctx context.Context, p ports.Principal, project, id string) (ports.ProjectCommit, error) {
	var zero ports.ProjectCommit
	if err := s.projectAccess(ctx, p, project, ports.ActionProjectRead); err != nil {
		return zero, err
	}
	if err := checkID("project_commit_id", id); err != nil {
		return zero, err
	}
	c, err := s.d.Store.ProjectCommit(ctx, project, id)
	if err != nil {
		return zero, mapErr(err, "project commit")
	}
	for _, e := range c.Entries {
		if _, err = s.member(ctx, p, project, e.WorkspaceID, ports.ActionWorkspaceRead); err != nil {
			return zero, err
		}
	}
	return c, nil
}

func (s *Service) ProjectTimeline(ctx context.Context, p ports.Principal, project string, pg Page) ([]ports.ProjectCommit, ports.ProjectHead, string, error) {
	var head ports.ProjectHead
	if err := s.projectAccess(ctx, p, project, ports.ActionProjectRead); err != nil {
		return nil, head, "", err
	}
	limit, err := pg.limit()
	if err != nil {
		return nil, head, "", err
	}
	scope := cursorScope('p', project, "main")
	var before ports.TimelineCursor
	if pg.Cursor != "" {
		cur, err := scope.parseTimelineCursor(pg.Cursor)
		if err != nil {
			return nil, head, "", err
		}
		before = *cur
	}
	head, err = s.d.Store.ProjectHead(ctx, project)
	if err != nil {
		return nil, head, "", mapErr(err, "ref")
	}
	// New commits strictly advance the timestamp of main. Bound the
	// exclusive cursor to the observed ref so a concurrent commit cannot
	// appear above the head returned with this page.
	if head.ID == "" {
		return nil, head, "", nil
	}
	if before.SnapshotID == "" || before.CreatedAtUs > head.CreatedAtUs {
		before = ports.TimelineCursor{SnapshotID: head.ID, CreatedAtUs: head.CreatedAtUs + 1}
	}
	items, more, err := s.d.Store.ProjectTimeline(ctx, project, before, limit)
	if err != nil {
		return nil, head, "", mapErr(err, "timeline")
	}
	next := ""
	if more && len(items) > 0 {
		last := items[len(items)-1]
		next = scope.timelineCursor(ports.TimelineCursor{CreatedAtUs: last.Created, SnapshotID: last.ID})
	}
	seen := map[string]bool{}
	for _, c := range items {
		for _, e := range c.Entries {
			if !seen[e.WorkspaceID] {
				if _, err = s.member(ctx, p, project, e.WorkspaceID, ports.ActionWorkspaceRead); err != nil {
					return nil, head, "", err
				}
				seen[e.WorkspaceID] = true
			}
		}
	}
	return items, head, next, nil
}

type WorkspaceDiff struct {
	WorkspaceID, From, To, Change string
	Files                         []tree.DiffEntry
	Truncated                     bool
}

type ProjectChanges struct {
	Items                   []WorkspaceDiff
	Added, Removed, Changed int
	Truncated               bool
}

func (s *Service) projectSnapshot(ctx context.Context, tx ports.Tx, project, ws, id string) (ports.Snapshot, error) {
	v, err := s.d.Store.GetSnapshot(ctx, tx, id)
	if errors.Is(err, ports.ErrNotFound) {
		return ports.Snapshot{}, newError("snapshot_missing", "snapshot unavailable", nil)
	}
	if err != nil {
		return ports.Snapshot{}, mapErr(err, "snapshot")
	}
	if v.ProjectID != project || v.WorkspaceID != ws {
		return ports.Snapshot{}, notFound("snapshot")
	}
	return v, nil
}

func (s *Service) projectRoot(ctx context.Context, ws ports.Workspace, id string) (contenthash.Hash, error) {
	if id == "" {
		return tree.EmptyRoot, nil
	}
	v, err := s.projectSnapshot(ctx, nil, ws.ProjectID, ws.ID, id)
	return v.RootTreeHash, err
}

func (s *Service) ProjectDiff(ctx context.Context, p ports.Principal, project, from, to string, limit int) (ProjectChanges, error) {
	var out ProjectChanges
	limit, err := (Page{Limit: limit}).limit()
	if err != nil {
		return out, err
	}
	a, err := s.GetProjectCommit(ctx, p, project, from)
	if err != nil {
		return out, err
	}
	b, err := s.GetProjectCommit(ctx, p, project, to)
	if err != nil {
		return out, err
	}
	all := map[string]WorkspaceDiff{}
	for _, e := range a.Entries {
		all[e.WorkspaceID] = WorkspaceDiff{WorkspaceID: e.WorkspaceID, From: e.SnapshotID}
	}
	for _, e := range b.Entries {
		v := all[e.WorkspaceID]
		v.WorkspaceID, v.To = e.WorkspaceID, e.SnapshotID
		all[e.WorkspaceID] = v
	}
	for _, v := range all {
		out.Items = append(out.Items, v)
	}
	sort.Slice(out.Items, func(i, j int) bool { return out.Items[i].WorkspaceID < out.Items[j].WorkspaceID })
	for i := range out.Items {
		v := &out.Items[i]
		switch {
		case v.From == "":
			v.Change = "added"
			out.Added++
		case v.To == "":
			v.Change = "removed"
			out.Removed++
		case v.From == v.To:
			v.Change = "unchanged"
			if _, err := s.projectSnapshot(ctx, nil, project, v.WorkspaceID, v.From); err != nil {
				return ProjectChanges{}, err
			}
			continue
		default:
			v.Change = "changed"
			out.Changed++
		}
		ws, _, err := s.access(ctx, p, v.WorkspaceID, ports.ActionWorkspaceRead)
		if err != nil {
			return ProjectChanges{}, err
		}
		left, err := s.projectRoot(ctx, ws, v.From)
		if err != nil {
			return ProjectChanges{}, err
		}
		right, err := s.projectRoot(ctx, ws, v.To)
		if err != nil {
			return ProjectChanges{}, err
		}
		if left == right {
			continue
		}
		if limit == 0 {
			v.Truncated = true
		} else {
			v.Files, v.Truncated, err = tree.Diff(ctx, s.getter(ws), left, right, nil, limit)
			if err != nil {
				return ProjectChanges{}, projectTreeError(err)
			}
			limit -= len(v.Files)
		}
		out.Truncated = out.Truncated || v.Truncated
	}
	return out, nil
}
