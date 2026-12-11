# 阶段 12：三条豁免的属性化收口

**日期：** 2026-12-11  
**基线提交：** `e33c9f86`（阶段 12 开始时的 `main`；本轮只新增测试与本文档，未提交）  
**输入：** [phase1-bug-map.md](phase1-bug-map.md) §3.1 的三条豁免（B003、B048、B099）  
**范围：** 新增 3 个测试文件与本文档；未改生产代码、未改既有测试、未改共享映射
（`phase1-bug-map.md`、`final-report.md`、`risk-register.md` 由 lead 维护），未触碰
`internal/domain/token` 生产文件、`internal/infra/events`、`internal/app/container`、
`internal/infra/sqlite/lottery.go`、`bench/`、`formal/`、`justfile`。

## 1. 结论

1. **三条豁免全部转换为生成式属性测试**：B003、B048、B099。最终口径为
   **60 条高风险 Bug = 属性测试 60 + 替代回归 0 + 豁免 0**；阶段 11 的 57 条属性
   保持不变，本阶段新增 3 条。三条原有回归测试全部保留。
2. **每条转换都在修复前实现上验证会失败**（不是在固定示例上重跑）。反证在
   `/tmp` 的独立 `git worktree` 中只改回对应旧行为，主工作区生产代码从未修改；
   证据见 §4。
3. 本阶段没有新增豁免，也没有把任何条目改回「替代回归」。共享映射表的统计数字由
   lead 更新；`phase1-bug-map.md` 保持阶段 11 的历史快照，本文给出最终表与逐条证据。

## 2. 方法与边界

- **生成器：** `pgregory.net/rapid v1.3.0`，每个属性默认 100 组输入；失败时打印
  seed、完整生成值与 `-rapid.seed` 复现命令。
- **真实路径：**
    - B003 使用 `properties/` 的真实组合根 `container.Open()`（真实 SQLite 文件、
      repository、事务管理器、replay protection 与 ledger 装配），与生产一致；
    - B048 使用真实 `rootCmd.Execute()` 在同一进程内执行多条 CLI 命令，覆盖
      `store.OpenShared()` + `blockchain.InitWithError()` 的进程级单例生命周期；
    - B099 使用真实 `backup.BackupService`，并让独立写者连接真实持有 SQLite 写锁。
- **只新增文件：** 未修改任何既有测试或生产代码；三条原回归测试
  （`properties/token_property_test.go:TestConcurrentTokenTransfersDoNotSelfDeadlock`、
  `cmd/aurora/cmd/lottery_reset_test.go:TestLotteryResetThenCreateKeepsTheChainHandleUsable`、
  `internal/infra/backup/live_writer_regression_test.go:TestBackupCreateToleratesALiveWriter`）
  原样保留。
- **生成空间不是证明：** 每个属性 100 组输入覆盖的是明确列出的输入类别，不是穷尽；
  rapid 在失败时会收缩到最小反例。

## 3. 最终映射（60 条）

