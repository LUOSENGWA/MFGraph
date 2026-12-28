# API

[English](../api.md) | **简体中文**

REST/JSON，版本化在 `/api/v1` 下。MCP 与 CLI 都是同一 API 的薄适配器。

当前接口以 [OpenAPI 契约](../../contracts/openapi.yaml) 为准。独立部署和[模块模式](../module-mode.md)均支持 M1.0a 的基础接口。0.1.1 增加了断点续传、工作区用量、权限检查、工作流、分支管理、显式快照和租约。后文规划的其他接口以契约中已列出的路径为准。

## 第一个核心切片（M1.0a）

```text
GET    /healthz                                   存活检查（免鉴权）
GET    /readyz                                    就绪检查：db、storage（模块模式另有 outbox）；unicode_version、version
POST   /api/v1/projects                           创建项目（创建者是拥有者）
GET    /api/v1/projects/{project_id}
POST   /api/v1/workspaces                         创建工作区及其 main 分支
GET    /api/v1/workspaces/{workspace_id}          含 main_branch_id
GET    /api/v1/workspaces/{workspace_id}/branches
PUT    /api/v1/workspaces/{workspace_id}/objects  上传一个完整文件（暂存）
PUT    /api/v1/objects/{workspace_id}             同一个上传，放在上传路径 /objects/ 下
POST   /api/v1/workspaces/{workspace_id}/commits  提交文件改动并移动分支
GET    /api/v1/workspaces/{workspace_id}/timeline?branch_id=
GET    /api/v1/snapshots/{snapshot_id}
GET    /api/v1/snapshots/{snapshot_id}/tree?path=
GET    /api/v1/snapshots/{snapshot_id}/file?path=
GET    /api/v1/snapshots/{snapshot_id}/diff?base=
POST   /api/v1/snapshots/{snapshot_id}/restore
```

