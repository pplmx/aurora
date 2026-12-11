# 阶段 10：把最后一批「替代回归」Bug 属性化

**日期：** 2026-12-11  
**基线提交：** `de2b3e3f`（任务开始时；本轮只在工作区新增测试与本文档，未提交）  
**输入：** [phase1-bug-map.md](phase1-bug-map.md) 中仍标为「替代回归」的 16 条、
[phase9-properties.md](phase9-properties.md) §6 的未覆盖清单  
**范围：** 仅新增测试文件和本文档；未改生产代码、未改既有测试、未改共享映射
（`phase1-bug-map.md`、`final-report.md`、`risk-register.md` 由 lead 维护）、
未触碰 `internal/app/lotteryapp/`、`internal/infra/sqlite/lottery.go`、`bench/`、
`formal/`、`justfile`。

## 1. 结论

1. **新增 9 条历史 Bug 的 rapid 属性测试**：B004、B036、B046、B050、B052、
   B056、B064、B097、B100，分布在 7 个包、9 个新测试文件、12 个属性测试，
   每个属性默认 100 组生成输入。目标是 8 条，实际完成 9 条。
2. 本轮把「多进程/连接池时序」「装配布尔值」「HTTP 状态码映射」三类里**有真实
   生成输入空间**的条目真正属性化：并发事务组合、日志权限的既有 mode、调度器
   数据源/区间/读数、投票事务内的故障点、append 依赖状态、账本损坏行、校验后
   的字节替换、备份/恢复的失败点、恢复副本的既有 mode。没有把 sentinel →
   状态码的映射表改写成「生成器遍历同一张表」。
3. **每个属性都做了修复前反证**：在 `/tmp` 用 `git archive HEAD` 建干净检出，
   只复制 9 个新测试文件，先确认未打补丁时 12/12 通过；再对每条 Bug 在独立副本
   里只改回对应旧行为，10 个模拟（覆盖 12 个属性）全部按预期失败。证据见第 4 节，完整输出在
   `/tmp/phase10-prefix-evidence.txt`（本地证据，不入库）。
4. 阶段 10 结束后映射口径：60 条高风险 Bug 中 **属性测试 50 条**
   （阶段 9 的 41 + 本轮 9）、**替代回归 7 条**、**豁免 3 条**。实际数字由 lead
   更新到 [phase1-bug-map.md](phase1-bug-map.md)；本文只提供逐条证据。
5. 没有删除、跳过或弱化任何既有回归测试；被转换条目的原回归测试全部保留。

## 2. 方法与边界

- **生成器：** `pgregory.net/rapid v1.3.0`，每个属性默认 100 组输入；失败时打印
  seed、完整生成值和复现命令。
- **贴近真实路径：**
    - B004 使用真实 `NewTokenRepository`（真实 `_txlock=immediate` +
      `_busy_timeout` DSN）、真实 `TxManager` 和真实并发 goroutine；
    - B036 直接调用生产 `logger.Init()`，对生成出来的已存在目录/文件 mode 断言
      修复结果；
    - B046 使用真实 `Runtime.Start`（生产装配）、真实 `sqlite.OracleRepository`
      与真实 `blockchain.Chain`；
    - B050 使用真实 `CastVoteUseCase`、真实 SQLite 事务和真实
      `blockchain.WithBlockTransaction`，只在事务内的 `SaveVote` /
      `IncrementCandidateVoteCount` 注入故障；
    - B052 直接调用生产 `ledger.AppendWithRecord` /
      `AppendRecordWithHeight`，生成依赖状态而非枚举固定组合；
    - B056 使用真实 `NewWithDB` / `loadBlocksFromDB` / `AddBlock` 与真实损坏行；
    - B064、B097、B100 使用真实 `BackupService`、真实 `VACUUM INTO`、
      临时文件 + rename、`Verify`/`Restore` 与真实文件权限。
- **只新增文件：** 未修改任何既有测试或生产代码。任务开始时工作区里已存在其他
  任务未跟踪的 `formal/tla/Backup.*` 与 `states/`，本轮未触碰。
- **生成空间不是证明：** 每个属性 100 组输入覆盖的是明确列出的输入类别，不是
  穷尽；失败时 rapid 会收缩到最小反例。

