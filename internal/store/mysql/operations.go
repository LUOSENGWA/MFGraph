package mysql

import (
	"context"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

func (s *Store) InsertOperation(ctx context.Context, tx ports.Tx, op ports.Operation) error {
	q, err := s.writer(tx)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, "INSERT INTO project_restore_operations(operation_id,project_id,project_commit_id,status,attempt,requested_by_ref,requested_by_type,requested_by_principal_uid,created_at_us,updated_at_us) VALUES(?,?,?,?,?,?,?,?,?,?)", op.ID, op.ProjectID, op.CommitID, op.Status, op.Attempt, []byte(op.Actor), nullString(op.ActorType), nullString(op.ActorUID), op.Created, op.Updated)
	if err != nil {
		return wrap(err)
	}
	for _, e := range op.Entries {
		_, err = q.ExecContext(ctx, "INSERT INTO project_restore_entries(operation_id,workspace_id,branch_id,expected_generation,target_snapshot_id,status,updated_at_us) VALUES(?,?,?,?,?,?,?)", op.ID, e.WorkspaceID, e.BranchID, e.Generation, e.Target, e.Status, e.Updated)
		if err != nil {
			return wrap(err)
		}
	}
	return nil
}
func (s *Store) Operation(ctx context.Context, tx ports.Tx, project, id string) (op ports.Operation, err error) {
	q, err := s.reader(tx)
	if err != nil {
		return op, err
	}
	err = q.QueryRowContext(ctx, "SELECT operation_id,project_id,project_commit_id,status,attempt,requested_by_ref,COALESCE(requested_by_type,''),COALESCE(requested_by_principal_uid,''),created_at_us,updated_at_us FROM project_restore_operations WHERE operation_id=? AND project_id=?"+lockSuffix(tx), id, project).Scan(&op.ID, &op.ProjectID, &op.CommitID, &op.Status, &op.Attempt, &op.Actor, &op.ActorType, &op.ActorUID, &op.Created, &op.Updated)
	if err != nil {
		return op, wrap(err)
	}
	rows, err := q.QueryContext(ctx, "SELECT workspace_id,branch_id,expected_generation,target_snapshot_id,COALESCE(pre_restore_snapshot_id,''),COALESCE(restored_snapshot_id,''),status,COALESCE(error_code,''),COALESCE(error_message,''),updated_at_us FROM project_restore_entries WHERE operation_id=? ORDER BY workspace_id"+lockSuffix(tx), id)
	if err != nil {
		return op, wrap(err)
	}
	defer rows.Close()
	for rows.Next() {
		var e ports.RestoreEntry
		if err = rows.Scan(&e.WorkspaceID, &e.BranchID, &e.Generation, &e.Target, &e.Before, &e.Restored, &e.Status, &e.Code, &e.Message, &e.Updated); err != nil {
			return op, wrap(err)
		}
		op.Entries = append(op.Entries, e)
	}
	return op, wrap(rows.Err())
}
func (s *Store) UpdateOperation(ctx context.Context, tx ports.Tx, op ports.Operation) error {
	q, err := s.writer(tx)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, "UPDATE project_restore_operations SET status=?,attempt=?,updated_at_us=? WHERE operation_id=?", op.Status, op.Attempt, op.Updated, op.ID)
	return wrap(err)
}
func (s *Store) SaveRestoreEntry(ctx context.Context, tx ports.Tx, id string, e ports.RestoreEntry) error {
	q, err := s.writer(tx)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, "UPDATE project_restore_entries SET expected_generation=?,pre_restore_snapshot_id=?,restored_snapshot_id=?,status=?,error_code=?,error_message=?,updated_at_us=? WHERE operation_id=? AND workspace_id=?", e.Generation, nullString(e.Before), nullString(e.Restored), e.Status, nullString(e.Code), nullString(e.Message), e.Updated, id, e.WorkspaceID)
	return wrap(err)
}
