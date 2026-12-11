# TLA+ 形式化模型

这里放阶段 4、阶段 6、阶段 7、阶段 10、阶段 11、阶段 12、阶段 13、阶段 14 与
阶段 15 的核心不变量模型。模型是对 Go 实现的**抽象建模**，不是从代码自动抽取：每个动作都对应一个具体
函数/事务边界，阶段 4 的映射见 [docs/quality/phase4-formal.md](../docs/quality/phase4-formal.md)，
I3/I14 的补充映射见 [docs/quality/phase6-formal.md](../docs/quality/phase6-formal.md)，
I18 审计 outbox 的提交后路径补充映射见
[docs/quality/phase7-formal.md](../docs/quality/phase7-formal.md)，I16 备份/恢复
完整性的补充映射见
[docs/quality/phase10-formal.md](../docs/quality/phase10-formal.md)，I4 创建唯一
与 I15 oracle 排序的补充映射见
[docs/quality/phase11-formal.md](../docs/quality/phase11-formal.md)，A2 事务内捕获
之后的 captured/fallback 两模式映射见
[docs/quality/phase12-formal-audit.md](../docs/quality/phase12-formal-audit.md)，
I17 SSRF 策略的保存/取回/重定向/拨号分层映射见
[docs/quality/phase13-formal-ssrf.md](../docs/quality/phase13-formal-ssrf.md)，
I21 搜索等价与 I22 FTS 索引一致性的映射、反例与边界见
[docs/quality/phase14-formal-search.md](../docs/quality/phase14-formal-search.md)，
I19 记录 ID 与 I24 批量导入等价的映射、反例与边界见
[docs/quality/phase15-formal-import-id.md](../docs/quality/phase15-formal-import-id.md)。

## 模型与不变量

