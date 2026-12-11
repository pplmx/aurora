# 阶段 12：I18 审计事务内捕获（A2）的形式化模型更新

**日期：** 2026-12-11  
**基线：** `ac57fdce`（main；A2 与配套基础设施已提交，本轮只改 `formal/` 与本文档，未提交）  
**工具：** TLA+ / TLC 2.19（`tla2tools.jar` v1.7.4，Java 27.0.1.1）  
**模型目录：** [formal/](../../formal/README.md)  
**输入不变量：** [phase1-properties.md](phase1-properties.md) 的 I18  
**设计/实现来源：** [phase9-audit-window.md](phase9-audit-window.md) §5（A2 设计）、[phase12-audit-atomic.md](phase12-audit-atomic.md)（实现、测试与证据）  
**运行：** `TLA2TOOLS=/path/to/tla2tools.jar just formal`

## 1. 结论

1. **[formal/tla/Outbox.tla](../../formal/tla/Outbox.tla) 与
   [Outbox.cfg](../../formal/tla/Outbox.cfg) 更新为显式两模式**：captured（默认
   SQLite 装配，A2）与 fallback（非事务装配、旧 pending 行）。cfg 的
   `Modes = {"captured", "fallback"}` 让一次 TLC 运行覆盖两种模式、2 个初始状态。
   `just formal` 的 11 个检查全部输出
   `Model checking completed. No error has been found.`，退出码 0
   （2026-12-11 21:00:58–21:01:11 +08:00，约 13s）。
2. **Outbox 结果：** TLC 有界穷举 **3,065 generated / 820 distinct states**
   （深度 10）。按模式拆分：captured 61/38、fallback 3,004/782，合计 3,065/820
   （782 + 38 = 820）；`PROPERTY Live` 检查 3 个分支、合计
   **2,460 total distinct states**（820 × 3），同样通过。
3. **captured 模式把 R15 模型化为“提交即捕获”。** `CommitCaptured` 在同一个
   原子步骤里写 `opState[e] = "committed"`、`outcome[e] = "captured"` 与
   `audit`；`RecordInTx` 失败只能走 `Abort`（整笔回滚）。因此
   `CommittedAudited`（committed ⇒ captured ∧ visible）在该模式成立，且
   captured 模式没有任何 publish/park/lost/drain 动作——没有提交后窗口、没有
   pending 行、不依赖 drainer。
4. **fallback 模式保留阶段 7 的语义。** `CommitFallback` 先提交，
   `PublishSaved`/`PublishParked`/`PublishLost` 在提交后发生，drain 成功投递、
   失败只退避。`NoPhantom`、`NoDuplicate` 两种模式共享；
   `CapturedWhenEnqueued`、`SavedVisible`、`LostAfterCommit` 与 `Live` 只约束
   fallback。fallback 仍允许“提交后进程退出、从未发布”的状态（安全不变量不报
   违例），模型**不**声称该路径无窗口。
5. **三个要求的反例都被 TLC 以退出码 12 抓到，并定位到单一子不变量：**
   captured 提交不写事件 → `CommittedAudited`（2/2 states，2 状态轨迹）；
   fallback 重复投递 → `NoDuplicate`（268/135 states，5 状态轨迹）；
   fallback 投递失败丢 outbox 行 → `CapturedWhenEnqueued`
   （77/53 states，4 状态轨迹）。另做两个见证：captured 提交可达（2/2，证明
   `CommittedAudited` 非空真）；去掉 drain 弱公平后 `PROPERTY Live` 被违例
   （3,004/782，退出码 13，8 状态轨迹，证明 liveness 非空真）。`-coverage 1`
   显示所有动作都被执行过。
6. **没有发现 A2 实现与声称不变量之间的矛盾。** captured 路径的“业务写与
   `events` 行同事务提交、捕获失败整笔回滚、成功时跳过 post-commit `Publish`”
   与模型一致。模型边界是：`*sql.Tx` 与事件店必须属于同一 SQLite 文件的装配
   假设、SQLite 提交原子且持久的内核假设（不建模断电/WAL 细节）、混合装配、
   真实锁/多进程交错、handler panic 与退避节奏；`CreateToken` 不在审计面内。
   模型是有界交叉验证 + 人工归纳论证，不是对 Go 代码的机械化证明（§6）。

## 2. 模型、结果与映射

### 2.1 十一个检查

