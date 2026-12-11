# 阶段 7：I18 审计事件与 outbox 的形式化建模

**日期：** 2026-12-11  
**基线：** `7c0394ea`（main；本轮改动全部在本地，未提交）  
**工具：** TLA+ / TLC 2.19（`tla2tools.jar` v1.7.4，Java 27.0.1.1）  
**模型目录：** [formal/](../../formal/README.md)  
**输入不变量：** [phase1-properties.md](phase1-properties.md) 的 I18（I1–I20 其余条目仍以阶段 4/6 为准）  
**运行：** `TLA2TOOLS=/path/to/tla2tools.jar just formal`

## 1. 结论

1. **I18 有了专门的模型**：新增 `formal/tla/Outbox.tla` 与 `Outbox.cfg`。TLC 在
   3 个事件/操作上有界穷举 **3004 generated / 782 distinct states**，安全不变量
   无违例；时序性质 `PROPERTY Live` 检查 3 个分支、合计 2346 个 distinct state，
   同样通过。连同阶段 4/6 的七个模型，`just formal` 的 8 个检查全部输出
   `Model checking completed. No error has been found.`，退出码 0（约 9.8s）。
2. **I18 的“恰好一次”必须拆开表述，不能整体宣称。** 模型证明的是四条安全性质
   与一条条件时序性质：NoPhantom（可见审计事件 ⇒ 操作已提交）、NoDuplicate
   （每个 event id 至多一行）、SavedVisible（直接 Save 成功 ⇒ 可见）、
   CapturedWhenEnqueued（outbox 入队成功 ⇒ 投递前不会静默丢失）；以及
   “已捕获的 committed 事件在弱公平与投递最终成功的前提下最终可见”。模型
   **不**声称“每个 committed 操作都恰好有一条审计”。
3. **两条损失路径被明确建模并各有见证**：
    - `PublishLost`：直接 `Save` 与 `EnqueuePending` 都失败时，handler 返回原始
      Save 错误，上层得到 `ErrAuditPublishFailed`，操作保持已提交，审计事件可能
      丢失。`/tmp` 里的 `NoLossYet` 见证运行给出 14/14 state、3 状态轨迹，证明
      该分支可达而不是被守卫真空禁用。
    - 提交后、发布/入队前的**崩溃窗口**没有建模。真实实现里进程在这一步退出会
      直接丢掉审计事件且不产生任何错误；这是模型覆盖不到的残余风险（§6）。
4. **反例机制有效**：三个要求的削弱变体都被 TLC 抓到——publish-before-commit
   （8/8 state，2 状态即违反 NoPhantom）、去掉按 event id 去重（268/135，
   5 状态出现 `<<e1,e1>>`）、投递失败丢弃 outbox 行（77/53，4 状态违反
   CapturedWhenEnqueued）。另做两个有效性对照：loss 分支可达（14/14）；
   去掉 drain 弱公平后 `Live` 被违例（3004/782），说明时序性质不是空洞的。
   `-coverage 1` 显示所有动作（含 `Abort`、`PublishLost`、`DrainFailure`）
   都在搜索中执行过（§5）。
5. **没有把模型结论冒充机械化证明**：模型是手工抽象，不建模真实 SQLite 锁、
   多进程、wall-clock 退避、崩溃/重启、handler panic。安全不变量对任意事件数
   有归纳论证；TLC 只在 3 个事件上做有界交叉验证（§4、§6）。

## 2. 模型、结果与映射

八个检查的 TLC 结果（`TLA2TOOLS=/tmp/tla2tools.jar just formal` 一次完整运行，
2026-12-11 16:56 +08:00，退出码 0）：

