package mysql

import (
	"context"
	"database/sql"
	"errors"

	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

func (s *Store) ProjectWorkspaces(ctx context.Context, project string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT workspace_id FROM workspaces WHERE project_id=? AND status='active' ORDER BY workspace_id", project)
	if err != nil {
		return nil, wrap(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, wrap(err)
		}
		ids = append(ids, id)
	}
	return ids, wrap(rows.Err())
}

func (s *Store) ProjectHead(ctx context.Context, project string) (h ports.ProjectHead, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT project_commit_id,generation,updated_at_us FROM project_refs WHERE project_id=? AND ref_name='main'", project).Scan(&h.ID, &h.Generation, &h.CreatedAtUs)
	if errors.Is(err, sql.ErrNoRows) {
		return h, nil
	}
	return h, wrap(err)
}

func (s *Store) ObservedSequence(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(last_allocated),0) FROM outbox_sequence").Scan(&n)
	return n, wrap(err)
}

func (s *Store) SaveCommit(ctx context.Context, tx ports.Tx, c ports.ProjectCommit, base ports.ProjectHead) (bool, error) {
	q, err := s.writer(tx)
	if err != nil {
		return false, err
	}
	if base.Generation == 0 {
		_, err = q.ExecContext(ctx, "INSERT INTO project_refs(project_id,ref_name,project_commit_id,generation,updated_at_us) VALUES(?,'main',?,1,?)", c.ProjectID, c.ID, c.Created)
		if errors.Is(wrap(err), ports.ErrAlreadyExists) {
			return false, nil
		}
	} else {
		var res sql.Result
		res, err = q.ExecContext(ctx, "UPDATE project_refs SET project_commit_id=?,generation=generation+1,updated_at_us=? WHERE project_id=? AND ref_name='main' AND project_commit_id=? AND generation=?", c.ID, c.Created, c.ProjectID, base.ID, base.Generation)
		if err == nil {
			n, e := res.RowsAffected()
			if e != nil || n != 1 {
				return false, wrap(e)
			}
		}
	}
	if err != nil {
		return false, wrap(err)
	}
	_, err = q.ExecContext(ctx, "INSERT INTO project_commits(project_commit_id,project_id,parent_commit_id,author_ref,author_type,author_principal_uid,message,observed_event_seq,consistency,created_at_us) VALUES(?,?,?,?,?,?,?,?,?,?)", c.ID, c.ProjectID, nullString(c.Parent), []byte(c.Author), nullString(c.AuthorType), nullString(c.AuthorUID), c.Message, c.Sequence, c.Consistency, c.Created)
	if err != nil {
		return false, wrap(err)
	}
	for _, e := range c.Entries {
		_, err = q.ExecContext(ctx, "INSERT INTO project_commit_entries(project_commit_id,workspace_id,snapshot_id,branch_id,ref_name,project_node_id,observed_at_us) VALUES(?,?,?,?,?,?,?)", c.ID, e.WorkspaceID, e.SnapshotID, nullString(e.BranchID), []byte(e.RefName), nullString(e.NodeID), e.Observed)
		if err != nil {
			return false, wrap(err)
		}
	}
	return true, nil
}

const commitCols = "project_commit_id,project_id,COALESCE(parent_commit_id,''),author_ref,COALESCE(author_type,''),COALESCE(author_principal_uid,''),message,observed_event_seq,consistency,created_at_us"

func scanProjectCommit(row scanner, count *int) (c ports.ProjectCommit, err error) {
	dest := []any{&c.ID, &c.ProjectID, &c.Parent, &c.Author, &c.AuthorType, &c.AuthorUID, &c.Message, &c.Sequence, &c.Consistency, &c.Created}
	if count != nil {
		dest = append(dest, count)
	}
	err = row.Scan(dest...)
	return c, wrap(err)
}

func (s *Store) entries(ctx context.Context, commits []ports.ProjectCommit, summary bool) error {
	if len(commits) == 0 {
		return nil
	}
	ids := make([]any, len(commits))
	index := map[string]int{}
	for i, c := range commits {
		ids[i] = c.ID
		index[c.ID] = i
	}
	cols := "project_commit_id,workspace_id,snapshot_id"
	if !summary {
		cols += ",COALESCE(branch_id,''),ref_name,COALESCE(project_node_id,''),observed_at_us"
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+cols+" FROM project_commit_entries WHERE project_commit_id IN ("+placeholders(len(ids))+") ORDER BY project_commit_id,workspace_id", ids...)
	if err != nil {
		return wrap(err)
	}
	defer rows.Close()
	for rows.Next() {
		var e ports.ProjectEntry
		var id string
		dest := []any{&id, &e.WorkspaceID, &e.SnapshotID}
		if !summary {
			dest = append(dest, &e.BranchID, &e.RefName, &e.NodeID, &e.Observed)
		}
		if err := rows.Scan(dest...); err != nil {
			return wrap(err)
		}
		i := index[id]
		commits[i].Entries = append(commits[i].Entries, e)
	}
	return wrap(rows.Err())
}