`TLA2TOOLS=/tmp/tla2tools.jar just formal` 一次完整运行（2026-12-11
21:00:58 起，退出码 0）。除 Outbox 外的十个模型与阶段 11 报告逐项一致，本轮
未修改：

| 模型            | 常量（cfg）                                                | TLC 结果（generated / distinct states） | 对应实现                                                                                     |
| --------------- | ---------------------------------------------------------- | --------------------------------------: | -------------------------------------------------------------------------------------------- |
| `Token.tla`     | 3 账户、初始 3、上限 6、单次 <= 2                          |                           1366 / **84** | `domain/token/service_{mint,transfer,burn}.go`、`sqlite/token_balances.go`                   |
| `Create.tla`    | 2 个 token id、2 个 owner、上限 3、单次 <= 2（8 次尝试）   |                       69441 / **15376** | `domain/token/service_queries.go CreateToken`、`infra/sqlite/token.go SaveToken`             |
| `Nonce.tla`     | 2 身份、每身份 3 次 claim                                  |                             25 / **16** | `infra/events/replay.go ClaimNextNonce`（SQLite UPSERT）                                     |
| `Voting.tla`    | 2 voter、2 candidate、2 session                            |                           837 / **361** | `app/votingapp/castvote.go`、`sqlite/voting.go` claims、`results.go`                         |
| `Ledger.tla`    | 2 种 payload、最多 3 块                                    |                             15 / **15** | `infra/blockchain/block.go appendBlock`、`load.go`、`VerifyIntegrity`                        |
| `NFT.tla`       | 2 NFT、3 actor、操作上限 4                                 |                           953 / **289** | `domain/nft/service.go`、`sqlite/nft.go`                                                     |
| `Allowance.tla` | 3 actor、额度上限 2、金额上限 2                            |                     1240030 / **19683** | `domain/token/service_approve.go`、`service_transfer.go`、`sqlite/token_approvals.go`        |
| `Integrity.tla` | 2 种 payload、最多 3 行（含 height 0）                     |                           389 / **124** | `infra/blockchain/load.go`（reload + fail-closed）、`chain_verify.go VerifyIntegrity`        |
| `Outbox.tla`    | 3 个事件/操作、2 种捕获模式（2 个初始状态）                |                          **3065 / 820** | `infra/events/{transaction_bus,event_store,handlers,outbox}.go`；`domain/token/service_*.go` |
| `Backup.tla`    | 2 个配置数据库（其中 1 个初始不存在）、归档内外各 1 个名字 |                           227 / **163** | `infra/backup/{restore,verify,service,files}.go`                                             |
| `Oracle.tla`    | 3 条 reading、2 个 timestamp                               |                         2553 / **1009** | `infra/sqlite/oracle.go SaveData / GetLatestData / GetDataBySource`                          |

`Outbox.cfg` 仍同时检查 `INVARIANT Inv` 与 `PROPERTY Live`；其余十个 cfg 只检查
`INVARIANT Inv`。复跑命令（11 个检查都输出
`Model checking completed. No error has been found.`）：

```bash
cd /workspace/aurora
TLA2TOOLS=/tmp/tla2tools.jar just formal
```

`tla2tools.jar` 不入库，下载方式见 [formal/README.md](../../formal/README.md)。
模型不是从 Go 代码自动抽取的。

### 2.2 Outbox 的两模式结果

| 模式                        | cfg 常量                           | TLC 结果（generated / distinct） | 初始状态 | 说明                                           |
| --------------------------- | ---------------------------------- | -------------------------------: | -------- | ---------------------------------------------- |
| captured                    | `Modes = {"captured"}`             |                      61 / **38** | 1        | 只有提交/回滚，无 drain 状态图                 |
| fallback                    | `Modes = {"fallback"}`             |                   3004 / **782** | 1        | 与阶段 7 的旧路径计数一致                      |
| 两模式（仓库 `Outbox.cfg`） | `Modes = {"captured", "fallback"}` |                   **3065 / 820** | 2        | 两模式的并集；2,460 = 820 × 3 个 liveness 分支 |

TLC 的两条相关输出：

```text
Finished computing initial states: 2 distinct states generated at ...
Progress(10): 3,065 states generated, 820 distinct states found, 0 states left on queue.
Checking 3 branches of temporal properties for the complete state space with 2460 total distinct states
```

单模式结果用同一模型、只改 cfg 的 `Modes` 取得，用来确认 820 = 782 + 38（两模式
状态图不共享转移：`mode` 在每一步都保持不变）。