| 编号 | 模块       | 类别                 | 属性测试                                                                                                              | 状态                              |
| ---- | ---------- | -------------------- | --------------------------------------------------------------------------------------------------------------------- | --------------------------------- |
| B001 | token      | 并发/TOCTOU          | `TestFailedTokenMutationsPublishNothing`                                                                              | 属性测试 + 回归                   |
| B002 | events     | 并发/TOCTOU          | `TestNonceClaimsAreUniqueAndMonotonic`                                                                                | 属性测试 + 回归                   |
| B003 | token      | 并发/TOCTOU          | `TestConcurrentTokenMutationsNeverSelfDeadlock`（`properties/token_self_deadlock_property_test.go`）                  | 属性测试 + 回归（本阶段新增属性） |
| B004 | sqlite     | 并发/TOCTOU          | `TestConcurrentTokenTransfersNeverSurfaceSQLiteBusy`                                                                  | 属性测试 + 回归                   |
| B005 | token      | 并发/TOCTOU          | `TestConcurrentTokenCreatesHaveOneWinner`                                                                             | 属性测试 + 回归                   |
| B008 | blockchain | 并发/TOCTOU          | `TestMultiProcessHeightReservationNeverOverwritesCommittedBlocks`                                                     | 属性测试 + 回归                   |
| B011 | token      | 并发/TOCTOU          | `TestConcurrentSpendsCannotOverdraw`                                                                                  | 属性测试 + 回归                   |
| B013 | lottery    | 金额/计数/溢出       | `TestVRFProofsRoundTripAndRejectTampering`                                                                            | 属性测试 + 回归                   |
| B016 | api        | 金额/计数/溢出       | `TestTokenDecimalsBoundaryIsAClientError`                                                                             | 属性测试 + 回归                   |
| B018 | lottery    | 金额/计数/溢出       | `TestRecordIDsAreDeterministicAndDerived`                                                                             | 属性测试 + 回归                   |
| B020 | token      | 金额/计数/溢出       | `TestAmountComparisonIsATotalOrder`                                                                                   | 属性测试 + 回归                   |
| B021 | token      | 金额/计数/溢出       | `TestMintSupplySaturationIsAClientError`                                                                              | 属性测试 + 回归                   |
| B022 | token      | 金额/计数/溢出       | `TestTokenAllowanceAdjustmentsSaturate`                                                                               | 属性测试 + 回归                   |
| B023 | token      | 金额/计数/溢出       | `TestTransferCreditSaturationIsAClientError`                                                                          | 属性测试 + 回归                   |
| B024 | api        | 权限/鉴权/SSRF       | `TestCORSOnlyEchoesExactlyAllowlistedOrigins`                                                                         | 属性测试 + 回归                   |
| B025 | oracle     | 权限/鉴权/SSRF       | `TestFetchRevalidatesSourceURLAgainstSSRF`                                                                            | 属性测试 + 回归                   |
| B027 | ratelimit  | 权限/鉴权/SSRF       | `TestRateLimitKeysOnTheSocketPeerNotForwardedHeaders / TestRateLimitTrustedProxyKeepsPerClientBudgets`                | 属性测试 + 回归                   |
| B030 | api        | 权限/鉴权/SSRF       | `TestConfiguredAPIKeyAndAuditSubscriptionAreWired`                                                                    | 属性测试 + 回归                   |
| B031 | backup     | 权限/鉴权/SSRF       | `TestArchiveDatabaseNameNeverEscapesTheArchive`                                                                       | 属性测试 + 回归                   |
| B034 | security   | 权限/鉴权/SSRF       | `TestDialGuardBlocksEveryBlockedLiteral`                                                                              | 属性测试 + 回归                   |
| B036 | security   | 权限/鉴权/SSRF       | `TestInitTightensGeneratedPreExistingLogPermissions`                                                                  | 属性测试 + 回归                   |
| B037 | oracle     | 权限/鉴权/SSRF       | `TestBlockedIPCoversPrivateAndTranslationRanges`                                                                      | 属性测试 + 回归                   |
| B039 | oracle     | 权限/鉴权/SSRF       | `TestBlockedIPCoversPrivateAndTranslationRanges`                                                                      | 属性测试 + 回归                   |
| B041 | oracle     | 权限/鉴权/SSRF       | `TestBlockedIPCoversPrivateAndTranslationRanges`                                                                      | 属性测试 + 回归                   |
| B046 | oracle     | 状态机/生命周期      | `TestSchedulerFetchRecordsEveryObservationOnChain`                                                                    | 属性测试 + 回归                   |
| B048 | cli        | 状态机/生命周期      | `cmd/aurora/cmd:TestLotteryResetLifecycleKeepsChainHandleUsable`                                                      | 属性测试 + 回归（本阶段新增属性） |
| B050 | blockchain | 状态机/生命周期      | `TestCastVoteKeepsLedgerAndBallotAtomicOnGeneratedFailures`                                                           | 属性测试 + 回归                   |
| B052 | ledger     | 状态机/生命周期      | `TestLedgerAppendFailsClosedOnGeneratedDependencyState / TestLedgerHeightAppendFailsClosedOnGeneratedDependencyState` | 属性测试 + 回归                   |
| B053 | voting     | 状态机/生命周期      | `TestVotingLifecycleGate`                                                                                             | 属性测试 + 回归                   |
| B054 | voting     | 状态机/生命周期      | `TestCommittedBallotIsWriteOnce`                                                                                      | 属性测试 + 回归                   |
| B056 | blockchain | 状态机/生命周期      | `TestReloadRejectsGeneratedLedgerCorruption / TestAppendRejectsGeneratedRuntimeLedgerCorruption`                      | 属性测试 + 回归                   |
| B060 | voting     | 状态机/生命周期      | `TestVotingLifecycleGate`                                                                                             | 属性测试 + 回归                   |
| B062 | lottery    | 幂等/重复提交        | `TestLotteryImportIsIdempotentAcrossReimports`                                                                        | 属性测试 + 回归                   |
| B063 | token      | 幂等/重复提交        | `TestAuditPublishFailureKeepsExactlyOneCommittedMutation`                                                             | 属性测试 + 回归                   |
| B064 | backup     | 幂等/重复提交        | `TestRestoreBindsStagedCopyToVerifiedBytes`                                                                           | 属性测试 + 回归                   |
| B067 | lottery    | 序列化/反序列化      | `TestLotteryAuditBlockCarriesTheVerifiedDecision`                                                                     | 属性测试 + 回归                   |
| B069 | oracle     | 序列化/反序列化      | `TestExtractByPathPreservesGeneratedNumberLexemes / TestFetcherPreservesGeneratedLargeNumbers`                        | 属性测试 + 回归                   |
| B071 | token      | 序列化/反序列化      | `TestAuditPayloadsEncodeGeneratedKeys`                                                                                | 属性测试 + 回归                   |
| B072 | nft        | 序列化/反序列化      | `TestNFTMintPayloadEncodesGeneratedOwner`                                                                             | 属性测试 + 回归                   |
| B073 | token      | 排序/分页/缓存一致性 | `TestTransferHistoryPagesPartitionTheStream`                                                                          | 属性测试 + 回归                   |
| B075 | lottery    | 排序/分页/缓存一致性 | `TestLotteryListOrderIsTotalAcrossSameSecondDraws`                                                                    | 属性测试 + 回归                   |
| B076 | api        | 排序/分页/缓存一致性 | `TestListEndpointsNeverPassAnUnboundedPage`                                                                           | 属性测试 + 回归                   |
| B077 | token      | 排序/分页/缓存一致性 | `TestTransferHistoryPagingIgnoresUnreadableAuditRows`                                                                 | 属性测试 + 回归                   |
| B082 | api        | 输入边界/校验        | `TestMalformedBase64IsAClientError`                                                                                   | 属性测试 + 回归                   |
| B084 | domain     | 输入边界/校验        | `TestVotingTextBoundsMatchTheDocumentedRule / TestTokenTextAndAmountBounds`                                           | 属性测试 + 回归                   |
| B085 | token      | 输入边界/校验        | `TestZeroAddressOwnershipRules`                                                                                       | 属性测试 + 回归                   |
| B086 | token      | 输入边界/校验        | `TestZeroAddressOwnershipRules`                                                                                       | 属性测试 + 回归                   |
| B088 | nft        | 输入边界/校验        | `TestNFTZeroAddressRules`                                                                                             | 属性测试 + 回归                   |
| B091 | backup     | 迁移/备份/数据完整性 | `TestBackupRejectsTamperedSnapshot`                                                                                   | 属性测试 + 回归                   |
| B092 | backup     | 迁移/备份/数据完整性 | `TestCreateRefusesEveryAliasOfTheLiveDatabase`                                                                        | 属性测试 + 回归                   |
| B093 | nft        | 迁移/备份/数据完整性 | `TestNFTOwnershipAndHistoryInvariants`                                                                                | 属性测试 + 回归                   |
| B094 | backup     | 迁移/备份/数据完整性 | `TestCreateSnapshotIncludesEveryWALCommit`                                                                            | 属性测试 + 回归                   |
| B096 | backup     | 迁移/备份/数据完整性 | `TestRestoreUndoSnapshotIsWALComplete / TestRestoreRefusesGeneratedArchiveAliases`                                    | 属性测试 + 回归                   |
| B097 | backup     | 迁移/备份/数据完整性 | `TestCreateKeepsThePreviousVerifiedSetOnGeneratedFailure / TestRestorePreparationFailureLeavesLiveSetIntact`          | 属性测试 + 回归                   |
| B099 | backup     | 迁移/备份/数据完整性 | `internal/infra/backup:TestCreateToleratesGeneratedLiveWriterLoad`                                                    | 属性测试 + 回归（本阶段新增属性） |
| B100 | backup     | 迁移/备份/数据完整性 | `TestRestoreKeepsGeneratedDatabaseCopiesPrivate`                                                                      | 属性测试 + 回归                   |
| B103 | backup     | 迁移/备份/数据完整性 | `TestMultiDatabaseRestoreIsAllOrNothing`                                                                              | 属性测试 + 回归                   |
| B110 | config     | 其他                 | `TestConfigPrecedenceEnvFileDefaults`                                                                                 | 属性测试 + 回归                   |
| B111 | cli        | 其他                 | `TestCLITokenOperationsLandInHistory`                                                                                 | 属性测试 + 回归                   |
| B116 | token      | 其他                 | `TestUnknownTokenReadsFailClosed`                                                                                     | 属性测试 + 回归                   |

