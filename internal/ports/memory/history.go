package memory

import (
	"context"
	"slices"
	"sort"

	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

func (s *Store) ProjectWorkspaces(_ context.Context, id string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []string
	for _, ws := range s.cur.workspaces {
		if ws.ProjectID == id && ws.Status == "active" {
			out = append(out, ws.ID)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (s *Store) ProjectHead(_ context.Context, id string) (ports.ProjectHead, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cur.refs[id], nil
}

func (s *Store) ObservedSequence(context.Context) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return int64(len(s.cur.events)), nil
}

func (s *Store) SaveCommit(_ context.Context, tx ports.Tx, c ports.ProjectCommit, base ports.ProjectHead) (bool, error) {
	st, err := s.write(tx)
	if err != nil {
		return false, err
	}
	if current := st.refs[c.ProjectID]; current.ID != base.ID || current.Generation != base.Generation {
		return false, nil
	}
	if _, exists := st.history[c.ID]; exists {
		return false, ports.ErrAlreadyExists
	}
	c.Entries = slices.Clone(c.Entries)
	st.history[c.ID] = c
	st.refs[c.ProjectID] = ports.ProjectHead{ID: c.ID, Generation: base.Generation + 1, CreatedAtUs: c.Created}
	return true, nil
}

func (s *Store) ProjectCommit(_ context.Context, project, id string) (ports.ProjectCommit, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.cur.history[id]
	if !ok || c.ProjectID != project {
		return ports.ProjectCommit{}, ports.ErrNotFound
	}
	c.Entries = slices.Clone(c.Entries)
	return c, nil
}

func (s *Store) ProjectTimeline(_ context.Context, project string, before ports.TimelineCursor, limit int) ([]ports.ProjectCommit, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []ports.ProjectCommit
	for _, c := range s.cur.history {
		if c.ProjectID == project && (before.SnapshotID == "" || c.Created < before.CreatedAtUs || c.Created == before.CreatedAtUs && c.ID < before.SnapshotID) {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.Created > b.Created || a.Created == b.Created && a.ID > b.ID
	})
	var total int
	for i, c := range out {
		if i >= limit || i > 0 && total+len(c.Entries) > ports.ProjectPageEntries {
			return out[:i], true, nil
		}
		total += len(c.Entries)
		entries := make([]ports.ProjectEntry, len(c.Entries))
		for j, e := range c.Entries {
			entries[j] = ports.ProjectEntry{WorkspaceID: e.WorkspaceID, SnapshotID: e.SnapshotID}
		}
		out[i].Entries = entries
	}
	return out, false, nil
}

func (s *Store) SavePin(_ context.Context, tx ports.Tx, p ports.Pin) error {
	st, err := s.write(tx)
	if err != nil {
		return err
	}
	if _, exists := st.pins[p.ID]; exists {
		return ports.ErrAlreadyExists
	}
	st.pins[p.ID] = p
	return nil
}

func (s *Store) GetPin(_ context.Context, id string) (ports.Pin, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.cur.pins[id]
	if !ok {
		return p, ports.ErrNotFound
	}
	return p, nil
}

func (s *Store) Pins(_ context.Context, snapshot string, now int64) ([]ports.Pin, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []ports.Pin
	for _, p := range s.cur.pins {
		if p.SnapshotID == snapshot && p.Released == 0 && (p.Expires == 0 || p.Expires > now) {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *Store) ReleasePin(_ context.Context, tx ports.Tx, id string, now int64) error {
	st, err := s.write(tx)
	if err != nil {
		return err
	}
	if p, ok := st.pins[id]; ok && p.Released == 0 {
		p.Released = now
		st.pins[id] = p
	}
	return nil
}

func (s *Store) InsertOperation(_ context.Context, tx ports.Tx, op ports.Operation) error {
	st, err := s.write(tx)
	if err != nil {
		return err
	}
	if _, exists := st.ops[op.ID]; exists {
		return ports.ErrAlreadyExists
	}
	op.Entries = slices.Clone(op.Entries)
	st.ops[op.ID] = op
	return nil
}

func (s *Store) Operation(_ context.Context, tx ports.Tx, project, id string) (ports.Operation, error) {
	st, release, err := s.read(tx)
	if err != nil {
		return ports.Operation{}, err
	}
	defer release()
	op, ok := st.ops[id]
	if !ok || op.ProjectID != project {
		return ports.Operation{}, ports.ErrNotFound
	}
	op.Entries = slices.Clone(op.Entries)
	return op, nil
}

func (s *Store) LockPendingRestore(_ context.Context, tx ports.Tx, project, id string, attempt int64, workspace string) (bool, error) {
	st, err := s.write(tx)
	if err != nil {
		return false, err
	}
	op, ok := st.ops[id]
	if !ok || op.ProjectID != project || op.Attempt != attempt || op.Status != "pending" {
		return false, nil
	}
	for _, entry := range op.Entries {
		if entry.WorkspaceID == workspace {
			return entry.Status == "pending", nil
		}
	}
	return false, nil
}

func (s *Store) UpdateOperation(_ context.Context, tx ports.Tx, op ports.Operation) error {
	st, err := s.write(tx)
	if err != nil {
		return err
	}
	current, ok := st.ops[op.ID]
	if !ok {
		return ports.ErrNotFound
	}
	current.Status, current.Attempt, current.Updated = op.Status, op.Attempt, op.Updated
	st.ops[op.ID] = current
	return nil
}

func (s *Store) SaveRestoreEntry(_ context.Context, tx ports.Tx, id string, e ports.RestoreEntry) error {
	st, err := s.write(tx)
	if err != nil {
		return err
	}
	op := st.ops[id]
	op.Entries = slices.Clone(op.Entries)
	for i, entry := range op.Entries {
		if entry.WorkspaceID == e.WorkspaceID {
			e.Target, e.BranchID = entry.Target, entry.BranchID
			op.Entries[i] = e
			st.ops[id] = op
			return nil
		}
	}
	return ports.ErrNotFound
}
