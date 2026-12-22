# Storage

[English](storage.md) | [简体中文](zh-CN/storage.md)

## Selecting a backend

Use `MFGRAPH_BLOB_BACKEND=posix` (default) or `s3`. To configure an S3
bucket, supply `MFGRAPH_S3_ENDPOINT`, `MFGRAPH_S3_BUCKET`, `AWS_REGION`,
`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and optionally `AWS_SESSION_TOKEN`
through the service environment. The adapter uses static credentials read
at startup. It does not load AWS profiles, assume IAM roles, exchange web
identity tokens or refresh temporary credentials. To rotate credentials,
update the environment and restart the service before any session token
expires. Keep credentials and signed links private.

Keep both the original POSIX root and the same endpoint and bucket available
during a switch. Existing workspaces retain their binding. An unavailable
binding yields HTTP 503. Changing the default affects new workspaces.

### S3 readiness and writes

At startup, the server writes a probe object, reads a byte range, checks
version and multipart support, and cleans up the probe. Concurrent
`/readyz` requests share a check. A successful S3 result is reused for five
seconds, so an outage can take up to five seconds to appear in readiness.
Failures are retried on the next poll. Explicit capability checks and POSIX
readiness run without this cache.

When the entire input fits in 64 KiB, the adapter checks the length and
SHA-256 before issuing a single PUT to the final key. This includes small
tree nodes. Larger streams use a private temporary object, or a local
scratch file on single-PUT backends. An interrupted stream fails before
publication. The 64 KiB buffer is independent of the small-file pack threshold.

Direct uploads require versioning and presigning. The service needs
`s3:ListBucketVersions` on the bucket plus `s3:GetObjectVersion` and
`s3:DeleteObjectVersion` for private staging objects. Keep these permissions
server-side. Each signed PUT targets one part for at most 15 minutes.
Progress follows the current version even when a replacement has the same
ETag. Once completion freezes the manifest, assembly uses the pinned
versions. If a pinned version is permanently removed, poll for missing
parts and upload them again. Retain versions used by active sessions.
Completion, cancellation and expiry trigger cleanup. A background worker
retries unfinished cleanup.

Keep recorded versions available while referenced. When a commit packs a
staged file, it reads the recorded version even if a delete marker hides
the current key. Download links for whole files last at most 15 minutes.
POSIX, packs and multi-part layouts use authenticated file reads.

Run `make test-s3` with a disposable service from `deploy/compose.storage-test.yml`
and the development MySQL instance. The suite creates and removes test buckets.

## Content layouts in 0.1.1

A snapshot always identifies a file by the SHA-256 of its original bytes.
A whole-file upload writes one extent. A pre-0.1.1 row without a layout
keeps its original object key. A missing explicit layout yields `410 blob_missing`.

At commit, newly staged whole files up to `MFGRAPH_SMALL_FILE_BYTES`
(default 1 MiB, accepted range 1 byte to 16 MiB) are sorted by digest and
written to uncompressed workspace packs. `MFGRAPH_PACK_BYTES` sets the target
(default 64 MiB, range 64–256 MiB). The final pack may be smaller. Empty
files remain whole. A branch conflict rolls back all pack metadata.

Fixed layouts store one independent object per 4–16 MiB chunk, with a
possibly shorter last chunk. A Range is relative to the logical file.
Packed reads verify only the selected file slice. Fixed reads verify one
chunk at a time. Neither path exposes a shared object's unrestricted URL.

## BlobStore interface

```text
Put / PutIfAbsent / Get / GetRange / Stat / Delete / List / Copy
MultipartInit / MultipartPutPart / MultipartComplete / MultipartAbort
PresignPut / PresignGet
Capabilities
```

The first core slice implements `PutIfAbsent`, `PutStream`, `Get` (with ranges), `Stat` and `Delete` (`internal/ports`), in memory for tests and on a POSIX file system (`internal/blob/posix`):

- an object is the file `<root>/<storage prefix>/<key>`; keys with empty, `.` or `..` segments, backslashes or NUL bytes are refused;
- a put writes a temporary file on the same file system (`.tmp-*.part`, created with `O_EXCL`), fsyncs it, renames it to its final name and fsyncs the directory (and the parents of new directories) before it returns. A put that finds the object, or a directory on its way, already there (possibly written a moment ago by a concurrent put) fsyncs the object's directory, and the parent of every directory the process has not handled before, before it returns too;
- `PutStream` hashes an upload while it writes it; the key follows from the hash, so the bytes are written once and renamed, and memory use does not grow with the size; a size limit or a checksum mismatch stores nothing;
- objects are content-addressed: an existing object of the expected size is kept; one of another size, or one that cannot be examined, is treated as damaged and replaced atomically, with a warning in the log (a background audit of full hashes comes later). A download checks the size of the stored object before it starts: a missing or damaged object gives `410 blob_missing` and a warning, never a truncated response.

Tree nodes go through the tree store (`internal/treestore`), which keeps the zstd-compressed canonical bytes in the same blob store under `tree/<hh>/<hex>.json.zst`.

## Adapter tiers

| Adapter | v1 | Notes |
|---|---|---|
| S3-compatible (AWS S3, RustFS, MinIO, Ceph RGW, R2, B2, OSS S3 mode, IBM COS, Oracle S3) | ✅ first-class | multipart, presign, range; capability probe |
| POSIX (local/NFS) | ✅ first-class | temp file + atomic rename; no multipart; DB lease for locks |
| Azure Blob | planned | native block blob/SAS; do not force S3 gateway |
| GCS | planned | native resumable upload/signed URL |
| WebDAV | optional | no standard multipart |
| HDFS / CIFS/SMB | not first-class | semantics/locking differ |

## RustFS vs POSIX

| Dimension | RustFS (S3-compatible) | POSIX (local/NFS) |
|---|---|---|
| API | S3 REST | file path |
| Large files | multipart, presign, range | temp file/merge, pread |
| Atomicity | object PUT; no directory rename | same-directory rename |
| Directories | flat key prefixes | real directories/inodes |
| Locks | no file locks; DB lease | local flock; NFS locks unreliable |
| Scale | multi-node/HA/cloud | single node; shared FS for HA |
| Fit | shared/HA/K8s | single-node/air-gap/dev |

## Content layout

```text
<storage_prefix>/                   # default: tenants/<tenant_id>/projects/<project_id>/workspaces/<workspace_id>
  objects/<hh>/<sha256>             # whole-file content (frozen)
  tree/<hh>/<sha256>.json.zst       # tree nodes: zstd of the canonical bytes (frozen)
  chunks/<sha256>                   # SHA-256 of one fixed chunk
  packs/<sha256>.pack               # SHA-256 of the uncompressed pack
  uploads/<upload_id>/              # private session parts
  derived/<source_hash>/<kind>/
  trash/<yyyy>/<mm>/
