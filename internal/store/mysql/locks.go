package mysql

import (
	"context"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

const dbNow = "CAST(UNIX_TIMESTAMP(NOW(6))*1000000 AS SIGNED)"

func (s *Store) Fence(ctx context.Context, tx ports.Tx, ws string, _ int64) (ports.Fence, error) {
	var f ports.Fence
	q, err := s.writer(tx)
	if err != nil {
		return f, err
	}
	_, err = q.ExecContext(ctx, "INSERT INTO workspace_fencing(workspace_id,fencing_token,updated_at_us) VALUES (?,0,"+dbNow+") ON DUPLICATE KEY UPDATE workspace_id=workspace_id", ws)
	if err != nil {
		return f, wrap(err)
	}
	err = q.QueryRowContext(ctx, "SELECT fencing_token,"+dbNow+" FROM workspace_fencing WHERE workspace_id=? FOR UPDATE", ws).Scan(&f.Token, &f.Now)
	return f, wrap(err)
}

func (s *Store) BumpFence(ctx context.Context, tx ports.Tx, ws string, f ports.Fence) error {
	q, err := s.writer(tx)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, "UPDATE workspace_fencing SET fencing_token=fencing_token+1,updated_at_us=? WHERE workspace_id=?", f.Now, ws)
	return wrap(err)
}

const leaseCols = "lock_id,workspace_id,path_prefix,mode,owner_ref,COALESCE(owner_type,''),COALESCE(owner_principal_uid,''),COALESCE(holder_instance_id,''),fencing_token,ttl_seconds,status,acquired_at_us,heartbeat_at_us,expires_at_us,COALESCE(released_at_us,0),COALESCE(reason,'')"

func scanLease(row scanner) (l ports.Lease, err error) {
	err = row.Scan(&l.ID, &l.WorkspaceID, &l.Prefix, &l.Mode, &l.Owner, &l.OwnerType, &l.OwnerUID, &l.Instance, &l.Token, &l.TTL, &l.Status, &l.Acquired, &l.Heartbeat, &l.Expires, &l.Released, &l.Reason)
	return l, wrap(err)
}

func (s *Store) GetLease(ctx context.Context, tx ports.Tx, id string) (ports.Lease, error) {
	q, err := s.reader(tx)
	if err != nil {
		return ports.Lease{}, err
	}
	return scanLease(q.QueryRowContext(ctx, "SELECT "+leaseCols+" FROM workspace_locks WHERE lock_id=?"+lockSuffix(tx), id))
}

func (s *Store) ActiveLeases(ctx context.Context, tx ports.Tx, ws string) ([]ports.Lease, error) {
	q, err := s.reader(tx)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, "SELECT "+leaseCols+" FROM workspace_locks WHERE workspace_id=? AND status='active' ORDER BY lock_id"+lockSuffix(tx), ws)
	if err != nil {
		return nil, wrap(err)
	}
	defer rows.Close()
	var out []ports.Lease
	for rows.Next() {
		l, err := scanLease(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, wrap(rows.Err())
}

func (s *Store) SaveLease(ctx context.Context, tx ports.Tx, l ports.Lease, insert bool) error {
	q, err := s.writer(tx)
	if err != nil {
		return err
	}
	key := contenthash.SumBytes([]byte(l.Prefix)).Hex()
	if insert {
		_, err = q.ExecContext(ctx, "INSERT INTO workspace_locks(lock_id,workspace_id,path_prefix,mode,owner_ref,owner_type,owner_principal_uid,holder_instance_id,fencing_token,active_key,ttl_seconds,status,acquired_at_us,heartbeat_at_us,expires_at_us,reason) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)", l.ID, l.WorkspaceID, []byte(l.Prefix), l.Mode, []byte(l.Owner), nullString(l.OwnerType), nullString(l.OwnerUID), nullBytes(l.Instance), l.Token, key, l.TTL, l.Status, l.Acquired, l.Heartbeat, l.Expires, nullString(l.Reason))
		if err == nil && l.Mode == "exclusive" {
			_, err = q.ExecContext(ctx, "INSERT INTO lock_exclusive_active(workspace_id,active_key,lock_id) VALUES(?,?,?)", l.WorkspaceID, key, l.ID)
		}
	} else {
		if l.Status != "active" {
			key = ""
		}
		_, err = q.ExecContext(ctx, "UPDATE workspace_locks SET active_key=?,status=?,ttl_seconds=?,heartbeat_at_us=?,expires_at_us=?,released_at_us=NULLIF(?,0),reason=? WHERE lock_id=? AND workspace_id=?", nullString(key), l.Status, l.TTL, l.Heartbeat, l.Expires, l.Released, nullString(l.Reason), l.ID, l.WorkspaceID)
		if err == nil && key == "" && l.Mode == "exclusive" {
			_, err = q.ExecContext(ctx, "DELETE FROM lock_exclusive_active WHERE workspace_id=? AND lock_id=?", l.WorkspaceID, l.ID)
		}
	}
	return wrap(err)
}

func (s *Store) ExpiredWorkspaces(ctx context.Context, _ int64, limit int) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT DISTINCT workspace_id FROM workspace_locks WHERE status='active' AND expires_at_us<="+dbNow+" ORDER BY workspace_id LIMIT ?", limit)
	if err != nil {
		return nil, wrap(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, wrap(err)
		}
		out = append(out, id)
	}
	return out, wrap(rows.Err())
}
