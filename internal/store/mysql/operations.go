package mysql

import (
	"context"
	"database/sql"
	"errors"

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

// Read the attempt and its entries in one statement, even outside a
// transaction. A retry can change both between two independent SELECTs.
func (s *Store) Operation(ctx context.Context, tx ports.Tx, project, id string) (op ports.Operation, err error) {
	q, err := s.reader(tx)
	if err != nil {
		return op, err
	}
	rows, err := q.QueryContext(ctx, `SELECT o.operation_id,o.project_id,o.project_commit_id,o.status,o.attempt,o.requested_by_ref,
		COALESCE(o.requested_by_type,''),COALESCE(o.requested_by_principal_uid,''),o.created_at_us,o.updated_at_us,
		e.workspace_id,e.branch_id,e.expected_generation,e.target_snapshot_id,COALESCE(e.pre_restore_snapshot_id,''),
		COALESCE(e.restored_snapshot_id,''),e.status,COALESCE(e.error_code,''),COALESCE(e.error_message,''),e.updated_at_us
		FROM project_restore_operations o JOIN project_restore_entries e ON e.operation_id=o.operation_id
		WHERE o.operation_id=? AND o.project_id=? ORDER BY e.workspace_id`+lockSuffix(tx), id, project)
	if err != nil {
		return op, wrap(err)
	}
	defer rows.Close()
	for rows.Next() {
		var e ports.RestoreEntry
		if err = rows.Scan(&op.ID, &op.ProjectID, &op.CommitID, &op.Status, &op.Attempt, &op.Actor, &op.ActorType, &op.ActorUID, &op.Created, &op.Updated,
			&e.WorkspaceID, &e.BranchID, &e.Generation, &e.Target, &e.Before, &e.Restored, &e.Status, &e.Code, &e.Message, &e.Updated); err != nil {
			return op, wrap(err)
		}
		op.Entries = append(op.Entries, e)
	}
	if err = rows.Err(); err != nil {
		return op, wrap(err)
	}
	if len(op.Entries) == 0 {
		return op, ports.ErrNotFound
	}
	return op, nil
}

// Lock just the operation and one pending entry, independent of project size.
func (s *Store) LockPendingRestore(ctx context.Context, tx ports.Tx, project, id string, attempt int64, workspace string) (bool, error) {
	q, err := s.writer(tx)
	if err != nil {
		return false, err
	}
	var one int
	err = q.QueryRowContext(ctx, `SELECT 1 FROM project_restore_operations o
		JOIN project_restore_entries e ON e.operation_id=o.operation_id
		WHERE o.project_id=? AND o.operation_id=? AND o.attempt=? AND o.status='pending'
		AND e.workspace_id=? AND e.status='pending' FOR UPDATE`, project, id, attempt, workspace).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, wrap(err)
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