| 模型            | 常量（cfg）                            | TLC 结果（generated / distinct states） | 对应实现                                                                               |
| --------------- | -------------------------------------- | --------------------------------------: | -------------------------------------------------------------------------------------- |
| `Token.tla`     | 3 账户、初始 3、上限 6、单次 <= 2      |                           1366 / **84** | `domain/token/service_{mint,transfer,burn}.go`、`sqlite/token_balances.go`             |
| `Nonce.tla`     | 2 身份、每身份 3 次 claim              |                             25 / **16** | `infra/events/replay.go ClaimNextNonce`（SQLite UPSERT）                               |
| `Voting.tla`    | 2 voter、2 candidate、2 session        |                           837 / **361** | `app/votingapp/castvote.go`、`sqlite/voting.go` claims、`results.go`                   |
| `Ledger.tla`    | 2 种 payload、最多 3 块                |                             15 / **15** | `infra/blockchain/block.go appendBlock`、`load.go`、`VerifyIntegrity`                  |
| `NFT.tla`       | 2 NFT、3 actor、操作上限 4             |                           953 / **289** | `domain/nft/service.go`、`sqlite/nft.go`                                               |
| `Allowance.tla` | 3 actor、额度上限 2、金额上限 2        |                     1240030 / **19683** | `domain/token/service_approve.go`、`service_transfer.go`、`sqlite/token_approvals.go`  |
| `Integrity.tla` | 2 种 payload、最多 3 行（含 height 0） |                           389 / **124** | `infra/blockchain/load.go`（reload + fail-closed）、`chain_verify.go VerifyIntegrity`  |
| `Outbox.tla`    | 3 事件/操作                            |                          3004 / **782** | `infra/events/handlers.go`、`outbox.go`、`event_store.go`；`domain/token/service_*.go` |

`Outbox.cfg` 同时检查 `INVARIANT Inv` 与 `PROPERTY Live`。TLC 的 liveness 检查
报告 `Checking 3 branches of temporal properties ... with 2346 total distinct
states`（每个事件一个分支、每分支 782 个 state）。

复跑命令（八个检查都输出 `Model checking completed. No error has been found.`）：

```bash
cd /workspace/aurora
TLA2TOOLS=/tmp/tla2tools.jar just formal
```

`tla2tools.jar` 不入库，下载方式见 [formal/README.md](../../formal/README.md)。
模型不是从 Go 代码自动抽取的；Outbox 的动作映射如下：

| 模型动作           | 实现位置                                                                               | 语义来源 / 原子性假设                                                                                           |
| ------------------ | -------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------- |
| `Commit` / `Abort` | `token/service_{mint,burn,transfer,approve}.go` 的 `withBlockTransaction` / 单条仓储写 | 事务提交或回滚；事件对象可在事务前构造，但 `Publish` 只在 `err == nil` 后执行（ISS-074）                        |
| `PublishSaved`     | `AuditHandler.Handle` → `SQLiteEventStore.Save`（`INSERT INTO events`）                | Save 与审计行同一次 autocommit INSERT；`events.id` 是主键                                                       |
| `PublishParked`    | `AuditHandler.Handle`：Save 失败、`EnqueuePending` 成功                                | `INSERT OR IGNORE INTO pending_events`；handler 返回 nil，操作视为已捕获                                        |
| `PublishLost`      | `AuditHandler.Handle`：Save 与 `EnqueuePending` 都失败                                 | handler 返回原始 Save 错误 → `errdetail.Wrap(ErrAuditPublishFailed, err)`；操作仍已提交                         |
| `DrainSuccess`     | `OutboxDrainer.DrainOnce`：`SaveIdempotent` 成功；`DropPending` 成功或失败             | `INSERT OR IGNORE INTO events`（按 event id 幂等）；drop 失败只记日志、pending 行保留，下一轮重投递是无害 no-op |
| `DrainFailure`     | `DrainOnce`：`SaveIdempotent` 失败 → `BackoffPending(attempts, next_attempt_at)`       | 行留在 outbox；模型把重试节奏抽象成 stutter                                                                     |
| `Visible(e)`       | `events` 表按 id 可读（history/audit 读路径）                                          | 模型里 `audit` 是追加序列，唯一性由插入守卫（= 主键 + 每操作一个 UUID）表达                                     |

生产装配只订阅一个全局审计 handler，并把它接上同一个 event store 作为 outbox：
`internal/app/container/container.go` 的 `eventBus.SubscribeAll(NewAuditHandlerWithOutbox(eventStore, eventStore).Handle)`
与 `cmd/aurora/cmd/token.go` 的同名装配；CLI 在关闭句柄前额外执行一次
`DrainOnce`。模型按这个单订阅者形态建模；bus 的“任一 handler 失败即短路”
时序在 §6 说明。

