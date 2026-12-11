# 阶段 12：token 审计的事务内捕获（A2，R15 修复实现）

**日期：** 2026-12-11
**基线提交：** `e33c9f86`（本任务开始时；旧实现证据取自该提交。其后 main 多了一次仅测试的提交 `80cd1dc6`，不改变 token 写路径）
**设计来源：** [phase9-audit-window.md](phase9-audit-window.md) §5–6（A2、AC1–AC8、测试矩阵）
**范围：** token 模块 7 个有审计事件的写操作；不包含 `CreateToken`（见 §10）与形式化模型
**性质：** 实现报告。记录已落在代码里的行为、证据、性能与限制；风险表、最终报告、
`phase7-formal.md` 与 `Outbox.tla` 的跟进由独立任务维护，本文不声称模型已更新。

## 1. 结论

1. **A2 已实现并接入两处生产装配**（`internal/app/container`、`cmd/aurora/cmd/token.go`）。
   Mint / Transfer / TransferFrom / Burn 在业务事务回调里、业务写入之后把审计事件写进同一
   事务；Approve / IncreaseAllowance / DecreaseAllowance 的三次写操作包进一个
   `txManager.WithTransaction`，在同一个回调里捕获。捕获失败即返回错误，事务整体回滚。
2. **默认 SQLite 装配下恢复的不变量：** 操作 committed ⇔ 恰好一条 `events` 行；aborted ⇒
   无 `events` 行、无 block、无余额/供应量/allowance 变化、无 pending 行。该不变量不依赖
   drainer、不依赖任何后台进程。
3. **默认装配不再调用 post-commit `Publish` 投递 token 审计事件**（捕获成功时跳过）。
   `SyncEventBus`、`AuditHandler`、`pending_events` 与 drainer 全部保留，作为非事务装配、
   旧二进制遗留 pending 行与未来订阅者的兜底；清理路径语义未变。
4. **v1.82 契约按设计收紧：** 默认装配下审计写失败 = 整笔回滚 + 普通数据库错误（可安全
   重试）；`ErrAuditPublishFailed` / API `AUDIT_PUBLISH_FAILED` / CLI“已提交、勿重试”
   警告只由无法在事务内记录的兜底装配产生。API/CLI 文档与 CHANGELOG 已同步。
5. **无 schema 变更、无迁移。** `events` / `pending_events` 仍由事件店自举；回滚是纯代码
   revert，旧版本二进制可打开新库并继续 drain 旧 pending 行。
6. **性能：** 在同机、同数据、同一个真实 `token.Service` 上连续 3 次运行，A2 的 p50 比
   post-commit baseline 低 6.2%–7.6%，均值低 6.3%–8.2%（§8）。方向与设计原型一致，
   幅度更小，因为真实路径还包含 `ClaimNextNonce` 的独立提交与 PoW 挖块。

## 2. 改动清单

**端口（`internal/domain/token/ports.go`）**

```go
type EventRecorder interface {
    RecordInTx(tx *sql.Tx, event events.Event) error
}
```

可选能力：`EventBus` 的既有契约不变，服务用结构化类型断言发现它；不要求测试 double
实现。

**服务（`internal/domain/token/service*.go`）**

- `withBlockTransaction` 的回调新增 `tx *sql.Tx` 参数，4 个 block 操作在业务写入之后调用
  `recordEvent(tx, event)`；4 个调用点只在新捕获成功时跳过提交后的 `Publish`。
- `withWriteTransaction` 把 3 个 allowance 操作包进一个事务；`txRepo(tx)` 上的
  `SaveApproval` / `TryAdjustApproval` 与审计捕获同一回调。
- `recordEvent`：bus 不是 `EventRecorder` 或 `tx == nil`（no-op 事务管理器/内存仓储）时
  返回 `captured=false`，调用方保留旧 post-commit `Publish` 与
  `errdetail.Wrap(ErrAuditPublishFailed, err)`。
- `withWriteTransaction` 对 nil 事务管理器保持旧的非事务行为，不 panic（生产装配不会出现，
  只为手写 service 保留与 block 路径一致的失败语义）。

**infra（`internal/infra/events/`）**

