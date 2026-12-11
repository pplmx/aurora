# 阶段 11：收尾历史 Bug 属性图

**日期：** 2026-12-11  
**基线提交：** `b3a0e1af`（任务开始时；本轮只在工作区新增测试与本文档，未提交）  
**输入：** [phase1-bug-map.md](phase1-bug-map.md) 中仍标为「替代回归」的 7 条
（B008、B016、B021、B023、B030、B067、B111），以及
[phase10-properties.md](phase10-properties.md) §6 的未覆盖清单  
**范围：** 仅新增 5 个测试文件和本文档；未改生产代码、未改既有测试、未改共享映射
（`phase1-bug-map.md`、`final-report.md`、`risk-register.md` 由 lead 维护）、
未触碰 `internal/infra/sqlite/lottery.go`、`bench/`、`formal/`、`justfile`。

## 1. 结论

1. **7 条全部转换为属性/集成属性测试**：B008、B016、B021、B023、B030、B067、B111。
   阶段 11 后的映射口径：60 条高风险 Bug 中 **属性测试 57 条**（阶段 1/7/8/9/10 的
   50 条 + 本轮 7 条）、**替代回归 0 条**、**豁免 3 条**（B003/B048/B099，已在阶段 1
   补回归测试并保持豁免说明）。统计数字由 lead 更新到共享映射表，本文只提供逐条证据。
2. **没有把 sentinel → 状态码映射表抄成生成器。** B016/B021/B023 的三条属性都启动
   真实 server 装配（container + 真实 SQLite + 真实 handler 分类），让生成值先经过
   真实的 domain/repository 边界守卫，再断言客户端可见的 status/code 以及「不得为
   500」；同时断言被拒绝的写没有留下副作用。
3. **每条转换都做了修复前反证。** 在 `/tmp` 用 `git archive HEAD` 建干净检出，复制
   本轮 5 个新测试文件，先确认未打补丁时 7/7 属性通过；再对每条 Bug 在独立副本里只
   改回对应旧行为，8 个模拟（B030 拆成装配与环境绑定两个模拟）全部按预期失败。证据
   见 §4，完整输出在 `/tmp/phase11-prefix-evidence.txt`（本地证据，不入库）。
4. 没有删除、跳过或弱化任何既有回归测试；被转换条目的原回归测试全部保留。

## 2. 方法与边界

- **生成器：** `pgregory.net/rapid v1.3.0`，每个属性默认 100 组输入；失败时打印
  seed、完整生成值和复现命令。
- **贴近真实路径：**
    - B008 使用与 `internal/infra/blockchain/multiprocess_test.go` 相同的多进程模型：
      同一个 SQLite 文件上的独立句柄，每个句柄一个独立的 in-memory chain；
    - B016/B021/B023/B030 使用真实 `api.NewServer()`（真实 container、SQLite
      migrations、真实 handler、真实分类器）；
    - B067 使用真实 `lotteryapp.Create`、真实 `sqlite.LotteryRepository` 和真实
      `blockchain.Chain`；
    - B111 用真实 CLI 命令（`token create/mint/transfer/history/balance`）和真实
      默认审计装配。
- **只新增文件：** 未修改任何既有测试或生产代码。
- **生成空间不是证明：** 每个属性 100 组输入覆盖的是明确列出的输入类别，不是穷尽；
  失败时 rapid 会收缩到最小反例。

## 3. 新增 Bug → 属性测试映射