### 2.3 动作映射

| 模型动作              | 模式     | 实现位置                                                                                                                                                                                                      | 语义来源 / 原子性假设                                                                                             |
| --------------------- | -------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------- |
| `Init` 的 `mode` 选择 | 两者     | 组合根：`internal/app/container/container.go`、`cmd/aurora/cmd/token.go` 的 `NewTransactionAuditBus`；非事务装配用 `SyncEventBus`                                                                             | 一个装配对应一个模式；默认 SQLite 装配是 captured，手写/内存/测试装配是 fallback                                  |
| `CommitCaptured(e)`   | captured | `service_{mint,transfer,burn}.go` 的 `withBlockTransaction` 回调、`service_approve.go` 的 `withWriteTransaction`；`TokenService.recordEvent`；`TransactionAuditBus.RecordInTx`；`SQLiteEventStore.RecordInTx` | 业务写与 `INSERT INTO events` 在同一个 `*sql.Tx` 上提交；`RecordInTx` 失败使回调返回错误、整笔事务回滚（`Abort`） |
| `CommitFallback(e)`   | fallback | 同一批 service 在“bus 不实现 `EventRecorder` 或 `tx == nil`”时的 `recordEvent` 返回 `captured=false`                                                                                                          | 业务事务单独提交；`Publish` 只在此后执行（ISS-074）                                                               |
| `Abort(e)`            | 两者     | 事务回滚（含 captured 模式的 `RecordInTx` 失败）                                                                                                                                                              | 提交前失败：无业务变更、无 `events` 行；captured 模式用同一动作表达捕获失败                                       |
| `PublishSaved(e)`     | fallback | `AuditHandler.Handle` → `SQLiteEventStore.Save`（autocommit `INSERT INTO events`）                                                                                                                            | Save 成功即立即可见；`events.id` 是主键                                                                           |
| `PublishParked(e)`    | fallback | `AuditHandler.Handle`：Save 失败、`EnqueuePending` 成功（`INSERT OR IGNORE INTO pending_events`）                                                                                                             | handler 返回 nil，事件已持久捕获，可见性延迟到 drain                                                              |
| `PublishLost(e)`      | fallback | `AuditHandler.Handle`：Save 与 `EnqueuePending` 都失败                                                                                                                                                        | handler 返回原始 Save 错误 → service 包成 `ErrAuditPublishFailed`；操作保持 committed，审计可能丢失               |
| `DrainSuccess(e)`     | fallback | `OutboxDrainer.DrainOnce`：`SaveIdempotent`（`INSERT OR IGNORE`）成功；`DropPending` 成功或失败                                                                                                               | 有键 upsert 让重投递成为 no-op；drop 失败时行留在 outbox，下一轮再投递仍安全                                      |
| `DrainFailure(e)`     | fallback | `DrainOnce`：`SaveIdempotent` 失败 → `BackoffPending(attempts, next_attempt_at)`                                                                                                                              | 行留在 outbox；模型把重试节奏抽象成 stutter                                                                       |
| `Visible(e)`          | 两者     | `events` 表按 id 可读（history/audit 读路径）                                                                                                                                                                 | 模型里 `audit` 是追加序列，唯一性由插入守卫（= 主键 + 每操作一个 UUID）表达                                       |

默认装配在 A2 之后仍保留 `SyncEventBus` + 审计 handler 订阅、`pending_events` 与
drainer：它们处理非事务装配、旧二进制遗留的 pending 行和未来订阅者；默认 token
写路径不再走它们。CLI 退出前的 `DrainOnce` 也仅为旧 pending 行保留。这些装配事实
来自 [phase12-audit-atomic.md](phase12-audit-atomic.md) §2 与 §4。

### 2.4 模式开关与实现条件

`TokenService.recordEvent` 的返回决定单次操作走哪条路径：

```text
captured = bus implements EventRecorder && tx != nil
```

- 默认 SQLite 装配（`TransactionAuditBus` + 真实事务管理器/链事务）→ 全部 7 个
  token 写操作 captured；
- 非事务装配（内存/fake bus、`NewServiceWithoutTx` 的 no-op 事务管理器）→
  fallback；
- 实现里每条操作独立做这个判断；模型把模式当成装配级常量，**不建模混合装配**
  （一部分操作 captured、一部分 fallback）。生产两处装配是一致的，混合只可能
  出现在手写 service 或测试 double 中，见 §6。

## 3. I18 的精确状态（两模式）

