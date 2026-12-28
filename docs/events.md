# Events

MFGraph writes events to `outbox_events` in the same transaction as the
corresponding change. Rollback discards both. The event kinds,
envelopes and IDs are the same in both deployment forms:

- **standalone:** the events stay in `outbox_events` (status `pending`); no
  publisher reads them yet;
- **module mode:** a forwarder in the server process copies them to the
  outbox table of the host platform, in the order described below (see
  [Module mode](module-mode.md#events)).

This document is the vocabulary of the events. A host platform can use it to
check that what a module emits is what it registered (a drift check): the
event kinds and `data` fields below are checked against the code by a test.

## Envelope

Every event is one JSON object:

```json
{
  "v": 1,
  "event_id": "24a8aaa9d8587be65a35434a315fa98a712eaf74b228393fccb9ccb282d6c433",
  "occurred_at": "2026-11-16T08:00:00.000000Z",
  "project_id": "01JD3X5Q8Z9W2V4T6R8P0N2P01",
  "actor": {"type": "human", "id": "manager"},
  "data": {"workspace_id": "01JD3X5Q8Z9W2V4T6R8P0N2W01", "main_branch_id": "01JD3X5Q8Z9W2V4T6R8P0N2B01", "storage_backend_id": "default"}
}
```

| Field | Meaning |
|---|---|
| `v` | Version of the envelope: `1`. Incompatible changes increment it. |
| `event_id` | 64 lowercase hex digits, derived from the content (see [Event IDs](#event-ids)): the same event always has the same ID. Consumers deduplicate by it. |
| `occurred_at` | When the change was made: RFC 3339, UTC, with microseconds. The events of one change have the same time. |
| `project_id` | The project of the change (a ULID). |
| `actor.type` | The type of the actor that made the change, as the host platform names it (for example `human` or `worker`); `null` in a standalone deployment. |
| `actor.id` | The actor reference of that actor, complete (at most 255 bytes of UTF-8). |
| `data` | The fields of the event kind, below. |

Events carry IDs, refs, hashes, counts and actor references; never file
contents, file paths, tokens or storage locations. An envelope has at most
256 KiB: a larger one is refused, never truncated (the change fails and is
rolled back). Real envelopes have a few KiB at most.

## Event IDs

```text
event_id = lowercase hex of sha256("mfgraph\n" + kind + "\n" + scope_id + "\n" + key + "\n" + version)
```

- `kind` is the event kind, for example `mfgraph.commit_created`;
- `scope_id` is the project ID;
- `key` identifies the snapshot for commit, explicit snapshot and restore events.
  For branch, workspace and lease events it is the branch, workspace or lock ID.
- `version` is decimal. Branch creation uses 1, head moves use the new
  generation and archival uses the last generation plus one. Lease events
  use the token issued to that lease solely to derive the ID. Workspace
  and snapshot events use 1.
- For project commits the key is the project commit ID and the version is
  its entry count. For restore outcomes the key is
  `operation_id:status:completed:failed:skipped`, using decimal counts,
  and the version is 1. Retries with the same outcome have the same event ID.

Replaying a completed request emits nothing. A project restore key identifies
an attempt. Replaying it can resume unfinished entries and finalize the
operation. Each successful member emits `snapshot_created` for the pre-restore
snapshot, then `snapshot_restored` and `branch_updated`. The terminal project
event follows the member results. A redelivered event keeps its ID. The ID of the
example above is that of `mfgraph.workspace_created` for project
`01JD3X5Q8Z9W2V4T6R8P0N2P01` and workspace `01JD3X5Q8Z9W2V4T6R8P0N2W01`.

## Vocabulary

| Event | Emitted when | `data` fields |
|---|---|---|
| `mfgraph.workspace_created` | a workspace is created; followed by `mfgraph.branch_created` for its main branch, in the same transaction | `workspace_id`, `main_branch_id`, `storage_backend_id` |
| `mfgraph.branch_created` | a branch is created | `workspace_id`, `branch_id`, `ref_name`, `generation` |
| `mfgraph.commit_created` | a commit creates a snapshot; followed by `mfgraph.branch_updated` with reason `commit` | `workspace_id`, `snapshot_id`, `branch_id`, `ref_name`, `root_tree_hash`, `parent_ids`, `trigger_kind`, `entry_count`, `total_bytes`, `on_behalf_of` |
| `mfgraph.snapshot_restored` | a restore creates a snapshot; followed by `mfgraph.branch_updated` with reason `restore` | `workspace_id`, `snapshot_id`, `branch_id`, `ref_name`, `root_tree_hash`, `parent_ids`, `trigger_kind`, `entry_count`, `total_bytes`, `on_behalf_of`, `restored_from` |
| `mfgraph.branch_updated` | a commit, restore or explicit snapshot moved the head of a branch | `workspace_id`, `branch_id`, `ref_name`, `head_snapshot_id`, `previous_head_snapshot_id`, `generation`, `reason` |
| `mfgraph.snapshot_created` | explicit snapshot, checkpoint or pre-restore backup, followed by `mfgraph.branch_updated` only when moving a branch | `workspace_id`, `snapshot_id`, `branch_id`, `ref_name`, `root_tree_hash`, `parent_ids`, `trigger_kind`, `entry_count`, `total_bytes`, `on_behalf_of` |
| `mfgraph.lock_acquired` | acquisition or takeover | `lock_id`, `workspace_id`, `mode`, `expires_at_us` |
| `mfgraph.lock_released` | release | `lock_id`, `workspace_id`, `mode` |
| `mfgraph.lock_expired` | first observation of expiration | `lock_id`, `workspace_id`, `expired_at_us` |
| `mfgraph.branch_deleted` | a branch was archived | `workspace_id`, `branch_id`, `ref_name` |
| `mfgraph.project_commit_created` | a project reference advances | `project_commit_id`, `parent_commit_id`, `entry_count`, `workspace_ids` |
| `mfgraph.project_restore_completed` | a restore attempt reaches a terminal state | `operation_id`, `project_commit_id`, `status`, `counts` |

Only the listed fields may appear in lock event data. Inspect paths through the
authorized lock listing. Never include a path prefix, fencing token or release
reason in an event. Lease times are Unix microseconds from the database clock.

Lease changes and their events commit together. Break-glass releases the existing lease. A takeover also acquires a new lease. Renewal updates the heartbeat without a new event.

## Data fields

| Field | Type | Meaning |
|---|---|---|
| `workspace_id`, `snapshot_id`, `branch_id`, `main_branch_id`, `head_snapshot_id`, `restored_from` | ULID | A detached snapshot has `branch_id: null`. A restore copies from `restored_from`. |
| `previous_head_snapshot_id` | ULID or `null` | The head before the change; `null` for the first commit of a branch. |
| `ref_name` | string | The branch ref, empty for a detached snapshot. |
| `generation` | integer | The generation of the branch after the change (starts at 1 and increases by 1 per head move). |
| `reason` | string | `commit`, `snapshot` or `restore`. |
| `root_tree_hash` | string | `sha256:` and 64 lowercase hex digits. |
| `parent_ids` | array of ULIDs | The parents of the snapshot (empty for the first one). |
| `trigger_kind` | string | `manual`, `checkpoint`, `pre_restore` or `restore`. |
| `entry_count`, `total_bytes` | integer | File count and total size on snapshots. Project commits use `entry_count` for the number of workspaces. |
| `workspace_ids` | array of ULIDs | Workspaces in the project commit, ordered by ID. |
| `counts` | object | Counts of `completed`, `failed` and `skipped` workspaces. |
| `storage_backend_id` | string | The storage backend of the workspace (never its storage location). |
| `on_behalf_of` | object | `{"type": ..., "id": ...}`: the actor the author acted for, when the host platform named one; absent otherwise. `type` is `null` when it was not given. |

## Order and delivery

- **Within one branch, events follow its generations.** The events of one
  transaction have a defined order (`workspace_created` before `branch_created`, the snapshot event before
  `branch_updated`) and are one microsecond apart in the outbox, and a
  change of a branch is recorded at least two microseconds after its
  previous change. Writers reserve consecutive outbox positions in the
  same transaction as their changes. Within a batch, rows sort by creation
  time and then row ID. Older rows with a null position drain first in
  their original order. A rollback consumes no positions.
- **Between branches, events follow
  the order in which their transactions completed,** not the time they
  record: a change that started earlier but committed later reaches the
  host table after a change that committed first. A consumer must therefore
  read the host's table in the order of its own row ID (the order of
  insertion) and must not use `created_at` (the time of the change) as a
  cursor: a later row can carry an earlier time.
- Delivery is at least once: an event may arrive again (after a restart, or
  when the forwarder could not record that it delivered it), always with the
  same `event_id`; the host's table deduplicates by a unique index on
  `event_id`.
- An event that can never be delivered stops the delivery of the module's
  later events until it is repaired or skipped by hand (see
  [Module mode](module-mode.md#a-stalled-forwarder)); a skipped event does
  not reach the host.
