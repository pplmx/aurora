# 阶段 9：审计崩溃窗口（R15）修复设计

**日期：** 2026-12-11
**基线提交：** `db6b64b5`（main；本次只新增本文档，未改代码、未提交）
**范围：** token 模块 7 个会产生审计事件的写操作（Mint / Transfer / TransferFrom / Burn /
Approve / IncreaseAllowance / DecreaseAllowance）；`CreateToken` 不在审计面内，见 §2.5
**性质：** 设计报告。第 5 节给出推荐方案与验收标准，第 6 节是测试计划，第 7 节是原型
测量；**本文没有实现修复**，也没有把设计当成已实现的行为。
**关联：** [phase7-formal.md](phase7-formal.md) · [risk-register.md](risk-register.md) R15 ·
[phase8-iteration.md](phase8-iteration.md) §7 · [final-report.md](final-report.md) §5.3 ·
[phase1-properties.md](phase1-properties.md) I18

## 1. 结论

1. **R15 不是单一窗口。** 7 个审计写操作各自在“事务提交 → `eventBus.Publish` → 审计
   handler 写 `events`/`pending_events`”之间有几段不同的窗口；其中提交后、发布前的
   进程死亡（W1）与 handler panic（W4）是**无错误、无 outbox 行的静默丢失**；双失败
   （W3）会产生 `ErrAuditPublishFailed`，但同样丢审计（§3）。
2. **窗口的根因是审计写在操作事务之外。** 业务事务（block + 余额/供应量/allowance）
   在 `ledger.AppendWithRecord`/`Chain.WithBlockTransaction` 里提交，`Publish` 与 handler
   的 INSERT 都发生在提交之后，三者不在一个事务里；`pending_events` 只覆盖“publish
   已经开始、handler 的 Save 失败”这一段（§2）。
3. **比较了 5 个方案**：A1（事务内写 `pending_events` + 提交后投递）、A2（事务内直接写
   `events`）、B（事务外预写 intent + 对账）、C（从链上 block 重建）、D（接受并监控）。
   推荐 **A2**：把审计行写进操作自己的 SQLite 事务，默认装配下不再有 post-commit
   审计投递；`SyncEventBus`/`AuditHandler`/`pending_events`/drainer 保留为非事务装配、
   旧版本遗留 pending 行与未来订阅者的兜底（§4、§5）。
4. **A2 的不变量最强**：committed ⇔ 恰好一条 `events` 行（在默认 SQLite 装配内），
   不依赖 drainer 运行；崩溃窗口与 handler panic 一起消失。A1 只能做到“committed ⇒
   已捕获、drainer 运行时最终可见”，且需要额外的 handler 模式。
5. **A2 也更便宜。** `/tmp` 原型（同样的 SQLite schema、`_txlock=immediate` 写 DSN、
   WAL、两个连接）3 次独立运行（每次 7 轮交错）：A2 的中位数 176–235 µs/op，baseline（先提交业务事务、
   再 autocommit 写 events）258–324 µs/op，**约 −17% 到 −32%**，因为少一次提交/fsync；
   A1 是 332–391 µs/op（+21% 到 +31%），A1-lazy 291–332 µs/op（+2% 到 +22%，另加
   drainer 每行 20–37 µs）。原型不是仓库基准，机器 load 98–120，绝对值不可与阶段 3/7
   的数字直接比；方向在三次运行中一致（§7）。
6. **代价是一个明确的行为变化**：默认装配下 token 写操作不再产生
   `ErrAuditPublishFailed`；审计写失败改为整笔回滚，返回普通（可安全重试的）数据库
   错误。`ErrAuditPublishFailed` 及其 API/CLI 映射保留给非事务装配。这是对 v1.82 契约
   的**收紧**而不是放松，但必须在后续实现轮同步更新风险表、最终报告、形式化模型与
   CHANGELOG，不能在本文里声称已完成（§5.3）。
7. **无 schema 变更、无迁移**：`events` 与 `pending_events` 都由
   `SQLiteEventStore.createTables` 的 `CREATE TABLE IF NOT EXISTS` 自举
   （[event_store.go](../../internal/infra/events/event_store.go) 第 65–128 行），没有
   migration 创建它们；A2 不新增列或表。回滚是一次纯代码 revert（§5.5）。

## 2. 当前行为

### 2.1 一次 token 写操作的完整路径

以 Mint 为例（Transfer / TransferFrom / Burn 形状相同）：

1. 校验与事件对象构造在事务之前：`NewMintEvent` 在
   [service_mint.go](../../internal/domain/token/service_mint.go) 第 34 行拿到 UUID 与
   `time.Now()`（事件构造函数见 [event.go](../../internal/domain/token/event.go) 第 91–99
   行）；此时还没有任何持久化。
2. `withBlockTransaction`（[service.go](../../internal/domain/token/service.go) 第 173–182
   行）进入 `ledger.AppendWithRecord`
   （[append.go](../../internal/ledger/append.go) 第 22–55 行）；生产链是
   `*blockchain.Chain`，命中 `BlockTransactionWriter` 分支，走
   `Chain.WithBlockTransaction`（[block.go](../../internal/infra/blockchain/block.go) 第
   186–192 行）→ `withAppendTransaction`（第 210–288 行）：同一事务里先 `insertBlock`
   （第 259 行），再执行 token 业务回调（第 262 行），最后提交。块与余额/供应量同事务，
   失败一起回滚，因此没有“有块无余额”的幻影块。
3. 事务提交成功后，服务在事务外调用 `eventBus.Publish(event)`，失败则包成
   `ErrAuditPublishFailed`（Mint：service_mint.go 第 67–68 行；Transfer：service_transfer.go
   第 90–91 行；TransferFrom：第 193–194 行；Burn：service_burn.go 第 68–69 行）。
4. `SyncEventBus.Publish`（[bus.go](../../internal/infra/events/bus.go) 第 65–98 行）按
   global → typed 顺序同步调用订阅者；任一 handler 返回错误即短路返回该错误。
5. 生产唯一订阅者是 `AuditHandler.Handle`
   （[handlers.go](../../internal/infra/events/handlers.go) 第 44–57 行）：先
   `store.Save`（autocommit `INSERT INTO events`，event_store.go 第 130–136 行）；失败则
   `outbox.EnqueuePending`（event_store.go 第 165–174 行，`INSERT OR IGNORE INTO
   pending_events`），成功即返回 nil；两者都失败才返回原始 Save 错误。
6. 装配：API/桌面走 `container.Open`（[container.go](../../internal/app/container/container.go)
   第 134–161 行），CLI 走 `newTokenService`（[token.go](../../cmd/aurora/cmd/token.go)
   第 22–82 行）。两者都只订阅一个全局审计 handler
   （container.go 第 146 行、token.go 第 49 行）。
7. drainer：API 在 [main.go](../../cmd/api/main.go) 第 275–279 行启动，桌面在
   [deskapp.go](../../desktop/internal/deskapp/deskapp.go) 第 180 行启动；CLI 没有后台
   drainer，只在命令退出前的 `cleanup` 里同步执行一次 `DrainOnce`
   （token.go 第 68–79 行，DrainOnce 在 [outbox.go](../../internal/infra/events/outbox.go)
   第 106–131 行）。