A2 改变了 I18 的成立条件，因此模型把旧的四条安全性质 + 条件 liveness 拆到
模式上。阶段 1/4/7 的 I18 口径以本报告为准：

| 子项                      | 精确陈述                                                                          | 模型检查                                         | 模式                         | 强度 / 条件                                                                                          |
| ------------------------- | --------------------------------------------------------------------------------- | ------------------------------------------------ | ---------------------------- | ---------------------------------------------------------------------------------------------------- |
| CommittedAudited          | committed ⇒ `outcome = "captured"` 且同一状态可见；提交与审计插入是同一个原子步骤 | `CommittedAudited`（820 state 中 captured 部分） | captured                     | 安全；在“同一 SQLite 事务 + 提交原子”假设内无条件成立；没有提交后窗口                                |
| NoPhantom                 | 可见审计行 ⇒ 对应操作已提交                                                       | `NoPhantom`                                      | 两者                         | 安全；两种模式的追加动作都以 committed/提交步骤为前提                                                |
| NoDuplicate               | 每个 event id 至多一行可见审计                                                    | `NoDuplicate`                                    | 两者                         | 安全；真实由 `events.id` 主键与每个操作一个 UUID 保证；`INSERT OR IGNORE` 让已落库的重投递成为 no-op |
| CapturedWhenEnqueued      | `EnqueuePending` 成功 ⇒ 事件在可见前始终存在于 outbox（不静默删除）               | `CapturedWhenEnqueued`                           | fallback                     | 安全；条件于 enqueue 成功                                                                            |
| SavedVisible              | 直接 Save 成功 ⇒ 该事件可见                                                       | `SavedVisible`                                   | fallback                     | 安全；autocommit INSERT 的语义                                                                       |
| LostAfterCommit           | `outcome = "lost"` ⇒ 操作已提交                                                   | `LostAfterCommit`                                | fallback                     | 显式允许的条件分支；`ErrAuditPublishFailed` 上游契约                                                 |
| Live（EventuallyVisible） | committed 且已捕获（Save 成功或已入 outbox）⇒ 最终可见                            | `Live`（`PROPERTY`）                             | fallback                     | 时序；条件：drainer 持续运行、每个 due 事件被反复尝试（弱公平）、投递最终成功                        |
| CrashWindow               | 提交后、publish/入队前进程退出 ⇒ 审计丢失且无错误                                 | 未作为违例；模型允许“committed 且从未发布”       | captured 关闭、fallback 保留 | captured 的提交包含审计；fallback 是 R15 旧窗口的残余风险（§6）                                      |

**captured 模式的“恰好一次”口径：** 对 7 个有审计事件的 token 写操作，默认
SQLite 装配下 committed ⇔ 恰好一条 `events` 行（模型由 `CommittedAudited` +
`NoDuplicate` + `NoPhantom` 共同表达），aborted ⇒ 无 `events` 行。该保证不依赖
drainer、不依赖后台进程；`RecordInTx` 失败是整笔回滚 + 普通数据库错误，调用方
可以安全重试。

**fallback 模式的口径：** 与阶段 7 相同，I18 不是无条件的 exactly-once。
双失败（Save 与 enqueue 都失败）允许丢失，上层拿到 `ErrAuditPublishFailed`；
提交后崩溃窗口（W1/W2/W4）仍在模型外/未关闭。fallback 的 `Live` 只保证已捕获
事件最终可见。

**可观察性：** captured 成功路径在操作返回时审计行已提交，history/audit 立即可读；
fallback 的 `PublishParked` 成功时操作返回成功但审计行要等 drainer 下一轮，模型用
`CapturedWhenEnqueued` + `Live` 表达“不丢、最终可见”，不声称同步可见。

**范围：** A2 只覆盖 7 个有审计事件的 token 写操作；`CreateToken` 不构造/发布
事件（[phase9-audit-window.md](phase9-audit-window.md) §2.5），模型也不覆盖它。
NFT/voting/lottery/oracle 在今天的生产代码里不向该事件总线发布（phase9 W11）。
阶段 7 报告中的 CrashWindow 行仍描述旧路径；按任务范围本轮不改
[phase7-formal.md](phase7-formal.md)，其 I18 口径以本文为准。

## 4. 归纳论证（模型层证明）

