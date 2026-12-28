# 存储

[English](../storage.md) | **简体中文**

## 选择存储后端

`MFGRAPH_BLOB_BACKEND` 默认取 `posix`，也支持 `s3`。通过进程环境提供
`MFGRAPH_S3_ENDPOINT`、`MFGRAPH_S3_BUCKET`、`AWS_REGION`、`AWS_ACCESS_KEY_ID`、
`AWS_SECRET_ACCESS_KEY` 和可选的 `AWS_SESSION_TOKEN`。适配器只使用启动时读取的静态凭证。
它不会加载 AWS 共享配置文件、自动获取 IAM 角色凭证、交换 Web Identity 令牌或刷新临时凭证。
轮换凭证时需更新环境变量并重启服务。使用会话令牌时，请在过期前完成轮换。妥善保管凭证和签名链接。

切换默认值只影响新工作区。保留原 POSIX 根目录以及相同的端点与桶配置，
已有工作区按原绑定读写，绑定不可用时返回 HTTP 503。

### S3 就绪检查与写入

服务启动时会写入探测对象、读取指定字节范围、检查版本和分片上传能力，并清理探测对象。
并发的 `/readyz` 请求共享一次检查。S3 探测成功后，结果会复用 5 秒，故障在就绪状态中可能延迟最多 5 秒才体现。
检查失败后，下次轮询立即重试。显式能力检查和 POSIX 就绪检查不使用此缓存。

完整输入不超过 64 KiB 时，适配器先校验长度和 SHA-256，再用一次 PUT 写入最终对象键。
小型树节点也走这条路径。更大的流先写入私有临时对象，仅支持单次 PUT 的后端则使用本地临时文件。
输入异常中断时不会发布对象。64 KiB 缓冲上限与小文件打包阈值相互独立。

仍有引用的版本必须保留。提交时打包暂存文件会读取已登记的对象版本，即使当前键被删除标记遮住也能读取。
整文件的下载签名最长有效期为 15 分钟。POSIX、pack 和多段文件通过授权代理读取。

直传要求在私有暂存前缀启用版本管理及预签名。存储账号需能列举桶内对象版本
（`s3:ListBucketVersions`），读取和清理指定版本（`s3:GetObjectVersion`、
`s3:DeleteObjectVersion`）。这些权限只授予服务端。每个上传地址仅允许向指定
分片写入，最长有效 15 分钟。冻结清单前使用最新版本，即使替换后的 ETag 相同。
冻结后继续使用已固定的版本。若该版本被永久删除，客户端可查询进度并重传缺片。
保留活跃会话引用的版本。完成、取消和过期都会触发清理，后台任务重试未完成的清理。

在隔离环境中启动
`deploy/compose.storage-test.yml` 的一个测试服务和开发用 MySQL，然后运行
`make test-s3`。测试自动创建和清理临时桶。

## 0.1.1 内容布局

快照以整文件原始字节的 SHA-256 标识内容。整文件上传登记一个分段。
旧版本没有布局的记录仍按原对象键读取。新布局缺失时返回 `410 blob_missing`。

提交时将新增、非空、大小不超过 `MFGRAPH_SMALL_FILE_BYTES` 的暂存整文件按哈希排序，写入工作区的无压缩 pack。阈值默认 1 MiB，可设为 1 字节至 16 MiB。`MFGRAPH_PACK_BYTES` 默认 64 MiB，可设为 64–256 MiB，最后一包可不满。分支更新冲突时回滚全部 pack 元数据。

固定分片各自存成独立对象，每片 4–16 MiB，末片可更短。Range 相对逻辑文件计算。读取时只校验包中目标文件对应的字节，固定分片每次校验一片，禁止暴露共享对象的完整下载地址。

## BlobStore 接口

```text
Put / PutIfAbsent / Get / GetRange / Stat / Delete / List / Copy
MultipartInit / MultipartPutPart / MultipartComplete / MultipartAbort
PresignPut / PresignGet
Capabilities
```

第一个核心切片实现了 `PutIfAbsent`、`PutStream`、`Get`（支持范围读取）、`Stat` 和 `Delete`（`internal/ports`），有测试用的内存实现和 POSIX 文件系统实现（`internal/blob/posix`）：

- 每个对象是文件 `<root>/<存储前缀>/<key>`；含空段、`.`、`..`、反斜杠或 NUL 字节的 key 一律拒绝；
- 写入先在同一个文件系统上建临时文件（`.tmp-*.part`，用 `O_EXCL` 创建），fsync 之后 rename 到最终位置，再 fsync 所在目录（新建目录时也 fsync 其上级），然后才返回。写入时如果发现对象或路径上的目录已经存在（可能是并发写入刚刚写的），同样先 fsync 对象所在目录，以及本进程尚未处理过的每级目录的上级，再返回；
- `PutStream` 边写边计算上传内容的 hash，key 由 hash 决定，所以内容只写一次、最后 rename，内存占用不随文件大小增长；超过大小上限或校验和不符时什么都不保存；
- 对象按内容寻址：key 上已有大小相符的对象就保留；大小不符或无法检查的对象当作损坏，原子替换为新内容，并记录一条警告日志（全量 hash 的后台巡检以后再做）。下载开始前先检查存储对象的大小：对象缺失或损坏时返回 `410 blob_missing` 并记录警告，不会返回被截断的内容。