| 模型                | 对应实现                                                                                                                                                                       | 检查的不变量                                                                                                                                                                            |
| ------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `tla/Token.tla`     | `internal/domain/token`、`infra/sqlite/token_*`                                                                                                                                | 供应量 = Σ 余额；余额非负；类型边界                                                                                                                                                     |
| `tla/Create.tla`    | `domain/token/service_queries.go`、`infra/sqlite/token.go`                                                                                                                     | I4：每个 token id 至多成功创建一次；重复 create 不写 supply/余额；创建事务原子                                                                                                          |
| `tla/Nonce.tla`     | `infra/events/replay.go`                                                                                                                                                       | 每 (token, owner) 的 nonce 连续、唯一、不重号                                                                                                                                           |
| `tla/Voting.tla`    | `app/votingapp`、`infra/sqlite/voting*`、`session_vote_claims`                                                                                                                 | claims 与 ballots 一致；每 voter/session 一张票；tally 等于选票数；draft 无选票；End 后选票集冻结                                                                                       |
| `tla/Ledger.tla`    | `infra/blockchain/block.go`、`load.go`                                                                                                                                         | 高度连续、prev/hash 链接、内存与持久化一致                                                                                                                                              |
| `tla/NFT.tla`       | `domain/nft/service.go`、`sqlite/nft.go`                                                                                                                                       | 单一 owner；burn 后保留历史；操作计数                                                                                                                                                   |
| `tla/Allowance.tla` | `domain/token/service_approve.go`、`service_transfer.go`、`infra/sqlite/token_approvals.go`                                                                                    | I3：0 <= allowance <= MaxInt64；approve 覆盖、增减饱和、transferFrom 条件扣减                                                                                                           |
| `tla/Integrity.tla` | `infra/blockchain/load.go`、`chain_verify.go`                                                                                                                                  | I14：加载链全部通过校验；摘要未重写的篡改行在 Load 时被拒绝                                                                                                                             |
| `tla/Outbox.tla`    | `infra/events/transaction_bus.go`、`event_store.go` 的 `RecordInTx`、`handlers.go`、`outbox.go`；`domain/token/service_*.go` 的事务内捕获（默认）与提交后发布（fallback）      | I18：captured 模式 committed ⇒ 原子可见（CommittedAudited）；两种模式都无幻影、无重复；fallback 模式入 outbox 后不静默丢失、捕获后最终可见（弱公平 + 最终投递成功）、双失败允许丢失     |
| `tla/Backup.tla`    | `infra/backup/restore.go`、`verify.go`、`service.go`、`files.go`                                                                                                               | I16：成功恢复的 live 字节 = 校验通过字节；失败恢复回滚到 pre-restore 内容且无临时文件残留；归档名字/校验和绑定；校验失败不可提升                                                        |
| `tla/Oracle.tla`    | `infra/sqlite/oracle.go`                                                                                                                                                       | I15：latest = 最大 timestamp（同秒取最早插入）；历史严格按 (timestamp, insertion) 排序、无丢失/重排                                                                                     |
| `tla/SSRF.tla`      | `internal/netguard/{blocked,host}.go`、`domain/oracle/service.go`、`app/oracleapp/usecase.go`、`infra/http/{fetcher,transport}.go`（redirect policy/dial guard/trusted proxy） | I17：保存、取回重校验、逐跳重定向与拨号都拒绝 blocked 地址；存储 URL 被改后取回仍重校验；trusted-proxy 例外只拨配置的代理端点；malformed/无法解析的重定向与拨号 fail closed             |
| `tla/Index.tla`     | `infra/sqlite/search.go` 的 `ensureFTSTable` 触发器、`lottery.go` 的 `saveLotteryRecord`/`bulkSaveLotteryRecords`、`migrations/000010`                                         | I22：每条 live 基表行在索引中恰有一个当前 rowid 条目且文本 = LOWER(base)；无孤儿/陈旧条目；REPLACE 的 delete-trigger 与按 id 清理开关；D1 反例                                          |
| `tla/Search.tla`    | `infra/sqlite/search.go` 的 `searchTable.where`/`ftsCandidates`/`ftsQueryTerm`、`lottery.go` 的 `ListMatching`                                                                 | I21：候选集 ⊇ LIKE 匹配；selective 候选逐个 LIKE 重检；短词与稠密候选 fallback 完整；结果/顺序 = LIKE oracle；NUL 假阳性被拒                                                            |
| `tla/RecordID.tla`  | `domain/lottery/entity.go` 的 `LotteryRecordID`、`app/lotteryapp/verify.go` 的 `VerifyRecord`、`portability.go` 的导入校验                                                     | I19：存储记录 id = f(seed, output)；verify 重算并当且仅当匹配时接受；外部提供/被改写的 id 被拒；信任输入 id 的变体违例                                                                  |
| `tla/Import.tla`    | `app/lotteryapp/portability.go` 的 `ImportRecords`、`importRecordsBatchWithWorkers`、`importBatchCommittedPrefix`、`importBatchChunkEnd`                                       | I24：批处理导入的最终 ImportResult（Imported/Rejected/Rejections）与存储状态 = 逐条导入；首块失败全量重放、后续块失败后缀重放；无重复写/覆盖已有行；跳过 lookup/全量重放/不重放变体违例 |

## 运行

需要 Java 17+ 与 `tla2tools.jar`（TLA+ v1.7.4）：

```bash
curl -L -o /tmp/tla2tools.jar \
  https://github.com/tlaplus/tlaplus/releases/download/v1.7.4/tla2tools.jar
TLA2TOOLS=/tmp/tla2tools.jar just formal
```

`just formal` 依次运行十六个 TLC 检查；每个配置在 `tla/*.cfg`。`Outbox.cfg` 的
`Modes = {"captured", "fallback"}` 让同一次检查覆盖两种捕获模式（2 个初始状态），
除 `INVARIANT Inv` 外还检查时序性质 `PROPERTY Live`（只在 fallback 模式非空）。
没有把 `tla2tools.jar` 提交进仓库（2.2MB 二进制、带自己的发布周期）。

## 范围、假设与限制