| Bug  | 缺陷摘要                                       | 属性测试（文件:测试名）                                                                                                          | 生成输入                                                                                                                  | 断言的不变量                                                                                                                                                                                                                                       |
| ---- | ---------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| B008 | 多进程区块高度预留非 DB 权威，追加覆盖已提交块 | `internal/infra/blockchain/multiprocess_height_property_test.go:TestMultiProcessHeightReservationNeverOverwritesCommittedBlocks` | 并发进程数 2–4；每个进程随机 payload；启动后滞留进程数 1–3；每个滞留进程 boot 后 peer 提交的 gap 1–3 块；随机最终 payload | 并发进程的 payload 落在 1..N 的连续高度且各出现一次；每个 boot 后滞留的进程追加时落到 DB 权威的下一高度，gap 内 peer payload 逐字节保留；合法高度从 0 开始无洞；追加前后快照中的已提交块 hash/prev_hash/data 完全不变；整链 `VerifyIntegrity` 通过 |
| B016 | 负 decimals 映射为 500                         | `internal/api/token_numeric_boundary_property_test.go:TestTokenDecimalsBoundaryIsAClientError`                                   | 完整 `int8` 范围 −128..127                                                                                                | 负值恒为 400 `INVALID_DECIMALS`（绝不为 500），且被拒的 create 没有留下可读 token；0..127 恒为 200 且读回的 `decimals` 等于生成值                                                                                                                  |
| B021 | 供应量溢出返回 500 而非客户端错误              | `internal/api/token_numeric_boundary_property_test.go:TestMintSupplySaturationIsAClientError`                                    | 供应量 = MaxInt64 − gap（gap 0..1,000,000）；mint 数量 = gap + 1..1,000,000（必然溢出）                                   | 恒为 400 `AMOUNT_TOO_LARGE`（绝不为 500）；被拒 mint 后读回的 `total_supply` 精确等于生成供应量                                                                                                                                                    |
| B023 | 余额饱和返回 500 而非客户端错误                | `internal/api/token_numeric_boundary_property_test.go:TestTransferCreditSaturationIsAClientError`                                | 接收方余量 room 0..1,000,000；转入数量 = room + 1..1,000,000；token 供应量置为 MaxInt64                                   | 恒为 400 `AMOUNT_TOO_LARGE`（绝不为 500）；事务回滚后 owner 余额仍为 MaxInt64、recipient 余额仍等于预置值                                                                                                                                          |
| B030 | API server 未读取 AURORA_API_KEY 且未订阅审计  | `internal/api/api_key_audit_property_test.go:TestConfiguredAPIKeyAndAuditSubscriptionAreWired`                                   | 可见 ASCII API key 8–40 字符；owner/recipient 随机 Ed25519 密钥；供应量 1,000–1,000,000；转账额 1..供应量                 | `config.Load` 与 `config.GetAPIKey` 返回生成的环境变量 key；每个 key 启动的真实 server 对缺失/错误 key 返回 401、对配置 key 放行到 handler；生成的转账恰好一条出现在 `token/history`，金额与双方公钥精确匹配                                       |
| B067 | 链上审计块在验证前序列化，verified 恒为 false  | `internal/app/lotteryapp/audit_verified_property_test.go:TestLotteryAuditBlockCarriesTheVerifiedDecision`                        | 参与者 1–8 名；seed 3–64 字符；中奖人数 1..参与者数                                                                       | 创建响应 Verified=true；DB 记录与链上 JSON 的 Verified 均为 true；链上 `block_height` 等于实际高度与响应高度；独立 `VerifyRecord` 的 ProofVerified=true，且链上 Verified 精确等于该独立验证结果与 DB 记录                                          |
| B111 | CLI 未接审计 handler，token 操作不落历史       | `cmd/aurora/cmd/token_audit_property_test.go:TestCLITokenOperationsLandInHistory`                                                | token 供应量 10–1,000,000；随机是否 mint 及 mint 数量 1–1,000；转账额 1..供应量+mint；随机 32 字节 recipient；唯一 symbol | CLI 转账后 `token history --json` 恰好 1 行，金额/from/to/正块高精确匹配生成值；`token balance --json` 的余额精确等于生成转账额                                                                                                                    |

合计：**7 个 bug ID / 7 个属性测试 / 5 个新文件**。

## 4. 判别力证据：修复前反证

### 4.1 方法

