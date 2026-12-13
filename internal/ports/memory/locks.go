package memory

import (
	"context"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"sort"
)

func (s *Store) Fence(ctx context.Context, tx ports.Tx, ws string, now int64) (ports.Fence, error) {
	st, err := s.write(tx)
	if err != nil {
		return ports.Fence{}, err
	}
	return ports.Fence{Token: st.fences[ws], Now: now}, nil
}
func (s *Store) BumpFence(ctx context.Context, tx ports.Tx, ws string, _ ports.Fence) error {
	st, err := s.write(tx)
	if err != nil {
		return err
	}
	st.fences[ws]++
	return nil
}
func (s *Store) GetLease(ctx context.Context, tx ports.Tx, id string) (ports.Lease, error) {
	st, release, err := s.read(tx)
	if err != nil {
		return ports.Lease{}, err
	}
	defer release()
	l, ok := st.leases[id]
	if !ok {
		return l, ports.ErrNotFound
	}
	return l, nil
}
func (s *Store) ActiveLeases(ctx context.Context, tx ports.Tx, ws string) ([]ports.Lease, error) {
	st, release, err := s.read(tx)
	if err != nil {
		return nil, err
	}
	defer release()
	var out []ports.Lease
	for _, l := range st.leases {
		if l.WorkspaceID == ws && l.Status == "active" {
			out = append(out, l)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
func (s *Store) SaveLease(ctx context.Context, tx ports.Tx, l ports.Lease, insert bool) error {
	st, err := s.write(tx)
	if err != nil {
		return err
	}
	if _, ok := st.leases[l.ID]; insert && ok {
		return ports.ErrAlreadyExists
	}
	st.leases[l.ID] = l
	return nil
}
func (s *Store) ExpiredWorkspaces(ctx context.Context, now int64, limit int) ([]string, error) {
	st, release, err := s.read(nil)
	if err != nil {
		return nil, err
	}
	defer release()
	seen := map[string]bool{}
	var out []string
	for _, l := range st.leases {
		if l.Status == "active" && l.Expires <= now && !seen[l.WorkspaceID] {
			seen[l.WorkspaceID] = true
			out = append(out, l.WorkspaceID)
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}