## 3. I18 的精确状态

阶段 1 把 I18 写成“审计事件当且仅当事务提交后发布（无幻影事件）”，阶段 4 标为
“属性/回归”。本轮把它拆成可分别检查的陈述：

阶段 4 报告第 3 节里的 I18 状态行没有回改；本轮补模型后，I18 以本报告为准。

| I18 子项             | 精确陈述                                                                                                          | 模型检查                               | 强度 / 条件                                                                                                                                             |
| -------------------- | ----------------------------------------------------------------------------------------------------------------- | -------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------- |
| NoPhantom            | 可见的审计行 ⇒ 对应操作已提交                                                                                     | `NoPhantom` + TLC 782 state            | 安全；在模型假设内无条件成立                                                                                                                            |
| NoDuplicate          | 每个 event id 至多一行可见审计                                                                                    | `NoDuplicate`                          | 安全；真实由 `events.id` 主键与每操作一个 UUID 保证；`INSERT OR IGNORE` 让已落库的重投递成为无害 no-op（去掉它不会写重复行，而是让 pending 行卡在重试） |
| SavedVisible         | 直接 Save 成功 ⇒ 该事件可见                                                                                       | `SavedVisible`                         | 安全；autocommit INSERT 的语义                                                                                                                          |
| CapturedWhenEnqueued | `EnqueuePending` 成功 ⇒ 事件在可见之前始终存在于 outbox（不会被静默删除）                                         | `CapturedWhenEnqueued`                 | 安全；条件于 enqueue 成功                                                                                                                               |
| EventuallyVisible    | committed 且已捕获（Save 成功或已入 outbox）⇒ 最终可见                                                            | `Live`（`PROPERTY`）                   | 时序；条件：drainer 持续运行、每个 due 事件被反复尝试（弱公平）、投递最终成功（失败是瞬时的）                                                           |
| LossPossible         | Save 与 enqueue 都失败 ⇒ 审计**可能丢失**；操作保持 committed；上层收到 `ErrAuditPublishFailed`，且不得重试该操作 | `PublishLost` + `NoLossYet` 反例（§5） | 显式允许的条件分支；不保证 exactly-once                                                                                                                 |
| CrashWindow          | 提交后、发布/入队前进程退出 ⇒ 审计丢失且无错误                                                                    | **未建模**                             | 残余风险：真实实现没有事务性 outbox 或崩溃恢复补偿（§6）                                                                                                |

**口径修正（finding）。** 实现与测试已经明确“双失败即可能丢审计”：`handlers.go`
注释写明“若连 enqueue 都失败，审计记录真正丢失”，`errors.go` 的
`ErrAuditPublishFailed` 注释写明“操作已提交、审计未能持久化、调用方不得重试”，
`TestAuditHandler_NoOutboxSurfacesSaveFailure` / `TestAuditPublishFailure_OpStillCommits`
分别钉住这两半。因此 I18 不能写成无条件的“恰好一次”；本报告把它重述为
“无幻影 + 有键去重 + 捕获后不静默丢失 + 条件性最终可见；双失败允许丢失”。
这不是新缺陷，而是把原有实现契约写准确。

**“恰好一次”的实际成立条件：** 操作提交，且 publish 调用确实发生，且
（直接 Save 成功 或 EnqueuePending 成功）。缺少任一条件时，可能的后果是**丢失**
而不是重复；直接 Save 路径的重复（同一 event id 被发布两次）在实现里是编程错误，
plain INSERT 会返回主键冲突，模型用 `~Visible(e)` 守卫表达这一点。

**可观察性上的一个真实边界：** 走 `PublishParked` 成功时，操作返回成功，但审计行
要等 drainer 下一轮才出现（读后写不保证立即可见）；桌面/CLI 的 outbox 积压
指标与 `aurora doctor` 的 outbox 行暴露这段延迟。模型用 `CapturedWhenEnqueued` +
`Live` 表达“不丢、最终可见”，不声称同步可见。

