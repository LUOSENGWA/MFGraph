package ports

import "context"

type ProjectEntry struct {
	WorkspaceID, SnapshotID, BranchID, RefName, NodeID string
	Observed                                           int64
}

type ProjectCommit struct {
	ID, ProjectID, Parent, Author, AuthorType, AuthorUID, Message, Consistency string
	Sequence, Created                                                          int64
	Entries                                                                    []ProjectEntry
}

type ProjectHead struct {
	ID          string
	Generation  int64
	CreatedAtUs int64 // the head commit and its main ref are published together
}

type Pin struct {
	ID, WorkspaceID, SnapshotID, Owner, OwnerType, OwnerUID, Reason string
	Created, Expires, Released                                      int64
}

type RestoreEntry struct {
	WorkspaceID, BranchID, Target, Before, Restored, Status, Code, Message string
	Generation, Updated                                                    int64
}

type Operation struct {
	ID, ProjectID, CommitID, Status, Actor, ActorType, ActorUID string
	Attempt, Created, Updated                                   int64
	Entries                                                     []RestoreEntry
}

// Bound the workspace references loaded for a timeline page. A single
// larger commit still fits on its own page and is never split.
const ProjectPageEntries = 4096

type HistoryRepo interface {
	ProjectWorkspaces(ctx context.Context, project string) ([]string, error)
	ProjectHead(ctx context.Context, project string) (ProjectHead, error)
	ObservedSequence(context.Context) (int64, error)
	SaveCommit(ctx context.Context, tx Tx, c ProjectCommit, base ProjectHead) (bool, error)
	ProjectCommit(ctx context.Context, project, id string) (ProjectCommit, error)
	ProjectTimeline(ctx context.Context, project string, before TimelineCursor, limit int) (items []ProjectCommit, more bool, err error)
	SavePin(context.Context, Tx, Pin) error
	GetPin(ctx context.Context, id string) (Pin, error)
	Pins(ctx context.Context, snapshot string, now int64) ([]Pin, error)
	ReleasePin(ctx context.Context, tx Tx, id string, now int64) error
	InsertOperation(context.Context, Tx, Operation) error
	Operation(ctx context.Context, tx Tx, project, id string) (Operation, error)
	// LockPendingRestore protects a single workspace publication against a
	// competing worker or an obsolete attempt. Call only inside a transaction.
	LockPendingRestore(ctx context.Context, tx Tx, project, id string, attempt int64, workspace string) (bool, error)
	UpdateOperation(context.Context, Tx, Operation) error
	SaveRestoreEntry(ctx context.Context, tx Tx, op string, e RestoreEntry) error
}