- **有界模型检查，不是全称证明。** TLC 穷举给定常量下的所有可达状态；常数
  取值见各 `.cfg`（账户 3、候选人 2、会话 2、区块 3、NFT 2、操作上限 4；
  额度模型 3 个 actor、上限与金额各 2；完整性模型 2 种 payload、最多 3 行；
  outbox 模型 3 个事件/操作、2 种捕获模式（2 个初始状态）；backup 模型 2 个配置数据库（其中 1 个初始不存在）、
  1 个归档内的未配置名字、1 个逃逸到归档外的名字；创建模型 2 个 token id、
  2 个 owner、供应上限 3、单次金额上限 2；oracle 模型 3 条 reading、2 个
  timestamp）；SSRF 模型 6 个抽象 URL（public/private/translation 字面量、
  可 rebinding 的名字、无法解析的名字、malformed URL）、4 个具体地址加一个
  `noAddr` 哨兵、1 个 trusted proxy，`MaxHops = 3`（初始请求 + 最多 2 次
  重定向），1 个初始状态；索引模型 2 条基表行、3 个 rowid、2 种 LOWER 文本与
  `DeleteTriggerOnReplace`/`ExplicitDeleteFix` 两个开关；搜索模型 5 个抽象 term
  （普通/短词/稠密/NUL 假阳性/无命中）与 `MaxProbe = 2`；记录 ID 模型 2 个 seed、
  2 个 output、4 个派生 id 加 2 个伪造 id 与 `TrustInput` 开关；导入模型 14 条
  抽象记录（6 条被预检接受）、每块 2 条、`clean`/`failing` 两种场景、1 个已存在
  行 id、1 个写失败 id，以及 `SkipLookupCheck`/`ReplayMode` 两个开关）。
- **动作原子性。** 每个 TLA+ 动作对应实现里一个数据库事务/链写锁保护的区间；
  实现用 `BEGIN IMMEDIATE`、链写锁和行级条件 UPDATE 把并发收敛为可串行化，
  因此模型用交错而非细粒度指令级并发。
- **未建模的部分**：进程崩溃/磁盘错误、审计 outbox 的 wall-clock 退避节奏
  与进程重启、HTTP/CLI 表示层、Ed25519 签名验证（模型假设只有持钥者能触发
  动作）、SQLite 外键行为。这些由阶段 1 的回归/属性测试覆盖，不能由本模型证明。
- **Allowance/Integrity 的两个边界**：`Allowance.tla` 把缺行等价为 0，把 `MaxInt64` 抽象成
  cfg 里的 `MaxAllowance`，并要求 `MaxAmount <= MaxAllowance`；失败调用按事务
  回滚建模为状态不变。`Integrity.tla` 把摘要抽象成 `<<height, prev, data>>` 的
  单射编码，假设哈希无碰撞；不建模 SHA-256 工作量证明与重挖，也不建模磁盘/扫描
  错误。`VerifyIntegrity` 没有外部锚点，因此“重算摘要并重写一致尾部”的篡改
  不在检测范围内。
- **反例验证**：对 Token/Voting/Ledger、Allowance/Integrity、Outbox、Backup
  以及 Create/Oracle 做过“故意破坏”的对照运行，确认 TLC 会报 invariant
  violation（见阶段 4、6、7、10、11 报告的“反例”一节）；A2 之后 Outbox 的
  captured/fallback 两模式反例与见证见
  [docs/quality/phase12-formal-audit.md](../docs/quality/phase12-formal-audit.md)；
  SSRF 的五个破坏变体（跳过保存/取回/重定向/拨号检查、代理例外放行任意地址）
  与一处 policy 弱化反例见
  [docs/quality/phase13-formal-ssrf.md](../docs/quality/phase13-formal-ssrf.md)；
  Index 的 D1 变体（REPLACE 既不触发 delete trigger、也不按 id 清理）复现
  陈旧/孤儿索引行，Search 的跳过重检/跳过短词与稠密 fallback/候选集缺项变体
  均被 TLC 抓到，见
  [docs/quality/phase14-formal-search.md](../docs/quality/phase14-formal-search.md)；
  RecordID 的 `TrustInput = TRUE` 变体接受不匹配的序列化 id，Import 的
  `SkipLookupCheck`/`ReplayMode = "whole"`/`"none"` 三个变体分别复现覆盖已有
  行、后续块失败后全量重放、不重放后缀，见
  [docs/quality/phase15-formal-import-id.md](../docs/quality/phase15-formal-import-id.md)。