## 4. 归纳论证（模型层证明）

以下论证对任意事件数成立；TLC 只在 cfg 的 3 个事件上穷举同一组转移，两者独立。

### 4.1 安全不变量

`audit` 是事件 id 的追加序列，`Visible(e)` 表示 `e` 在序列中；`outbox` 是
`pending_events` 的集合；`outcome[e]` 记录该事件的发布结果
（`none`/`saved`/`parked`/`lost`）。

- **NoPhantom.** `Init` 时 `audit = <<>>`。`PublishSaved` 要求
  `opState[e] = "committed"`；`PublishParked` 也要求 committed，且 `outbox` 只能
  由它增加；`DrainSuccess` 只处理 `outbox` 中的事件，而 `outbox` 中每个事件都
  来自一次 committed 的 `PublishParked`；`Commit`/`Abort` 之外没有动作改变
  `opState`，且 committed 不能再变成 aborted。因此所有可达状态满足
  `Visible(e) ⇒ opState[e] = "committed"`。
- **NoDuplicate.** `PublishSaved` 在 `~Visible(e)` 时追加；`DrainSuccess` 用
  `IF Visible(e) THEN audit ELSE Append(audit, e)` 追加（`INSERT OR IGNORE` 的
  有键插入）。`audit` 从不缩短，两个追加动作都保证追加后序列仍无重复 id，
  `Init` 为空序列，故 `NoDuplicate` 归纳成立。真实实现的第一层保证是
  `events.id TEXT PRIMARY KEY`（重复直接报错）与每操作只生成一个 UUID 事件；
  模型把这两层合并成“按 id 的有键插入”。
- **SavedVisible.** `PublishSaved` 同时置 `outcome[e] = "saved"` 并追加 `e`；
  之后没有动作移除 audit 行，故 saved ⇒ visible 保持。
- **CapturedWhenEnqueued.** `outcome[e] = "parked"` 只由 `PublishParked` 设置，
  它在同一步把 `e` 加入 `outbox`。唯一从 `outbox` 移除动作是 `DrainSuccess`，
  而它在同一步把 `e` 追加到 `audit`（无论 drop 成功还是失败）。因此
  `parked ⇒ Visible(e) ∨ e ∈ outbox` 在每一步保持：drop 失败时行仍在 outbox，
  drop 成功时事件已可见。`BackoffPending` 失败也只记日志、不删行，模型里是
  stutter。
- **LostAfterCommit.** `outcome[e] = "lost"` 只在 `PublishLost` 中设置，该动作
  要求 `opState[e] = "committed"`；committed 是终态。所以“双失败后操作仍已提交”
  是模型的不变量，而不是假设。

### 4.2 时序性质 Live

```text
Live == \A e \in Events: CommittedCaptured(e) ~> Visible(e)
Fairness == \A e \in Events: WF_vars(DrainSuccess(e))
Spec == Init /\ [][Next]_vars /\ Fairness
```

`CommittedCaptured(e)` 指 `opState[e] = "committed"` 且
`outcome[e] ∈ {"saved", "parked"}`。证明：若某状态满足它且事件尚不可见，则
`SavedVisible` 排除 `saved`，故 `outcome[e] = "parked"`；由 Captured 不变量，
`e ∈ outbox`，且只有 `DrainSuccess(e)` 能移除它。`DrainSuccess(e)` 在
`e ∈ outbox` 的每个状态都使能，因此在 `e` 可见之前持续使能；`WF_vars(DrainSuccess(e))`
迫使它最终发生，而它发生时 `audit` 必然已包含 `e`（若之前已包含则不变）。故
`◇Visible(e)`。

**公平性与前提的准确表述：**

1. **每个事件单独弱公平**（不是整个 drain 循环的弱公平）。依据是
   `DrainOnce` 对 `ListDuePending` 返回的每个 due 事件都尝试一次
   `SaveIdempotent`，所以一个一直留在 outbox 的事件会在每一轮被再次尝试；
   模型忽略 wall-clock 的 `next_attempt_at`，把“到点”抽象为始终 due。
