# API

[English](api.md) | [简体中文](zh-CN/api.md)

REST/JSON, versioned under `/api/v1`. MCP and CLI are thin adapters over the same API.

The [OpenAPI contract](../contracts/openapi.yaml) lists the implemented routes for standalone and [module](module-mode.md) deployments. Version 0.1.1 extends the M1.0a routes with resumable uploads, usage, workstreams, branches, explicit snapshots and leases. Other planned v1 operations become available when they appear in the contract.

## The first core slice (M1.0a)

```text
GET    /healthz                                   liveness (no authentication)
GET    /readyz                                    readiness: db, storage (module mode: outbox); unicode_version, version
POST   /api/v1/projects                           create a project (its creator owns it)
GET    /api/v1/projects/{project_id}
POST   /api/v1/workspaces                         create a workspace and its main branch
GET    /api/v1/workspaces/{workspace_id}          includes main_branch_id
GET    /api/v1/workspaces/{workspace_id}/branches
PUT    /api/v1/workspaces/{workspace_id}/objects  upload one whole file (staged)
PUT    /api/v1/objects/{workspace_id}             the same upload, under the upload path /objects/
POST   /api/v1/workspaces/{workspace_id}/commits  commit changes and move a branch
GET    /api/v1/workspaces/{workspace_id}/timeline?branch_id=
GET    /api/v1/snapshots/{snapshot_id}
GET    /api/v1/snapshots/{snapshot_id}/tree?path=
GET    /api/v1/snapshots/{snapshot_id}/file?path=
GET    /api/v1/snapshots/{snapshot_id}/diff?base=
POST   /api/v1/snapshots/{snapshot_id}/restore
```