以下论证对任意事件数成立；TLC 只在 cfg 的 3 个事件上穷举同一组转移，两者独立。
变量含义：`mode` 是装配模式（运行中不变）；`opState[e]` 是该操作
pending/committed/aborted；`outcome[e]` 是该事件的发布结果
（`none`/`captured`/`saved`/`parked`/`lost`）；`outbox` 是 `pending_events` 的
集合；`audit` 是可见 `events` 行的追加序列。

### 4.1 安全不变量

- **CommittedAudited（captured）。** 该模式下唯一能把 `opState[e]` 置为
  committed 的动作是 `CommitCaptured`，它在同一步令 `outcome[e] = "captured"`
  并 `Append(audit, e)`；`audit` 从不缩短，`outcome`/`opState` 在 captured 模式
  下没有别的写动作。因此 committed ⇒ captured ∧ visible 归纳成立。`Abort` 是
  captured 下另一个使能动作，但它只写 aborted，不产生“committed 但不可见”的状态。
- **NoPhantom。** `Init` 时 `audit = <<>>`。`CommitCaptured` 先要求
  `opState[e] = "pending"` 再在同一步提交；`PublishSaved`/`PublishParked` 要求
  `opState[e] = "committed"`；`audit` 只能由 `CommitCaptured`、`PublishSaved`
  或 `DrainSuccess` 追加，而 `DrainSuccess` 只处理 `outbox` 中由 parked 事件
  构成的行。committed 是终态（没有任何动作把 committed 改回
  pending/aborted），故所有可达状态满足 Visible(e) ⇒ committed。
- **NoDuplicate。** 三个追加点都带守卫：`CommitCaptured` 与 `PublishSaved` 要求
  `~Visible(e)`；`DrainSuccess` 用
  `IF Visible(e) THEN audit ELSE Append(audit, e)`（`INSERT OR IGNORE` 的抽象）。
  `audit` 从不缩短，事件在每次 `Append` 前都保证不在其中，故按 id 无重复。
- **CapturedWhenEnqueued（fallback）。** `outcome[e] = "parked"` 只由
  `PublishParked` 设置，它在同一步把 `e` 放入 `outbox`。唯一移除 outbox 元素的
  动作是 `DrainSuccess` 的 drop 成功分支，而它在同一步把 `e` 追加到 `audit`；
  drop 失败分支保留行。`DrainFailure` 是 stutter（行保留）。故 parked ⇒ visible
  或仍在 outbox。
- **SavedVisible（fallback）。** `PublishSaved` 同时置 saved 与追加 audit，
  audit 不回退。
- **LostAfterCommit（fallback）。** `outcome[e] = "lost"` 只在 `PublishLost`
  中设置，该动作要求 `opState[e] = "committed"`；committed 是终态。

### 4.2 时序性质 Live（仅 fallback）

```text
FallbackCaptured(e) == InFallback /\ opState[e] = "committed"
                       /\ outcome[e] \in {"saved", "parked"}
Live == \A e \in Events: FallbackCaptured(e) ~> Visible(e)
Fairness == \A e \in Events: WF_vars(DrainSuccess(e))
Spec == Init /\ [][Next]_vars /\ Fairness
```

若某状态满足 `FallbackCaptured(e)` 且 `e` 尚不可见：`SavedVisible` 排除
`outcome = "saved"`，故 `outcome = "parked"`；由 `CapturedWhenEnqueued` 得
`e \in outbox`。只有 `DrainSuccess(e)` 能移除它，而该动作在 `e \in outbox` 的
每个状态都使能；`WF_vars(DrainSuccess(e))` 迫使它最终发生，且发生时会追加
`e`（已可见则 audit 不变，但仍可见）。因此 `◇Visible(e)`。captured 模式不依赖
这条性质：`CommittedAudited` 把“最终”变成“同一状态”。

**公平性的准确表述：** 每个事件单独弱公平（`DrainOnce` 对每个 due 事件都尝试
`SaveIdempotent`），模型把“到点”抽象为始终 due；drainer 必须持续运行；投递最终
成功（失败是瞬时的）。永久失败的投递方会让事件永远留在 outbox，`Live` 不成立，
但安全不变量不受影响。

### 4.3 为什么 captured 模式不需要条件

captured 的提交步骤包含 `events` 插入，失败则整笔回滚，所以不存在“已提交但
未捕获”的中间状态；这正是 A2 相对 fallback 的强度提升。模型用两个互斥动作
`CommitCaptured`（captured）与 `CommitFallback`（fallback）表达这个区别，并用
`mode` 守卫确保 fallback 的 publish/park/drain 动作在 captured 模式不会执行，
captured 也没有重复发布动作。