统计：**60 条高风险 Bug，属性测试 60 条，替代回归 0 条，豁免 0 条**。

## 4. 三条转换详情

### 4.1 B003 — BEGIN IMMEDIATE 事务内重复 SaveNonce 自死锁

- **历史缺陷：** `05d84953`（TASK-086 / ISS-078）。API server 装配让 token
  repository、审计存储与 replay protection 共用 `aurora.db`；事务内再次
  `SaveNonce` 会通过第二个连接写同一文件，而该连接等待的就是当前事务持有的
  `BEGIN IMMEDIATE` 写锁，5s busy timeout 后变成虚假的 500。
- **新属性：** `properties/token_self_deadlock_property_test.go:TestConcurrentTokenMutationsNeverSelfDeadlock`。
- **生成输入：** 并发 worker 2–16；每 worker 的 grant/spend/mint/burn 金额与
  spare supply；每个 worker 必走 transfer，另有约 1/3 概率走 approve+transferFrom、
  mint、burn，因此每个用例的转账/铸币/销毁/授权组合都不同。
- **断言的不变量：** 所有操作必须在 20s 内完成且不出现 busy/lock 错误（5s busy
  timeout 会让真实自死锁在远早于 backstop 时失败）；完成后余额、总供应量与
  allowance 精确等于闭式模型，且「所有余额之和 = 总供应量」。