- **A database is required.** Without one (`MFGRAPH_DB_DSN` unset or unreachable) the server still starts, `/readyz` answers 503, and every business endpoint answers `503 db_unavailable`; there is no database-less mode.
- **Prefix.** `/api/v1` is the default prefix of the business endpoints; `MFGRAPH_API_PREFIX` moves them (for example to `/files/v1`, so that `/files/v1/projects` is `POST /api/v1/projects` of the contract), while `/healthz` and `/readyz` stay at the root. Requests to any other path get a JSON 404, and so do paths below the prefix that are not in their clean form (`//`, `/./`, `/../`, a trailing `/`): they are never redirected.
- **Standalone access.** Creating a project requires `write`. Its creator owns the project and its workspaces. Other callers receive `404 not_found`.
- **Module mode.** As a module process of a host platform (`MFGRAPH_MODE=module`, [module mode](module-mode.md)) the server listens on a Unix domain socket below `/internal/v1/mfgraph`; the host's proxy authenticates callers and passes identity headers (actor, actor type, project, optionally the actor acted for) along with the internal token, required `<prefix>MFGraph-Capabilities` and optional `<prefix>MFGraph-Quota-Bytes`. If a resource belongs to another project or is otherwise hidden from the caller, the module returns `404 not_found`, just as it does for an unknown ID. A workspace can only be created in the request's project, and `/projects` returns 404. See [Errors](#errors) for the 0.1.1 capability checks.
- **Readiness in module mode.** `/readyz` also checks that the host's outbox table can be reached (503 otherwise) and reports the delivery of events to it: `checks.outbox` is `ok`, or `stalled` when the event at the head of the queue failed 5 times in a row or for 5 minutes. A stall leaves the server ready (200), because restarting it or sending it less traffic would not help; the field `outbox` has `pending` and `oldest_pending_at`, and when stalled `stalled_since` and `last_error`. See [module mode](module-mode.md).
- **Upload path.** `PUT /api/v1/objects/{workspace_id}` is the upload of `PUT /api/v1/workspaces/{workspace_id}/objects` (same responses and errors) under a path that starts with `/objects/`, so that a proxy can give uploads their own size and time limits by path prefix. Relay parts use `/uploads/`.
- **Events.** Workspace, branch, snapshot and lease [events](events.md) are written in the same transaction as their corresponding changes.
- **Limits.** One upload is at most `MFGRAPH_MAX_UPLOAD_BYTES` (10 GiB; `413 file_too_large` with `details.max_bytes`, checked against `Content-Length` before the body is read); the body of any other request is at most `MFGRAPH_MAX_JSON_BODY_BYTES` (16 MiB; `413 request_too_large` with `details.max_bytes`, checked against `Content-Length` first and never read beyond the limit); one commit has at most `MFGRAPH_MAX_COMMIT_CHANGES` changes (10,000); paginated lists return at most 500 items per page (default 50). File paths of reads travel in the `path` query parameter (at most 4096 bytes before encoding; a percent-encoded CJK path can reach about 12 KB, more than some proxies accept).
- **Downloads.** `GET .../file` returns `application/octet-stream` with `Content-Disposition: attachment` (the file name as `filename*` in UTF-8 and as an ASCII `filename` fallback), `X-Content-Type-Options: nosniff`, `ETag`, `304` for a matching `If-None-Match`, and one `Range` (206, or 416). A missing or damaged stored object gives `410 blob_missing` (`missing_in_storage`) before anything is sent.
- **Names.** A project name and a workspace display name are free text of at most 255 bytes (UTF-8) without control characters, noncharacters, bidi controls or invisible characters (the disallowed list of the path rules); a project name must not be empty or only white space. Otherwise `400 invalid_request`.
- **JSON bodies.** A POST with a JSON body sends `Content-Type: application/json` (no parameter but `charset=utf-8`; otherwise `415`, code `invalid_request`, `details.reason` = `unsupported_content_type`), and its body is a single JSON value: anything but white space after it gives `400 invalid_request`.
- **Command line.** `mfg` is a thin client of these endpoints: `project create`, `workspace create`, `upload`, `commit`, `log`, `ls`, `cat`, `diff`, `restore` (`mfg help`). It reads `MFGRAPH_URL` (`http://host:port` or `unix:<socket>`), `MFGRAPH_TOKEN` and `MFGRAPH_API_PREFIX` and prints the server's error responses as received.

## Project history, restore and pins

```text
POST   /api/v1/workspaces
GET    /api/v1/workspaces/{id}
POST   /api/v1/projects/{project_id}/commits
GET    /api/v1/projects/{project_id}/commits
GET    /api/v1/projects/{project_id}/commits/{commit_id}
GET    /api/v1/projects/{project_id}/timeline
GET    /api/v1/projects/{project_id}/diff?from={commit_id}&to={commit_id}
POST   /api/v1/projects/{project_id}/restore
GET    /api/v1/projects/{project_id}/restore-operations/{operation_id}
POST   /api/v1/projects/{project_id}/restore-operations/{operation_id}/retry
POST   /api/v1/snapshots/{snapshot_id}/pin
GET    /api/v1/snapshots/{snapshot_id}/pins
DELETE /api/v1/pins/{pin_id}
```

Create a commit with a `message` and one `entries` item per selected
workspace. Supply `workspace_id`, `snapshot_id` and optionally `branch_id`,
`ref_name` or `project_node_id`. A commit stores references. File bytes
and branch heads stay in place. The project's `main` ref starts at generation
zero. Send `expected_generation` or `parent_commit_id` to protect a particular
base. After a `409 project_ref_conflict`, read the new head before deciding
whether to submit a new commit.

With `auto_heads: true`, each entry may omit its snapshot to sample the
specified branch or its workspace's main branch. Omit `entries` to sample
all active workspaces. Such a commit has `consistency: observed`.
`as_of_event_seq` is the committed event position after sampling. Workspace
heads can change between reads.

The list and timeline return newest commits first. Entries contain just
workspace and snapshot IDs. Fetch the commit for full details. Follow
`next_cursor` until absent. A page can end early after 4,096 references
and never splits a single commit. Diff reports added, removed, changed
and unchanged members. The file limit is shared across workspaces. Check
`truncated` on the result and individual members. Diff returns metadata only.

Send `project_commit_id` and optionally `workspaces` to restore. Omitting
`workspaces` selects every entry. Supply a nonempty list of distinct IDs
for a subset. Null, unknown and repeated fields are rejected. All selected
members must be readable and writable before an operation is created.
A lease proof applies only to its workspace. Each branch update rechecks
the lease and generation and saves a `pre_restore` snapshot of the previous
head. The project ref stays in place.

Inspect `status` and `entries` even after HTTP 200. A missing snapshot or
object can fail a member with `snapshot_missing` or `blob_missing`.
Completed work survives other failures. After a disconnect, repeat the same
body and `Idempotency-Key` to resume pending work. For `partial` or `failed`,
inspect current heads, resolve conflicts and POST to `/retry` without a body
using a new key. Only failed entries receive fresh branch generations.

Pin a snapshot with a nonblank `reason` (up to 255 UTF-8 bytes) and optional
future RFC 3339 `expires_at`. Active pins retain snapshots without granting
access. Listing requires read access. Creating or releasing one's own pin
requires write access. Releasing another actor's pin requires admin access.

## Workstream / branch

```text
POST   /api/v1/workspaces/{workspace_id}/workstreams
GET    /api/v1/workspaces/{workspace_id}/workstreams
POST   /api/v1/workstreams/{workstream_id}/archive
POST   /api/v1/workspaces/{workspace_id}/branches
GET    /api/v1/workspaces/{workspace_id}/branches
DELETE /api/v1/workspaces/{workspace_id}/branches/{branch_id}
```

Create a workstream with `display_name` and an optional `scope_node_id`.
The response includes its new `workstreams/<id>/main` branch. A branch
requires `branch_name` and optionally `workstream_id` and `from_snapshot_id`.
By default it starts at the workspace main head. Names are unique after
Unicode case folding within each workstream or the workspace root.
Archiving a workstream makes all its branches read-only and keeps their
snapshots readable. Main cannot be deleted individually.

## Snapshot / diff / restore

```text
POST   /api/v1/workspaces/{id}/snapshots
GET    /api/v1/snapshots/{id}
GET    /api/v1/snapshots/{id}/tree?path=
GET    /api/v1/snapshots/{id}/file?path=
GET    /api/v1/workspaces/{id}/timeline
GET    /api/v1/snapshots/{id}/diff?base=
POST   /api/v1/snapshots/{id}/restore
```

Use `POST .../snapshots` to import `root_manifest.files`. Each entry contains
`path`, `hash` and optionally `mode` and `size_bytes`. The server verifies the
content and optional `root_tree_hash`. A manifest can be imported without a
branch. To checkpoint an existing head, supply its `branch_id`, set
`trigger_kind` to `checkpoint` and omit `root_manifest`. The default trigger
is `manual`.

The head stays in place unless `move_branch=true` and `expected_generation`
matches. Omitting `parent_ids` inherits the current head. When moving a
nonempty branch, its head must be the first parent. The server records
`snapshot_created` followed by `branch_updated` only if the branch moves.

## Upload

```text
POST   /api/v1/workspaces/{workspace_id}/uploads
GET    /api/v1/workspaces/{workspace_id}/uploads
GET    /api/v1/workspaces/{workspace_id}/usage
GET    /api/v1/uploads/{upload_id}
POST   /api/v1/uploads/{upload_id}/parts
PUT    /api/v1/uploads/{upload_id}/parts?part_number=1
POST   /api/v1/uploads/{upload_id}/complete
DELETE /api/v1/uploads/{upload_id}
```

0.1.1 supports restartable sessions in both modes. Create a session with
`path`, `size_bytes`, optional `checksum_sha256`, `part_size_bytes` and
`chunking` (`whole` by default or `fixed` above 64 MiB). The default limit
is 10 GiB. The default part size is 16 MiB. A ticket supplies `part_size`,
`total_parts`, `mode`, expiry and an initial set of URLs.

Send a raw PUT for each part. Send credentials only to the relative proxy
URL. A presigned URL grants access to one private versioned object for
at most 15 minutes. Submit the ordered part numbers and ETags in `parts`.
Progress lists missing numbers and the verified byte count. The service
hashes the contiguous prefix, pins each direct upload by version and uses
server-side copies. A client that never checks progress pays for remaining
verification during completion. Relay assembly streams the original parts
through SHA-256 once. A successful completion stages content, without
moving a branch. Retrying the same manifest returns the original receipt.

Session access requires `write` and the initiating actor reference and type.
Reading workspace usage requires `read`. The first ticket covers up to 16
parts. Request fresh URLs with `POST /uploads/{upload_id}/parts` and
`part_numbers` containing 1 to 100 distinct one-based numbers. Fixed parts
are 4 to 16 MiB except for a shorter tail. Complete an empty file with
`{"parts":[]}`.

A different manifest after freezing returns 409. A whole-file checksum
mismatch reopens the session for corrections. For lost parts, poll progress
and resend just the missing numbers. Expiry returns `410 upload_expired`.
A body timeout returns 408 with `details.reason` set to `upload_timeout`.
Transfers, progress verification and completion share the upload limit.
On 429 wait for `Retry-After` before retrying.

Each workspace reserves bytes until completion, cancellation or expiry.
Its used balance counts each distinct verified digest once. Quota errors
return 413 and a missing ledger returns 503. The quota field is omitted
when unlimited. Set `MFGRAPH_UPLOAD_SESSION_TTL` (24h),
`MFGRAPH_UPLOAD_TIMEOUT` (1h), `MFGRAPH_UPLOAD_CONCURRENCY` (8) and
`MFGRAPH_TREE_CONCURRENCY` (8) to tune the defaults. Standalone operators
may supply a JSON map of actor references to comma-separated grants in
`MFGRAPH_ACTOR_GRANTS`. Ordinary tokens default to read and write within
their own projects. Grant admin explicitly.

## Lock

```text
GET    /api/v1/workspaces/{id}/locks
POST   /api/v1/workspaces/{id}/locks
POST   /api/v1/locks/{lock_id}/takeover
POST   /api/v1/locks/{lock_id}/renew
DELETE /api/v1/locks/{lock_id}
POST   /api/v1/locks/{lock_id}/break-glass
```

Leases span branches and expire by the database clock. Always supply
`path_prefix` on acquisition. An explicit `""` covers the workspace. Prefixes
are NFC-normalized and match whole path segments. Shared leases may overlap.
An exclusive lease conflicts with any equal, ancestor or descendant lease.
Set a positive `ttl_seconds` to override the default of 1800 seconds.

For commits, restores, explicit snapshots and upload completion, send
`X-MFGraph-Lock-Id` and `X-MFGraph-Fencing-Token` together on protected paths.
Use one pair per request. Split writes that require different leases.
Clients may omit both headers when no lease overlaps. An uncredentialed
conflict returns `409 lock_conflict` with `lock_id` and `path_prefix`.
Wrong or revoked credentials return `409 stale_fencing`. An owner presenting
an expired lease receives `410 lock_expired`. Retry a blocked completion
with a valid lease and the same part manifest. The server rechecks the
lease before settlement even if the parts were already frozen.

Renew with the token header or the JSON field `fencing_token`. If both are
present they must match. Release requires the token header (400 if absent).
Repeating release with the original credentials returns 204. Takeover and
forced release require admin and a nonblank `reason`. Takeover issues a
new lock ID and token. Listings and events omit tokens.

## Merge (optional module)

```text
POST   /api/v1/workspaces/{id}/merges
GET    /api/v1/merges/{id}
GET    /api/v1/merges/{id}/conflicts
POST   /api/v1/merges/{id}/resolve
POST   /api/v1/merges/{id}/complete
POST   /api/v1/merges/{id}/abort
```

## Headers

```text
Authorization: Bearer <token>        standalone; module mode: identity headers (module-mode.md)
Idempotency-Key: <ulid>
If-Match: <generation>
X-Request-Id: <ulid>
X-Workflow-Id: <optional>
X-Task-Id: <optional>
X-Correlation-Id: <optional>
```

## Errors

Every error has one flat body: `{"code": "...", "message": "...", "request_id": "...", "details": {...}}`. Codes: `invalid_request` (400), `unauthenticated` (401), `capability_denied` or `forbidden` (403), `not_found` (404), `conflict`, `idempotency_key_reuse`, `lock_conflict` and `stale_fencing` (409), `upload_expired`, `blob_missing` and `lock_expired` (410), `precondition_failed` (412), `quota_exceeded`, `file_too_large` and `request_too_large` (413), `invalid_path` and `unsupported_format` (422), `rate_limited` (429), `internal` (500), `not_implemented` (501), `storage_unavailable` and `db_unavailable` (503).

The [0.1.1 module upgrade contract](module-mode.md#upgrade-contract-for-011) specifies these checks in order.

| Condition | Response |
|---|---|
| The `<prefix>MFGraph-Capabilities` header is missing, repeated or malformed, or contains an unknown or duplicate grant | `401 unauthenticated` |
| Credentials are valid but the resource is unknown, belongs to another project or is otherwise hidden | `404 not_found` |
| The resource is visible but the caller's valid grants lack the capability required for the operation | `403 capability_denied` |

For `invalid_path`, `details.kind` names the violated rule; the values are listed by the `PathErrorKind` enum of the [contract](../contracts/openapi.yaml). The kind is guaranteed only when a path breaks a single rule.

Other details of the first core slice:

| Code | `details` |
|---|---|
| `invalid_request` (400) | `reason`: `checksum_mismatch` (upload), `no_changes` (a commit or restore that leaves the tree as it is), `too_many_changes` (with `max_changes`), `not_a_directory` (tree listing of a file), `not_a_file` (download of a directory), `invalid_cursor` (a `cursor` that is not the `next_cursor` of a page of the same list) |
| `conflict` (409) | `current_generation` (a stale `expected_generation`), or `reason`: `path_not_found` (a delete of a path that is not a file), `in_progress` (a request with the same `Idempotency-Key` is running) |
| `blob_missing` (410) | `hashes`, and `reason`: `not_uploaded` (never uploaded to this workspace) or `missing_in_storage` (uploaded, but the object is gone) |
| `file_too_large` (413) | `max_bytes` |
| `request_too_large` (413) | `max_bytes` (the body of a request other than an upload) |
| `db_unavailable` / `storage_unavailable` (503) | `reason`: `not_configured` when the dependency is not configured; `/readyz` adds `check`. `db_unavailable` with `reason` `lock_timeout` (MySQL and seekdb error 1205) or `deadlock` (MySQL error 1213; seekdb reports deadlocks as lock wait timeouts) carries `Retry-After: 1`: concurrent requests held the rows this one needed, nothing was changed, and the request can be repeated as it is |

An `Idempotency-Key` is kept for 24 hours. While the first request with it runs, a repeat gets `409 conflict` with `reason` `in_progress`. The first request holds the key for `MFGRAPH_IDEMPOTENCY_LEASE` (60 s): a repeat after that takes the key over and runs, and the first request, if it still runs, fails with `409 conflict` without making its change. A change is therefore made at most once, even when a server stops in the middle of a request.

A commit checks the names it creates against the names of the base snapshot's directory, including names that another change of the same request deletes: changing only the case of a name, or turning a file into a directory, takes two commits.

A restore of one `path` treats the names it adds to the head as created names: the restored name, when the head's directory does not have it byte for byte, and every directory above it that the head does not have. They must not have the case-fold key of another name in their directory of the head (`invalid_path`, `case_conflict`): after `README.md` was deleted and `readme.md` created, restoring `README.md` fails until `readme.md` is deleted. The entries inside a restored directory are not checked.

## File paths

- **Written paths** (commits) follow the write-time rules of the [content format](spec/content-format.md#2-paths) and are stored in NFC. A commit applies them only to the names it creates (the segments of a path that do not exist in the base snapshot); a change that replaces or deletes a file finds it like a lookup and keeps its stored name, and entries carried over from the base snapshot keep their stored bytes.
- **Looked-up paths** (`path` of the tree and file endpoints, of a restore, and of a commit change that replaces or deletes a file) must be valid UTF-8 without `\`, control characters or noncharacters; the server converts them to NFC, checks for empty, `.` and `..` segments and the 255/4096-byte limits, and then looks for the path as sent, byte for byte, and after that for its NFC form. Unassigned code points, the disallowed list and case are not checked.
- **Responses** always contain the stored path, which is NFC for every name written under the write-time rules and can differ from what the client sent (NFC turns `e` + U+0301 into `é` and the CJK compatibility ideograph U+FA10 into U+585A).
- **Lists** of paths are in path order: segment by segment, each segment by its UTF-8 bytes (`a`, `a/x`, `a-b`, `a.txt`).
- **Empty files** are valid: an upload with an empty body stores the empty file.

## Actor references

Every operation is performed by an **actor**: the authenticated caller, and optionally the actor it acts on behalf of. MFGraph records actors as **actor references**, not as IDs of its own. An actor reference is a string that

- is non-empty, valid UTF-8 and at most **255 bytes**;
- contains no control characters (U+0000–U+001F, U+007F–U+009F).

Nothing else is required: actor references are stored exactly as given and compared byte for byte, with no Unicode normalization, no case folding and no check that they are ULIDs (`a` and `a ` are two actors). A host platform passes its own identity strings, for example a worker name, a user name such as `manager`, or an ID such as `@alice:example.com`. In a standalone deployment the actor reference of a principal is the string form of its `principal_uid` (a ULID), and the static tokens of `MFGRAPH_AUTH_TOKENS` map to actor references (`token=alice` and `token=01J...` are both valid).

Responses carry the actor reference in `*_ref` fields (`ActorRef` in the [contract](../contracts/openapi.yaml)), with an optional `*_principal_uid` that stays `null` until a host platform provides ULIDs for its actors. The Go implementation is `internal/actorref`.

A host platform also names the **type** of every actor (`[a-z0-9_-]{1,16}`, for example `human` or `worker`), and actors of different types may have the same reference. MFGraph stores the type next to the reference: a snapshot has `author_type` and, when its author acted on behalf of another actor, `on_behalf_of_ref` and `on_behalf_of_type`; these fields are omitted when they do not apply (standalone deployments have no types). An `Idempotency-Key` is replayed only to the actor that used it, with the same type: the same reference with another type gets `409 idempotency_key_reuse`.