- `SQLiteEventStore.RecordInTx(tx, event)`：与 `Save` 相同的 plain
  `INSERT INTO events`，跑在调用方事务上。刻意不用 `INSERT OR IGNORE`：同一操作重复写是
  编程错误，应让事务失败；幂等重投只属于 `SaveIdempotent`。
- `TransactionAuditBus`（新文件 `transaction_bus.go`）：同时满足 `token.EventBus` 与
  `token.EventRecorder`，`Publish` 委托 `SyncEventBus`，`RecordInTx` 委托事件店。infra 不
  导入 `domain/token`。
- `outbox.go` 包注释修正：`pending_events` 是非事务装配与旧行兜底，不再声称所有审计都与
  业务同事务（设计 §2.4 记录的文档漂移）。

**装配**

- `internal/app/container/container.go`：保留 `SyncEventBus` + 审计 handler 订阅，
  `token.NewService` 改收 `NewTransactionAuditBus(bus, eventStore)`。
- `cmd/aurora/cmd/token.go`：同样替换传给 service 的 bus；`DrainOnce` cleanup 保留，用于
  旧版本遗留 pending 行。
- 装配不变量写在两处注释里：`RecordInTx` 收到的 `*sql.Tx` 必须来自与事件店同一个 SQLite
  文件；两处装配都用 `store.Path()` 打开 token 仓储与事件店。

## 3. 不变量与崩溃窗口证据

### 3.1 结构化证据：事件在操作事务上，提交前对其它连接不可见

`internal/infra/sqlite/audit_atomic_integration_test.go`
`TestTokenAuditAtomic_EventIsInsertedOnOperationTransactionBeforeCommit` 在
`RecordInTx` 之后、事务提交之前用两个探针观察：

| 观察点                            | 断言                         |
| --------------------------------- | ---------------------------- |
| 操作事务 `tx` 内查询 `events`     | 1 行（事件已插入）           |
| 同一 `tx` 内查询 `blocks`         | 1 行（block 与事件同一事务） |
| 独立连接查询 `events`             | 0 行（未提交不可见）         |
| 独立连接查询 `blocks`             | 0 行                         |
| recording bus 的 `Publish` 调用数 | 0（默认装配不投递）          |
| 操作返回后独立连接                | events 1 行、block 1 行      |

它替代设计 §6.2 的“阻塞 Publish”测试：A2 的默认路径根本不调用 `Publish`，阻塞它只能
得到“没有被调用”的空结论。结构化探针直接证明“提交前审计行已与业务行同事务存在”。

### 3.2 提交边界证据：崩溃在“提交后、返回前”不丢审计

`TestTokenAuditAtomic_EventIsDurableWhenOperationCommits` 包装 `TransactionManager`，在
`WithTransaction` 返回 nil（已提交）、service 尚未返回的瞬间，用独立连接查询 `events`：
1 行。这正是旧实现 W1 窗口（提交 → `Publish` 前）的位置，也是 AC3 的确定性替代。

### 3.3 旧实现上的判别力（在 `/tmp` 的 detached worktree 复跑）

在 `e33c9f86` 的只读 worktree（`/tmp/aurora-a2-old`）里放入同一断言的旧装配版本
（plain `SyncEventBus` + audit handler，无 recorder），运行：

```bash
cd /tmp/aurora-a2-old
CGO_ENABLED=0 go test -count=1 -run 'TestTokenAuditAtomic_EventIsDurableWhenOperationCommits' ./internal/infra/sqlite/ -v
```

实际输出：

```text
=== RUN   TestTokenAuditAtomic_EventIsDurableWhenOperationCommits
    a2_crash_window_old_test.go:90:
        	Error Trace:	/tmp/aurora-a2-old/internal/infra/sqlite/a2_crash_window_old_test.go:90
        	Error:      	Not equal:
        	            	expected: 1
        	            	actual  : 0
        	Test:       	TestTokenAuditAtomic_EventIsDurableWhenOperationCommits
        	Messages:   	a crash between commit and return must not lose the audit row; the old implementation has 0 at this instant
--- FAIL: TestTokenAuditAtomic_EventIsDurableWhenOperationCommits (0.02s)
FAIL	github.com/pplmx/aurora/internal/infra/sqlite	0.035s
```

