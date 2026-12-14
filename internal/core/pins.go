package core

import (
	"context"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"strings"
)

func (s *Service) Pin(ctx context.Context, p ports.Principal, id, reason string, expires int64, key string) (ports.Pin, error) {
	var zero ports.Pin
	_, ws, err := s.snapshotAccess(ctx, p, id, ports.ActionWorkspaceWrite)
	if err != nil {
		return zero, err
	}
	if len(reason) > 255 || strings.TrimSpace(reason) == "" {
		return zero, invalid("pin reason must be between 1 and 255 bytes")
	}
	return idempotent(ctx, s, p, "POST /snapshots/{snapshot_id}/pin", key, struct {
		ID, Reason string
		Expires    int64
	}{id, reason, expires}, func(ctx context.Context, done completer) (ports.Pin, error) {
		pin := ports.Pin{ID: s.d.IDs.NewID(), WorkspaceID: ws.ID, SnapshotID: id, Reason: reason, Owner: p.Ref, OwnerUID: p.PrincipalUID, OwnerType: p.ActorType, Created: s.nowUs(), Expires: expires}
		if expires != 0 && expires <= pin.Created {
			return zero, invalid("pin expiration must be in the future")
		}
		err := s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error {
			if err := s.d.Store.SavePin(ctx, tx, pin); err != nil {
				return err
			}
			return completeIf(ctx, done, tx, pin)
		})
		return pin, mapErr(err, "pin")
	})
}
func (s *Service) Pins(ctx context.Context, p ports.Principal, snapshot string) ([]ports.Pin, error) {
	if _, _, err := s.snapshotAccess(ctx, p, snapshot, ports.ActionWorkspaceRead); err != nil {
		return nil, err
	}
	list, err := s.d.Store.Pins(ctx, snapshot, s.nowUs())
	return list, mapErr(err, "pins")
}
func (s *Service) Unpin(ctx context.Context, p ports.Principal, id string) error {
	pin, err := s.d.Store.GetPin(ctx, id)
	if err != nil {
		return mapErr(err, "pin")
	}
	action := ports.ActionWorkspaceWrite
	if p.Ref != pin.Owner || p.ActorType != pin.OwnerType {
		action = ports.ActionWorkspaceAdmin
	}
	if _, _, err = s.access(ctx, p, pin.WorkspaceID, action); err != nil {
		return err
	}
	return mapErr(s.d.Store.WithTx(ctx, func(ctx context.Context, tx ports.Tx) error { return s.d.Store.ReleasePin(ctx, tx, id, s.nowUs()) }), "pin")
}