**Approve / IncreaseAllowance / DecreaseAllowance 是另一条形状**：它们没有 block，
不调用 `withBlockTransaction`，业务写是 autocommit 的
`SaveApproval`/`TryAdjustApproval`（[service_approve.go](../../internal/domain/token/service_approve.go)
第 42、86、134 行），随后同形状地 `Publish`（第 47–48、92–93、140–141 行）。所以这 3 个
操作的“提交后”窗口与上面完全等价，但链上没有任何对应记录（影响方案 C）。

### 2.2 v1.82 契约

`ErrAuditPublishFailed` 的注释写明了契约：操作已提交、审计事件未持久化，调用方**不得
重试**，否则会重复已提交的资金变动（[errors.go](../../internal/domain/token/errors.go)
第 63–70 行）。API 映射为 500 `AUDIT_PUBLISH_FAILED` 并给出
“operation committed but the audit event could not be persisted; do not retry”
（[helpers.go](../../internal/api/handler/helpers.go) 第 65 行、第 203–210 行）；CLI 用
`formatCLIError` 输出专门的“已提交、勿重试”提示
（[root.go](../../cmd/aurora/cmd/root.go) 第 122–140 行）。测试把这条契约钉在
`TestAuditPublishFailure_OpStillCommits`
（[service_test.go](../../internal/domain/token/service_test.go) 第 1801–1866 行）与
`TestAuditPublishFailureKeepsExactlyOneCommittedMutation`
（[audit_publish_property_test.go](../../internal/domain/token/audit_publish_property_test.go)
第 232–380 行）。

`pending_events`/drainer 是 v1.82 之后的补强（TASK-119 / ISS-111）：handler 在 Save
失败时把事件停进 outbox，drainer 用 `SaveIdempotent`（`INSERT OR IGNORE`，event_store.go
第 145–151 行）重投，成功后 `DropPending`（第 216–219 行），失败则
`BackoffPending` 退避（第 226–232 行）。API/桌面每 1 秒 drain 一次，首轮立即执行
（outbox.go 第 78–94 行）；CLI 只在退出时 drain 一次。

### 2.3 现有保证与模型边界

[phase7-formal.md](phase7-formal.md) §3 已把 I18 拆开：NoPhantom、NoDuplicate、
SavedVisible、CapturedWhenEnqueued 是安全不变量；EventuallyVisible 只对“已捕获”（Save
成功或 enqueue 成功）且 drainer 持续运行、投递最终成功的事件成立；双失败允许丢失
（`PublishLost`，`Outbox.tla` 第 105–114 行）。模型明确**不覆盖**提交后、publish/入队
前的崩溃窗口（phase7-formal.md 第 28–29 行、第 101–102 行、第 193–196 行），也不覆盖
handler panic（第 285–288 行）。`Outbox.tla` 的 `Commit` 只改 `opState`、不碰
`outbox`/`audit`（第 69–75 行），正是这个“先提交、后捕获”的抽象。

### 2.4 文档漂移

[outbox.go](../../internal/infra/events/outbox.go) 第 1–7 行的包注释写着
“events are written in the same transaction as the change they describe”，但当前实现
并不是：审计写发生在业务事务提交之后，`pending_events` 只在“publish 已发生、Save 失败”
时才有行。注释描述的是目标形态，不是现状。这一点本身不影响 R15 的结论，但说明事务内
写审计是既有设计意图；A2 会让这句注释对 `events` 成立（实现轮应顺带修正包注释与措辞）。

### 2.5 范围外发现：`CreateToken` 没有审计事件

`CreateToken` 写 token 行与所有者余额（[service_queries.go](../../internal/domain/token/service_queries.go)
第 47–60 行），但**从不构造或发布事件**。因此“每个 committed token 操作都有审计”在
今天即使没有任何崩溃也不成立：token 创建没有 `token.create` 事件。本文的验收标准只
覆盖 7 个有审计事件的写操作；是否补 `CreateToken` 的审计是独立的产品/契约决定，记录
在这里以免把 A2 的保证扩大解释。

## 3. 窗口地图

下表在 `db6b64b5` 上逐段定位。**“静默”** 指进程直接死亡、不返回错误、也不留
`pending_events` 行；“可见错误”指调用方收到 `ErrAuditPublishFailed`。

| 编号 | 窗口                                                               | 精确位置（`file:line`）                                                                                                                                                                                                          | 崩溃/失败结果                                            | 现有可观察性                                                                                                               | 模型覆盖             |
| ---- | ------------------------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------- | -------------------- |
| W1   | 业务事务提交后、`Publish` 调用前                                   | Mint `service_mint.go:37-61 → 67`；Transfer `service_transfer.go:52-86 → 90`；TransferFrom `:153-189 → 193`；Burn `service_burn.go:38-64 → 68`；Approve `service_approve.go:42 → 47`；Increase `:86 → 92`；Decrease `:134 → 140` | **静默**：无 events 行、无 pending 行、无错误            | 无直接信号；崩溃前连日志都没有                                                                                             | 未建模（模型外）     |
| W2   | `Publish` 已进入、handler `Save` 之前                              | `bus.go:65-98` → `handlers.go:44-57`；Save 为 autocommit INSERT（`event_store.go:130-136`）                                                                                                                                      | **静默**：Publish 尚未落库，进程死亡即丢                 | 无                                                                                                                         | 未建模（模型外）     |
| W3   | `Save` 与 `EnqueuePending` 都失败                                  | `handlers.go:45-55`；包装点在 7 个 service 的 `errdetail.Wrap`（见 W1 行）                                                                                                                                                       | 已提交、审计**可能丢失**，返回 `ErrAuditPublishFailed`   | 调用方错误；无 outbox 行                                                                                                   | `PublishLost`        |
| W4   | 审计 handler panic                                                 | `bus.go:106-113`：`recover()` 只记日志，`Publish` 返回 nil                                                                                                                                                                       | **静默**：服务返回成功，事件丢失                         | 日志里有 `event bus subscriber panicked`                                                                                   | 未建模（模型外）     |
| W5   | handler `Save` 成功、进程在返回前死亡                              | `handlers.go:44-57`                                                                                                                                                                                                              | 安全：events 行已 autocommit 落库                        | 无                                                                                                                         | SavedVisible         |
| W6   | 进程崩溃后无人 drain，或 CLI 单次 `DrainOnce` 失败                 | CLI `token.go:68-79`（第 73 行只 `logger.Error`，不改变退出码）；drainer 未启动/未运行                                                                                                                                           | 不丢：pending 行在，但**可见性延迟到下一次 drain**       | `aurora doctor` 的 outbox（`doctor.go:160-181`）、`aurora_outbox_pending_events`（`metrics_gauge.go:21-49`）、桌面 backlog | Live 的公平性前提    |
| W7   | drainer `SaveIdempotent` 成功、`DropPending` 失败                  | `outbox.go:115-129`                                                                                                                                                                                                              | 安全：行还在，下一轮按 id 幂等重投 + 再删                | 只有 warn 日志                                                                                                             | 模型允许 drop 失败   |
| W8   | 进程启动时、drainer 启动前已有的 pending 行                        | `container.go:180-186`、`cmd/api/main.go:275-279`、`deskapp.go:180`；drainer 首轮立即执行（`outbox.go:78-83`）                                                                                                                   | 不丢；启动后 1 秒内开始投递                              | pending 计数可见                                                                                                           | Live                 |
| W9   | 审计表与业务表是**同一个文件、不同连接**，不在一个事务             | 事件店独立 DSN（`event_store.go:41-49`，`_busy_timeout` 无 `_txlock`）；token 库 DSN 是 `BEGIN IMMEDIATE`（[dsn.go](../../internal/infra/sqlite/dsn.go) 第 35 行）                                                               | 无法用回滚撤销审计写：这就是 W1 的结构原因               | 无                                                                                                                         | 模型把每次动作当原子 |
| W10  | Approve / Increase / Decrease 没有 block 事务，业务写是 autocommit | `service_approve.go:42`、`:86`、`:134`；随后 `:47`、`:92`、`:140` 发布                                                                                                                                                           | W1 同样存在；链上没有任何对应 block                      | 无                                                                                                                         | 未建模               |
| W11  | 非 token 模块是否走同一 handler                                    | 生产发布点只有 token：7 处 `s.eventBus.Publish`；NFT/voting/lottery/oracle 不向该总线发布（grep 生产代码为空）；handler 是全局订阅（`container.go:146`、`cmd/aurora/cmd/token.go:49`）                                           | R15 今天的实际范围 = token；未来新增发布者会继承同一窗口 | 无                                                                                                                         | 范围只到 token       |
| W12  | 多进程 / 并发                                                      | 同一 SQLite 文件，`_busy_timeout=5000`（`event_store.go:46`、`dsn.go:35`）；outbox 按 event id 主键幂等（`event_store.go:109-118`、`:165-174`）                                                                                  | W1 不受影响；并发 drain 安全                             | 无                                                                                                                         | 未建模               |