旧实现在提交边界是 0 行；新实现同断言通过。旧实现还有一个 publish 前的窗口子测试
`TestTokenAuditAtomic_OldWiringKeepsPostCommitWindow`（在仓库测试里保留）：进入
`Publish` 时 block 已提交（1 行）、`events` 仍为 0 行，随后 handler 在 `Publish` 内写入。
这三个测试合起来说明：窗口的消失不是时序调优，而是审计行与业务行变成了同一次提交。

**边界：** 以上是进程级崩溃（SIGKILL/`os.Exit`/panic）的确定性模拟，不是断电/磁盘损坏
测试；SQLite WAL 的掉电持久性边界与 phase7-formal §6 的声明一致，不在本次扩大声称。

## 4. fallback 语义（保留原契约）

当 bus 不实现 `EventRecorder`（内存/测试/第三方装配）或事务管理器是 no-op（`tx == nil`）
时，7 个操作走与 v1.82 完全相同的路径：业务先提交，然后 `Publish`；失败则
`errdetail.Wrap(ErrAuditPublishFailed, err)`；带 outbox 的 handler 仍会把失败事件停进
`pending_events` 并由 drainer 重投。

`internal/infra/sqlite/audit_atomic_integration_test.go`
`TestTokenAuditAtomic_FallbackSentinelAndOutboxPreserved` 用真实 SQLite 覆盖两条：

- handler 无 outbox：`Save` 失败 → 操作已提交、返回 `ErrAuditPublishFailed`、events 0、
  pending 0；
- handler 带 outbox：`Save` 失败 → handler 把事件停进 pending 并返回 nil（操作成功），
  `OutboxDrainer.DrainOnce` 之后 events 1、pending 0。

既有 `internal/domain/token` 的 sentinel 属性测试、`internal/infra/events` 的
handler/outbox 测试全部保持原断言并通过；没有删除、跳过或弱化任何测试。

## 5. API / CLI 契约变化

| 场景                   | 旧默认装配                                        | A2 默认装配                                       |
| ---------------------- | ------------------------------------------------- | ------------------------------------------------- |
| 审计写失败             | 操作已提交 + `500 AUDIT_PUBLISH_FAILED`，不得重试 | **整笔回滚** + `500 INTERNAL_ERROR`，可安全重试   |
| 提交后进程崩溃         | 可能静默丢审计（W1）                              | 审计行已随提交落库，无窗口                        |
| 成功路径可见性         | 立即可见                                          | 立即可见（与提交同时）                            |
| `AUDIT_PUBLISH_FAILED` | 默认装配会返回                                    | 仅 fallback 装配返回                              |
| CLI 审计失败文案       | “已提交、请勿重试”                                | 普通错误前缀（可重试）；fallback 保留原警告       |
| outbox / drainer       | 正常路径使用                                      | 仅 fallback 与旧 pending 行；正常写不产生 pending |

已同步：

- `docs/api.md`：错误响应章节增加默认装配的回滚语义，并在错误码表后注明
  `AUDIT_PUBLISH_FAILED` 只属于 fallback；outbox 指标语义未变（仍统计 fallback/旧行）。
- `docs/cli.md`：把“已提交、请勿重试”警告限定为兜底装配；默认装配是普通可重试错误。
- `CHANGELOG.md`：`[Unreleased] / Changed` 记录行为变化。

未改（由 lead 的独立任务维护）：`docs/quality/final-report.md`、`risk-register.md`、
`phase7-formal.md`、`formal/`、`docs/ablation.md`。

## 6. 测试清单

新增/更新（全部为真实 SQLite 或真实装配）：

