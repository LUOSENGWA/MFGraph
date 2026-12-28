package ports

import "context"

type Workstream struct {
	ID, WorkspaceID, ProjectID, ScopeNodeID, Name, Owner, OwnerUID, Status string
	Created, Updated                                                       int64
}

type WorkstreamRepo interface {
	InsertWorkstream(context.Context, Tx, Workstream) error
	GetWorkstream(ctx context.Context, tx Tx, id string) (Workstream, error)
	Workstreams(ctx context.Context, tx Tx, ws, after string, limit int) ([]Workstream, error)
	ArchiveWorkstream(ctx context.Context, tx Tx, id string, now int64) error
	ArchiveBranch(ctx context.Context, tx Tx, id string, now int64) error
}