**可达性与影响：** W1 要求进程在“事务提交返回”与“`Publish` 调用”之间的极短窗口内死亡，
但触发方式不止一种：SIGKILL/OOM killer/掉电、提交后另一个 goroutine `os.Exit`、
提交后服务自身 panic、CLI 被终止等。W3/W4 的触发概率更低但模型已给出可达见证
（phase7-formal.md §5：`PublishLost` 的 `NoLossYet` 见证 14/14 state；handler panic 是
真实代码路径）。仓库目前**没有遥测能统计 W1 的发生率**，本文不估计频率；能确定的是：
一旦发生就是静默的、不可从进程内恢复的审计缺口，且无法用重试操作补（重试会重复资金
变动）。

## 4. 方案比较

### 4.1 目标不变量与评分维度

- **G1（NoLoss）**：每个 committed 的审计写操作最终恰好有一条可见 `events` 行。
- **G2（NoPhantom）**：可见 `events` 行 ⇒ 对应操作已提交（I18 已有）。
- **G3（NoDuplicate）**：每个 event id 至多一行（I18 已有）。
- **G4（NoWindow）**：进程在“操作已提交”之后任意时刻死亡，都不产生未捕获的审计缺口。
- **G5（兼容）**：v1.82 的“committed 不得被当成普通失败诱导重试”语义不被放松；
  `ErrAuditPublishFailed` 的去留与作用域写清楚。
- **G6（可迁移）**：schema/迁移成本可接受，旧版本二进制仍能打开数据库，回滚可执行。

### 4.2 总表

| 方案 | 恢复/加强的不变量                                            | 与 v1.82 / `ErrAuditPublishFailed`                                                                                              | schema / 迁移                                | 主要失败模式                                                                                                                                                                | 写路径成本（原型，§7）                                              | 结论                         |
| ---- | ------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------- | ---------------------------- |
| A1   | G4：提交前已把审计事件写进 `pending_events`；G1 依赖 drainer | 事务内写失败 ⇒ 整笔回滚、普通错误；提交后投递失败不再需要报 sentinel（handler 需改为“已捕获则 nil”）                            | 无（复用 `pending_events`）                  | CLI 崩溃后 pending 行等到下一次 token 命令/服务启动；永久投递失败则一直 pending（安全但不 Live）；正常写入也产生瞬时 pending 行，doctor/指标会有噪声；需要新增 handler 模式 | +21% ~ +31%（同步投递）；A1-lazy +2% ~ +22%，另加 drain 20–37 µs/行 | 可行但不推荐                 |
| A2   | G4 且 G1 不依赖 drainer：committed ⇔ 恰好一条 `events` 行    | 事务内写失败 ⇒ 整笔回滚、普通错误；默认装配下 sentinel 不可达（保留给非事务装配）；契约从“报告审计失败”收紧为“不允许提交无审计” | **无**：`events` 由事件店自举，无新列/新表   | 审计写失败会阻止业务提交（fail-closed，同库同失败域）；默认装配下总线不再收到 token 事件；历史缺口不可修复；多进程锁范围不变但事务更大                                      | **−17% ~ −32%**（少一次提交/fsync）                                 | **推荐**                     |
| B    | 意图在操作前持久化；提交后 finalize；启动/周期对账           | 预写失败可中止操作；提交后 finalize 失败可由对账补；但**无法区分**“已提交但 finalize 丢失”与“操作回滚后的孤儿意图”              | 新表 + 对账状态；可能要改 block payload 格式 | 孤儿意图可能制造幻影审计（违反 G2），或保守删除导致丢审计；多进程对账需要 claim；预写是额外一次提交                                                                         | 额外一次 commit（阶段 7 量级约 153 µs/record 固定开销）+ 对账扫描   | 不推荐                       |
| C    | 从链上 block 重建缺失事件                                    | 不改变现有错误语义；可做**检测器**，不能做修复                                                                                  | 无，但需新工具                               | block 只有 token/from/to（缺 amount、nonce、signature、spender）；approve 系列没有 block；同形 transfer 无法与既有事件可靠配对                                              | 读路径 O(块数)，无写成本                                            | 仅可做取证，不可作修复       |
| D    | 不恢复任何不变量                                             | 完全不变                                                                                                                        | 无                                           | W1 依旧静默；现有 outbox 指标看不到 W1；进程内计数器在崩溃时一起丢                                                                                                          | 0                                                                   | 不可接受（除非显式接受风险） |

### 4.3 A1：事务内写 `pending_events` + 提交后投递

做法：在 4 个 block 事务的 callback 末尾、3 个 allowance 写操作新包的事务里，把事件以
`INSERT OR IGNORE INTO pending_events` 写入同一事务（复用
`SQLiteEventStore.EnqueuePending` 的 SQL，加一个接受 `*sql.Tx` 的变体）；提交后仍调用
`Publish` 做即时投递。handler 需要知道“该事件已经在事务里捕获”：Save 成功则顺带删
pending 行（或留给 drainer 批量删），Save 失败时即使 `EnqueuePending` 也失败也要返回
nil，否则会给一个**审计已捕获**的已提交操作返回 `ErrAuditPublishFailed` 的假警报。

- **不变量**：G4 成立（pending 行与业务状态同事务提交）；G1 条件于 drainer 运行；G2/G3
  由既有 `events` 主键与 `SaveIdempotent` 保持；W4 也关闭（handler panic 时行已在）。
- **v1.82**：事务内写失败 → 整笔回滚，返回普通错误（可重试）；提交后投递失败 →
  handler 返回 nil，不再产生 sentinel；`ErrAuditPublishFailed` 只留给非事务装配。
- **schema/迁移**：无；`pending_events` 第 109–118 行的列足够，`next_attempt_at` 用事件
  时间即可 due。
- **失败模式**：CLI 单次 drain 失败/进程被杀后 pending 行要等下一次 token 命令或服务启动
  才可见；目标库永久失败时行永久 pending（安全不丢，但不满足 Live）；正常路径每次写都
  会产生瞬时 pending 行，`doctor`/`aurora_outbox_pending_events` 的“积压”语义被稀释。