| 文件                                                     | 覆盖                                                                                                                                                                                                                                                                                                 |
| -------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `internal/infra/events/transaction_bus_test.go`          | `RecordInTx` 随调用方事务提交/回滚、独立连接提交前不可见、重复 id 使事务失败、nil tx 报错；`TransactionAuditBus` 两种能力委托且不重复投递；编译期双接口断言                                                                                                                                          |
| `internal/infra/sqlite/audit_atomic_integration_test.go` | 7 个操作各产生 1 条 events 行（id 对应、pending 0、publish 0）；捕获失败回滚矩阵（7 个操作：无 block/余额/供应量/allowance 变化、无事件、无 pending、错误不是 sentinel）；结构化提交前探针；提交边界探针；旧装配窗口对照；fallback sentinel/outbox 保留；8 并发 Mint 各一条唯一事件且供应量/余额正确 |
| `internal/app/container/audit_atomic_wiring_test.go`     | 生产组合根：Mint 的事件行与业务同库可见、pending 0；`events` 触发器使审计写失败时 Transfer 回滚（无新 block、收支/供应量不变、非 sentinel）                                                                                                                                                          |
| `internal/api/token_audit_atomic_test.go`                | 真实 HTTP：成功 transfer 后 history 立即可读；审计写失败 → `500 INTERNAL_ERROR`（非 `AUDIT_PUBLISH_FAILED`、不含“committed”），余额/区块/历史保持不变                                                                                                                                                |
| `cmd/aurora/cmd/token_audit_atomic_test.go`              | 真实 CLI：transfer/approve 的返回 id 对应唯一 events 行、pending 0、history 立即可读；审计写失败为普通错误（无“⚠ 已提交”警告）、余额与区块不变；cleanup `DrainOnce` 仍能投递旧 pending 行                                                                                                            |
| `bench/token_audit_atomic_bench_test.go`                 | 新旧装配同一真实写路径的 p50/均值对比（§8）                                                                                                                                                                                                                                                          |

已有测试的更新：无。旧行为断言全部通过 fallback 路径保留；默认装配的新行为由新测试文件
覆盖。`TestAuditPublishFailure_OpStillCommits`、`TestAuditPublishFailureKeepsExactlyOne
CommittedMutation`、handler/outbox 测试的断言未改动。

## 7. 复跑命令

```bash
cd /workspace/aurora

# 本任务新增/相关测试
CGO_ENABLED=0 go test -count=1 ./internal/domain/token/ ./internal/infra/events/ \
  ./internal/infra/sqlite/ ./internal/app/container/ ./internal/api/ ./cmd/aurora/cmd/
CGO_ENABLED=1 go test -race -count=1 ./internal/domain/token/ ./internal/infra/events/ \
  ./internal/infra/sqlite/ ./internal/app/container/ ./internal/api/ ./cmd/aurora/cmd/

# 全量门槛（check-verify 只读；不要跑会 -w 的 just check）
just check-verify
CGO_ENABLED=0 go test ./...
golangci-lint run

# 性能（同机 3 次；先看 uptime）
CGO_ENABLED=0 go test ./bench -run '^$' -bench 'TokenWriteAudit' -benchtime=2s -count=3
```

本次实测结果：`go test ./...` 全绿；上述 6 个包 `-race` 全绿；`go vet ./...` 通过；
`golangci-lint run` 0 issues（全仓，2026-12-11 20:44 左右）。

## 8. 性能

**环境：** AMD EPYC 7742 64-Core（128 逻辑核）、Linux、Go 1.27.4、`CGO_ENABLED=0`、
`nproc=128`；三次运行前后 load average 7.52–9.05（采样见下）。数据库在 `b.TempDir()`，
两个变体各自独立建库，除审计写入位置外共享同一 `token.Service`、replay、chain、miner 与
事件店 schema。

**命令：** `CGO_ENABLED=0 go test ./bench -run '^$' -bench 'TokenWriteAudit' -benchtime=2s -count=1`
连续 3 次（不用 `-count=3` 是为了在每次之间采样 load）。每个变体每次约 3.5k–3.9k 次
Transfer。

| 运行 | load（前→后） | baseline 均值 ns/op | baseline p50 µs | A2 均值 ns/op | A2 p50 µs |  p50 变化 |
| ---- | ------------- | ------------------: | --------------: | ------------: | --------: | --------: |
| 1    | 9.05 → 8.20   |             664,198 |           601.3 |       609,788 |     557.5 | **−7.3%** |
| 2    | 8.20 → 7.72   |             675,391 |           613.9 |       630,818 |     575.8 | **−6.2%** |
| 3    | 7.72 → 7.52   |             684,000 |           620.7 |       641,249 |     573.7 | **−7.6%** |