- **判别力：** 修复前失败发生在第一次 transfer/transferFrom 等待共享写锁时，
  与具体生成值无关；不是固定 16 worker 例子的复制。主工作区保留的固定 16 路回归
  测试仍作为第二层安全网。
- **修复前反证：** 在 `/tmp/aurora-prefix` worktree 中只把两处
  `s.replay.SaveNonce(...)` 调用加回 `service_transfer.go` 的事务回调，测试在
  0 组输入后失败：

  ```text
  generated concurrent mutation failed: transfer: database is locked (5) (SQLITE_BUSY)
  （原始 traceback：transfer: claim next nonce: database is locked）
  ```

  反证耗时 55.2s（每个受阻事务等满 5s busy timeout），seed
  `9755422679088464489`。
- **修复后：** 单测 `ok` 3.5s（100 组）；`-race` 24.2s，无 data race。

### 4.2 B048 — lottery reset/db-info 关闭进程级链单例

- **历史缺陷：** `a0653957`（TASK-262 / ISS-258）。`reset` 与 `db-info` 对
  `store.OpenShared()` 返回的进程级 `*sql.DB` 调用了 `db.Close()`，却没有重置
  `sync.Once`；同进程的下一条命令拿到已关闭句柄，失败为 `sql: database is closed`。
- **新属性：** `cmd/aurora/cmd/lottery_lifecycle_property_test.go:TestLotteryResetLifecycleKeepsChainHandleUsable`。
- **生成输入：** 参与者 2–8 名、随机 seed、中奖人数 1..参与人数、reset 前的
  draw 数 0–3、是否在 db-info 后直接 create、是否在 reset 后继续第二次 create/reset。
- **断言的不变量：** 每条命令都必须成功；每次 reset 后 `db-info --json` 的
  blocks=0、`lottery history --json` 为空、`blockchain verify --json` 为 valid；
  reset 后首抽的块高精确为 1，history 的 seed/参与者/中奖人数/verified 与生成值
  一致；后续 create 继续复用同一进程句柄并可验证。
- **判别力：** 生成的状态与命令顺序决定「哪条命令跟在 reset/db-info 之后」，覆盖
  了旧实现里「关闭单例后下一次 Init 失败」的时序，而不是固定 reset→create 例子。
- **修复前反证：** 在 worktree 中只给两个命令加回 `defer func() { _ = db.Close() }()`，
  测试在 0 组输入后失败：

  ```text
  pre-case db-info: `lottery db-info --json` failed: failed to count blocks: sql: database is closed
  ```

  seed `11677934568375599313`。
- **修复后：** 单测 `ok` 1.6s（100 组）；`-race` 18.3s，无 data race。

### 4.3 B099 — 对 live writer 开库遇 SQLITE_BUSY 直接失败