- **性能**：原型 A1 332–391 µs/op，baseline 258–324 µs/op（+21% 到 +31%）；A1-split
  （Save 与 DELETE 分两次 autocommit）357–405 µs/op；A1-lazy（只捕获、不删，交给
  drainer）291–332 µs/op，再加每行 20–37 µs 的 drain 成本。额外成本来自 pending INSERT、
  投递事务里的 INSERT + DELETE 以及第二/第三次提交的固定开销（阶段 7 测得每记录事务固定
  开销约 153 µs，`AddBlock` 基线 465 µs/块；阶段 7/8 的导入数字见 §7.5）。
- **测试计划**：pending 行与业务状态同提交/同回滚；崩溃后 drainer 投递；handler 在
  Save 失败时返回 nil；非事务装配仍返回 sentinel；正常写不因瞬时 pending 行误报 doctor
  （需要阈值/年龄口径调整）。
- **结论**：可行、改动可控，但比 A2 多一次写放大、多一个 handler 模式、还要改积压指标
  口径；在 A2 可行的前提下没有收益。

### 4.4 A2：事务内直接写 `events`（推荐）

做法：在业务事务里直接 `INSERT INTO events`；提交后不再为该事件调用审计持久化路径。
由于 `events.id` 是主键、每个操作只生成一个 UUID，插入天然是“有键插入”；操作回滚时
审计行随事务消失，不存在幻影。

- **不变量**：G1/G2/G3/G4 同时成立，且**不依赖 drainer**：committed ⇒ 恰好一条 events
  行；aborted ⇒ 无 events 行。W1–W4 全部关闭（W5 本来就是安全路径）；W6/W7 只与旧版本
  遗留 pending 行有关。
- **v1.82**：事务内写失败 → 整笔回滚，返回普通数据库错误（调用方可以安全重试，因为
  **什么都没提交**）；默认装配下 `ErrAuditPublishFailed` 不再产生。sentinel、API 映射、
  CLI 文案与既有测试保留给非事务装配（in-memory repo、no-op tx、第三方/测试装配）。
- **schema/迁移**：无；`events` 表与索引已由事件店自举（event_store.go 第 74–119 行）；
  没有 migration 创建它们，因此也不需要新增 migration。旧库升级/回退都不动 schema。
- **失败模式**：审计写失败会阻止业务提交（fail-closed）。因为审计表与业务表在同一个
  SQLite 文件，故障域本来就重叠（磁盘满/文件损坏两者都失败）；这里只是把“已提交但
  无审计”换成“未提交、可重试”。默认装配下 token 事件不再经过 `SyncEventBus`：今天
  唯一的订阅者就是审计店，所以行为等价；如果未来新增订阅者，需要补一个“已持久化”
  标记的提交后通知（见 §8 未决项）。
- **性能**：原型 A2 176–235 µs/op vs baseline 258–324 µs/op（−17% 到 −32%）：把审计
  INSERT 放进已经存在的提交，去掉第二次 fsync；`insertBlock`、余额更新、6 个 events
  索引都在同一事务里，提交的 WAL 页更多但只 fsync 一次。阶段 3 的 `AddBlock` 465 µs/块
  与阶段 7 的每记录提交约 153 µs 说明“少一次提交”是这条路径上最值钱的结构性收益。
- **测试计划**：见第 6 节；关键是“提交后、返回前”的崩溃回归测试在旧实现上必须失败。
- **结论**：**推荐**。它是 option (a) 的完整形态（把审计写进操作事务），不需要
  post-commit 投递；outbox/drainer 作为非事务装配与历史 pending 行的兜底保留。

### 4.5 B：事务外预写 intent + 提交后 finalize + 对账

做法：像 `ClaimNextNonce`（`internal/infra/events/replay.go:120-136` 的独立连接
autocommit UPSERT）那样，在业务事务**之前**把事件/意图写进独立表；提交后 finalize
（写 `events`、标记 intent 完成）；启动/周期扫描未完成 intent 做对账。

- **不变量**：只有在“能判断对应操作是否提交”时才成立。事务外预写没有拿到 block
  height，也没有 event id 之外的关联键；对账面对两种不可区分的情况：操作已回滚留下的
  孤儿 intent，和操作已提交但 finalize 丢失的 intent。把 intent 当“已提交”物化会制造
  幻影（G2 违例）；当“未提交”删除会丢审计（G1 违例）。
- **补关联键的代价**：把 intent id 写进 block payload 会改变链上数据格式（`records`
  解析、CLI/桌面展示、既有链兼容性、测试都要改），而且 `approve` 系列没有 block，仍
  然覆盖不到；在业务事务里再写一行“已提交确认”则等于把 A 方案做两遍。
- **schema/迁移**：新表 + 对账状态 + 清理/GC；需要 up/down migration、老库升级测试与
  回滚演练（风险表 R7 的既有流程）。
- **性能**：额外一次 autocommit 提交（阶段 7 的每记录事务固定开销约 153 µs；导入
  10k 时提交次数是 10,000，批处理把提交降到 20 才拿到 1.43x，可作为“提交很贵”的
  旁证），加启动扫描；比 A1/A2 都贵。
- **结论**：不推荐。它把窗口从“提交后→发布前”挪成“intent→提交→finalize”，用对账
  的不可判定性换了一点解耦，却引入幻影/丢失的二选一。

### 4.6 C：从链上 block 重建

当前 block payload（`service_*.go` 的 `data` 字面量）：

| 操作                      | block data 形状                               | 事件 payload 还缺什么                               |
| ------------------------- | --------------------------------------------- | --------------------------------------------------- |
| Mint                      | `mint\|<token>\|<base64 to>`                  | `amount`、event id、精确 timestamp                  |
| Transfer                  | `transfer\|<token>\|<base64 from>\|<to>`      | `amount`、`nonce`、`signature`、event id、时间      |
| TransferFrom              | `transferfrom\|<token>\|<base64 owner>\|<to>` | `amount`、`spender`、`nonce`、`signature`、event id |
| Burn                      | `burn\|<token>\|<base64 from>`                | `amount`、event id、精确 timestamp                  |
| Approve/Increase/Decrease | **没有 block**                                | 全部字段都不可从链上恢复                            |

`block_height` 在事务回调里设置（Mint `service_mint.go:38`、Transfer `:53`、
TransferFrom `:154`、Burn `:39`），事件 payload 带 `block_height`；因此可以用“token
block 高度 ↔ events payload 的 block_height”做**缺口检测**（只覆盖 4 个操作，且旧事件
可能有 0 高度、多个 token block 与 NFT/lottery 块交错）。但重建需要 `amount` 等字段，
block 里没有；用合成 id/时间/金额写回审计会改变审计记录的真实性，并可能与既有事件
配对错误（同 token、同 from/to 的连续转账无法区分），制造重复或错误行。
**结论**：不能作为修复；最多作为独立的取证/巡检工具，且必须明确“只检测、不物化”。

### 4.7 D：接受并监控

