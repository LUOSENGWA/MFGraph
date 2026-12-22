package memory

import (
	"context"
	"sort"

	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

func (s *Store) InsertWorkstream(ctx context.Context, tx ports.Tx, w ports.Workstream) error {
	st, err := s.write(tx)
	if err != nil {
		return err
	}
	if _, ok := st.streams[w.ID]; ok {
		return ports.ErrAlreadyExists
	}
	st.streams[w.ID] = w
	return nil
}

func (s *Store) GetWorkstream(ctx context.Context, tx ports.Tx, id string) (ports.Workstream, error) {
	st, release, err := s.read(tx)
	if err != nil {
		return ports.Workstream{}, err
	}
	defer release()
	w, ok := st.streams[id]
	if !ok {
		return w, ports.ErrNotFound
	}
	return w, nil
}

func (s *Store) Workstreams(ctx context.Context, tx ports.Tx, ws, after string, limit int) ([]ports.Workstream, error) {
	st, release, err := s.read(tx)
	if err != nil {
		return nil, err
	}
	defer release()
	var out []ports.Workstream
	for _, w := range st.streams {
		if w.WorkspaceID == ws && w.ID > after {
			out = append(out, w)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out[:min(len(out), limit)], nil
}

func (s *Store) ArchiveWorkstream(ctx context.Context, tx ports.Tx, id string, now int64) error {
	st, err := s.write(tx)
	if err != nil {
		return err
	}
	w, ok := st.streams[id]
	if !ok || w.Status != ports.StatusActive {
		return nil
	}
	w.Status, w.Updated = "archived", now
	st.streams[id] = w
	return nil
}

func (s *Store) ArchiveBranch(ctx context.Context, tx ports.Tx, id string, now int64) error {
	st, err := s.write(tx)
	if err != nil {
		return err
	}
	b, ok := st.branches[id]
	if !ok || b.Status != ports.StatusActive {
		return nil
	}
	b.Status, b.UpdatedAtUs = "archived", now
	b.Generation++
	st.branches[id] = b
	return nil
}