2. **drainer 必须持续运行**：API/桌面由后台循环启动（`StartAuditOutboxDrainer`），
   CLI 在关闭句柄前执行一次 `DrainOnce`。命令行只投递一次：若那次失败，事件留在
   outbox，需要下一次 token 命令或启动服务才会继续投递。模型假设有持续的
   drainer；不假设崩溃。
3. **投递最终成功**：`SaveIdempotent` 永久失败（目标库永久不可用）时，事件会一直
   留在 outbox，`Live` 不成立；模型用“成功动作始终使能 + 弱公平”表达“失败是
   瞬时的”。这与 outbox 的设计目标一致，但不能证明永久故障下最终可见。
4. 批量上限 `outboxBatch = 50` 被忽略；3 个事件的模型里每个事件每轮都会被尝试。

### 4.3 为什么不能宣称无条件 exactly-once

- **双失败丢失**（模型内）：`PublishLost` 可达，`outcome = "lost"` 时
  `audit` 为空、`outbox` 为空、`opState = "committed"`。上层拿到
  `ErrAuditPublishFailed`；按 `errors.go` 的契约不得重试操作，否则会重复已经
  提交的金额变动。模型只保证“没有幻影、没有重复、已捕获的不静默丢失”。
- **崩溃窗口**（模型外）：`Commit` 与 `PublishSaved`/`PublishParked` 之间没有
  原子性。模型允许 committed 后永不发布（安全不变量仍成立），这正好对应真实
  实现中进程在两次调用之间退出；不会有 outbox 行，也没有错误返回。模型没有
  把这条路径变成不变量违例，报告把它列为残余风险而不是“已证明安全”。

## 5. 反例与见证（检查器有效性验证）

在 `/tmp/formal-i18/` 下复制新模型，每次只削弱一处，用同一份 `.cfg` 运行
TLC；仓库中的模型文件没有被改动。三个要求的变体全部被 TLC 报违例
（invariant 退出码 12，temporal 退出码 13）：

| 变体      | 破坏方式                                                                                                                  | TLC 结果                                                                                                                                                                                                                             |
| --------- | ------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `phantom` | `PublishSaved/PublishParked/PublishLost` 的前置 `opState[e] = "committed"` 改为 `opState[e] \in {"pending", "committed"}` | `Invariant Inv is violated`；**8 generated / 8 distinct**；2 状态轨迹：`audit = <<e1>>` 而 `opState[e1] = "pending"` → NoPhantom 违例                                                                                                |
| `dedupe`  | `DrainSuccess` 把 `IF Visible(e) THEN audit ELSE Append(audit, e)` 改成无条件 `Append(audit, e)`                          | `Invariant Inv is violated`；**268 generated / 135 distinct**；5 状态轨迹：`Init → Commit(e1) → PublishParked(e1) → DrainSuccess`（drop 失败，`audit=<<e1>>`, `outbox={e1}`）→ `DrainSuccess`（`audit=<<e1,e1>>`）→ NoDuplicate 违例 |
| `drop`    | `DrainFailure` 改为 `outbox' = outbox \ {e}`（投递失败即丢行）                                                            | `Invariant Inv is violated`；**77 generated / 53 distinct**；4 状态轨迹：`Init → Commit(e1) → PublishParked(e1) → DrainFailure` 后 `outcome[e1]="parked"`、`audit=<<>>`、`outbox={}` → CapturedWhenEnqueued 违例                     |

两个额外见证运行：

| 见证                   | 做法                                                                                      | TLC 结果                                                                                                                                                         |
| ---------------------- | ----------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `lostwitness`          | 加 `NoLossYet == \A e \in Events: outcome[e] /= "lost"` 作为 `INVARIANT`，去掉 `PROPERTY` | `Invariant NoLossYet is violated`；**14 generated / 14 distinct**；3 状态轨迹 `Init → Commit(e1) → PublishLost(e1)`：操作 committed 而审计丢失                   |
| `liveness`（无公平性） | 保留模型，只把 `Fairness` 改为 `TRUE`，继续检查 `PROPERTY Live`                           | `Temporal properties were violated`；**3004 generated / 782 distinct**；7 状态反例以 `PublishParked(e1)` 后永远 stutter 结束，`e1` 从未可见 → 证明 `Live` 非空洞 |