不恢复不变量，只依赖现有 outbox/pending 指标、`aurora doctor` 与桌面 backlog。它们
能看见 W3/W6，**看不见 W1**：W1 发生时没有行、没有错误、没有日志。可在启动时用 4.6 的
block-height 检测器补一点可见性，但它覆盖不全（approve 系列没有 block），也无法补数据。
若选择接受，应把 R15 从“开放”改写成明确的“已接受残留风险（审计完整性 best-effort
under crash）”，并在 README/风险表写清楚；这与 v1.82 “提交后审计失败要报告”的方向
相反。**结论**：不可接受为修复；最多作为过渡期监控补强。

## 5. 推荐方案与实现蓝图

### 5.1 选择：A2

选择 A2 的理由按优先级：

1. **正确性最强**：审计行与业务状态同事务，G1–G4 不依赖任何后台进程或重试假设。
2. **性能更好**：少一次提交/fsync，原型中位数为 baseline 的 −17% 到 −32%。
3. **迁移最保守**：不新增/修改 schema，不改 migration；回滚是纯代码 revert。
4. **对 R15 的 panic 分支**：默认装配下审计 handler 不再位于 token 写路径，handler
   panic 不可能丢掉 token 审计（非事务装配仍有该风险，见 §8）。
5. **实现面小**：一个窄端口、一个 store 方法、一个总线适配器、7 个写操作的捕获调用；
   outbox/drainer/handler 不删、不改语义。

代价是 §5.3 的行为变化与“默认装配不再经过总线”的约束；两者都显式记录，并通过
测试与文档固化。

### 5.2 实现蓝图

**端口（`internal/domain/token/ports.go`）**：

```go
// EventRecorder persists an event inside the caller's database transaction.
// When the bus implements it, the token service records the audit event in the
// same transaction as the business write, closing the post-commit crash window
// (R15). A bus that does not implement it keeps the post-commit publish path.
type EventRecorder interface {
    RecordInTx(tx *sql.Tx, event events.Event) error
}
```

端口是**可选能力**（结构化类型断言），不改变 `EventBus` 的既有契约，也不要求测试
double 实现它。`database/sql` 已在 token 包内使用（service.go 的 `TransactionManager`
与 `WithTx`），不引入新依赖。

**服务（`internal/domain/token/service*.go`）**：

- `withBlockTransaction` 的 callback 增加 `tx *sql.Tx` 参数，4 个调用点（Mint /
  Transfer / TransferFrom / Burn）在业务写之后调用捕获；捕获失败返回错误，事务回滚。
- 3 个 allowance 写操作包进 `s.txManager.WithTransaction(...)`：
  `txRepo(tx)` 做 `SaveApproval`/`TryAdjustApproval`，同一 callback 内构造事件并捕获。
- 捕获用一个私有 helper：

```go
// recordEvent writes the event into the operation transaction when the bus
// supports it. captured=false means the caller still owns the post-commit
// publish (non-transactional wiring / test doubles).
func (s *TokenService) recordEvent(tx *sql.Tx, event events.Event) (captured bool, err error) {
    recorder, ok := s.eventBus.(EventRecorder)
    if !ok || tx == nil {
        return false, nil
    }
    if err := recorder.RecordInTx(tx, event); err != nil {
        return false, err
    }
    return true, nil
}
```

- 提交后只在 `!captured` 时调用 `s.eventBus.Publish(event)`；`captured` 时直接返回成功。
  现有 `ErrAuditPublishFailed` 包装保留在 fallback 分支。

**infra**：

- `SQLiteEventStore.RecordInTx(tx *sql.Tx, event events.Event) error`：与 `Save` 相同的
  plain `INSERT INTO events`。plain INSERT 是刻意的：同一操作重复写是编程错误，应让
  事务失败而不是 `OR IGNORE` 静默吞掉。
- `internal/infra/events` 新增一个组合适配器（名字实现时定）：

```go
type TransactionAuditBus struct {
    bus   *SyncEventBus
    store *SQLiteEventStore
}

func (b *TransactionAuditBus) Publish(e events.Event) error { return b.bus.Publish(e) }

func (b *TransactionAuditBus) RecordInTx(tx *sql.Tx, e events.Event) error {
    return b.store.RecordInTx(tx, e)
}
```

它结构化地同时满足 `token.EventBus` 与 `token.EventRecorder`；infra 不导入
`domain/token`。

**装配不变量：** `RecordInTx` 收到的 `*sql.Tx` 必须来自**与事件店同一个数据库文件**的
连接。生产的两处装配都用 `store.Path()` 打开 token repo 与该事件店，满足这一点；测试
如果分别用两个临时库装配，会出现“写进 A 库、从 B 库读”的假装配，AC1 的集成测试必须
覆盖“同一文件写后读”。这条不变量比接口签名更弱（类型系统不检查），需要在装配与测试
注释里写明。

**装配**：

- `internal/app/container/container.go` 第 142–146 行：bus 与 handler 保持不变；把
  `NewTransactionAuditBus(bus, eventStore)` 传给 `token.NewService`
  （第 161 行）。
- `cmd/aurora/cmd/token.go` 第 48–49、66–67 行：同样替换传给 service 的 bus；cleanup
  里的 `DrainOnce`（第 73 行）保留，用于旧版本遗留 pending 行。
- API/桌面的 drainer 启动点（`cmd/api/main.go:275`、`deskapp.go:180`）不变。

**fallback**：当 bus 不实现 `EventRecorder`，或 `tx == nil`（no-op tx manager、内存
仓储装配）时，走今天的 post-commit publish；`ErrAuditPublishFailed` 与 outbox 行为
完全不变。这保证现有域测试、e2e 的 in-memory 装配、以及第三方装配不被破坏。

### 5.3 与 v1.82 的差异

| 场景                              | 今天（v1.82 + outbox）                       | A2 默认装配                                                             |
| --------------------------------- | -------------------------------------------- | ----------------------------------------------------------------------- |
| 业务事务提交，审计写失败          | 已提交 + `ErrAuditPublishFailed`（不得重试） | **整笔回滚** + 普通数据库错误（安全重试）                               |
| 提交后、`Publish` 前进程/机器崩溃 | 静默丢失（R15 W1）                           | 无此窗口：审计行已随提交落库                                            |
| handler panic                     | 静默丢失（R15 W4）                           | 默认装配不经过 handler；fallback 仍保留原风险                           |
| `Publish` 后、Save 前崩溃         | 静默丢失（W2）                               | 无此窗口                                                                |
| Save/Enqueue 双失败               | `ErrAuditPublishFailed`，可能丢审计（W3）    | 无此窗口（审计写失败发生在提交前，事务回滚）                            |
| 审计可见性                        | 成功路径立即可见；parked 事件等 drainer      | 成功路径立即可见（与提交同时）；旧 pending 行仍由 drainer 处理          |
| API 错误码                        | 500 `AUDIT_PUBLISH_FAILED`（提交已发生）     | 审计写失败 → 500 通用错误（未提交）；`AUDIT_PUBLISH_FAILED` 仅 fallback |
| CLI 错误文案                      | “已提交、勿重试”                             | 审计写失败 → 普通失败（可重试）；fallback 保留原文案                    |

**必须同步更新（实现轮，不在本文范围）：**

- `risk-register.md` R15：从“开放”改为“已修复/关闭”，并记录 A2 的 fail-closed 语义。
- `final-report.md` §5.3 与残留风险表、`phase8-iteration.md` §7 的“R15 未修”表述。
- `phase7-formal.md` §3/§6：CrashWindow 行改为“由 A2 关闭”，并更新模型的
  `Commit`/`PublishLost`/`Fairness` 说明；同时更新 `Outbox.tla`（见 §6.3）。