- **历史缺陷：** `a56a984f`（TASK-222 / ISS-218 backup-part）。备份服务的
  4 处 `sql.Open("sqlite", path)` 使用裸 DSN（busy timeout = 0）；源库被另一个
  进程持有写锁时，`VACUUM INTO`/版本探测立即返回 `database is locked`，而不是等待。
- **新属性：** `internal/infra/backup/live_writer_property_test.go:TestCreateToleratesGeneratedLiveWriterLoad`。
- **生成输入：** 已提交行数 1–25 与每行值；在 rollback-journal 源库上让独立写者
  连接执行 `BEGIN EXCLUSIVE` + 未提交 INSERT（生成 inflight key），备份在持锁
  期间启动。
- **断言的不变量：** 先由 fixture 证明锁真的被持有：裸 DSN 探针读必须失败为
  `SQLITE_BUSY`（这正是旧备份的失败方式）；备份在锁未释放时必须仍在飞行；写者
  commit 后备份必须成功（不得返回 busy 错误）；`Verify` 通过；存档必须精确包含
  所有在事务前已提交的行，且 inflight 行最多为写者 commit 的那一行。
- **建模说明：** WAL 模式下读者不被写者阻塞；普通 `BEGIN IMMEDIATE` 也只占
  RESERVED 锁，实测裸 DSN 的 `VACUUM INTO` 约 1ms 就成功，无法区分修复前后。
  `BEGIN EXCLUSIVE` 是 SQLite 排他锁状态（写者提交临界区的锁状态），也是
  busy timeout=0 的读者无法等待的确定性状态；这是本属性选择该锁型的原因。
- **修复前反证：** 在 worktree 中把备份包的 4 处 `sqlite.DSN(...)` 改回裸路径，
  测试在 0 组输入后失败（0.22s）：

  ```text
  backup against a live writer returned before the lock was released:
  err=snapshot aurora: database is locked (5) (SQLITE_BUSY)
  ```

  seed `301354792150842291`。
- **修复后：** 单测 `ok` 4.3s（100 组）；`-race` 8.4s，无 data race。

## 5. 验证命令与结果

### 5.1 格式与静态检查

```bash
cd /workspace/aurora
gofmt -l -s properties/token_self_deadlock_property_test.go \
  cmd/aurora/cmd/lottery_lifecycle_property_test.go \
  internal/infra/backup/live_writer_property_test.go    # 无输出
goimports -l properties/token_self_deadlock_property_test.go \
  cmd/aurora/cmd/lottery_lifecycle_property_test.go \
  internal/infra/backup/live_writer_property_test.go    # 无输出
CGO_ENABLED=0 go vet ./properties/ ./cmd/aurora/cmd/ ./internal/infra/backup/   # 退出码 0
golangci-lint run ./properties/... ./cmd/aurora/cmd/... ./internal/infra/backup/...  # 0 issues
```

### 5.2 触及包

```bash
CGO_ENABLED=0 go test -count=1 ./properties/ ./internal/infra/backup/ ./cmd/aurora/cmd/
# 结果：3 个包全部 ok（properties 18.8s、backup 20.2s、cmd 11.1s，含既有测试）
```

### 5.3 根模块全量

```bash
CGO_ENABLED=0 go test ./... -count=1
```

结果：42 个包全部通过（`ok` 或无测试文件），退出码 0。

### 5.4 定向 race

```bash
CGO_ENABLED=1 go test -race -count=1 \
  -run 'TestConcurrentTokenMutationsNeverSelfDeadlock' ./properties/
CGO_ENABLED=1 go test -race -count=1 \
  -run 'TestLotteryResetLifecycleKeepsChainHandleUsable' ./cmd/aurora/cmd/
CGO_ENABLED=1 go test -race -count=1 \
  -run 'TestCreateToleratesGeneratedLiveWriterLoad' ./internal/infra/backup/
# 结果：3 个包全部 ok（properties 24.2s、cmd 18.3s、backup 8.4s），无 data race
```

### 5.5 实际结果汇总

| 检查                           | 命令/范围                              | 结果                     |
| ------------------------------ | -------------------------------------- | ------------------------ |
| `gofmt -l -s` + `goimports -l` | 3 个新测试文件                         | 无输出                   |
| `go vet`                       | 3 个触及包                             | 退出码 0                 |
| 触及包测试                     | 3 个包全量                             | 全部 `ok`                |
| 全量测试                       | `CGO_ENABLED=0 go test ./... -count=1` | 42 包，退出码 0          |
| 定向 race                      | 3 个新属性                             | 全部 `ok`，无 data race  |
| `golangci-lint`                | 3 个触及包                             | 0 issues                 |
| `rumdl check`                  | `docs/quality/phase12-properties.md`   | Success: No issues found |