- **必须连数据库。** 没有数据库（未设置 `MFGRAPH_DB_DSN` 或连不上）时服务照常启动，但 `/readyz` 返回 503，所有业务接口返回 `503 db_unavailable`；没有"无数据库模式"。
- **路径前缀。** 业务接口的默认前缀是 `/api/v1`；`MFGRAPH_API_PREFIX` 可以改到别处（例如 `/files/v1`，这时 `/files/v1/projects` 就是契约里的 `POST /api/v1/projects`），`/healthz` 和 `/readyz` 始终在根路径。其他路径一律返回 JSON 格式的 404；前缀下不规范的路径（`//`、`/./`、`/../`、末尾多出的 `/`）也返回 404，不会重定向。
- **独立部署权限。** 创建项目需要 `write` 权限。创建者是项目及其工作区的唯一拥有者，其他人访问返回 `404 not_found`。
- **模块模式。** 作为宿主平台的模块进程运行时（`MFGRAPH_MODE=module`，见[模块模式](../module-mode.md)），服务监听 Unix domain socket，业务路径在 `/internal/v1/mfgraph` 下；由宿主的代理认证调用者，并通过身份头（操作者、操作者类型、项目，以及可选的"代表谁操作"）连同内部 token、必填的 `<prefix>MFGraph-Capabilities` 和可选的 `<prefix>MFGraph-Quota-Bytes` 传给模块。如果资源属于其他项目，或因其他原因对调用者不可见，模块会像处理不存在的 ID 一样返回 `404 not_found`。工作区只能建在请求所属的项目里，`/projects` 返回 404。0.1.1 的权限检查见[错误](#错误)。
- **模块模式的就绪检查。** `/readyz` 还检查宿主的 outbox 表能否访问（不能访问时返回 503），并报告事件投递的状态：`checks.outbox` 为 `ok`；队首的事件连续失败 5 次或持续失败 5 分钟时为 `stalled`。卡住时服务仍然就绪（200），因为重启或减少流量都解决不了问题；字段 `outbox` 给出 `pending` 和 `oldest_pending_at`，卡住时还有 `stalled_since` 和 `last_error`。见[模块模式](../module-mode.md)。
- **上传路径。** `PUT /api/v1/objects/{workspace_id}` 就是 `PUT /api/v1/workspaces/{workspace_id}/objects` 的上传（响应和错误完全相同），只是路径以 `/objects/` 开头，便于代理按路径前缀给上传单独的大小和时长限制。代理分片使用 `/uploads/` 路径。
- **事件。** 工作区、分支、快照和租约的[事件](../events.md)与对应的变更在同一事务内写入。
- **限制。** 单次上传最多 `MFGRAPH_MAX_UPLOAD_BYTES`（10 GiB；超过返回 `413 file_too_large`，带 `details.max_bytes`，读取请求体之前先按 `Content-Length` 检查）；其他请求的请求体最多 `MFGRAPH_MAX_JSON_BODY_BYTES`（16 MiB；超过返回 `413 request_too_large`，带 `details.max_bytes`，先按 `Content-Length` 检查，超出上限的部分不会被读取）；一次提交最多 `MFGRAPH_MAX_COMMIT_CHANGES` 条改动（10000）；分页列表每页最多 500 条（默认 50）。读取接口的文件路径放在 `path` 查询参数里（编码前最多 4096 字节；百分号编码后的中文路径可达约 12 KB，超过部分代理的上限）。
- **下载。** `GET .../file` 返回 `application/octet-stream`，带 `Content-Disposition: attachment`（文件名以 UTF-8 的 `filename*` 和 ASCII 的 `filename` 后备形式给出）、`X-Content-Type-Options: nosniff`、`ETag`；`If-None-Match` 匹配时返回 304；支持单段 `Range`（206，或 416）。存储对象缺失或损坏时，在发送任何内容之前返回 `410 blob_missing`（`missing_in_storage`）。
- **名称。** 项目名和工作区显示名是自由文本，最多 255 字节（UTF-8），不能含控制字符、非字符、双向控制字符和不可见字符（即路径规则的禁止清单）；项目名不能为空，也不能只有空白。否则返回 `400 invalid_request`。
- **JSON 请求体。** 带 JSON 请求体的 POST 需要发送 `Content-Type: application/json`（参数只允许 `charset=utf-8`；否则返回 `415`，错误码 `invalid_request`，`details.reason` 为 `unsupported_content_type`），请求体必须是单个 JSON 值：值后面除空白外还有内容时返回 `400 invalid_request`。
- **命令行。** `mfg` 是这些接口的薄客户端：`project create`、`workspace create`、`upload`、`commit`、`log`、`ls`、`cat`、`diff`、`restore`（`mfg help`）。它读取 `MFGRAPH_URL`（`http://host:port` 或 `unix:<socket>`）、`MFGRAPH_TOKEN` 和 `MFGRAPH_API_PREFIX`，服务端返回的错误原样输出。

## 工作区、项目历史、恢复与固定快照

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

创建项目提交时传入 `message` 和 `entries`。每个工作区只出现一次，条目包含
`workspace_id`、`snapshot_id`，还可以指定 `branch_id`、`ref_name` 或
`project_node_id`。提交只记录快照引用，文件和各工作区分支保持原样。
项目的 `main` 引用从第 0 代开始。可用 `expected_generation` 或
`parent_commit_id` 指定基线。遇到 `409 project_ref_conflict` 时先读取新的
项目提交，再决定是否重新提交。

设置 `auto_heads: true` 后，条目可省略快照 ID，服务会依次读取指定分支或
工作区的主分支。省略 `entries` 表示选择所有活跃工作区。结果标为
`consistency: observed`。`as_of_event_seq` 表示采集结束时已提交的事件序号。
两次读取之间分支可能变化。

列表与时间线按创建时间倒序排列。条目摘要仅含工作区和快照 ID，完整信息见提交详情。
使用 `next_cursor` 继续翻页，直到该字段消失。页面按 4096 条引用控制大小，
单个提交始终完整返回。差异按工作区汇总新增、移除、变更和未变更的成员。
所有成员共享文件条数上限，结果只含元数据。可查看整体和各成员的 `truncated`。

恢复时传入 `project_commit_id`。省略 `workspaces` 会选择全部条目。
如需部分恢复，传入非空且无重复的工作区 ID 列表。服务拒绝空值、未知字段和重复字段。
创建操作前检查全部选中工作区的读写权限。锁凭据只作用于所属工作区。
每次移动分支前复核租约和分支代数，并用 `pre_restore` 快照保留原分支内容。
项目引用保持不变。

即使收到 HTTP 200，也要查看 `status` 和 `entries`。缺失快照或对象的成员会记录
`snapshot_missing` 或 `blob_missing`，已完成的成员保持成功。断线后用相同请求体和
`Idempotency-Key` 续跑。若结果是 `partial` 或 `failed`，先检查当前分支并处理冲突，
再用新键向 `/retry` 发起无请求体的 POST。只有失败成员会按最新分支代数重试。

固定快照时提供非空的 `reason`（UTF-8 编码最多 255 字节），可以设置未来的
RFC 3339 时间 `expires_at`。固定快照不会增加访问权限。列出有效 Pin 需要读权限，
创建和释放自己的 Pin 需要写权限，释放其他操作者的 Pin 需要管理权限。

## Workstream / branch

```text
POST   /api/v1/workspaces/{workspace_id}/workstreams
GET    /api/v1/workspaces/{workspace_id}/workstreams
POST   /api/v1/workstreams/{workstream_id}/archive
POST   /api/v1/workspaces/{workspace_id}/branches
GET    /api/v1/workspaces/{workspace_id}/branches
DELETE /api/v1/workspaces/{workspace_id}/branches/{branch_id}
```

创建工作流时提交 `display_name` 和可选的 `scope_node_id`，服务端同时创建
`workstreams/<id>/main`。创建分支时提交 `branch_name`，可指定 `workstream_id`、
`from_snapshot_id`。省略起点时沿用工作区 main 当前指向的快照。
分支名在所属工作流或工作区根范围内按 Unicode 大小写折叠检查唯一性。
归档工作流会使其所有分支只读，历史快照仍可读取。main 不能单独删除。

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

`POST .../snapshots` 可导入 `root_manifest.files`，每项包含 `path`、`hash` 和可选的
`mode`、`size_bytes`。服务端验证文件内容及可选的 `root_tree_hash`。导入时可以
不指定分支。只想保存当前状态时，提交非空分支的 `branch_id`，将 `trigger_kind`
设为 `checkpoint`，省略 `root_manifest`。默认触发类型为 `manual`。

默认保留分支指向。只有设置 `move_branch=true` 并提供匹配的 `expected_generation`
才会移动分支。省略 `parent_ids` 会继承当前 head。移动非空分支时，首个父快照
必须是当前 head。先记录 `snapshot_created`，移动分支时再记录 `branch_updated`。

## 上传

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

0.1.1 在两种部署模式下支持续传。初始化传入 `path`、`size_bytes`，
可选 `checksum_sha256`、`part_size_bytes` 和 `chunking`。默认布局为 `whole`，
超过 64 MiB 可以指定 `fixed`。文件上限默认 10 GiB，每片默认 16 MiB。
返回 `part_size`、`total_parts`、`mode`、到期时间及首批 URL。

每片使用 PUT 发送原始字节。只有相对路径的代理地址需要身份凭据。
预签名地址最长有效 15 分钟，只允许写入一个临时对象。查询进度返回缺片和已校验
字节数。完成时按顺序提交片号及 ETag。直传按版本固定每片，按连续前缀校验并由
存储端组装。未主动查询进度时，完成请求需等待剩余分片校验。代理按原始字节流式
组装并计算 SHA-256。完成仅登记暂存内容，重发相同清单返回同一结果。

上传会话仅限创建它的主体和身份类型访问，且需要 `write`。查询工作区用量需要 `read`。
首批最多返回 16 个地址。向 `POST /uploads/{upload_id}/parts` 提交 `part_numbers`
可重新申请地址，每次 1 到 100 个不重复的片号，从 1 开始。`fixed` 每片 4 到 16 MiB，
最后一片可更短。空文件用 `{"parts":[]}` 完成。

清单冻结后，改用另一份清单会返回 409。整文件摘要不符时可替换分片后重新完成。
分片丢失时查询进度，只补传缺片。过期返回 `410 upload_expired`。接收请求体超时
返回 408，`details.reason` 为 `upload_timeout`。上传、校验进度查询和完成共享并发
上限，收到 429 后按 `Retry-After` 等待再试。

工作区在初始化时预留额度，完成后按整文件哈希去重结算，取消或到期释放预留。
超额返回 413，账本缺失返回 503。不限额时省略额度字段。会话有效期
`MFGRAPH_UPLOAD_SESSION_TTL` 默认 24h，接收超时 `MFGRAPH_UPLOAD_TIMEOUT` 默认
1h，进程上传和树操作并发数 `MFGRAPH_UPLOAD_CONCURRENCY`、`MFGRAPH_TREE_CONCURRENCY`
各默认 8。独立部署可用 `MFGRAPH_ACTOR_GRANTS` 提供从主体引用到逗号分隔能力的 JSON
映射。原有令牌默认可读写本人项目，管理权限需显式配置。

## 锁

```text
GET    /api/v1/workspaces/{id}/locks
POST   /api/v1/workspaces/{id}/locks
POST   /api/v1/locks/{lock_id}/takeover
POST   /api/v1/locks/{lock_id}/renew
DELETE /api/v1/locks/{lock_id}
POST   /api/v1/locks/{lock_id}/break-glass
```

租约跨分支生效，由数据库计时。申请时必须显式传 `path_prefix`，空字符串
`""` 表示整个工作区。前缀按 NFC 规范化，按完整路径段判断是否重叠。
`shared` 可与其他共享租约共存，`exclusive` 与相同、祖先或后代路径上的任何租约互斥。
默认有效期 1800 秒，可通过正整数 `ttl_seconds` 指定。

提交、恢复、显式快照和完成上传遇到受保护的路径时，请同时传
`X-MFGraph-Lock-Id` 和 `X-MFGraph-Fencing-Token`。每次写入只允许一对凭据。
需要不同租约时拆分请求。没有重叠租约时可以省略这两个头。缺少所需的租约时
返回 `409 lock_conflict`，含冲突的 `lock_id` 和 `path_prefix`。错误或已撤销的
凭据返回 `409 stale_fencing`，持有者出示已过期的凭据返回 `410 lock_expired`。
完成上传遇到冲突时，先取得有效凭据，再用相同分片清单重试。冻结后仍会在结算前复查。

续租时用请求头或 JSON 字段 `fencing_token` 传入原令牌，两处同时传值时必须一致。
释放时必须传令牌头，缺失返回 400。用原凭据重复释放返回 204。接管和强制释放
需要 admin 和非空的 `reason`。接管会发放新的锁 ID 和令牌。列表和事件均不含令牌。

## Merge（可选模块）

```text
POST   /api/v1/workspaces/{id}/merges
GET    /api/v1/merges/{id}
GET    /api/v1/merges/{id}/conflicts
POST   /api/v1/merges/{id}/resolve
POST   /api/v1/merges/{id}/complete
POST   /api/v1/merges/{id}/abort
```

## 请求头

```text
Authorization: Bearer <token>        独立部署；模块模式改用身份头（见 module-mode.md）
Idempotency-Key: <ulid>
If-Match: <generation>
X-Request-Id: <ulid>
X-Workflow-Id: <optional>
X-Task-Id: <optional>
X-Correlation-Id: <optional>
```

## 错误

所有错误都使用同一种扁平结构：`{"code": "...", "message": "...", "request_id": "...", "details": {...}}`。错误码：`invalid_request`（400）、`unauthenticated`（401）、`capability_denied` 或 `forbidden`（403）、`not_found`（404）、`conflict`、`idempotency_key_reuse`、`lock_conflict` 与 `stale_fencing`（409）、`upload_expired`、`blob_missing` 与 `lock_expired`（410）、`precondition_failed`（412）、`quota_exceeded`、`file_too_large` 与 `request_too_large`（413）、`invalid_path` 与 `unsupported_format`（422）、`rate_limited`（429）、`internal`（500）、`not_implemented`（501）、`storage_unavailable` 与 `db_unavailable`（503）。

[0.1.1 模块升级契约](../module-mode.md#upgrade-contract-for-011)规定按以下顺序检查。

| 条件 | 响应 |
|---|---|
| `<prefix>MFGraph-Capabilities` 请求头缺失、重复出现、格式无效，或权限列表中有未知项或重复项 | `401 unauthenticated` |
| 凭证有效，但资源不存在、属于其他项目或因其他原因对调用者不可见 | `404 not_found` |
| 凭证有效且资源可见，但调用者缺少执行该操作所需的权限 | `403 capability_denied` |

`invalid_path` 错误的 `details.kind` 说明违反了哪条规则，取值见[契约](../../contracts/openapi.yaml)中的 `PathErrorKind` 枚举。只有在单一违规时，这个类别才是确定的。

第一个核心切片的其他 `details`：

| 错误码 | `details` |
|---|---|
| `invalid_request`（400） | `reason`：`checksum_mismatch`（上传）、`no_changes`（提交或恢复后树没有变化）、`too_many_changes`（带 `max_changes`）、`not_a_directory`（对文件列目录）、`not_a_file`（下载目录）、`invalid_cursor`（`cursor` 不是同一列表某一页的 `next_cursor`） |
| `conflict`（409） | `current_generation`（`expected_generation` 已过期），或 `reason`：`path_not_found`（删除的路径不是文件）、`in_progress`（相同 `Idempotency-Key` 的请求还在执行） |
| `blob_missing`（410） | `hashes`，以及 `reason`：`not_uploaded`（从未上传到这个工作区）或 `missing_in_storage`（上传过，但对象已丢失） |
| `file_too_large`（413） | `max_bytes` |
| `request_too_large`（413） | `max_bytes`（上传以外的请求的请求体） |
| `db_unavailable` / `storage_unavailable`（503） | 依赖未配置时 `reason` 为 `not_configured`；`/readyz` 另带 `check`。`db_unavailable` 的 `reason` 为 `lock_timeout`（MySQL 与 seekdb 的 1205 错误）或 `deadlock`（MySQL 的 1213 错误；seekdb 把死锁报告为锁等待超时）时带 `Retry-After: 1`：并发请求占着这次请求需要的行，没有做任何改动，原样重试即可 |

`Idempotency-Key` 保留 24 小时。使用它的第一个请求还在执行时，重复请求得到 `409 conflict`，`reason` 为 `in_progress`。第一个请求持有这个 key 的时间是 `MFGRAPH_IDEMPOTENCY_LEASE`（60 秒）：超过之后，重复请求会接管这个 key 并执行；第一个请求如果还在执行，会以 `409 conflict` 失败，不做任何改动。因此即使服务在请求中途停止，同一改动也最多执行一次。

提交新建的名字要和基准快照里该目录已有的名字做冲突检查，包括同一请求中另一条改动要删除的名字：只改名字的大小写，或者把文件改成目录，需要两次提交。

按 `path` 恢复时，恢复给 head 增加的名字视为新建的名字：head 的对应目录里没有按字节完全相同的名字时的恢复名字，以及它上面 head 中不存在的每个目录。它们不能与 head 中所在目录的其他名字有相同的大小写折叠键（`invalid_path`，`case_conflict`）：`README.md` 被删除、之后又新建了 `readme.md`，那么在删除 `readme.md` 之前，恢复 `README.md` 会失败。恢复出的目录里面的条目不检查。

## 文件路径

- **写入的路径**（提交）按[内容格式](../spec/zh-CN/content-format.md#2-路径)的写入时规则检查，以 NFC 形式保存。提交只对它新建的名字（路径中在基准快照里不存在的段）执行这些规则；替换或删除文件的变更像查找一样定位文件，并保留它存储时的名字；从基准快照带过来的条目保留存储时的字节。
- **用于查找的路径**（目录、文件接口和 restore 的 `path`，以及替换或删除文件的提交变更的 `path`）必须是合法 UTF-8，不含 `\`、控制字符和非字符；服务端把它转为 NFC，检查空段、`.` 段、`..` 段和 255/4096 字节上限，然后先按客户端发送的原样字节查找，再按 NFC 形式查找。不检查未分配码位、禁止清单和大小写。
- **响应**里的路径总是存储时的形式；凡是按写入时规则写入的名字都是 NFC，可能与客户端发送的不同（NFC 会把 `e` + U+0301 变成 `é`，把 CJK 兼容表意字 U+FA10 变成 U+585A）。
- **路径列表**按路径顺序排列：逐段比较，每段按 UTF-8 字节比较（`a`、`a/x`、`a-b`、`a.txt`）。
- **空文件合法**：请求体为空的上传保存一个空文件。

## 身份引用（actor reference）

每个操作都由一个**操作者（actor）**执行：认证后的调用者，另可附带它所代表的操作者。MFGraph 记录操作者时用**身份引用**，而不是自己的 ID。身份引用是满足以下条件的字符串：

- 非空、合法 UTF-8，至多 **255 字节**；
- 不含控制字符（U+0000–U+001F、U+007F–U+009F）。

除此之外没有其他要求：身份引用按原样保存、按字节比较，不做 Unicode 规范化、不做大小写折叠，也不检查是否为 ULID（`a` 与 `a ` 是两个操作者）。宿主平台传入它自己的身份字符串，例如 worker 名、`manager` 这样的用户名，或 `@alice:example.com` 这样的 ID。独立部署时，一个 principal 的身份引用就是其 `principal_uid`（ULID）的字符串形式；`MFGRAPH_AUTH_TOKENS` 的静态 token 映射到身份引用（`token=alice` 与 `token=01J...` 都合法）。

响应里用 `*_ref` 字段携带身份引用（[契约](../../contracts/openapi.yaml)中的 `ActorRef`），另有可选的 `*_principal_uid`，在宿主平台为其操作者提供 ULID 之前保持 `null`。Go 实现在 `internal/actorref`。

宿主平台还会给出每个操作者的**类型**（`[a-z0-9_-]{1,16}`，例如 `human`、`worker`），不同类型的操作者可能同名。MFGraph 把类型和身份引用存在一起：快照有 `author_type`，作者代表别人操作时还有 `on_behalf_of_ref` 和 `on_behalf_of_type`；不适用时这些字段省略（独立部署没有类型）。`Idempotency-Key` 只会对用过它的同一个操作者（同一类型）回放：同名但类型不同时返回 `409 idempotency_key_reuse`。
