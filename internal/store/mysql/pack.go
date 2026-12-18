package mysql

import (
	"context"
	"strings"

	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

func (s *Store) RecordPack(ctx context.Context, tx ports.Tx, ws string, w ports.PackWrite, at int64) error {
	q, err := s.writer(tx)
	if err != nil {
		return err
	}
	p := w.Pack
	_, err = q.ExecContext(ctx, `INSERT INTO packs (workspace_id,pack_id,storage_key,size_bytes,sha256,created_at_us)
			VALUES (?,?,?,?,?,?) ON DUPLICATE KEY UPDATE sha256=sha256`, ws, p.ID, []byte(p.Key), p.Size, p.Hash.Hex(), at)
	if err != nil {
		return wrap(err)
	}
	var id string
	if err = q.QueryRowContext(ctx, "SELECT pack_id FROM packs WHERE workspace_id=? AND sha256=? FOR UPDATE", ws, p.Hash.Hex()).Scan(&id); err != nil {
		return wrap(err)
	}
	for len(w.Chunks) > 0 {
		n := min(len(w.Chunks), batch)
		args := make([]any, 0, n*6)
		for _, c := range w.Chunks[:n] {
			args = append(args, ws, c.Hash.Hex(), id, c.Offset, c.Length, at)
		}
		_, err = q.ExecContext(ctx, `INSERT INTO chunks (workspace_id,chunk_hash,pack_id,offset_bytes,length_bytes,created_at_us) VALUES `+
			strings.TrimSuffix(strings.Repeat("(?,?,?,?,?,?),", n), ",")+" ON DUPLICATE KEY UPDATE length_bytes=length_bytes", args...)
		if err != nil {
			return wrap(err)
		}
		w.Chunks = w.Chunks[n:]
	}
	return nil
}