均值变化分别为 −8.2%、−6.6%、−6.3%。方向三次一致，幅度小于设计原型的 −17%–−32%，
原因是真实路径固定成本更高：每次 Transfer 还有 `ClaimNextNonce` 的独立 autocommit
提交、PoW 挖块与内存链同步；A2 只省掉“业务提交后事件店 autocommit INSERT”的第二次提交。
验收标准 AC5 是“p50 不慢于 baseline（目标 ≤ +5%）”，实测为稳定更快。

**读数注意：** 共享机器上 fsync 抖动会同时抬高两个变体，因此结论取同一次运行内的
ratio，而不是跨运行的绝对 µs；基线绝对值（~600 µs/op）不能与 phase3 的
`AddBlock` 465 µs/块或 phase9 原型的 200 µs/op 直接比较。

## 9. 迁移与回滚

- **无 schema 变更。** `events` 与 `pending_events` 仍由 `SQLiteEventStore.createTables`
  的 `CREATE TABLE IF NOT EXISTS` 自举；没有新列、新表或 migration。
- **升级：** 旧库直接可用；旧版本写出的 pending 行由新版本的同一 drainer/CLI cleanup
  继续消费。新版本写出的 `events` 行对旧版本就是普通行。
- **回滚：** 纯代码 revert。按设计 §5.5 的两段结构，若拆成两次提交落地：
  C1（`RecordInTx` + `TransactionAuditBus` + 端口，无生产调用者）可独立 revert；
  C2（service 捕获、7 个写操作、装配、文档）单独 revert 即回到今日行为，C1 留在树里
  无害。回滚后建议用临时库跑 create / mint / transfer / approve，确认 `token history`
  可读、`doctor` 无 outbox 异常。
- **数据修复：** 不需要，也不要做“补账”式合成事件（见 §10）。

## 10. 限制与未决

1. **`CreateToken` 仍无审计事件（R17）。** 它不在本次 7 个操作的范围内，A2 的
   “committed ⇒ 一条 events 行”只对这 7 个写操作成立；是否给创建补事件是独立产品决定。
2. **历史 R15 缺口不可修复。** 本次只阻止新缺口；已经丢失的事件无法从 block 重建
   amount/nonce/signature，approve 系列更没有 block。不要用合成事件补账。
3. **默认装配不再经过 token 事件总线。** 今天唯一的订阅者就是审计店，所以行为等价；
   若未来新增订阅者，需要设计“已持久化”标记的提交后通知，或让订阅者直接读 `events` 表。
4. **fail-closed 的可用性耦合。** 审计表不可写时 token 写操作失败。审计表与业务表在同一
   SQLite 文件，故障域本来就重叠（磁盘满/文件损坏两者都失败）；这是“宁可失败也不提交
   无审计”的显式选择。
5. **形式化模型未更新。** `phase7-formal.md` / `Outbox.tla` 的 CrashWindow 行仍描述旧
   实现；本文只声称实现级测试与证据，不声称模型已证明。模型跟进是独立任务。
6. **多进程/锁。** 审计行进入 token 事务后单事务的 WAL 页更多，但锁范围（同一文件的写
   锁）与 busy timeout（5s）不变；监控 `SQLITE_BUSY` 与 p95 的既有要求不变。
7. **进程级 vs 断电。** §3 的崩溃证据是进程级；断电/磁盘损坏下的持久性沿用 SQLite WAL
   的既有边界，本次不扩大声称。

## 11. 参考

- 设计：[phase9-audit-window.md](phase9-audit-window.md) §2、§5–6。
- 代码：`internal/domain/token/{ports.go,service.go,service_mint.go,service_burn.go,service_transfer.go,service_approve.go}`；
  `internal/infra/events/{event_store.go,transaction_bus.go,outbox.go}`；
  `internal/app/container/container.go`；`cmd/aurora/cmd/token.go`。
- 测试：§6 表格中的 5 个新测试文件与 1 个基准文件。
- 相关背景：[phase7-formal.md](phase7-formal.md) I18、`risk-register.md` R15、
  [phase3-performance.md](phase3-performance.md)、[phase7-import.md](phase7-import.md)。