## 3. 新增 Bug → 属性测试映射

| Bug  | 缺陷摘要                                   | 属性测试（文件:测试名）                                                                                                                                                 | 生成输入                                                                                                                                                                                | 断言的不变量                                                                                                                                                                                                                                                       |
| ---- | ------------------------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| B004 | 并发转账在 SQLite 上直接报 SQLITE_BUSY     | `internal/infra/sqlite/token_tx_concurrency_property_test.go:TestConcurrentTokenTransfersNeverSurfaceSQLiteBusy`                                                        | 并发 worker 数 2–16；每个 worker 的转账额 1–5；owner 余额 = 转账总和 + 0–1,000,000 的随机结余；随机 token ID                                                                            | 每个 read-then-write 事务都提交，没有任何错误（尤其没有 `SQLITE_BUSY`/`database is locked`）；最终 owner 余额精确等于结余、recipient 余额精确等于生成金额之和。金额各不相同，参数错位也会被余额断言抓住。                                                          |
| B036 | CLI/API 日志权限过宽，可能泄露密钥         | `internal/logger/permissions_repair_property_unix_test.go:TestInitTightensGeneratedPreExistingLogPermissions`                                                           | 已存在日志目录 mode ∈ {0700,0711,0750,0755,0770,0775,0777}；已存在日志文件 mode ∈ {0600,0640,0644,0660,0664,0666} 或文件不存在；随机是否已有文件                                        | `Init()` 后日志目录权限恒为 0700、日志文件恒为 0600；针对每种「旧版本留下的宽松 mode」都必须修复。只修一个特定 legacy mode 的实现会失败。                                                                                                                          |
| B046 | oracle scheduler 抓取的数据未上链记录      | `internal/app/oracleapp/scheduler_chain_property_test.go:TestSchedulerFetchRecordsEveryObservationOnChain`                                                              | 数据源 1–4 个；每源随机 interval 1–3600 秒、随机 ID/读数；`Runtime.Start` 的真实调度器初始 pass                                                                                         | 每个成功抓取的源恰好产生 1 条 `oracle_data` 且 `block_height > 0`；链上条目数等于源数；每个块 JSON 的 `block_height` 等于该块实际高度，且 `source_id`/`value` 与持久化行一致。nil chain（修复前）会在第一条断言失败。                                              |
| B050 | 链上审计块非事务，半写留下残块             | `internal/app/votingapp/castvote_atomicity_property_test.go:TestCastVoteKeepsLedgerAndBallotAtomicOnGeneratedFailures`                                                  | 候选人数 1–3、被选候选、投票会话窗口、候选人/会话名；失败点 ∈ {无, SaveVote, IncrementCandidateVoteCount}；真实 Ed25519 密钥                                                            | 注入失败时：报错、没有持久化/内存审计块、没有 votes/claims/vote_sessions 行、候选 tally 为 0、voter 标记为 0。成功时：恰好 1 个持久化块、块高度同时写进 ballot 行与响应、所选候选 tally 为 1、payload 精确包含 voter/candidate/session。                           |
| B052 | append 依赖缺失时未 fail closed            | `internal/ledger/append_property_test.go:TestLedgerAppendFailsClosedOnGeneratedDependencyState`；`…:TestLedgerHeightAppendFailsClosedOnGeneratedDependencyState`        | 链能力 ∈ {nil, plain BlockWriter, transactional BlockWriter, height-stamped RecordWriter}；txManager 存在/缺失/失败；callback 存在/缺失；append/writer 成功或失败；随机 payload 与高度  | 缺任一依赖时在触碰链/事务管理器之前报错，且零副作用；append/writer/事务失败不运行业务 callback；成功时 callback 收到链分配的高度，返回值/转发 payload 精确一致；transactional 分支不额外开事务。                                                                   |
| B056 | 运行期账本损坏未 fail closed               | `internal/infra/blockchain/corruption_property_test.go:TestReloadRejectsGeneratedLedgerCorruption`；`…:TestAppendRejectsGeneratedRuntimeLedgerCorruption`               | 记录数 1–4；损坏种类 ∈ {data, hash, nonce 不可扫描, previous_hash, 删除行}；随机目标高度（删除行要求至少 2 条记录、且不删最后一条）；运行期损坏为 seam hash / 不可扫描 peer / 外链 peer | 启动重载：任何生成损坏都必须返回 `ErrLedgerCorruption` 且不返回链；运行期 append：在 seam 处检测到损坏时返回 `ErrLedgerCorruption`、不增加内存块、最后已知良好链仍通过 `VerifyIntegrity` 且 payload 不变。                                                         |
| B064 | 恢复未绑定已校验字节，校验后可被替换       | `internal/infra/backup/restore_bytes_binding_property_test.go:TestRestoreBindsStagedCopyToVerifiedBytes`                                                                | 库数 1–3；是否在 Verify 与 copy 之间篡改；被篡改库；篡改方式 ∈ {替换成另一个合法 SQLite 库, 追加随机字节, 截断 1–16 字节}                                                               | 篡改后 `prepareRestore` 必须以「checksum mismatch after verification」失败，且 live 库内容不变、无 `.tmp` 残留；未篡改时每个 staging 文件的实际内容 hash 精确等于 Verify 观察到的 checksum。                                                                       |
| B097 | 备份元数据非原子写，restore 目标非原子替换 | `internal/infra/backup/create_atomicity_property_test.go:TestCreateKeepsThePreviousVerifiedSetOnGeneratedFailure`；`…:TestRestorePreparationFailureLeavesLiveSetIntact` | 库数 1–3；第二次 Create 的失败点 ∈ {第 k 个 snapshot promotion, metadata 短写, 无失败}；恢复准备的失败库索引；真实已有备份代与新 live 内容                                              | 失败：旧线上备份集的 DB 字节与 `metadata.json` 逐字节不变、旧集仍可通过 `Verify`、live 源库不被修改、无 `.tmp`/rollback 残留；无失败：新集可 Verify 且 metadata 记录的每库 hash 等于实际字节。恢复准备阶段失败：live 库内容不变、无替换 `.tmp`、archive 不被修改。 |
| B100 | 恢复的数据库副本权限过宽                   | `internal/infra/backup/restore_permissions_property_unix_test.go:TestRestoreKeepsGeneratedDatabaseCopiesPrivate`                                                        | 库数 1–2；live 库既有 mode ∈ {0600,0640,0644,0660,0664,0666}；archive 库既有 mode ∈ {0600,0640,0644,0664,0666}；是否存在 legacy staging 目录及其 mode ∈ {0711,0750,0755,0775,0777}      | 恢复后 live 副本与 pre_restore 副本恒为 0600、pre_restore 目录恒为 0700、pre_restore `metadata.json` 为 0600；archive 库的既有 mode 不被恢复过程改写；恢复内容精确为 archive 代。Unix-only（`//go:build !windows`）。                                              |