- `docs/ablation.md` 的 events 行（生产总线在默认 token 路径上只作 fallback）。
- CHANGELOG：行为变化（默认装配不再产生 `ErrAuditPublishFailed`，审计写失败整笔回滚）。
- `outbox.go` 包注释（§2.4）：改成“pending 行用于非事务装配/旧行兜底”，不再声称
  所有审计都与变更同事务。

### 5.4 验收标准

| 编号 | 标准                                                                                                              | 证据（测试/测量）                                                              |
| ---- | ----------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------ |
| AC1  | 默认 SQLite 装配下，7 个写操作 committed ⇒ 恰好 1 条 `events` 行、0 条 pending 行；返回前即可读                   | 真实 SQLite 集成测试，逐操作断言行数与 id；§6.1                                |
| AC2  | aborted 操作 ⇒ 无 `events` 行、无 block、无 pending 行                                                            | 注入审计写失败的属性测试 + 既有 onchain 原子性测试                             |
| AC3  | 提交后、返回前进程死亡（SIGKILL/`os.Exit`）仍留下恰好 1 条 `events` 行；**该测试在旧实现上必须失败**              | 崩溃窗口回归测试（§6.2）；原型已对 A2 形状验证（§7.3）                         |
| AC4  | 默认装配不再产生 `ErrAuditPublishFailed`；fallback 装配的既有 sentinel 测试全部保持                               | 现有 `TestAuditPublishFailure*`、handler/outbox 测试不改语义；新增默认装配断言 |
| AC5  | token 写路径 p50 不比 baseline 慢（目标 ≤ +5%，原型预期 −17% 到 −32%）；同机、同数据、3 次中位数，记录 load       | `bench/` 新基准；§6.3；阶段 3/7 的既有数字作量级交叉检查                       |
| AC6  | 无 schema 变更；旧版本二进制能打开新库并 drain 旧 pending 行；回滚后旧路径恢复                                    | 临时库 old→new→old 演练；§5.5                                                  |
| AC7  | 相关门槛全绿：`just check`、`just test`、`just lint`、`just race`；桌面改动跑 `just desktop-check`/`desktop-test` | 实现轮的门禁记录                                                               |
| AC8  | 文档/形式化跟进有独立任务：风险表、最终报告、phase7-formal、Outbox.tla、CHANGELOG                                 | 任务清单；本文不修改这些文件                                                   |

### 5.5 迁移与回滚

**迁移：** 没有 schema 迁移。`events`/`pending_events` 由事件店启动时自举，A2 只改审计
写的时机与位置。旧版本二进制写出的 pending 行在新版本里仍由同一个 drainer 消费；新版本写出的
`events` 行对旧版本就是普通行。升级前按仓库既有数据安全流程执行
`aurora backup create` + `aurora backup verify`（风险表 §“数据安全前置条件”），即使本次
无 schema 变更。

**分两个提交落地（保守）：**

1. **C1（基础设施，行为不变）**：`SQLiteEventStore.RecordInTx`、组合适配器、
   `EventRecorder` 端口、对应单元/集成测试；不接线到生产服务，因此可独立构建、评审、
   revert，不影响任何运行时行为。
2. **C2（行为切换）**：service 的捕获逻辑与 7 个写操作、`withBlockTransaction` 签名、
   container/CLI 接线、崩溃窗口/属性/API/CLI 测试、文档更新。C2 是唯一的运行时语义
   变更，单独 revert 即可回到今天的行为（C1 留在树里也无害，只是没有生产调用者）。

**回滚步骤：**

1. `git revert <C2>`；若 C1 也要撤，再 `git revert <C1>`（两者都可独立 revert）。
2. 重跑 `just check && just test && just lint`；桌面改动加 `just desktop-check`。
3. 用临时数据库演练 old→new→old：mint/transfer/approve 各一次，`token history` 能读到
   新版本写的行；旧版本能打开库、`doctor` 无 outbox 异常。
4. 无需 down migration；不要删除/重建 `events`/`pending_events`。

**升级后监控：** token 写 p95 延迟、SQLITE_BUSY 日志、`aurora_outbox_pending_events`
（应只剩旧版本遗留或 fallback 行）、`aurora doctor`、新增审计写失败错误率（应为 0 或
只有未提交的回滚错误）。若出现异常，按上面步骤回滚二进制即可，不需要数据修复。

**历史缺口：** A2 只阻止新缺口，不修复已发生的 R15 丢失：amount/nonce/signature/
spender 没有链上来源，approve 系列更没有 block；不要尝试用合成事件“补账”（会破坏审计
真实性并可能与既有事件配对错误）。历史缺口只能记录/披露，不能自动修复。

## 6. 测试计划

### 6.1 测试矩阵

| 层次             | 位置/测试（建议名）                                                                 | 断言                                                                                                  | 旧实现上会失败？ |
| ---------------- | ----------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------- | ---------------- |
| 域单元/属性      | `internal/domain/token` 新属性测试：7 个写操作 + 注入 `RecordInTx` 失败             | 成功：恰好 1 次捕获、0 次 publish、状态恰好应用一次；失败：状态/block/事件全部回滚，错误不是 sentinel | 是（新路径）     |
| infra 存储       | `internal/infra/events` 新测试：`RecordInTx`                                        | 提交后行可见；回滚后行消失；重复 id 报主键冲突（plain INSERT）                                        | 是（新路径）     |
| 集成/真实 SQLite | `internal/infra/sqlite` 或 `internal/app/container`：7 个操作逐个走真实 store/chain | AC1/AC2：events 行数、id、pending=0；approve 系列也覆盖；返回前可读；写与读同一文件                   | 是               |
| 崩溃窗口回归     | §6.2 的阻塞 `Publish` 测试 + 可选子进程 SIGKILL                                     | “Publish 尚未返回时 events 行已存在”；旧实现此时为 0 行                                               | 是（关键）       |
| fallback 保护    | 现有 handler/outbox/service 测试（不改断言）                                        | 非事务装配仍返回 sentinel、仍 park、仍由 drainer 投递                                                 | 否（回归）       |
| API              | `internal/api/handler`：默认装配失败路径                                            | 审计写失败 → 500 通用错误（无 `AUDIT_PUBLISH_FAILED`）且业务状态未变；fallback 的 sentinel 用例保持   | 是（新语义）     |
| CLI              | `cmd/aurora/cmd`：mint/transfer/approve 后立即可读 history；旧 pending 行可 drain   | 新写立即可见；cleanup drain 不破坏任何行                                                              | 是/部分          |
| 桌面             | `just desktop-check` + `desktop-test` token 页                                      | 写操作后列表/history 立即更新；无 pending backlog 噪声                                                | 否（回归）       |
| 并发/race        | `just race`（token/events/container/cmd）                                           | 同一 DB 上 drainer 与 in-tx 写并发无 race/死锁                                                        | 是（新路径）     |
| 性能             | `bench/` 新基准（真实 `token.Service` + SQLite + `TransactionAuditBus`）            | AC5；同机 3 次中位数；与 `db6b64b5` 的 detached worktree 对比                                         | 是（新路径）     |

### 6.2 关键回归测试：阻塞在 `Publish` 的崩溃窗口

不依赖真实进程死亡，用一个确定性测试模拟“提交已返回、Publish 尚未完成”：

