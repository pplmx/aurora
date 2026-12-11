# 阶段 13：token 创建的事务内审计（R17 修复实现）

**日期：** 2026-12-11
**基线提交：** `24e627b8`（本任务开始时 main 的干净状态；A2 的 R15 修复已在 `60fc2438` / `ac57fdce` 落地）
**设计来源：** [phase9-audit-window.md](phase9-audit-window.md) §10 限制 1、[phase12-audit-atomic.md](phase12-audit-atomic.md) §10 限制 1（CreateToken 仍无审计事件）
**范围：** `CreateToken` 一个写操作与新增的 `token.create` 事件。不新增或修改查询表面：`/token/history` 仍只是转账流水；不改形式化模型、风险表与最终报告。
**性质：** 实现报告。记录已落在代码里的行为、证据与限制。

## 1. 结论

1. `CreateToken` 在既有事务回调里、`SaveToken` 与 `SetAccountBalance` 之后，用
   `recordEvent` 在**同一 SQLite 事务**写入 `token.create` 事件；默认装配
   （`TransactionAuditBus`）捕获成功即跳过提交后的 `Publish`。
2. token 模块现在 **8 个写操作**（创建 + A2 的 7 个）满足同一不变量：committed ⇒ 恰好
   一条 `events` 行。创建失败或审计写失败 ⇒ 无 token 行、无账户余额、无 `events` 行、
   无 `pending_events` 行。
3. fallback（bus 不实现 `EventRecorder`，或事务管理器是 no-op 而拿到 `nil` tx）保留
   A2 之前的契约：业务事务先提交，再 `Publish`；发布失败返回
   `errdetail.Wrap(ErrAuditPublishFailed, err)`，API `AUDIT_PUBLISH_FAILED` / CLI
   “已提交、请勿重试”语义不变。
4. 无 schema 变更、无迁移。事件沿用其它 token 事件的 UUID/时间戳约定，payload 为可打印
   JSON（owner 为 base64），**没有** `block_height`：创建不写链上区块。
5. 历史表面不变：`TokenEventReader`、`/token/history`、`token history` 仍只读
   `token.transfer`。创建事件目前只能从事件店读取，没有新增 API/CLI 查询表面。

## 2. 改动清单

**domain（`internal/domain/token/`）**

- `event.go`：新增 `TokenCreatedEvent` 与 `NewTokenCreatedEvent(tokenID, name, symbol,
  totalSupply, owner, decimals)`。`EventType() == "token.create"`、
  `Module() == "token"`、`AggregateID() == token id`；payload 字段为
  `name`、`symbol`、`total_supply`（字符串）、`owner`（base64）、`decimals`（数字）。
- `service_queries.go`：`CreateToken` 的事务回调在两次业务写入成功后构造事件并调用
  `s.recordEvent(tx, event)`；捕获成功则不 publish，捕获失败直接返回错误让事务回滚。
  fallback 分支保留旧的 post-commit `Publish` 与 `errdetail.Wrap(ErrAuditPublishFailed,
  err)`。
- 事件在业务写入之后才构造：`ErrTokenExists`（事务前的重复检查，以及并发下
  `SaveToken` 的 `ON CONFLICT DO NOTHING` 结果）与任何写失败都不会产生事件。

**新增测试**

- `internal/domain/token/event_create_test.go`
- `internal/domain/token/service_create_audit_test.go`
- `internal/app/container/token_create_audit_test.go`
- `internal/api/token_create_audit_test.go`
- `cmd/aurora/cmd/token_create_audit_test.go`

**既有测试的 fixture 顺序修正（仅 4 处，见 §6）**

- `internal/domain/token/service_test.go`：1 处。
- `internal/infra/sqlite/audit_atomic_integration_test.go`：1 个用例 + 2 个子测试。

**文档**

- `CHANGELOG.md`：`[Unreleased] / Changed` 增加 R17 条目。
- `docs/api.md`：token 审计事务语义段落补充 `token create` 与 `token.create` 事件。
- `docs/cli.md`：审计事务段落补充 create 事件与 `token history` 仍只显示转账。
- 本文。

**未改**：`docs/quality/final-report.md`、`risk-register.md`、`phase7-formal.md`、
`formal/`、共享阶段文档；`internal/infra/sqlite` 的生产代码（只调整了其中既有审计
测试的 fixture 顺序，见 §6）。没有新增依赖。

## 3. 事件形状

| 属性          | 值                                                                     |
| ------------- | ---------------------------------------------------------------------- |
| event type    | `token.create`                                                         |
| module        | `token`                                                                |
| aggregate id  | token id（当前实现中 id == symbol）                                    |
| 事件 id       | 每次创建新生成的 UUID                                                  |
| timestamp     | 创建成功时刻（`time.Now()`，事件店以 Unix 秒持久化）                   |
| block height  | 无；payload 不写 `block_height`，创建不写 `blocks` 行                  |

Payload 示例：

```json
{
  "name": "Create Audit",
  "symbol": "CRA",
  "total_supply": "1000",
  "owner": "<base64 ed25519 public key>",
  "decimals": 8
}
```