合计：**9 个 bug ID / 12 个属性测试 / 9 个新文件**。

## 4. 判别力证据：修复前反证

### 4.1 方法

```bash
rm -rf /tmp/aurora-phase10-prefix && mkdir -p /tmp/aurora-phase10-prefix
cd /workspace/aurora
git archive HEAD | tar -x -C /tmp/aurora-phase10-prefix
# 只把本轮 9 个新测试文件复制进干净检出
cd /tmp/aurora-phase10-prefix
GOFLAGS=-buildvcs=false CGO_ENABLED=0 go test -count=1 \
  -run 'TestLedgerAppendFailsClosedOnGeneratedDependencyState|…' \
  ./internal/ledger/ ./internal/infra/blockchain/ ./internal/app/votingapp/ \
  ./internal/infra/sqlite/ ./internal/logger/ ./internal/app/oracleapp/ \
  ./internal/infra/backup/
```

结果：7 个包全部 `ok`，12 个属性各 `[rapid] OK, passed 100 tests`。随后每个模拟
在独立的 `cp -a` 副本上进行（只改回对应旧行为），生产工作区从未被修改。

### 4.2 模拟结果

| Bug  | 模拟的修复前行为                                                                                                         | 观察到的失败（退出码 1）                                                                                                                                                                                         |
| ---- | ------------------------------------------------------------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| B004 | `writeDSNQuery` 去掉 `_txlock=immediate` 与 `_busy_timeout=5000`，只留 `_foreign_keys=ON`                                | `concurrent transfer failed with workers=2 amounts=[2 1]: try subtract balance: database is locked (5) (SQLITE_BUSY)`                                                                                            |
| B036 | `ensurePrivateLogDir` 不再 chmod 已有目录；`openPrivateLogFile` 不再 chmod 已有文件                                      | `log dir mode after Init = 711, want 700; pre-existing dir mode was 711`                                                                                                                                         |
| B046 | `Runtime.Start` 删除 `fetch.SetChain(r.chain)`                                                                           | `scheduler row for source source-0-a has block_height=0; scheduler observations must be recorded on-chain`                                                                                                       |
| B050 | `withVoteBlock` 跳过 `BlockTransactionWriter` 分支，改为先 `AddBlock` 再开业务事务                                       | `save_vote failure left 1 persisted block(s) and 2 in-memory block(s); the audit block must roll back with the ballot`                                                                                           |
| B052 | `validateAppendDependencies` 不再检查 txManager/callback                                                                 | `a missing dependency reached the chain (plain=1 tx=0); it must fail closed before appending`                                                                                                                    |
| B056 | 启动：`bindChainToDB` 在重载后不再调用 `VerifyIntegrity`；运行期：`syncBeforeAppend` 忽略同步错误（旧 best-effort 回退） | `data corruption at height 1 of a 1-record ledger reloaded without error; corruption must fail closed`、`seam_hash corruption after loading 1 records still accepted an append at height 2; it must fail closed` |
| B064 | `prepareRestore` 在 metadata 有 checksum 时也接受 copy（恢复修复前的无比较行为）                                         | `replace tampering of "alpha" after verification was staged without error; the restore copy must be bound to the verified bytes`                                                                                 |
| B097 | Create 直接写 live `metadata.json` 且不执行 late-failure rollback；Restore 先 `O_TRUNC`+`io.Copy` 写 live 再失败         | `previous generation no longer verifies after a metadata failure: invalid metadata: unexpected end of JSON input`；`alpha after a failed restore = "archive-0" (present true), want current-0`                   |
| B100 | copy 创建 0644，`restrictBackupFile`/`restrictBackupDir` 变 no-op，pre_restore 快照保留宽松 mode                         | `.../backup.pre_restore/alpha.db mode = 644, want 600`                                                                                                                                                           |