```

The storage prefix is fixed when the workspace is created; the database stores keys relative to it. The key rules are specified in the [content format specification](spec/content-format.md#4-storage-keys).

## Commit protocol

1. Stage immutable content and record the whole-file SHA-256.
2. Check the referenced objects and write the changed tree nodes. The root node is the manifest.
3. Write immutable packs for eligible staged files.
4. In one database transaction, advance the branch by compare-and-swap, insert the snapshot and parents, switch staged extents, index the published slices, mark blobs live and append outbox events.

If another commit has already made a blob live, `SetExtents` returns `false`
and the blob keeps its existing layout. Only newly published slices enter
the index, at their original byte offsets. The pack's bytes, size and hash
stay unchanged. Identical pack bytes can serve different file boundaries
under the same pack ID.

If no slice is published, the transaction skips both `packs` and `chunks`
for that pack. A failed transaction also leaves no new metadata. A writer
never deletes the object on either path because another snapshot may use
it. Only a fully unreferenced pack is eligible for garbage collection after
the grace period.

There is no distributed transaction across DB and object storage. A commit is a **file/version correlation point**; workflow refs are observed, not transactional.

## Locks

- `exclusive` for binary/large files; `shared` for read-only inputs; shared locks may coexist, exclusive ones are mutually exclusive (helper table `lock_exclusive_active`);
- TTL + heartbeat + fencing token; the holder capability is the **lock_id**, not the principal;
- lease expiry is compared against **DB time** (`NOW(6)`), and lock acquire/takeover commit share the `workspace_fencing` row lock (serialization point);
- expired writer commits get 409; break-glass is admin-only and audited;
- commits carry `expected_generation`; a commit based on an outdated branch head returns 409 `conflict` — retries never silently overwrite.

## Garbage collection

- v1 **never deletes committed snapshots**: every committed snapshot is a root, so GC only reclaims orphans, staged objects and trash;
- two phases: **mark (DB) → sweep (object store)** with a 24h grace period; objects younger than the grace window are never deleted;
- bucket versioning is enabled by default: the sweeper deletes **specific version ids** (a plain `DELETE` only adds a delete marker); the grace window doubles as an undelete window; noncurrent versions expire after 30 days;
- GC never crosses workspaces; `gc_state` (one row per workspace) holds the watermark and the mutex;
- packs are not compressed in v1; range reads map directly to `offset/length`.