```bash
rm -rf /tmp/aurora-phase11-base && mkdir -p /tmp/aurora-phase11-base
cd /workspace/aurora
git archive HEAD | tar -x -C /tmp/aurora-phase11-base
# 只把本轮 5 个新测试文件复制进干净检出
cp internal/infra/blockchain/multiprocess_height_property_test.go /tmp/aurora-phase11-base/internal/infra/blockchain/
cp internal/app/lotteryapp/audit_verified_property_test.go /tmp/aurora-phase11-base/internal/app/lotteryapp/
cp internal/api/token_numeric_boundary_property_test.go internal/api/api_key_audit_property_test.go /tmp/aurora-phase11-base/internal/api/
cp cmd/aurora/cmd/token_audit_property_test.go /tmp/aurora-phase11-base/cmd/aurora/cmd/
```

干净检出上的结果：`internal/infra/blockchain` 1.818s、`internal/app/lotteryapp`
0.181s、`internal/api` 1.762s、`cmd/aurora/cmd` 1.119s，四个包全部 `ok`
（7 个属性各 `[rapid] OK, passed 100 tests`）。随后每个模拟在独立的 `cp -a` 副本上
进行，只改回对应旧行为，生产工作区从未被修改。

### 4.2 模拟结果

| Bug   | 模拟的修复前行为                                                            | 观察到的失败（退出码 1）                                                                                                  |
| ----- | --------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------- |
| B008  | `bindChainToDB` 不再装 `syncFromDB`；`insertBlock` 改回 `INSERT OR REPLACE` | `ledger holds 2 blocks, want 3 (genesis + 2 writers)`——第二个进程的已提交块被静默覆盖/丢失                                |
| B016  | `api/handler/helpers.go` 删除 `ErrTokenDecimalsInvalid` 分类项              | `token create with decimals -1 returned 500 ... {"error":"internal server error","code":"INTERNAL_ERROR"}`                |
| B021  | `token_approvals.go` 的供应溢出错误去掉 `%w` 包装                           | `mint amount 1 against supply 9223372036854775807 (room 0) returned 500 ... INTERNAL_ERROR`                               |
| B023  | `token_balances.go` 的余额溢出错误去掉 `%w` 包装                            | `transfer amount 1 onto a balance with 0 room returned 500 ... INTERNAL_ERROR`                                            |
| B030a | `container.Open` 删除 `eventBus.SubscribeAll(...)` 审计订阅                 | `token history has 0 rows, want exactly 1: the generated transfer was not persisted by the audit subscription`            |
| B030b | `config.load` 删除 `viper.BindEnv("api.key", "AURORA_API_KEY")`             | `config.Load API key = "pnKz…", want the generated AURORA_API_KEY "OxFl-6fldz5"`                                          |
| B067  | `lotteryapp.Create` 在验证前序列化记录，再把该 JSON 写链                    | `on-chain Verified = false, independently verified = true (serialization must follow verification)`                       |
| B111  | `cmd/aurora/cmd/token.go` 删除 `eventBus.SubscribeAll(...)` 审计订阅        | `token history has 0 rows, want exactly 1 (minted 0; the generated transfer was not persisted by the audit subscription)` |

结论：8 个模拟全部按预期失败，7 条转换全部具备区分修复前后的能力。完整输出保存在
`/tmp/phase11-prefix-evidence.txt`。

## 5. 验证命令与结果

### 5.1 格式与静态检查

```bash
cd /workspace/aurora
gofmt -l -s <5 个新测试文件>      # 无输出
goimports -l <5 个新测试文件>     # 无输出
CGO_ENABLED=0 go vet ./internal/infra/blockchain/ ./internal/app/lotteryapp/ \
  ./internal/api/ ./cmd/aurora/cmd/          # 退出码 0
golangci-lint run ./internal/infra/blockchain/ ./internal/app/lotteryapp/ \
  ./internal/api/ ./cmd/aurora/cmd/          # 0 issues
```

### 5.2 触及包

```bash
CGO_ENABLED=0 go test -p 4 -count=1 \
  ./internal/infra/blockchain/ ./internal/app/lotteryapp/ ./internal/api/ ./cmd/aurora/cmd/
# 结果：4 个包全部 ok（blockchain 2.232s、lotteryapp 0.803s、api 2.303s、cmd 6.620s）
```