**去重变体的诚实边界：** 真实 SQLite 里 `events.id` 是主键，去掉
`INSERT OR IGNORE` 后第二次投递会返回 PK 冲突，而不是写入重复行；后果是 pending
行永远删不掉（outbox 一直积压），而不是审计重复。因此 NoDuplicate 的真实保证是
“主键 + 每操作一个 UUID + OR IGNORE 让重投递无害”三者叠加；模型把 keyed insert
合并成插入守卫，`dedupe` 变体验证的是“若没有按 id 去重，协议本身会重复投递”的
判别力，而不是声称当前实现会写重复行。

`-coverage 1` 的原始摘录（在 `/tmp` 的副本上运行，确认被守卫的动作确实可达）：

```text
<Commit ...>: 7:225
<Abort ...>: 19:225
<PublishSaved ...>: 159:219
<PublishParked ...>: 64:219
<PublishLost ...>: 94:219
<DrainSuccess ...>: 438:1278
<DrainFailure ...>: 0:639
```

`DrainFailure` 是 stutter（不产生新的 distinct state），但被执行过；`Abort`、
`PublishLost` 与两个 drain 动作都在搜索中，说明“回滚不发布”“双失败丢失”
“投递失败保留/重投”都不是空守卫。

复现方式（变体文件在 `/tmp`，不提交）：

```bash
mkdir -p /tmp/formal-i18/phantom
cp formal/tla/Outbox.tla formal/tla/Outbox.cfg /tmp/formal-i18/phantom/
# 按上表改一处后：
cd /tmp/formal-i18/phantom
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -config Outbox.cfg Outbox.tla
```

`dedupe` 与 `drop` 同理：各复制一份模型，分别改 `DrainSuccess` 的追加条件、
`DrainFailure` 的 `outbox'`；`lostwitness` 在副本里加 `NoLossYet` 并把 cfg 的
`INVARIANT` 换掉；`liveness` 只把 `Fairness` 改为 `TRUE`。

## 6. 范围、假设与未覆盖

- **不是对 Go 代码的机械化证明。** TLA+ 模型是手工抽象，Go 实现没有被抽取或
  翻译验证；§2 的动作映射给出每个动作对应的实现位置与原子性假设。模型在
  3 个事件上有界穷举，归纳论证负责任意事件数，但论证本身是人工的。
- **有界常量。** cfg 取 3 个事件/操作；TLC 穷举该常量下的全部交错，归纳论证
  覆盖任意事件数。事件是同一抽象类的同构副本，3 个已能让多个事件同时处于
  不同阶段；没有逐个枚举更大的事件数。
- **事件身份假设。** 每个事件 id 是一个操作生成的 UUID（`NewBaseEvent` 用
  `uuid.New()`；typed token event 同样每次操作新建），不同操作不共享 id；
  `Save` 的重复直接发布是编程错误，模型用 `~Visible(e)` 守卫。模型不证明
  UUID 唯一性。
- **单订阅者假设。** 生产装配只把审计 handler 注册为全局订阅者
  （`container.go`、`cmd/aurora/cmd/token.go`）；`SyncEventBus.Publish` 的
  “任一 handler 失败即短路返回”没有被建模。如果以后在审计 handler 之后再加
  一个会失败的订阅者，调用方也会收到 `ErrAuditPublishFailed`，而审计其实已经
  落库——这与本模型的 `PublishLost` 语义不同，需要重新检查口径。
- **并发与多进程。** 模型把每个动作当成原子步骤；不建模 `BEGIN IMMEDIATE`、
  `SQLITE_BUSY`/`busy_timeout`、WAL、并发 drainer。多进程同时投递同一行时，
  真实实现依赖 `events.id` 主键阻止重复行、`INSERT OR IGNORE` 容纳并发重投递，
  但本模型没有证明这一点。
