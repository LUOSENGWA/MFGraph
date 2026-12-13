package mysql

import (
	"context"
	"strings"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

func (s *Store) SetExtents(ctx context.Context, tx ports.Tx, ws string, h contenthash.Hash, layout string, es []ports.Extent, at int64) (bool, error) {
	q, err := s.writer(tx)
	if err != nil {
		return false, err
	}
	var size int64
	var status string
	err = q.QueryRowContext(ctx, "SELECT size_bytes,status FROM blobs WHERE workspace_id=? AND blob_hash=? FOR UPDATE", ws, h.Hex()).Scan(&size, &status)
	if err != nil {
		return false, wrap(err)
	}
	if status != ports.BlobStaged {
		return false, nil
	}
	if err := ports.ValidateExtents(layout, size, es); err != nil {
		return false, err
	}
	if _, err = q.ExecContext(ctx, "UPDATE blobs SET storage_key='',chunking=? WHERE workspace_id=? AND blob_hash=?", layout, ws, h.Hex()); err != nil {
		return false, wrap(err)
	}
	if _, err = q.ExecContext(ctx, "DELETE FROM blob_extents WHERE workspace_id=? AND blob_hash=?", ws, h.Hex()); err != nil {
		return false, wrap(err)
	}
	for start := 0; start < len(es); start += batch {
		group := es[start:min(start+batch, len(es))]
		args := make([]any, 0, len(group)*9)
		for i, e := range group {
			var hash any
			if !e.ChunkHash.IsZero() {
				hash = e.ChunkHash.Hex()
			}
			args = append(args, ws, h.Hex(), start+i, []byte(e.Key), e.Offset, e.Length, hash, nullBytes(e.Version), at)
		}
		_, err = q.ExecContext(ctx, `INSERT INTO blob_extents
    (workspace_id,blob_hash,extent_index,storage_key,offset_bytes,length_bytes,chunk_hash,object_version,created_at_us)
    VALUES `+strings.TrimSuffix(strings.Repeat("(?,?,?,?,?,?,?,?,?),", len(group)), ","), args...)
		if err != nil {
			return false, wrap(err)
		}
	}
	return true, nil
}

func (s *Store) Extents(ctx context.Context, tx ports.Tx, ws string, h contenthash.Hash) ([]ports.Extent, error) {
	q, err := s.reader(tx)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT extent_index,storage_key,offset_bytes,length_bytes,COALESCE(chunk_hash,''),COALESCE(object_version,'')
   FROM blob_extents WHERE workspace_id=? AND blob_hash=? ORDER BY extent_index`, ws, h.Hex())
	if err != nil {
		return nil, wrap(err)
	}
	defer rows.Close()
	var es []ports.Extent
	for rows.Next() {
		var i int
		var hash string
		var e ports.Extent
		if err := rows.Scan(&i, &e.Key, &e.Offset, &e.Length, &hash, &e.Version); err != nil {
			return nil, wrap(err)
		}
		if i != len(es) {
			return nil, ports.ErrInvalidLayout
		}
		if hash != "" {
			e.ChunkHash, err = contenthash.ParseHex(contenthash.AlgoSHA256, hash)
			if err != nil {
				return nil, ports.ErrInvalidLayout
			}
		}
		es = append(es, e)
	}
	return es, wrap(rows.Err())
}