完整输出保存在 `/tmp/phase10-prefix-evidence.txt`。结论：10 个模拟（覆盖 12 个属性）全部按预期失败，
同一批测试在当前 `HEAD` 上全部通过，具备区分修复前后的能力。

## 5. 验证命令与结果

### 5.1 格式与静态检查

```bash
cd /workspace/aurora
gofmt -l -s <9 个新测试文件>      # 无输出
goimports -l <9 个新测试文件>     # 无输出
CGO_ENABLED=0 go vet ./...        # 退出码 0
golangci-lint run ./internal/ledger/ ./internal/infra/blockchain/ \
  ./internal/app/votingapp/ ./internal/infra/sqlite/ ./internal/logger/ \
  ./internal/app/oracleapp/ ./internal/infra/backup/
# 结果：见 5.5
```

### 5.2 触及包

```bash
CGO_ENABLED=0 go test -count=1 \
  ./internal/ledger/ ./internal/infra/blockchain/ ./internal/app/votingapp/ \
  ./internal/infra/sqlite/ ./internal/logger/ ./internal/app/oracleapp/ \
  ./internal/infra/backup/ -run '<12 个属性测试名的 OR，见 §8>'
# 结果：7 个包全部 ok（12 个属性各 100 组输入；包内既有测试在全量 5.3 中运行）
```

### 5.3 根模块全量

```bash
CGO_ENABLED=0 go test -p 8 ./... -count=1
# 结果：全部包 ok（含 internal/repocheck、cmd/aurora/cmd、properties）
```

### 5.4 定向 race

```bash
CGO_ENABLED=1 go test -race -p 1 -count=1 \
  ./internal/ledger/ ./internal/infra/blockchain/ ./internal/app/votingapp/ \
  ./internal/infra/sqlite/ ./internal/logger/ ./internal/app/oracleapp/ \
  ./internal/infra/backup/ -run '<12 个属性测试名的 OR，见 §8>'
# 结果：见 5.5
```

### 5.5 实际结果