- **Outbox 的边界**：`Outbox.tla` 显式区分两种捕获模式，`Outbox.cfg` 的 `Modes`
  让同一次检查同时覆盖两种（每个模式一个初始状态）。**captured（默认 SQLite
  装配）**：`CommitCaptured` 把业务提交与 `RecordInTx` 的 `events` 行放在同一步，
  `CommittedAudited` 保证 committed ⇒ 同一状态可见；捕获失败走 `Abort` 回滚，
  因此没有提交后发布、没有 pending 行、不依赖 drainer。**fallback（非事务装配）**：
  `CommitFallback` 先提交，`PublishSaved`/`PublishParked`/`PublishLost` 与 drain
  动作保留；`CapturedWhenEnqueued`、`SavedVisible` 是安全不变量，`Live` 依赖弱公平
  与最终投递成功。两种模式共享 `NoPhantom`、`NoDuplicate`；双失败丢失只存在于
  fallback。模型假设 captured 的 `*sql.Tx` 与事件店是同一 SQLite 文件、提交在
  内核/磁盘层原子且持久（不建模掉电与 WAL），也不建模混合装配、真实事务/锁/
  多进程交错、handler panic 与退避节奏；fallback 仍保留阶段 7 的提交后崩溃窗口。
  两模式的动作映射、反例与精确计数见
  [docs/quality/phase12-formal-audit.md](../docs/quality/phase12-formal-audit.md)，
  旧 fallback 语义见
  [docs/quality/phase7-formal.md](../docs/quality/phase7-formal.md)。
- **Backup 的边界**：`Backup.tla` 把存档内容抽象成内容 token（token 同时充当
  SHA-256，假设无碰撞），把 metadata 自校验抽象成 `<<names, dup, sums>>`，
  不建模 fsync/断电/崩溃、`VACUUM INTO` 的 WAL 细节、sidecar/权限/符号链接、
  并发 Restore、以及回滚步骤自身失败。“失败恢复全部回到 pre-restore 内容”
  依赖回滚成功：真实实现回滚失败时返回 joined error 并保留 `.pre_restore`
  归档，这条残余风险在模型外。`os.SameFile` 的 inode 别名检查也未建模，
  由 `restore_binding_property_test.go` 覆盖。反例、边界与精确计数见
  [docs/quality/phase10-formal.md](../docs/quality/phase10-formal.md)。
- **Create 的边界**：`Create.tla` 把一次 create 的 `GetToken` 预检、`SaveToken`
  （`ON CONFLICT(id) DO NOTHING`）与 `SetAccountBalance` 抽象成 Begin + 原子
  Commit；冲突时 RowsAffected 为 0、服务返回 `ErrTokenExists`、事务回滚，模型
  用“重复 Commit 不改持久状态”表达。未建模符号归一化/校验、事务失败、busy
  timeout、崩溃与磁盘错误；token id 被当成不可变原子。反例与计数见
  [docs/quality/phase11-formal.md](../docs/quality/phase11-formal.md)。
- **Oracle 的边界**：`Oracle.tla` 只建模单一 source，reading id 视为互不相同，
  rowid 视为稳定插入序；`INSERT OR REPLACE` 复用 id 导致重新分配 rowid、
  `VACUUM` 重编号隐式 rowid、`LIMIT/OFFSET` 分页以及并发读写都不在模型内。
  latest 的“同秒取最早插入”与实现的 `ORDER BY timestamp DESC, rowid ASC` 一致。
  反例与计数见
  [docs/quality/phase11-formal.md](../docs/quality/phase11-formal.md)。