- **进程与崩溃。** 不建模进程崩溃、重启、以及 `DrainOnce` 与关闭句柄的竞争。
  关键残余风险是 §3 的 CrashWindow：提交后、publish 前进程退出会丢失审计且
  不报错；outbox 只覆盖“publish 已经开始但 Save 失败”的窗口。断电/磁盘故障下
  SQLite 的 WAL 持久性也不在模型内（模型只抽象地假设 enqueue 成功后行是持久的）。
- **重试节奏。** `next_attempt_at`、`attempts`、`outboxBackoffBase/Cap`、
  每秒 ticker、`outboxBatch = 50`、due-time 过滤、`ListDuePending` 排序都没有
  建模；模型把失败重试抽象为 stutter，把“最终成功”写成公平性假设。永久失败的
  目标库会让事件永久留在 outbox（安全不丢，但不满足 `Live`），这需要靠
  `aurora_outbox_pending_events` / `aurora_outbox_oldest_pending_seconds` /
  `aurora doctor` 的 outbox 行监控发现。
- **handler panic。** `SyncEventBus.runHandler` 会 recover panic 并只记日志，
  随后 `Publish` 返回 nil；如果审计 handler 自身 panic，事件会丢失且不会进入
  outbox，也不会报错。模型假设 handler 不 panic；这是实现层面的低概率缺口，
  不在本模型覆盖范围。
- **范围只到 token 操作。** I18 的来源是 `domain/token/service_*.go`；NFT、
  voting、lottery、oracle 的发布点共享同一 handler/outbox，但各自的“发布在
  事务之后”没有逐个建模。模型证明的是 handler/outbox 协议，不是每个模块的
  调用点。

## 7. 门禁 7 验收

| 验收项               | 证据                                                                                          | 结论 |
| -------------------- | --------------------------------------------------------------------------------------------- | ---- |
| I18 有模型与归纳论证 | `Outbox.tla`：TLC 3004 generated / 782 distinct；§4 五条安全不变量与 Live 的归纳/公平性论证   | 通过 |
| 条件保证写清楚       | §3 子项表；双失败丢失有 `PublishLost` + `NoLossYet` 见证；崩溃窗口列为残余风险                | 通过 |
| liveness 不空洞      | 去掉 drain 公平性后 TLC 报 `Temporal properties were violated`（3004/782）                    | 通过 |
| 反例机制有效         | publish-before-commit（8/8）、去重删除（268/135）、投递失败丢行（77/53）三变体均被 TLC 报违例 | 通过 |
| 新检查进入可复跑门禁 | `just formal` 八个检查全绿、退出码 0；`Outbox.cfg` 已入库                                     | 通过 |
| 范围与未覆盖明确     | §6 逐条列出崩溃/并发/退避/panic/单订阅者/模块范围                                             | 通过 |
| 不改动他人范围       | 只改 `formal/`、`justfile`、本报告；没有改 Go 代码、其他质量文档或仓库历史；无 commit/push    | 通过 |

**门禁 7 判定：通过。** I18 从“属性/回归”提升为“模型证明（抽象）+ 条件明确的
时序性质”；报告没有把“恰好一次”扩大成实现不具备的无条件保证。模型文件、cfg、
运行配方已入库；`tla2tools.jar` 仍不入库，下载方式见
[formal/README.md](../../formal/README.md)。

## 8. 精确复跑命令

```bash
cd /workspace/aurora

# 八个模型（含 Outbox 的 INVARIANT Inv + PROPERTY Live）
TLA2TOOLS=/tmp/tla2tools.jar just formal

# 只跑 Outbox
java -cp /tmp/tla2tools.jar tlc2.TLC \
  -deadlock -config formal/tla/Outbox.cfg formal/tla/Outbox.tla

# 动作覆盖（在副本上跑，避免在仓库里留下统计文件）
mkdir -p /tmp/formal-i18/coverage
cp formal/tla/Outbox.tla formal/tla/Outbox.cfg /tmp/formal-i18/coverage/
cd /tmp/formal-i18/coverage
java -cp /tmp/tla2tools.jar tlc2.TLC \
  -deadlock -coverage 1 -config Outbox.cfg Outbox.tla
```