| 检查                           | 命令/范围                                   | 结果                                                                                                                                                           |
| ------------------------------ | ------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `gofmt -l -s` + `goimports -l` | 9 个新测试文件                              | 无输出                                                                                                                                                         |
| `go vet`                       | `CGO_ENABLED=0 go vet ./...`                | 退出码 0                                                                                                                                                       |
| 触及包测试                     | 7 个包，12 个新属性                         | 全部 `ok`（ledger 0.014s、blockchain 1.167s、votingapp 3.359s、sqlite 8.247s、logger 0.130s、oracleapp 1.426s、backup 4.818s）                                 |
| 全量测试                       | `CGO_ENABLED=0 go test -p 8 ./... -count=1` | 全部 `ok`（backup 14.493s、sqlite 15.315s、properties 15.130s）                                                                                                |
| 多种子重复                     | 12 个新属性 `-count=3`                      | 全部 `ok`（ledger 0.017s、blockchain 3.400s、votingapp 9.263s、sqlite 29.156s、logger 0.350s、oracleapp 4.125s、backup 13.650s），未出现依赖单次幸运输入的情况 |
| 定向 race                      | 12 个新属性，`-race`（cgo）                 | 全部 `ok`（ledger 1.056s、blockchain 3.584s、votingapp 14.773s、sqlite 29.936s、logger 1.123s、oracleapp 6.893s、backup 22.159s），无 data race                |
| `golangci-lint`                | 7 个触及包                                  | 0 issues                                                                                                                                                       |
| `rumdl check`                  | `docs/quality/phase10-properties.md`        | Success: No issues found                                                                                                                                       |

## 6. 仍为「替代回归」的 7 条与原因

阶段 1 映射表中仍标为「替代回归」的条目现在只剩 7 条。它们没有被本轮属性化的
共同原因是：缺陷信号属于**多进程时序**、**单一装配布尔值**或**sentinel → HTTP
状态码映射**；生成输入不改变判断，强行属性化只会得到低价值或不可靠的测试。
其中 B016/B021/B023 正是任务里明确禁止的「只遍历状态码映射表」形态。

| 分组            | 条目             | 仍为回归的原因                                                                                                                                                                                                                                                                                                 |
| --------------- | ---------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 多进程时序      | B008             | 「两个进程各自预留区块高度，追加不得覆盖已提交块」需要真实第二个进程和真实的 SQLite 文件锁竞争；单进程属性无法重建。已有 `internal/infra/blockchain/multiprocess_test.go:TestChain_SecondProcessAppend_NoSilentReplace` 覆盖。                                                                                 |
| HTTP 状态码映射 | B016、B021、B023 | 三条都是单一 sentinel（`ErrTokenDecimalsInvalid` / 供应量溢出 / 余额饱和）→ 4xx 或错误码的映射，输入金额一旦变成错误对象，分类器只剩查表；生成器只能重复既有 `TestClassifyError_*` 表。任务明确要求不要写这种属性。已有 `internal/api/handler/helpers_test.go` 与 `infra/sqlite/token_repo_test.go` 逐条锁定。 |
| 装配/接线断言   | B030、B111       | 分别是「API server 是否读取 AURORA_API_KEY 并订阅审计」「CLI 是否接审计 handler」的布尔装配事实；生成输入不改变判断。已有 `internal/api/token_audit_test.go:TestTokenAudit_TransferAppearsInHistoryOverHTTP`、`config/config_test.go` 与 `cmd/aurora/cmd/token_test.go:TestTokenHistory_HappyPath` 覆盖。      |
| 序列化调用顺序  | B067             | 「链上审计块在验证前序列化导致 verified 恒为 false」是 lottery use case 内一次固定的调用顺序，生成记录内容不改变顺序；且该生产文件不在本轮写范围。已有 `internal/app/lotteryapp/usecase_test.go:TestCreateLotteryUseCase_Execute` 覆盖。                                                                       |

B003、B048、B099 在阶段 1 即为「豁免（已补测）」，不在本轮范围。B073/B077 已在
阶段 8 复核为属性测试。

## 7. 残余风险

- **生成空间不是证明。** 每个属性默认 100 组输入；rapid 只保证在给定生成器上
  探索过，不能覆盖全部输入。B004 的并发规模、B050 的故障点、B056 的损坏种类、
  B097 的失败位置都是有限枚举加随机化，不代表穷尽。