## 5. 反例与见证（检查器有效性验证）

在 `/tmp/formal-a2/<variant>/` 下复制新模型，每次只削弱一处（并把 cfg 的
`Modes` 收窄到被检查的模式，以获得最短轨迹），用同一份 cfg 运行 TLC；仓库中的
模型文件没有被改动。

| 变体               | 破坏方式                                                                      | TLC 结果                                                                                                                                                                                                                                                                                              |
| ------------------ | ----------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `captured_noaudit` | `CommitCaptured` 只写 committed/outcome，不追加 audit（模拟“提交但不写事件”） | `Modes = {"captured"}`；`Invariant Inv is violated`，**2 generated / 2 distinct**；单独检查为 `CommittedAudited` 违例；2 状态轨迹：`Init → CommitCaptured(e1)`，终态 `audit = <<>>`、`opState[e1] = "committed"`、`outcome[e1] = "captured"`                                                          |
| `fallback_dup`     | `DrainSuccess` 把有键插入守卫改成无条件 `Append(audit, e)`                    | `Modes = {"fallback"}`；`Invariant Inv is violated`，**268 generated / 135 distinct**；单独检查为 `NoDuplicate` 违例；5 状态轨迹：`Init → CommitFallback(e1) → PublishParked(e1) → DrainSuccess`（drop 失败，`audit = <<e1>>`, `outbox = {e1}`）`→ DrainSuccess`，`audit = <<e1, e1>>`、`outbox = {}` |
| `fallback_drop`    | `DrainFailure` 改为 `outbox' = outbox \ {e}`（投递失败即丢 pending 行）       | `Modes = {"fallback"}`；`Invariant Inv is violated`，**77 generated / 53 distinct**；单独检查为 `CapturedWhenEnqueued` 违例；4 状态轨迹：`Init → CommitFallback(e1) → PublishParked(e1) → DrainFailure(e1)`，终态 `audit = <<>>`、`outbox = {}`、`outcome[e1] = "parked"`                             |

两个额外见证运行：

| 见证               | 做法                                                                                                                   | TLC 结果                                                                                                                                                                                                                               |
| ------------------ | ---------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `captured_witness` | 在模型副本加 `NoCapturedCommit == \A e \in Events: opState[e] /= "committed"` 作为 `INVARIANT`，`Modes = {"captured"}` | `Invariant NoCapturedCommit is violated`；**2 generated / 2 distinct**；`Init → CommitCaptured(e1)`，`audit = <<e1>>`、`opState[e1] = "committed"`、`outbox = {}`，证明 captured 提交可达且提交同一步写审计，`CommittedAudited` 非空真 |
| `live_witness`     | 把 `Fairness` 改为 `TRUE`，保留 `PROPERTY Live`，`Modes = {"fallback"}`                                                | `Temporal properties were violated`（退出码 13）；**3,004 generated / 782 distinct**；8 状态轨迹以 `Stuttering` 结束：`e1` 已 parked 但永远不可见（`audit = <<e3>>`），证明 `Live` 不是空守卫                                          |

**去重变体的诚实边界：** 真实 SQLite 里 `events.id` 是主键。去掉
`INSERT OR IGNORE` 后，第二次投递会返回主键冲突，而不是写入重复行；后果是
pending 行永远删不掉（outbox 积压），而不是审计重复。因此 `NoDuplicate` 的真实
保证是“主键 + 每操作一个 UUID + OR IGNORE 让重投递无害”三者叠加；模型把有键
插入合并成插入守卫，`fallback_dup` 验证的是“若没有按 id 去重，协议本身会重复
投递”的判别力。`fallback_drop` 对应真实实现中 `BackoffPending` 的语义：失败只
更新退避字段、绝不删除行。

`-coverage 1` 在 `/tmp` 副本上运行（避免在仓库里留下统计文件），所有动作都被
执行过：

```text
<Init ...>: 2:2
<CommitCaptured ...>: 15:30
<CommitFallback ...>: 7:225
<Abort ...>: 41:255
<PublishSaved ...>: 159:219
<PublishParked ...>: 64:219
<PublishLost ...>: 94:219
<DrainSuccess ...>: 438:1278
<DrainFailure ...>: 0:639
```

`DrainFailure` 是 stutter（不产生新的 distinct state），但被执行过；`Abort`、
`PublishLost` 与 captured/fallback 两个提交动作都在搜索中，说明“回滚不发布”
“双失败丢失”“两模式提交”都不是空守卫。