- `total_supply` 用字符串：与 mint/transfer 的 payload 一致，金额不经过浮点或 JSON 数字。
- `owner` 用 base64：与签名消息、NFT 记录、其余 token 事件一致；payload 保持可打印，
  不写原始密钥字节。
- `decimals` 原样记录，包含显式的 `0`（不会被默认值覆盖）。

## 4. 事务与 fallback 语义

写顺序：`SaveToken` → `SetAccountBalance` → `NewTokenCreatedEvent` →
`recordEvent(tx, event)` → commit。

| 场景                       | 默认装配（`TransactionAuditBus`）                                                           | fallback（无 recorder / `nil` tx）                                              |
| -------------------------- | ------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------- |
| 创建成功                   | token + account + events 同一事务提交；不 publish；`pending_events` 0                       | 业务先提交；随后 publish；handler 写 events 行（带 outbox 时失败会停进 outbox） |
| 审计写失败                 | 整笔回滚：无 token/account/event；返回普通数据库错误，**不是** `ErrAuditPublishFailed`      | 不适用（该路径没有事务内捕获）                                                  |
| 业务写失败（token 或余额） | 回滚；无事件、无 publish                                                                    | 回滚；无事件、无 publish                                                        |
| 重复 symbol                | 事务前 `ErrTokenExists`；无第二条事件、不覆盖原 token/余额                                  | 同左                                                                            |
| 并发创建同一 symbol        | SQLite `INSERT ... ON CONFLICT DO NOTHING` 仲裁：1 个成功 + 1 条事件，其余 `ErrTokenExists` | 同左                                                                            |
| fallback 发布失败          | 不适用                                                                                      | 创建已提交；返回 `ErrAuditPublishFailed`；events 0；调用方不得重试              |

`recordEvent` 的既有判定不变：bus 不是 `EventRecorder` 或 `tx == nil` 时返回
`captured=false`，调用方保留 post-commit `Publish`。默认装配下 events 行在 commit 前
插入：审计写失败使回调返回错误，`TxManager` 回滚整个创建。并发场景的“唯一赢家”由
`SaveToken` 的 insert-only 语义保证，与是否审计无关；输家的事务在写余额和事件之前就
以 `ErrTokenExists` 退出。

## 5. 测试

| 文件                                                 | 覆盖                                                                                                                                                                                                                                                                                                                                                                                                                                                                                               |
| ---------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `internal/domain/token/event_create_test.go`         | 事件字段/UUID/时间戳；`token.create`/`token`/aggregate id；payload 精确字段集、owner base64、`total_supply` 字符串、无 `block_height`、可打印；显式 `decimals=0` 原样保留。                                                                                                                                                                                                                                                                                                                        |
| `internal/domain/token/service_create_audit_test.go` | fallback 成功发布恰好 1 条且描述已持久化 token；fallback 发布失败 → sentinel + token/余额已提交、0 事件；重复 → `ErrTokenExists`、无第二事件、不覆盖；业务写失败 → 回滚 + 0 发布；校验失败 → 0 发布。                                                                                                                                                                                                                                                                                              |
| `internal/app/container/token_create_audit_test.go`  | 真实 SQLite/默认装配：恰好 1 条 `token.create`（payload/agg id/module）+ pending 0 + 无 chain block + token/account 存在；`/token/history` 创建后为空、转账后仅 1 条；计数 bus 证明捕获成功时 `Publish=0`；`token.create` 触发器注入 → 无 token/account/event/pending 且非 sentinel；重复 → `ErrTokenExists` + 1 条事件 + 原值未被覆盖；8 并发同 symbol → 1 成功、7 `ErrTokenExists`、1 token/1 account/1 event；fallback 成功（post-commit 写 1 行）与发布失败（sentinel + 已提交状态、0 事件）。 |
| `internal/api/token_create_audit_test.go`            | 真实 HTTP：创建 200、事件行/ payload 可见、pending 0、history 为空；重复创建 409 `TOKEN_EXISTS` 且无第二事件。                                                                                                                                                                                                                                                                                                                                                                                     |
| `cmd/aurora/cmd/token_create_audit_test.go`          | 真实 CLI：`token create` 成功、事件行/payload 可见、pending 0、`token history --json` 为 `[]`；重复 create 报错且无第二事件。                                                                                                                                                                                                                                                                                                                                                                      |

## 6. 既有测试的调整（未削弱）

创建从“无事件、无发布”变成“默认捕获 / fallback 发布”后，四处 fixture 的播种顺序必须
调整：它们原本用**失败**的 bus/recorder 播种 token，而创建现在也会经过审计路径。所有
调整都只是“先用健康的默认装配创建 token，再安装失败 bus 跑被测操作”。

