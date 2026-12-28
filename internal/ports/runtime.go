package ports

import (
	"context"
	"time"
)

// Clock returns the current time. Business timestamps come from the Clock;
// lock and lease expiry (later slice) use database time instead.
type Clock interface {
	Now() time.Time
}

// ClockFunc adapts a function, such as time.Now, to Clock.
type ClockFunc func() time.Time

// Now calls f.
func (f ClockFunc) Now() time.Time { return f() }

// Both deployment forms use the event catalog in docs/events.md.
const (
	EventProjectCommitCreated    = "mfgraph.project_commit_created"
	EventProjectRestoreCompleted = "mfgraph.project_restore_completed"
	EventWorkspaceCreated        = "mfgraph.workspace_created"
	EventBranchCreated           = "mfgraph.branch_created"
	EventCommitCreated           = "mfgraph.commit_created"
	EventBranchUpdated           = "mfgraph.branch_updated"
	EventSnapshotRestored        = "mfgraph.snapshot_restored"
	EventSnapshotCreated         = "mfgraph.snapshot_created"
	EventLockAcquired            = "mfgraph.lock_acquired"
	EventLockReleased            = "mfgraph.lock_released"
	EventBranchDeleted           = "mfgraph.branch_deleted"
	EventLockExpired             = "mfgraph.lock_expired"
)

// EventKinds is the registry. EmittedEventKinds lists the kinds the service emits.
var (
	EventKinds = []string{EventWorkspaceCreated, EventBranchCreated, EventCommitCreated, EventSnapshotRestored,
		EventBranchUpdated, EventSnapshotCreated, EventLockAcquired, EventLockReleased, EventLockExpired, EventBranchDeleted, EventProjectCommitCreated, EventProjectRestoreCompleted}
	EmittedEventKinds = []string{EventWorkspaceCreated, EventBranchCreated, EventCommitCreated, EventSnapshotRestored,
		EventBranchUpdated, EventSnapshotCreated, EventLockAcquired, EventLockReleased, EventLockExpired, EventBranchDeleted, EventProjectCommitCreated, EventProjectRestoreCompleted}
)

// Event is one outbox row (table outbox_events). It is written with status
// pending in the transaction of the change; module mode forwards it to the
// host platform's outbox afterwards (package outbox).
type Event struct {
	ID          string // event_id of the row, a ULID (the envelope has its own event_id)
	Type        string // the event kind
	WorkspaceID string
	AggregateID string // the business key: snapshot, branch, lease or workspace ID
	Payload     []byte // the envelope (JSON)
	CreatedAtUs int64  // epoch microseconds; orders rows within a single transaction
}

// Tx is an open unit of work created by a Transactor. It is passed to every
// adapter that must write in the same database transaction (business tables
// and the outbox); adapters type-assert it to the concrete type of the
// Transactor they are wired with, and a Tx from another Transactor is an
// error.
type Tx interface {
	// TxKind names the implementation ("mysql", "memory"), for diagnostics.
	TxKind() string
}

// Transactor runs fn in one transaction: it commits when fn returns nil and
// rolls back otherwise.
type Transactor interface {
	WithTx(ctx context.Context, fn func(ctx context.Context, tx Tx) error) error
}

// EventSink appends events to the outbox in the same transaction as the
// business writes, so that an event exists if and only if the change was
// committed. Publishing happens later (at least once).
type EventSink interface {
	Append(ctx context.Context, tx Tx, ev Event) error
}

// OutboxQueue is the read side of the outbox, for the publisher of module
// mode (package outbox): the events that are still to be delivered, in the
// order they must be delivered.
type OutboxQueue interface {
	// PendingEvents returns up to limit committed events that are not
	// published yet and have a current kind (mfgraph.*), in outbox order:
	// legacy rows first, then commit order. Each batch sorts by CreatedAtUs and ID.
	PendingEvents(ctx context.Context, limit int) ([]Event, error)
	// MarkPublished records that an event was delivered; a published event
	// stays published.
	MarkPublished(ctx context.Context, id string, publishedAtUs int64) error
	// MarkFailed records a failed delivery: the event stays pending, its
	// retry count grows by one and nextRetryAtUs says when the publisher
	// tries again.
	MarkFailed(ctx context.Context, id string, nextRetryAtUs int64) error
	// PendingCount returns how many events PendingEvents would return
	// without a limit, and the CreatedAtUs of the first of them (0 when
	// there is none): the backlog, for readiness and logs.
	PendingCount(ctx context.Context) (n, oldestAtUs int64, err error)
}

// EventPrefix starts every current event kind; PendingEvents leaves out
// rows of other kinds (written by an earlier version).
const EventPrefix = "mfgraph."

// Outbox row states. MFGraph writes only the first two; an operator may
// set EventSkipped by hand on an event that can never be delivered (see
// docs/module-mode.md): the publisher reads only pending events, so a
// skipped one stays in the table, visible, and is never delivered.
const (
	EventPending   = "pending"
	EventPublished = "published"
	EventSkipped   = "skipped"
)

// EventDelivery is the delivery state of an outbox row.
type EventDelivery struct {
	Status        string // EventPending or EventPublished
	RetryCount    int
	NextRetryAtUs int64 // 0 = NULL
	PublishedAtUs int64 // 0 = NULL
}