### 5.3 根模块全量

```bash
CGO_ENABLED=0 go test -p 8 -count=1 ./...
```

结果：42 个包中 **40 个 `ok`、2 个无测试文件、0 个失败**。首次全量运行时
`internal/repocheck:TestDocumentationAnchorsResolve` 曾因另一个并行任务尚未落盘
`docs/quality/phase11-formal.md` 而失败；该文档随后由形式化任务写入，复跑后全量
通过（该共享文档不在本轮改动范围内）。

### 5.4 定向 race

```bash
CGO_ENABLED=1 go test -race -p 1 -count=1 -run '<7 个属性测试名的 OR，见 §7>' \
  ./internal/infra/blockchain/ ./internal/app/lotteryapp/ ./internal/api/ ./cmd/aurora/cmd/
# 结果：4 个包全部 ok（blockchain 7.700s、lotteryapp 2.830s、api 29.624s、cmd 19.132s），无 data race
```

### 5.5 实际结果汇总

| 检查                           | 命令/范围                                   | 结果                      |
| ------------------------------ | ------------------------------------------- | ------------------------- |
| `gofmt -l -s` + `goimports -l` | 5 个新测试文件                              | 无输出                    |
| `go vet`                       | 4 个触及包                                  | 退出码 0                  |
| 触及包测试                     | 4 个包全量                                  | 全部 `ok`                 |
| 全量测试                       | `CGO_ENABLED=0 go test -p 8 ./... -count=1` | 40 ok / 2 无测试 / 0 fail |
| 定向 race                      | 7 个新属性，`-race`（cgo）                  | 全部 `ok`，无 data race   |
| `golangci-lint`                | 4 个触及包                                  | 0 issues                  |
| `rumdl check`                  | `docs/quality/phase11-properties.md`        | Success: No issues found  |

## 6. 剩余例外与残余风险

### 6.1 三条豁免（阶段 1 至今不变）

| 编号                                      | 原因                                                                                                                    | 现有安全网                                                                                                               | 状态                                                                         |
| ----------------------------------------- | ----------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------ | ---------------------------------------------------------------------------- |
| B003（事务内重复 SaveNonce 自死锁）       | 需要「BEGIN IMMEDIATE 持锁 + 第二个连接等待」的精确时序；库内属性无法稳定重建，强行测试会变成对 SQLite 调度器的脆弱假设 | `TestConcurrentSpendsCannotOverdraw` 覆盖同一事务写路径；`infra/sqlite/token_tx_concurrency_test.go` 覆盖 busy/lock 行为 | 阶段 1 已补 `TestConcurrentTokenTransfersDoNotSelfDeadlock`（16 路并发转账） |
| B048（reset/db-info 关闭进程级链单例）    | 缺陷在 CLI 进程生命周期与全局单例，跨进程状态无法在单进程属性中表达                                                     | 现有 CLI 测试覆盖命令本身；阶段 0 的 `just bench` 用真实二进制                                                           | 阶段 1 已补 `TestLotteryResetThenCreateKeepsTheChainHandleUsable`            |
| B099（备份对 live writer 的 SQLITE_BUSY） | 需要「独立写者持锁 + 备份开库」的并发时序                                                                               | `TestBackupRestoreRoundTrip` 覆盖静态快照往返；现有 WAL/durability 测试覆盖持久化                                        | 阶段 1 已补 `TestBackupCreateToleratesALiveWriter`                           |

三条豁免均为阶段 1 已有结论，本轮没有新增豁免，也没有把任何一条改回「替代回归」。

### 6.2 本轮证据的边界

- **B008 是「同机独立句柄」的多进程模型。** 它与 `multiprocess_test.go` 一样用同
  一 SQLite 文件上的独立 `*sql.DB` 句柄模拟两个进程（该文件的注释即如此定义），
  并用真实 SQLite 文件锁、UNIQUE 冲突和 chain 的 retry 循环验证高度预留。没有启动
  字面意义的 OS 子进程：当前机群的进程调度会让冲突次数不可复现，而本轮属性要断言的
  「已提交块不被覆盖/高度连续」在句柄模型下已由真实数据库约束决定。此边界与阶段 10
  对 B004「单进程、单连接池」的记录同类，不把它写成已覆盖 OS 级调度。