复现方式（变体文件在 `/tmp`，不提交）：

```bash
mkdir -p /tmp/formal-a2/captured_noaudit
cp formal/tla/Outbox.tla formal/tla/Outbox.cfg /tmp/formal-a2/captured_noaudit/
# 按上表改 CommitCaptured / DrainSuccess / DrainFailure 中的一处；
# 并把 cfg 的 Modes 改成 {"captured"} 或 {"fallback"}，然后：
cd /tmp/formal-a2/captured_noaudit
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -config Outbox.cfg Outbox.tla
```

`captured_witness` 在副本末尾追加 `NoCapturedCommit` 并把 cfg 的
`INVARIANT` 换成它；`live_witness` 把 `Fairness` 改为 `TRUE`、cfg 用
fallback 模式并保留 `PROPERTY Live`。

## 6. 范围、假设与未覆盖

- **不是对 Go 代码的机械化证明。** TLA+ 模型是手工抽象，Go 实现没有被抽取或
  翻译验证；§2.3 的动作映射给出每个动作对应的实现位置与原子性假设。TLC 在
  3 个事件上做有界穷举，归纳论证负责任意事件数，但论证本身是人工的。
- **同一 SQLite 文件假设。** captured 模式声称的原子性前提是：传给
  `RecordInTx` 的 `*sql.Tx` 与 `SQLiteEventStore` 属于同一个 SQLite 文件。
  两处组合根用 `store.Path()` 打开 token 仓储与事件店来满足它；若违反（把事务
  指到另一个库），审计行不再与业务行同库提交，`CommittedAudited` 的前提不成立。
  模型把这条装配不变量当成前提，不证明它。
- **SQLite 提交原子且持久的内核假设。** 模型把一次 commit 当成不可分割的原子
  步骤：崩溃只能发生在 commit 之前（回滚）或之后（审计已落库）。真实 SQLite
  在掉电/磁盘故障下的 WAL/fsync 持久性不在模型内；A2 的崩溃窗口测试是进程级
  SIGKILL/`os.Exit` 模拟，不是断电测试（phase12-audit-atomic §3.3 边界）。模型
  也不建模 commit 内部失败（磁盘满、I/O 错误）——实现会走回滚，与 `Abort` 同构，
  但“回滚本身失败”不在模型内。
- **模式是装配级常量。** 模型不允许一次运行里一部分操作 captured、一部分
  fallback。实现的 `recordEvent` 是逐操作判断的（bus 能力 + `tx != nil`）；
  生产两处装配一致，混合只可能出现在手写 service 或测试 double。若未来出现
  混合装配，需要把模型改成逐事件选择路径，或分别证明两条路径。
- **fallback 保留旧窗口。** fallback 模式下，提交后、`Publish`/入队前的进程
  退出（R15 W1/W2）与 handler panic（W4）仍然无错误、无 outbox 行地丢审计；
  模型允许“committed 且从未发布”的状态，不作违例。默认装配不再经过这些窗口，
  但只要还有 fallback 装配，它们就仍是残余风险；旧版本遗留的 pending 行由
  drainer 重投，本身不构成丢审计窗口。
- **并发与多进程。** 模型把每个动作当成原子步骤；不建模 `BEGIN IMMEDIATE`、
  `SQLITE_BUSY`/`busy_timeout`、WAL、并发 drainer。多进程同时投递同一行时，
  真实实现依赖 `events.id` 主键阻止重复行、`INSERT OR IGNORE` 容纳并发重投递，
  但本模型没有证明这一点。
- **事件身份与单订阅者。** 每个事件 id 是一个操作生成的 UUID，不同操作不共享
  id；模型不证明 UUID 唯一性。生产装配只把审计 handler 注册为全局订阅者，
  `SyncEventBus.Publish` 的“任一 handler 失败即短路返回”没有被建模；未来在
  审计 handler 之后再加一个会失败的订阅者，会改变 fallback 的错误语义。
- **重试节奏与批上限。** `next_attempt_at`、`attempts`、`outboxBackoffBase/Cap`、
  每秒 ticker、`outboxBatch = 50`、due-time 过滤、`ListDuePending` 排序都没有
  建模；模型把失败重试抽象为 stutter，把“最终成功”写成公平性假设。永久失败的
  目标库会让事件永久留在 outbox（安全不丢，但不满足 `Live`），需要靠
  `aurora_outbox_pending_events` / `aurora doctor` 的 outbox 行监控发现。