- **B004 是单进程、单连接池。** 它验证真实 SQLite 文件锁下的并发提交与
  `SQLITE_BUSY` 语义，不验证双进程场景；双进程由 B008 的回归测试覆盖。
- **B046 只验证调度器初始 pass 的上链语义。** 轮询同步通过 `Runtime.Stats()`
  计数，不重新测试 interval/backoff 的计时逻辑；后者由 `scheduler_test.go` 覆盖。
- **B050 的故障注入在仓储方法边界。** 它证明事务内的任一步失败会回滚审计块、
  ballot 与 tally，不注入 SQLite 驱动级 I/O 错误；SQLite 事务本身的原子性由
  既有 sqlite 测试覆盖。
- **B056 的运行期属性只覆盖 append 同步窗口能观察到的损坏**（seam 行或 peer
  行）；更早历史行的损坏要到下一次启动重载才会被发现，启动重载属性覆盖该面。
- **B064 直接按 `verifiedArchiveMetadata → planRestore → prepareRestore` 的
  生产步骤调用**，在 verify 与 copy 之间插入篡改；完整 `Restore` 还会重新
  Verify，端到端路径由既有 `TestRestore_RefusesArchiveSwappedAfterVerification`
  覆盖，本属性补的是 copy 绑定这一层。
- **B097 的 metadata 失败注入是「先写入截断字节再返回错误」**，模拟短写；
  进程崩溃/断电窗口由既有 staged durability 测试与 `recoverInterruptedCreate`
  的回归覆盖。
- **B100 只针对 Unix mode bits**（`//go:build !windows`）；Windows ACL 不在
  本属性的判定范围。
- **B036 不改变进程 umask**（`syscall.Umask` 是进程级全局状态，会干扰并行测试）；
  属性通过显式 chmod 后的既有 mode 验证修复路径，新建目录的 mode 由 `MkdirAll
  (0700)` + chmod 覆盖。

## 8. 复现命令

```bash
cd /workspace/aurora

# 12 个新属性（每个 100 组输入）
CGO_ENABLED=0 go test -count=1 \
  ./internal/ledger/ ./internal/infra/blockchain/ ./internal/app/votingapp/ \
  ./internal/infra/sqlite/ ./internal/logger/ ./internal/app/oracleapp/ \
  ./internal/infra/backup/ \
  -run 'TestLedgerAppendFailsClosedOnGeneratedDependencyState|TestLedgerHeightAppendFailsClosedOnGeneratedDependencyState|TestReloadRejectsGeneratedLedgerCorruption|TestAppendRejectsGeneratedRuntimeLedgerCorruption|TestCastVoteKeepsLedgerAndBallotAtomicOnGeneratedFailures|TestConcurrentTokenTransfersNeverSurfaceSQLiteBusy|TestInitTightensGeneratedPreExistingLogPermissions|TestSchedulerFetchRecordsEveryObservationOnChain|TestCreateKeepsThePreviousVerifiedSetOnGeneratedFailure|TestRestorePreparationFailureLeavesLiveSetIntact|TestRestoreBindsStagedCopyToVerifiedBytes|TestRestoreKeepsGeneratedDatabaseCopiesPrivate'

# 单个属性重放 rapid 最小反例
CGO_ENABLED=0 go test -count=1 -run '^TestConcurrentTokenTransfersNeverSurfaceSQLiteBusy$' \
  ./internal/infra/sqlite/ -rapid.seed=<seed>

# 门槛
CGO_ENABLED=0 go test -p 8 ./... -count=1
CGO_ENABLED=1 go test -race -p 1 -count=1 \
  ./internal/ledger/ ./internal/infra/blockchain/ ./internal/app/votingapp/ \
  ./internal/infra/sqlite/ ./internal/logger/ ./internal/app/oracleapp/ \
  ./internal/infra/backup/
golangci-lint run ./internal/ledger/ ./internal/infra/blockchain/ \
  ./internal/app/votingapp/ ./internal/infra/sqlite/ ./internal/logger/ \
  ./internal/app/oracleapp/ ./internal/infra/backup/
rumdl check docs/quality/phase10-properties.md
```