- **SSRF 的边界**：`SSRF.tla` 把 netguard 的真实前缀表抽象成
  public/private/translation 三类地址加一个 trusted-proxy 地址，不枚举真实
  CIDR（真实范围由 `internal/netguard/blocked_test.go` 与
  `host_test.go` 的地址类回归锁定）。DNS 解析抽象成“每次查询一个答案或失败”，
  不建模多 A/AAAA 记录、答案顺序、TTL 与 resolver 缓存；public → private 的
  两次不同答案就是 rebinding。重定向只建模目的地检查，不建模 scheme 之外的
  header 作用域与真实十跳计数（用 `MaxHops = 3` 表示初始请求 + 最多 2 跳）。
  trusted proxy 被当作 operator 配置的可信出口：模型只证明例外只拨
  `ProxyAddr`，**不**证明代理自身不会把请求转发到 blocked 地址；DNS 在
  check 与代理连接之间的变化落在 URL 检查之外。保存/取回层的“无法解析即
  放行”（不可达不是 SSRF 通道）与重定向/拨号的 fail-closed 差异在模型里显式
  分开；URL parser、userinfo/端口规范化、响应体大小、速率限制、`ControlContext`
  在 socket 创建之后才运行这些细节都没有建模。反例、边界与计数见
  [docs/quality/phase13-formal-ssrf.md](../docs/quality/phase13-formal-ssrf.md)。
- **Index 的边界**：`Index.tla` 把 SQLite 的隐式 rowid 分配抽象成
  `max(live rowid)+1`，并断言 `REPLACE` 只在 delete trigger 触发或写路径先按 id
  清理时移除旧索引行；新 rowid 上已有孤儿行时 `_ai` 的 INSERT 会失败并回滚整条
  写，模型用禁用该分支表达。未建模：显式 rowid、`VACUUM` 重编号、跨进程并发写、
  事务中途崩溃、真实 FTS5 表结构/多列投影与 SQLite 触发器启用顺序；`BulkRebuild`
  只建模块内索引重建（触发器已摘除、按 id 清理、按当前 rowid 回填），不建模真实
  批量写入对基表 rowid 的重新分配与块外历史行。反例、边界与精确计数见
  [docs/quality/phase14-formal-search.md](../docs/quality/phase14-formal-search.md)。
- **Search 的边界**：`Search.tla` 假设三角索引对可索引 term 的候选集是 LIKE
  匹配的超集（`ASSUME Fixture`），只显式建模 NUL 假阳性这一类分歧；LIKE 转义、
  非 ASCII/大小写折叠、FTS5 tokenizer 的真实行为、`ORDER BY timestamp DESC,
  block_height DESC, id` 的计算、LIMIT/OFFSET 分页、搜索期间并发写都与模型
  分开（由 `search_property_test.go` 等属性测试覆盖）。`MaxProbe = 2` 只是让
  稠密路径可达的抽象；真实实现是 32。反例、边界与精确计数见
  [docs/quality/phase14-formal-search.md](../docs/quality/phase14-formal-search.md)。
- **RecordID 的边界**：`RecordID.tla` 把 `LotteryRecordID` 抽象成有限域上的
  单射 `F(seed, output)`，**不**建模 SHA-256 的 16 位 hex 前缀、抗碰撞性、长度/
  hex 校验与 VRF 证明绑定（I20）；`TrustInput` 只切换 verify 是否重算，用来
  复现“信任序列化 id”的缺陷。`TamperId` 改的是待验证副本（导入/复验输入）而不是
  已存储行；磁盘层篡改与 SQLite 行完整性不在 I19 内，由 `VerifyRecord` 的
  `record.ID != LotteryRecordID(...)` 检查与属性/回归测试覆盖。
- **Import 的边界**：`Import.tla` 用固定的 14 条记录 fixture 抽象文档，把每条
  记录的结果写成内部类别（invalid/proof/read/valid 与按 id 的写失败），不解析
  真实 JSON、正则/VRF 校验或 FTS 文本；`SkipLookupCheck`/`ReplayMode` 是缺陷
  开关。块大小 `ChunkSize = 2` 替代 `importBatchChunkSize = 512` 与
  `importBatchChunkIndexBytes = 1 MiB` 的字节预算，只保留“接受序 + 块边界”的
  语义。`SaveBatch` 的 all-or-nothing 契约、并发预检 worker 数（结果与 worker
  数无关，`portability_parallel_test.go` 锁定）、SQLite 锁/busy timeout、事务
  中途崩溃、JSON 解码与真实导入 I/O 都在模型外；`ImportResult.Total` 恒等于
  文档长度，未建模为状态。反例、边界与精确计数见
  [docs/quality/phase15-formal-import-id.md](../docs/quality/phase15-formal-import-id.md)。