- **B016/B021/B023 断言的是可达的客户端错误，不是整张 sentinel 表。** 三条属性
  都先让生成值到达真实 domain/repository 守卫，再断言 400 + 文档错误码 + 无 500 +
  无副作用；它们不枚举分类表中的其余 sentinel（那会退化成映射表复制，阶段 10 明确
  拒绝）。
- **B023 的余额饱和前置状态由测试预置。** 在自洽账本中，任何账户余额都不可能接近
  MaxInt64 而供应量仍允许入账，因此该防御分支只在「既有数据已饱和」时可达；属性
  通过生产仓储的 `SetAccountBalance` 预置该状态（与既有
  `TestTokenRepository_TryAddBalance_OverflowRejected` 同一前置），再由真实 HTTP
  transfer 触发并断言事务回滚。它不声称正常业务路径能制造该状态。
- **B030 的属性按 case 重新执行 `config.Load` 并重建 router。** 这样每个生成的
  `AURORA_API_KEY` 都走真实的 env → viper → `config.GetAPIKey` → router 路径；
  每个 case 末尾关闭 server，进程级 env/viper 在 case 间重置。该包测试没有
  `t.Parallel`，不存在全局状态竞争。
- **B067 只覆盖 use case 可生成的合法 draw。** 伪造/篡改记录的 Verified 由
  import 与 verify 路径的既有测试覆盖（`portability_test.go`、`verify_test.go`）；
  本属性只证明「验证发生在序列化之前」这一调用顺序，且用独立 `VerifyRecord`
  作为判定基准，不依赖 chain 复制自身的字段。
- **B111 用 `--json` 断言精确值。** 文本渲染行会截断 base64 key，现有
  `TestTokenHistory_HappyPath` 覆盖文本路径；本属性选择 `--json` 是为了让金额、
  双方公钥与块高都能按生成值精确比对，避免截断掩盖参数错位。

## 7. 复现命令

```bash
cd /workspace/aurora

# 7 个新属性（每个 100 组输入）
CGO_ENABLED=0 go test -count=1 \
  ./internal/infra/blockchain/ ./internal/app/lotteryapp/ ./internal/api/ ./cmd/aurora/cmd/ \
  -run 'TestMultiProcessHeightReservationNeverOverwritesCommittedBlocks|TestTokenDecimalsBoundaryIsAClientError|TestMintSupplySaturationIsAClientError|TestTransferCreditSaturationIsAClientError|TestConfiguredAPIKeyAndAuditSubscriptionAreWired|TestLotteryAuditBlockCarriesTheVerifiedDecision|TestCLITokenOperationsLandInHistory'

# 单个属性重放 rapid 最小反例
CGO_ENABLED=0 go test -count=1 -run '^TestTokenDecimalsBoundaryIsAClientError$' \
  ./internal/api/ -rapid.seed=<seed>

# 门槛
CGO_ENABLED=0 go test -p 8 ./... -count=1
CGO_ENABLED=1 go test -race -p 1 -count=1 \
  ./internal/infra/blockchain/ ./internal/app/lotteryapp/ ./internal/api/ ./cmd/aurora/cmd/ \
  -run 'TestMultiProcessHeightReservationNeverOverwritesCommittedBlocks|TestTokenDecimalsBoundaryIsAClientError|TestMintSupplySaturationIsAClientError|TestTransferCreditSaturationIsAClientError|TestConfiguredAPIKeyAndAuditSubscriptionAreWired|TestLotteryAuditBlockCarriesTheVerifiedDecision|TestCLITokenOperationsLandInHistory'
golangci-lint run ./internal/infra/blockchain/ ./internal/app/lotteryapp/ \
  ./internal/api/ ./cmd/aurora/cmd/
rumdl check docs/quality/phase11-properties.md
```