| 文件与测试                                                                                                            | 调整                                                                                | 原因                                                                                            |
| --------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------- |
| `internal/domain/token/service_test.go` `TestAuditPublishFailure_OpStillCommits`                                      | 创建 fixture token 时用健康 bus，创建成功后再设置 `eventBus.err = busErr`           | fallback 下 create 也会发布；先装失败 bus 会让 fixture 直接返回 sentinel                        |
| `internal/infra/sqlite/audit_atomic_integration_test.go` `TestTokenAuditAtomic_CaptureFailureRollsBackWholeOperation` | 先用健康 recording service 执行 `op.seed`，再用 `failingRecordBus` 构建被测 service | seed 走 `CreateToken`，在失败 recorder 下会先于被测操作失败                                     |
| 同文件 `TestTokenAuditAtomic_FallbackSentinelAndOutboxPreserved/no_outbox...`                                         | `seedToken` 改用默认 recording service                                              | 失败 handler 会让 create 的 post-commit publish 失败，fixture 无法建立                          |
| 同文件 `TestTokenAuditAtomic_FallbackSentinelAndOutboxPreserved/outbox...`                                            | 同上                                                                                | 否则 create 的事件会被停进 outbox，污染后续 `pending_events == 1` 的计数（该计数属于 transfer） |

同时删除了测试辅助函数 `newMockEventBusWithErr`：它唯一的调用者就是上表第一处测试，
调整后不再有引用（`golangci-lint` 的 `unused` 检查要求清理，不涉及任何测试用例）。

没有删除、跳过或弱化任何断言。既有事件计数断言本来就按 `event_type`
（`token.transfer` / `token.mint` / …）或具体 event id 过滤，`token.create` 不进入这些
计数，因此无需修改计数期望。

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

# 文档
rumdl check docs/api.md docs/quality/phase13-create-audit.md
```

## 8. 验证结果

环境：`go1.27.4 linux/amd64`、`nproc=128`、共享机器 load average 约 6–9。以下均为
2026-12-11 本机实测。

| 门槛       | 命令                                                                                                                                                                          | 结果                                                                                                                                                                                                                                        |
| ---------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 格式与 vet | `just check-verify`                                                                                                                                                           | exit 0（22:13）                                                                                                                                                                                                                             |
| 全量测试   | `CGO_ENABLED=0 go test -count=1 ./...`                                                                                                                                        | 22:08 全部 `ok`、exit 0；22:13 复跑只有 `internal/repocheck` 的 `TestDocumentationAnchorsResolve` 失败，原因是并行任务修改的 `formal/README.md` 指向尚未落盘的 `docs/quality/phase13-formal-ssrf.md`，与本任务文件无关；本任务 6 个包均通过 |
| lint       | `just lint`                                                                                                                                                                   | 0 issues（22:11）                                                                                                                                                                                                                           |
| race       | `CGO_ENABLED=1 go test -race -count=1 ./internal/domain/token/ ./internal/infra/events/ ./internal/infra/sqlite/ ./internal/app/container/ ./internal/api/ ./cmd/aurora/cmd/` | 6/6 `ok`、exit 0（22:13）                                                                                                                                                                                                                   |
| 覆盖率底线 | `just coverage-floor`                                                                                                                                                         | 13 个包全部 ≥80%，`internal/domain/token` 为 91.0%（22:13）                                                                                                                                                                                 |
| Markdown   | `rumdl check docs/api.md docs/quality/phase13-create-audit.md`                                                                                                                | 0 issues；`docs/cli.md` 的 2 条 MD060 在既有行（66–67，非本次改动），`CHANGELOG.md` 的 MD024 也是既有版本章节重复                                                                                                                           |

## 9. 限制与未决

1. **历史表面未扩展。** 没有 `/token/history` 的 create 事件、没有新的 CLI 查询。
   是否展示创建事件是独立的产品决定（响应形状、分页、权限都要设计）；本文刻意不发明。
2. **无补写。** 本次之前创建的 token 没有 `token.create` 行；不要合成“补账”事件。
3. **fallback 崩溃窗口仍在。** 非事务装配仍是 commit → publish；进程在两者之间死亡会
   丢事件（A2 已记录的 W1）。默认装配不存在该窗口。
4. **无区块可定位。** create 不写 `blocks`，事件只能按 event id / aggregate id 查，
   没有 `block_height` 可用。
5. **形式化模型未更新。** `Outbox.tla` / `phase7-formal.md` 仍描述旧范围；本文只声称
   实现与测试级证据。
6. **审计可用性耦合。** create 现在也 fail-closed：`events` 表不可写时无法创建 token。
   这是“提交必须有审计”的一致取舍，与 7 个写操作相同。
7. **多进程/锁。** 单事务多一条 INSERT，锁范围（同一 SQLite 文件的写锁）与 busy
   timeout（5s）不变。

## 10. 参考

- 前序实现：[phase12-audit-atomic.md](phase12-audit-atomic.md)（A2/R15）。
- 设计背景：[phase9-audit-window.md](phase9-audit-window.md) §10。
- 代码：`internal/domain/token/{event.go,service_queries.go,service.go,ports.go}`；
  `internal/infra/events/{transaction_bus.go,event_store.go,handlers.go}`；
  `internal/app/container/container.go`；`cmd/aurora/cmd/token.go`。
- 测试：§5 表格中的 5 个新测试文件；§6 的 4 处 fixture 顺序修正。