## 6. 剩余豁免与残余风险

### 6.1 剩余豁免：无

三条原豁免的状态与本阶段处理如下：

| 编号 | 阶段 11 状态     | 本阶段处理                                            | 现状态          |
| ---- | ---------------- | ----------------------------------------------------- | --------------- |
| B003 | 豁免（已补回归） | 新增生成式并发属性，工作区与修复前反证均为真          | 属性测试 + 回归 |
| B048 | 豁免（已补回归） | 新增同进程 CLI 生命周期属性，工作区与修复前反证均为真 | 属性测试 + 回归 |
| B099 | 豁免（已补回归） | 新增生成式 live-writer 属性，工作区与修复前反证均为真 | 属性测试 + 回归 |

### 6.2 本阶段证据的边界

- **B048 是单进程命令组合模型。** 真实 CLI 进程通常只执行一条命令，缺陷位于
  进程级单例；属性用真实 `rootCmd` 在同一进程内执行生成的多命令序列来观察
  旧实现留下的已关闭句柄。它不声称覆盖字面意义的 OS 多进程调度。
- **B099 的写者锁型是 `BEGIN EXCLUSIVE`。** 如 §4.3 所述，这是能确定性区分
  busy timeout=0 与 5000 的锁状态（WAL 与 RESERVED 锁下裸 DSN 也能成功）。它
  验证的是「备份必须等待活跃写者而不是立即失败」这一契约；不模拟真实提交窗口
  的毫秒级竞争。
- **B003 的 20s backstop 不是 busy timeout。** SQLite 的 busy timeout 是 5s；
  20s 仅用于把硬挂起变成失败，避免测试套件卡死；修复前反证显示真实自死锁会在
  5s 超时后以 busy 错误暴露。
- **统计口径只含 60 条高风险历史 Bug。** 桌面 UI 等产品/工装边界与不在表内的
  B010 等条目未计入，与阶段 1 §3.2 的结构性缺口口径一致。

## 7. 复现命令

```bash
cd /workspace/aurora

# 3 个新属性（每个 100 组输入）
CGO_ENABLED=0 go test -count=1 -v \
  ./properties/ -run '^TestConcurrentTokenMutationsNeverSelfDeadlock$'
CGO_ENABLED=0 go test -count=1 -v \
  ./cmd/aurora/cmd/ -run '^TestLotteryResetLifecycleKeepsChainHandleUsable$'
CGO_ENABLED=0 go test -count=1 -v \
  ./internal/infra/backup/ -run '^TestCreateToleratesGeneratedLiveWriterLoad$'

# 单个属性重放 rapid 最小反例
CGO_ENABLED=0 go test -count=1 -run '^TestConcurrentTokenMutationsNeverSelfDeadlock$' \
  ./properties/ -rapid.seed=<seed>

# 门禁
CGO_ENABLED=0 go test ./... -count=1
CGO_ENABLED=1 go test -race -count=1 \
  ./properties/ -run '^TestConcurrentTokenMutationsNeverSelfDeadlock$'
CGO_ENABLED=1 go test -race -count=1 \
  ./cmd/aurora/cmd/ -run '^TestLotteryResetLifecycleKeepsChainHandleUsable$'
CGO_ENABLED=1 go test -race -count=1 \
  ./internal/infra/backup/ -run '^TestCreateToleratesGeneratedLiveWriterLoad$'
golangci-lint run ./properties/... ./cmd/aurora/cmd/... ./internal/infra/backup/...
rumdl check docs/quality/phase12-properties.md
```

## 8. 变更清单

| 文件                                                 | 类型     | 内容                               |
| ---------------------------------------------------- | -------- | ---------------------------------- |
| `properties/token_self_deadlock_property_test.go`    | 新增测试 | B003 生成式并发属性                |
| `cmd/aurora/cmd/lottery_lifecycle_property_test.go`  | 新增测试 | B048 生成式 CLI 生命周期属性       |
| `internal/infra/backup/live_writer_property_test.go` | 新增测试 | B099 生成式 live-writer 属性       |
| `docs/quality/phase12-properties.md`                 | 新增文档 | 最终映射、三条转换证据、边界与命令 |

未修改生产代码、既有测试与共享映射表；未提交、未推送。