1. 用真实 SQLite token repo + `blockchain.NewWithDB` + `SQLiteEventStore` + 组合适配器
   构造 service；在适配器外层包一个 `Publish` 阻塞在 channel 上的 wrapper。
2. 在 goroutine 里执行 `Transfer`；等待 wrapper 的信号（说明业务事务已提交、服务已
   进入 Publish）。
3. 在放行之前查 `events`：A2 下应有 1 行；旧实现下是 0 行（handler 还没跑）→ 测试在
   旧实现上失败，正是 R15 的回归判别力。
4. 放行，等待操作返回；再断言恰好 1 行、`pending_events` 为空。

可选子进程版本（更接近真实崩溃）：测试二进制用环境变量切换到“子进程模式”，执行一次
token 写并阻塞在 Publish，父进程 SIGKILL 后重新打开数据库断言 events 行存在；子进程
模式沿用 e2e/`TestMain` 的临时目录约定，不碰用户数据库。

### 6.3 门槛与命令

```bash
cd /workspace/aurora

# 相关测试
CGO_ENABLED=0 go test -count=1 ./internal/domain/token/ ./internal/infra/events/ ./internal/infra/sqlite/ ./internal/app/container/
CGO_ENABLED=1 go test -race -count=1 ./internal/infra/events/ ./internal/app/container/ ./internal/domain/token/
go test -count=1 ./internal/api/handler/ ./cmd/aurora/cmd/ ./e2e/

# 全量门槛
just check
just test
just lint
just race
# 桌面（container 装配被桌面使用）
just desktop-check
just desktop-test

# 性能（实现轮）
go test ./bench -run '^$' -bench 'TokenWriteAudit' -benchtime=3x -count=3
```

形式化跟进（独立任务，不在本次写库）：把 `Outbox.tla` 的 `Commit` 改为“提交时原子
追加 audit”，为 fallback 装配保留 `PublishParked/PublishLost`，新增
`CommittedAudited == \A e: committed ⇒ Visible(e)` 作为 `INVARIANT`，重跑
`TLA2TOOLS=/tmp/tla2tools.jar just formal` 并更新 phase7-formal 的 CrashWindow 行；
在模型更新前，本文只声称实现级设计，不声称“已被模型证明”。

## 7. 原型与测量

### 7.1 原型是什么

位置：`/tmp/r15-proto/`（独立 Go module，`modernc.org/sqlite v1.62.0`，未入库）。它用
与仓库一致的 schema（`blocks`、`accounts`、`events` + 6 个索引、`pending_events` +
索引，DDL 抄自 `event_store.go` 与 `blockchain/load.go`）、两个到同一文件的连接
（token 连接带 `_txlock=immediate&_busy_timeout=5000`，事件连接只带 `_busy_timeout`）、
WAL，模拟一次 token transfer 的写路径：

- `tx-only`：只做 block + 两条余额更新的业务事务（用于归因）。
- `baseline`：业务事务提交后，事件连接 autocommit `INSERT INTO events`（今天的形状）。
- `tx-pending`：业务事务里额外 `INSERT OR IGNORE INTO pending_events`（A1 的捕获成本）。
- `A1`：`tx-pending` + 一个投递事务（`INSERT events` + `DELETE pending`）。
- `A1-split`：`tx-pending` + 两次 autocommit（insert、delete）。
- `A1-lazy`：`tx-pending` + autocommit insert，pending 行交给 drainer 批量删；另测
  drainer 的 50 行/事务批量成本。
- `A2`：业务事务里直接 `INSERT INTO events`，无第二次提交。
- `A2-ignore`：A2 + 提交后 autocommit `INSERT OR IGNORE`（模拟“保留总线通知、handler
  幂等空写”的折中）。

每轮 200 op（20 warmup），7 轮，各变体**交错**执行以抵消机器负载漂移；取每 op 的
wall time 中位数与 p95。运行环境：`nproc=128`、AMD EPYC 7742 量级共享机器、load
average 98–120（每次运行前后记录），Go 1.27.4。

### 7.2 测量结果（µs/op，中位数）

| 变体      | Run 1（load 107→99） | Run 2（load 99→120） | Run 3（load 106→98） | 方向（相对 baseline） |
| --------- | -------------------: | -------------------: | -------------------: | --------------------- |
| tx-only   |                207.4 |                226.7 |                359.1 | 噪声较大，仅作归因    |
| baseline  |                270.4 |                324.2 |                258.3 | —                     |
| A1        |                354.3 |                391.0 |                331.7 | +21% ~ +31%           |
| A1-split  |                371.6 |                405.4 |                357.5 | 更高                  |
| A2        |                224.7 |                234.7 |                176.3 | **−17% ~ −32%**       |
| A2-ignore |                271.2 |                271.6 |                212.4 | 约 −18% ~ 0%          |
| A1-lazy   |                330.4 |                332.0 |                291.8 | +13% ~ +23%           |

A1-lazy 的 drainer 批量成本（同一份原型，已全部在 events 里的行按 50 行/事务
`INSERT OR IGNORE` + `DELETE`）：Run 1 **21.0 µs/行**，Run 2 **36.6 µs/行**，
Run 3 **20.2 µs/行**，批后 pending 归零。

**归因（结构性，不依赖单次数字）：**

- baseline 有两次提交（业务事务 + 事件 INSERT）；A2 只有一次，省掉的正是第二次
  fsync/提交。
- A1 在 baseline 之上又多了 pending INSERT、投递事务里的 events INSERT + pending
  DELETE 的页写，且仍有两次提交；A1-lazy 省掉同步 DELETE 但保留 pending INSERT 与
  drain 成本。
- `tx-only` 在 Run 3 明显偏高（359.1 µs，与其他两次 207/227 不一致），说明共享机器
  的 fsync 抖动不可忽视；因此本文只使用**方向**与跨三次运行一致的中位数区间，不把
  单个绝对值当结论。仓库内的性能验收必须用 §6.3 的同机 3 次中位数重测。

### 7.3 耐久性证据（原型的子进程检查）

原型用子进程验证 SQLite 提交的持久性（不是仓库测试，不替代 AC3 的实现轮测试）：

```text
exit-child after reopen: blocks=2 events=0 pending=1        # A1: 提交后立刻 exit(0)
after restart drain:     blocks=2 events=1 pending=0        # A1: 重启后 drainer 补投
A2 exit-child after reopen: blocks=2 events=1 pending=0     # A2: 事件已随提交落库
SIGKILL after commit:    blocks=2 events=0 pending=1        # A1: SIGKILL 后 pending 行仍在
A2 SIGKILL after commit: blocks=2 events=1 pending=0        # A2: SIGKILL 后 events 行仍在
rolled-back tx:          blocks=1 events=0 pending=0        # 回滚：pending 与 events 都不留
```

这些输出证明两件事：A1 的 pending 行确实能跨进程退出/SIGKILL 存活并由 drainer 补投；
A2 的 events 行确实与业务提交原子落库，不需要任何投递步骤。它们**不**证明断电/磁盘
故障下的 SQLite WAL 持久性（原型只覆盖进程级崩溃），该边界与 phase7-formal §6 的
声明一致。

### 7.4 原型的局限

- 原型是**写路径模型**，不是真实 `token.Service`：block 数据、余额更新、payload 都
  做了简化；绝对 µs 不能与阶段 3 的 `AddBlock` 465 µs/块或阶段 7 的导入数字直接比较，
  只能在同一原型内比较变体方向。