树节点通过 tree store（`internal/treestore`）存取：它把 zstd 压缩后的 canonical 字节存在同一个 BlobStore 的 `tree/<hh>/<hex>.json.zst` 下。

## 适配器分层

| 适配器 | v1 | 说明 |
|---|---|---|
| S3 兼容（AWS S3、RustFS、MinIO、Ceph RGW、R2、B2、OSS S3 模式、IBM COS、Oracle S3） | ✅ 一等 | multipart、presign、range；能力探测 |
| POSIX（本地/NFS） | ✅ 一等 | 临时文件 + 原子 rename；无 multipart；锁走 DB 租约 |
| Azure Blob | 计划中 | 原生 block blob/SAS；不强制走 S3 网关 |
| GCS | 计划中 | 原生 resumable upload/signed URL |
| WebDAV | 可选 | 无标准 multipart |
| HDFS / CIFS/SMB | 非一等 | 语义/锁差异大 |

## RustFS 与 POSIX 对比

| 维度 | RustFS（S3 兼容） | POSIX（本地/NFS） |
|---|---|---|
| API | S3 REST | 文件路径 |
| 大文件 | multipart、presign、range | 临时文件/合并、pread |
| 原子性 | 对象 PUT；无目录 rename | 同目录 rename |
| 目录 | 扁平 key 前缀 | 真实目录/inode |
| 锁 | 无文件锁；DB 租约 | 本地 flock；NFS 锁不可靠 |
| 规模 | 多节点/HA/云 | 单节点；HA 需共享文件系统 |
| 适用 | 共享/HA/K8s | 单机/隔离网/开发 |

## 内容布局

```text
<storage_prefix>/                   # 默认：tenants/<tenant_id>/projects/<project_id>/workspaces/<workspace_id>
  objects/<hh>/<sha256>             # 整文件内容（已冻结）
  tree/<hh>/<sha256>.json.zst       # 树节点：规范字节的 zstd 压缩（已冻结）
  chunks/<sha256>                   # 单个固定分片的 SHA-256
  packs/<sha256>.pack               # 未压缩 pack 的 SHA-256
  uploads/<upload_id>/              # 会话私有分片
  derived/<source_hash>/<kind>/
  trash/<yyyy>/<mm>/
```

存储前缀在创建 workspace 时确定，之后不变；数据库只保存相对于它的 key。key 规则见[内容格式规范](../spec/zh-CN/content-format.md#4-存储-key)。

## 提交协议

1. 暂存不可变内容对象，记录整文件的 SHA-256。
2. 检查引用的对象，写入有变化的树节点。根节点就是 manifest。
3. 将符合条件的暂存文件写入不可变的 pack。
4. 在同一个数据库事务中用 CAS 推进分支，写入快照及父快照关系，切换暂存文件的 extent，为本次发布的切片登记索引，将 blob 标记为 live，并追加 outbox 事件。

如果其他提交已经将某个 blob 标记为 live，`SetExtents` 会返回 `false`，该文件沿用已有布局。
本次只为新发布的切片登记索引，保留原始字节偏移。pack 的内容、大小和哈希均不变。
不同的文件组合如果产生完全相同的字节，可以共用同一个 pack ID，并各自保留切片索引。

如果某个 pack 没有新发布的切片，事务就跳过该包的 `packs` 和 `chunks` 写入。
事务失败时也不会留下新增元数据。这两种情况下，其他快照仍可能使用该对象，因此提交方不会立即删除它。
只有整个 pack 都没有引用且已过宽限期时，GC 才能回收它。

DB 与对象存储之间没有分布式事务。一次提交是**文件/版本关联点**；workflow 引用是观察值，不是事务参与者。

## 锁

- 二进制/大文件用 `exclusive`；只读输入用 `shared`；共享锁可并存、独占锁互斥（辅助表 `lock_exclusive_active`）；
- TTL + 心跳 + fencing token；持有凭据是 **lock_id**，不是 principal；
- 租约过期判定用 **DB 时间**（`NOW(6)`）；acquire/接管与提交共用 `workspace_fencing` 行锁（串行化点）；
- 过期写者的提交返回 409；break-glass 仅管理员可用，且必须审计；
- 提交携带 `expected_generation`；基于过期分支 head 的提交返回 409 `conflict`——重试绝不静默覆盖。

## 垃圾回收

- v1 **不删除任何已提交快照**：所有已提交快照都是根，GC 只回收孤儿、暂存与 trash；
- 两段式：**mark（DB）→ sweep（对象存储）**，24h grace；创建后未过 grace 的对象一律不删；
- 默认启用 bucket versioning：sweep 删除**具体 version id**（普通 `DELETE` 只加删除标记）；grace 期同时是撤消窗口；非当前版本 30 天后过期；
- GC 不跨 workspace；`gc_state`（每 workspace 一行）提供水位与互斥；
- v1 pack 不压缩；Range 直接映射 `offset/length`。
