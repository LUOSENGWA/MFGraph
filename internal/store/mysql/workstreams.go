package mysql

import (
	"context"

	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

func (s *Store) InsertWorkstream(ctx context.Context, tx ports.Tx, w ports.Workstream) error {
	q, err := s.writer(tx)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, "INSERT INTO workstreams(workstream_id,workspace_id,project_id,scope_node_id,display_name,owner_ref,owner_principal_uid,created_by_ref,created_by_principal_uid,status,created_at_us,updated_at_us) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)", w.ID, w.WorkspaceID, w.ProjectID, nullString(w.ScopeNodeID), w.Name, []byte(w.Owner), nullString(w.OwnerUID), []byte(w.Owner), nullString(w.OwnerUID), w.Status, w.Created, w.Updated)
	return wrap(err)
}

const workstreamCols = "workstream_id,workspace_id,project_id,COALESCE(scope_node_id,''),display_name,owner_ref,COALESCE(owner_principal_uid,''),status,created_at_us,updated_at_us"

func scanWorkstream(row scanner) (w ports.Workstream, err error) {
	err = row.Scan(&w.ID, &w.WorkspaceID, &w.ProjectID, &w.ScopeNodeID, &w.Name, &w.Owner, &w.OwnerUID, &w.Status, &w.Created, &w.Updated)
	return w, wrap(err)
}

func (s *Store) GetWorkstream(ctx context.Context, tx ports.Tx, id string) (ports.Workstream, error) {
	q, err := s.reader(tx)
	if err != nil {
		return ports.Workstream{}, err
	}
	return scanWorkstream(q.QueryRowContext(ctx, "SELECT "+workstreamCols+" FROM workstreams WHERE workstream_id=?"+lockSuffix(tx), id))
}

func (s *Store) Workstreams(ctx context.Context, tx ports.Tx, ws, after string, limit int) ([]ports.Workstream, error) {
	q, err := s.reader(tx)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, "SELECT "+workstreamCols+" FROM workstreams WHERE workspace_id=? AND workstream_id>? ORDER BY workstream_id LIMIT ?", ws, after, limit)
	if err != nil {
		return nil, wrap(err)
	}
	defer rows.Close()
	var out []ports.Workstream
	for rows.Next() {
		w, err := scanWorkstream(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, wrap(rows.Err())
}

func (s *Store) ArchiveWorkstream(ctx context.Context, tx ports.Tx, id string, now int64) error {
	q, err := s.writer(tx)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, "UPDATE workstreams SET status='archived',updated_at_us=?,version=version+1 WHERE workstream_id=? AND status='active'", now, id)
	return wrap(err)
}

func (s *Store) ArchiveBranch(ctx context.Context, tx ports.Tx, id string, now int64) error {
	q, err := s.writer(tx)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, "UPDATE branches SET status='archived',updated_at_us=?,generation=generation+1 WHERE branch_id=? AND status='active'", now, id)
	return wrap(err)
}