- 机器是共享的，load 98–120；p95 与单次绝对值抖动大，已用交错执行 + 3 次运行缓解。
- 没有覆盖：多进程并发、drainer 与写路径竞争、真实 7 个操作、真实 UUID/签名/JSON
  编码、断电、桌面/CLI 进程生命周期。
- 原型未入库、未提交；实现轮应在 `bench/` 里用真实 service 重测（§6.3）。

### 7.5 与仓库既有数字的交叉参照

| 来源                                                         | 数字                                                                  | 与本文的关系                                                 |
| ------------------------------------------------------------ | --------------------------------------------------------------------- | ------------------------------------------------------------ |
| [phase3-performance.md](phase3-performance.md) 第 124 行     | `AddBlock` 基线 465 µs/块，写事务/fsync 支配                          | 说明“每次提交很贵”，A2 少一次提交的收益方向                  |
| [phase7-import.md](phase7-import.md) 第 17–22 行             | 10k 导入 7.242 s（724 µs/record）；每记录事务固定开销约 153 µs/record | 方案 B 的额外预写提交与 A1 的第二次提交，按这个量级估算成本  |
| [phase7-import.md](phase7-import.md) 第 96 行                | `RepositorySave` 实测 410.7 µs/record（一次 Save 一个事务）           | 单次 autocommit 写的量级参照                                 |
| [phase8-import-batch.md](phase8-import-batch.md) 第 12–13 行 | 批处理 7.34 s → 5.14 s（1.43x），提交 10,000 → 20                     | “减少提交次数”是仓库已经验证过的结构性优化，与 A2 的方向一致 |

## 8. 风险与未决

| 风险/未决项                                  | 影响                                                                                  | 缓解/建议                                                                                                              |
| -------------------------------------------- | ------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------- |
| Fail-closed：审计写失败会阻止业务提交        | 审计表不可写时 token 写操作失败；可用性耦合                                           | 同库同失败域（磁盘满/损坏两者都失败）；这是“宁可失败也不提交无审计”的选择；若业务不可接受，需产品决策而不是悄悄绕过    |
| 默认装配不再向总线发布 token 事件            | 未来新增订阅者会漏掉 token 事件（今天没有第二个订阅者）                               | 适配器保留 `Publish` 给非捕获路径；新增订阅者前先设计“已持久化”标记的提交后通知（或让该订阅者读 events 表）            |
| 历史 R15 缺口不可修复                        | 已丢失的事件无法从 block 恢复 amount/nonce/signature；approve 系列没有 block          | 只披露、不合成；把“不影响余额、只影响审计完整性”写进风险表与最终报告                                                   |
| 形式化模型与实现漂移                         | 在 `Outbox.tla` 更新前，A2 的保证只有实现级测试，不是模型结论                         | 独立任务更新模型（§6.3）；本文不把“已证明”写给 A2                                                                      |
| 默认装配不再产生 `ErrAuditPublishFailed`     | 依赖该错误码的客户端/脚本会看到更少的 500；错误语义从“已提交勿重试”变成“未提交可重试” | 保留 sentinel 与映射供 fallback；在 CHANGELOG/API 文档写清楚；客户端按“可重试”处理是安全的                             |
| outbox/handler 在默认装配中成为兜底/遗留路径 | 死代码复审会问“还有生产调用者吗”；维护者可能想删                                      | 仍有生产调用者（装配、drainer、CLI drain）与升级/fallback 价值；若长期保留，需在 ablation 文档里写清楚；不要在本轮删除 |
| 多进程/锁                                    | 审计行进入 token 事务后，单事务 WAL 更大；与 drainer/其他进程竞争同一写锁             | 锁范围不变（本来就在同一文件写 block/余额）；busy timeout 5s 不变；监控 SQLITE_BUSY 与 p95                             |
| `CreateToken` 无审计（§2.5）                 | “每个 committed token 操作都有审计”仍不成立                                           | 独立产品决策；A2 的 AC1 只覆盖 7 个已有审计事件的写操作                                                                |
| 回滚演练不足                                 | 回滚后旧路径行为未验证                                                                | §5.5 的 old→new→old 临时库演练 + 门槛重跑；回滚后观察 outbox/doctor                                                    |

**明确未决：** 是否在 A2 之后彻底删除 fallback 的 `AuditHandler`/outbox（建议：至少保留
一个版本周期用于旧 pending 行升级与第三方/内存装配）；是否给默认装配加“提交后通知”
（等出现第二个订阅者的真实需求再做，避免为不存在的需求增加标记/抽象）。

## 9. 参考

**代码（`db6b64b5`）：**

- 事务与发布：`internal/domain/token/service.go:166-182`；`service_mint.go:34-71`；
  `service_transfer.go:48-95`、`:149-197`；`service_burn.go:35-72`；
  `service_approve.go:41-52`、`:83-96`、`:131-144`。
- 事件对象与 payload：`internal/domain/token/event.go:24-35`、`:91-99`、`:135-143`、
  `:180-189`。
- 调度链：`internal/ledger/append.go:22-55`；`internal/infra/blockchain/block.go:186-288`。
- 总线、handler、outbox：`internal/infra/events/bus.go:65-98`、`:106-113`；
  `handlers.go:44-57`；`outbox.go:1-7`、`:28-39`、`:78-131`；
  `event_store.go:41-128`、`:130-136`、`:145-151`、`:165-174`、`:180-232`。
- 装配与 drainer：`internal/app/container/container.go:134-161`、`:180-186`；
  `cmd/aurora/cmd/token.go:22-82`；`cmd/api/main.go:275-279`；
  `internal/api/server.go:66-80`；`desktop/internal/deskapp/deskapp.go:180`。
- 错误与可观察性：`internal/domain/token/errors.go:63-70`；
  `internal/api/handler/helpers.go:65`、`:203-210`；`cmd/aurora/cmd/root.go:122-140`；
  `cmd/aurora/cmd/doctor.go:160-181`；`internal/api/metrics_gauge.go:21-49`；
  `internal/app/container/ports.go:67-110`。
- 测试：`internal/domain/token/service_test.go:1801-1866`；
  `internal/domain/token/audit_publish_property_test.go:232-380`；
  `internal/infra/events/outbox_test.go:53-110`；
  `internal/infra/sqlite/onchain_transaction_atomicity_test.go`；
  `internal/infra/events/integration_test.go`。

**文档/模型：**

- [phase7-formal.md](phase7-formal.md) §3、§4、§6（I18 的精确陈述与未覆盖边界）。
- [formal/tla/Outbox.tla](../../formal/tla/Outbox.tla)：`Commit` 第 69–75 行、
  `PublishLost` 第 105–114 行、抽象边界第 43–45 行。
- [risk-register.md](risk-register.md) R15、R7（模式变更/回滚）。
- [phase7-import.md](phase7-import.md)、[phase8-import-batch.md](phase8-import-batch.md)、
  [phase3-performance.md](phase3-performance.md)（提交成本与导入数字）。
- [final-report.md](final-report.md) §5.3；[phase8-iteration.md](phase8-iteration.md) §7；
  [phase1-properties.md](phase1-properties.md) I18。

**原型：** `/tmp/r15-proto/main.go`（未入库；构建
`GOFLAGS=-mod=mod GOPROXY=off go build -buildvcs=false -o r15proto .`，运行
`./r15proto`）。