func (s *Store) ProjectCommit(ctx context.Context, project, id string) (ports.ProjectCommit, error) {
	c, err := scanProjectCommit(s.db.QueryRowContext(ctx, "SELECT "+commitCols+" FROM project_commits WHERE project_id=? AND project_commit_id=?", project, id), nil)
	if err != nil {
		return c, err
	}
	list := []ports.ProjectCommit{c}
	err = s.entries(ctx, list, false)
	return list[0], err
}

func (s *Store) ProjectTimeline(ctx context.Context, project string, before ports.TimelineCursor, limit int) ([]ports.ProjectCommit, bool, error) {
	query := "SELECT " + commitCols + `, (SELECT COUNT(*) FROM project_commit_entries e
		WHERE e.project_commit_id=c.project_commit_id) FROM project_commits c WHERE project_id=?`
	args := []any{project}
	if before.SnapshotID != "" {
		query += " AND (created_at_us<? OR (created_at_us=? AND project_commit_id<?))"
		args = append(args, before.CreatedAtUs, before.CreatedAtUs, before.SnapshotID)
	}
	query += " ORDER BY created_at_us DESC,project_commit_id DESC LIMIT ?"
	rows, err := s.db.QueryContext(ctx, query, append(args, limit+1)...)
	if err != nil {
		return nil, false, wrap(err)
	}
	defer rows.Close()
	var out []ports.ProjectCommit
	more := false
	var total int
	for rows.Next() {
		var count int
		c, err := scanProjectCommit(rows, &count)
		if err != nil {
			return nil, false, err
		}
		if len(out) == limit || len(out) > 0 && total+count > ports.ProjectPageEntries {
			more = true
			break
		}
		total += count
		out = append(out, c)
	}
	if err = rows.Err(); err != nil {
		return nil, false, wrap(err)
	}
	if err = rows.Close(); err != nil {
		return nil, false, wrap(err)
	}
	return out, more, s.entries(ctx, out, true)
}

const pinCols = "pin_id,workspace_id,snapshot_id,owner_ref,COALESCE(owner_type,''),COALESCE(owner_principal_uid,''),reason,created_at_us,COALESCE(expires_at_us,0),COALESCE(released_at_us,0)"

func scanPin(row scanner) (p ports.Pin, err error) {
	err = row.Scan(&p.ID, &p.WorkspaceID, &p.SnapshotID, &p.Owner, &p.OwnerType, &p.OwnerUID, &p.Reason, &p.Created, &p.Expires, &p.Released)
	return p, wrap(err)
}

func (s *Store) SavePin(ctx context.Context, tx ports.Tx, p ports.Pin) error {
	q, err := s.writer(tx)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, "INSERT INTO snapshot_pins(pin_id,workspace_id,snapshot_id,owner_ref,owner_type,owner_principal_uid,reason,created_at_us,expires_at_us) VALUES(?,?,?,?,?,?,?,?,NULLIF(?,0))", p.ID, p.WorkspaceID, p.SnapshotID, []byte(p.Owner), nullString(p.OwnerType), nullString(p.OwnerUID), p.Reason, p.Created, p.Expires)
	return wrap(err)
}

func (s *Store) GetPin(ctx context.Context, id string) (ports.Pin, error) {
	return scanPin(s.db.QueryRowContext(ctx, "SELECT "+pinCols+" FROM snapshot_pins WHERE pin_id=?", id))
}

func (s *Store) Pins(ctx context.Context, snapshot string, now int64) ([]ports.Pin, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+pinCols+" FROM snapshot_pins WHERE snapshot_id=? AND status='active' AND (expires_at_us IS NULL OR expires_at_us>?) ORDER BY pin_id", snapshot, now)
	if err != nil {
		return nil, wrap(err)
	}
	defer rows.Close()
	var out []ports.Pin
	for rows.Next() {
		p, err := scanPin(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, wrap(rows.Err())
}

func (s *Store) ReleasePin(ctx context.Context, tx ports.Tx, id string, at int64) error {
	q, err := s.writer(tx)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, "UPDATE snapshot_pins SET status='released',released_at_us=? WHERE pin_id=? AND status='active'", at, id)
	return wrap(err)
}