- **handler panic 与混合发布者。** `SyncEventBus.runHandler` 会 recover panic
  并只记日志，随后 `Publish` 返回 nil；fallback 下如果审计 handler 自身 panic，
  事件会丢失且不会进入 outbox。captured 模式不经过 handler，但模型假设
  `recordEvent` 的插入不会 panic。模型也不建模“同一事件既 captured 又
  post-commit publish”的重复投递（实现用 `captured` 标志跳过 Publish）。
- **范围只到 token 7 个写操作。** 模型证明的是 handler/outbox + `RecordInTx`
  的协议，不是每个模块的调用点；`CreateToken` 没有审计事件，NFT/voting/
  lottery/oracle 当前不向该总线发布（phase9 §2.5、W11）。

## 7. 门禁 12 验收

| 验收项                       | 证据                                                                                                                                          | 结论 |
| ---------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------- | ---- |
| `just formal` 11 个检查      | 退出码 0；11 条 `Model checking completed. No error has been found.`；Outbox 3,065/820，其余 10 个计数与阶段 11 一致                          | 通过 |
| captured/fallback 两模式     | `Outbox.cfg` 的 `Modes` 两值；单模式 61/38 与 3,004/782，合计 3,065/820；captured 无 drain 动作                                               | 通过 |
| 不变量按模式绑定             | `CommittedAudited`（captured）；`NoPhantom`/`NoDuplicate`（两者）；`CapturedWhenEnqueued`/`SavedVisible`/`LostAfterCommit`/`Live`（fallback） | 通过 |
| 反例机制有效                 | captured_noaudit 2/2、fallback_dup 268/135、fallback_drop 77/53，均被 TLC 报违例（退出码 12）                                                 | 通过 |
| liveness 非空洞              | 去掉 drain 弱公平后 `Temporal properties were violated`（3,004/782，8 状态，退出码 13）                                                       | 通过 |
| 动作可达                     | `-coverage 1` 显示所有动作执行过（`DrainFailure` 为 stutter）                                                                                 | 通过 |
| 不把模型结论扩大成无条件保证 | §3 分模式口径；§6 列出同库事务、SQLite 持久性、混合装配、fallback 旧窗口、并发/panic/退避等边界                                               | 通过 |
| 范围控制                     | 只改 `formal/tla/Outbox.{tla,cfg}`、`formal/README.md` 与本文档；无 Go 代码、其他文档改动；无 commit/push                                     | 通过 |

**门禁 12 判定：通过。** I18 从阶段 7 的“提交后发布 + 条件一次”更新为
“captured 模式提交即审计（R15 关闭）+ fallback 模式保留旧条件保证”，模型与
A2 实现不矛盾；模型没有把 captured 的强度错误地扩展到 fallback，也没有把
SQLite 的持久性假设写成已证明的事实。

## 8. 精确复跑命令

```bash
cd /workspace/aurora

# 十一个模型（含 Outbox 的 INVARIANT Inv + PROPERTY Live，两模式）
TLA2TOOLS=/tmp/tla2tools.jar just formal

# 只跑 Outbox（仓库两模式 cfg）
java -cp /tmp/tla2tools.jar tlc2.TLC \
  -deadlock -config formal/tla/Outbox.cfg formal/tla/Outbox.tla

# 单模式计数（在 /tmp 副本上只改 cfg 的 Modes）
mkdir -p /tmp/formal-a2/captured_only
cp formal/tla/Outbox.tla /tmp/formal-a2/captured_only/
printf 'CONSTANTS\n    Events = {e1, e2, e3}\n    Modes = {"captured"}\n\nSPECIFICATION Spec\nINVARIANT Inv\nCHECK_DEADLOCK FALSE\n' \
  > /tmp/formal-a2/captured_only/Outbox.cfg
cd /tmp/formal-a2/captured_only
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -config Outbox.cfg Outbox.tla

# 动作覆盖（在副本上跑，避免在仓库里留下统计文件）
rm -rf /tmp/formal-a2/coverage && mkdir -p /tmp/formal-a2/coverage
cp formal/tla/Outbox.tla formal/tla/Outbox.cfg /tmp/formal-a2/coverage/
cd /tmp/formal-a2/coverage
java -cp /tmp/tla2tools.jar tlc2.TLC \
  -deadlock -coverage 1 -config Outbox.cfg Outbox.tla
```
