package ports

import "context"

type Lease struct {
	ID, WorkspaceID, Prefix, Mode, Owner, OwnerType, OwnerUID, Instance, Reason, Status string
	Token, TTL, Acquired, Heartbeat, Expires, Released                                  int64
}
type Fence struct{ Token, Now int64 }

type LeaseRepo interface {
	// Fence serializes all decisions about overlapping paths. The last argument
	// is the clock used only by the memory implementation.
	Fence(ctx context.Context, tx Tx, ws string, fallback int64) (Fence, error)
	BumpFence(ctx context.Context, tx Tx, ws string, f Fence) error
	GetLease(ctx context.Context, tx Tx, id string) (Lease, error)
	ActiveLeases(ctx context.Context, tx Tx, ws string) ([]Lease, error)
	SaveLease(ctx context.Context, tx Tx, l Lease, insert bool) error
	ExpiredWorkspaces(ctx context.Context, fallback int64, limit int) ([]string, error)
}
