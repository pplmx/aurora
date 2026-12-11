# 阶段 1：属性测试与轻量不变量探索

**日期：** 2026-12-11  
**基线提交：** `ec75897c`（阶段 0 之后）  
**Bug 映射：** [phase1-bug-map.md](phase1-bug-map.md)  
**风险与回滚：** [risk-register.md](risk-register.md)

## 1. 结论

1. **安全网已建立。** 新增 `properties/` 包，32 个属性测试、默认每个 100 组生成输入，
   覆盖 token 守恒/授权/并发、voting 计票/会话/生命周期、NFT 所有权/审计、账本连续性/
   持久化/损坏检测、VRF、记录 ID、SSRF 策略、oracle 排序、备份往返与篡改检测。
2. **历史 Bug 已逐个归档。** 窗口内 60 条高风险 Bug：16 条有直接属性测试（并保留原
   回归测试），41 条由现有回归测试作为替代安全网（B111 为修复提交自带的直接 CLI
   回归；2026-12-11 复核更正），3 条豁免（原因与补测计划已写明）。映射见
   [phase1-bug-map.md](phase1-bug-map.md)。
3. **反例可复现。** 在修复提交的父版本上，两个新属性测试确实失败（ISS-096 VRF 未绑定
   公钥、ISS-085 NFT 销毁丢失审计）；在当前 HEAD 上全部通过。证据见第 5 节。
4. **不变量候选已成形。** 20 条候选带来源与当前状态（属性覆盖/仅回归/待形式化），
   作为阶段 4 的输入（第 4 节）。
5. **当前 HEAD 未发现新的产品反例。** 这只能说明属性在已生成空间内成立，不等于证明；
   未被属性覆盖的边界在第 6 节列出。

## 2. 方法

- **生成与收缩：** `pgregory.net/rapid v1.3.0`（测试依赖，MIT，无传递依赖，Go ≥1.23）。
  失败时打印可重放的 seed 与生成值，自动收缩到最小反例。
- **真实装配：** 需要存储/事务的属性使用 `container.Open()` 的真实组合根（SQLite、
  TxManager、replay protection、链、事件总线），不是手写 fake；纯领域属性直接调用
  domain 函数。
- **数据集：** 每个属性默认 100 组输入；序列类属性每组 4–24 步；并发属性每组 2–8 个
  worker。整套在当前机器约 10.5s，race 约 95.7s。
- **退出码：** `CGO_ENABLED=0 go test ./properties/ -count=1` 全绿；
  `CGO_ENABLED=1 GOMAXPROCS=4 go test -race -count=1 ./properties/` 全绿。
- **不替代原有测试：** 所有历史回归测试保留；属性测试是新增安全网。

## 3. 属性测试清单（32）

|    # | 测试                                                   | 覆盖的不变量                                                    |
| ---: | ------------------------------------------------------ | --------------------------------------------------------------- |
|    1 | `TestSelectWinnersInvariants`                          | 中奖者数量正确、唯一、属于名单；同一输出可重放                  |
|    2 | `TestSelectWinnersBoundaries`                          | 全选返回原顺序；空名单返回空                                    |
|    3 | `TestVRFProofsRoundTripAndRejectTampering`             | 合法证明通过；换 key/message/篡改字节被拒（ISS-096）            |
|    4 | `TestRecordIDsAreDeterministicAndDerived`              | 记录 ID 是 seed+output 的纯函数、16 位 hex（ISS-018 类）        |
|    5 | `TestLotteryRecordJSONRoundTrip`                       | 导出/导入字段不变                                               |
|    6 | `TestParticipantAndWinnerValidationBoundaries`         | 名单/重名/非法字符/中奖数边界                                   |
|    7 | `TestTokenOperationsPreserveSupplyAndBalances`         | 供应量 = Σ 余额；成功操作精确更新；失败操作零副作用             |
|    8 | `TestTokenAllowanceAdjustmentsSaturate`                | 授权增减饱和到 [0, MaxInt64]，拒绝不改值（ISS-022 类）          |
|    9 | `TestTokenCreateIsWriteOnce`                           | 同 symbol 第二次 create 被拒，不覆盖 owner/balance（ISS-067）   |
|   10 | `TestTokenTextAndAmountBounds`                         | token 名称/符号/decimals/金额边界                               |
|   11 | `TestConcurrentSpendsCannotOverdraw`                   | 并发扣款不超支、不丢信用（TOCTOU）                              |
|   12 | `TestConcurrentTokenCreatesHaveOneWinner`              | 并发同 symbol create 恰好一个成功                               |
|   13 | `TestVotingTallyMatchesAcceptedBallots`                | 每会话/候选人 tally = 被接受的选票；会话隔离                    |
|   14 | `TestVotingRejectsForgedBallots`                       | 公开 key 不能伪造选票；拒绝不入账/不上链                        |
|   15 | `TestVotingLifecycleGate`                              | 仅 active 且在窗口内接受选票                                    |
|   16 | `TestSessionCreationValidation`                        | 重复候选人/悬空引用/倒置窗口被拒且不落库（ISS-114）             |
|   17 | `TestVotingDuplicateBallotIsRejected`                  | 同一 voter/session 第二次投票被拒、tally 仍为 1                 |
|   18 | `TestConcurrentDuplicateBallotsHaveOneWinner`          | 并发重复选票恰好一个成功、上链一块                              |
|   19 | `TestCommittedBallotIsWriteOnce`                       | 已提交选票不可重写（审计不可变）                                |
|   20 | `TestVotingTextBoundsMatchTheDocumentedRule`           | voting 自由文本长度边界（ISS-267）                              |
|   21 | `TestNFTOwnershipAndHistoryInvariants`                 | 单一 owner；拒绝零副作用；burn 保留审计（ISS-085）              |
|   22 | `TestConcurrentNFTTransfersHaveOneWinner`              | 并发转移恰好一个赢家、一条审计                                  |
|   23 | `TestBlockchainAppendSequencesAreContiguousAndDurable` | 高度连续、链接正确、PoW 达标、重载一致                          |
|   24 | `TestBlockchainConcurrentAppendsKeepEveryBlock`        | 并发追加高度不重、不丢、链可验证                                |
|   25 | `TestBlockchainRejectsTamperedLedger`                  | 篡改行导致重载拒绝                                              |
|   26 | `TestNonceClaimsAreUniqueAndMonotonic`                 | 并发 nonce 唯一、连续、按身份隔离（ISS-075）                    |
|   27 | `TestAmountComparisonIsATotalOrder`                    | 任意 Amount（含 nil/零值）比较不 panic、反对称、传递（ISS-020） |
|   28 | `TestBlockedIPCoversPrivateAndTranslationRanges`       | 私网/保留/NAT64/6to4/组播地址全部阻断，公网不误伤               |
|   29 | `TestIsBlockedIPRejectsUnparseableInput`               | 解析失败 fail closed                                            |
|   30 | `TestOracleReadingsKeepNewestFirstOrder`               | latest/历史按时间倒序，同秒按插入顺序                           |
|   31 | `TestBackupRestoreRoundTrip`                           | 备份→校验→恢复后记录与身份一致                                  |
|   32 | `TestBackupRejectsTamperedSnapshot`                    | 篡改备份字节后校验失败（ISS-091）                               |

## 4. 不变量候选（阶段 4 输入）

状态含义：**属性** = 当前属性测试覆盖；**回归** = 只有历史/回归测试；**候选** = 尚待
形式化建模。

|    # | 不变量                                              | 来源                                          | 当前状态                       |
| ---: | --------------------------------------------------- | --------------------------------------------- | ------------------------------ |
|   I1 | `total_supply = Σ balances`（烧毁同时减供应量）     | `token/service_{mint,burn}.go`                | 属性                           |
|   I2 | 任何账户余额 ≥ 0                                    | `sqlite/token_balances.go` 条件 UPDATE        | 属性（并发）                   |
|   I3 | `0 ≤ allowance ≤ MaxInt64`，减少饱和到 0            | `sqlite/token_approvals.go`                   | 属性                           |
|   I4 | token id（symbol）唯一且 create 一次性              | `token/service_queries.go`                    | 属性（并发）                   |
|   I5 | nonce 每 `(token, owner)` 严格递增且并发唯一        | `infra/events/replay.go`                      | 属性                           |
|   I6 | 每个 NFT 至多一个 owner；转移/销毁是原子的          | `nft/service.go`、`TryTransferOwnership`      | 属性（并发）                   |
|   I7 | burn 删除资产但保留全部操作审计                     | `nft.go` 无级联外键                           | 属性 + 旧版本反例              |
|   I8 | 每 `(session, voter)` 至多一张有效选票              | `session_vote_claims` 主键                    | 属性（并发）                   |
|   I9 | 每 `(session, candidate)` tally = 被接受选票数      | `votingapp/results.go`、`CountVotesBySession` | 属性                           |
|  I10 | 只有 active 且在窗口内的会话接受选票                | `voting.Session.CanAcceptVotes`               | 属性                           |
|  I11 | 选票只计入自己的会话，不跨会话泄漏                  | `CastVote` + claims                           | 属性                           |
|  I12 | 链高度 0..n 连续、`PrevHash` 链接、hash 满足难度    | `blockchain/block.go`、`proof.go`             | 属性                           |
|  I13 | 已提交块可重载且与内存一致                          | `blockchain/load.go`                          | 属性                           |
|  I14 | 持久化行被篡改时拒绝加载                            | `bindChainToDB`/`VerifyIntegrity`             | 属性                           |
|  I15 | latest = 最大 timestamp；同秒取最早插入             | `oracle.go` SQL + rowid                       | 属性                           |
|  I16 | 备份恢复内容 = 校验通过的字节；篡改被拒             | `infra/backup`                                | 属性                           |
|  I17 | 私网/保留/翻译地址在保存、重定向、拨号时都被拒      | `netguard` + fetcher                          | 属性（地址类）+ 回归（URL 类） |
|  I18 | 审计事件当且仅当事务提交后发布（无幻影事件）        | `token/service_*.go`                          | 回归；候选形式化               |
|  I19 | 记录 ID = f(seed, output)，verify 重算而非信任 JSON | `lottery/entity.go`、`lotteryapp`             | 属性                           |
|  I20 | VRF 证明绑定 (pk, message, output)；换任一者失败    | `lottery/vrf.go`                              | 属性 + 旧版本反例              |

**阶段 6/7 后的状态（追加，不改变阶段 1 时点结论）：** I3（额度）与 I14（篡改检测）
已由 `Allowance.tla` / `Integrity.tla` 模型证明；I18（审计 outbox）由 `Outbox.tla`
证明无幻影/无重复/已捕获不丢与条件 liveness，并暴露提交后崩溃窗口（R15）；
I21–I23（搜索与 LIKE 等价、FTS 索引一致性、迁移/自举 schema 等价）是阶段 6 新识别
的不变量。完整 I1–I23 状态见 [phase7-iteration.md](phase7-iteration.md) 第 6 节。

## 5. 反例复现记录

两次复现都在 `git worktree` 中完成，未触碰主工作区；修复提交的父版本缺乏新测试，
因此把属性断言写成最小测试放进去运行。

### 5.1 ISS-096：旧 VRF 验证忽略公钥

```bash
git worktree add /tmp/aurora-old-vrf 357ce0ef^
# 在 worktree 中写 TestOldVRFRejectsWrongKey：用 sk 生成 proof，用另一把 pk2 验证
CGO_ENABLED=0 go test ./internal/domain/lottery -run TestOldVRFRejectsWrongKey -count=1
# --- FAIL: TestOldVRFRejectsWrongKey
#     old_vrf_property_test.go:23: pre-fix verifier accepted a proof under a key it was not made with
```

结论：新属性 `TestVRFProofsRoundTripAndRejectTampering` 中的“换公钥必须失败”具有
判别力；修复后同断言通过。

### 5.2 ISS-085：旧 NFT 销毁级联删除审计

```bash
git worktree add /tmp/aurora-old-nft 12249f68^
# 在 worktree 中写 TestOldBurnKeepsAuditTrail（fake 链 + 真实 SQLite repo）
CGO_ENABLED=1 go test ./internal/infra/sqlite -run TestOldBurnKeepsAuditTrail -count=1
# --- FAIL: TestOldBurnKeepsAuditTrail
#     old_burn_property_test.go:43: pre-fix cascade deleted the burn audit trail
```

结论：新属性 `TestNFTOwnershipAndHistoryInvariants` 的“burn 后审计仍存在”具有判别力；
修复后通过。旧版本使用 `mattn/go-sqlite3`，需 `CGO_ENABLED=1`。

### 5.3 当前 HEAD

- 属性套件：32/32 通过（默认 100 组/测试）；后续迭代追加至 35，三处豁免已补回归（见 phase5-iteration.md）。
- 全量 `go test ./...`：通过（含新增 `properties/`）。
- race：`properties/` 通过（95.7s）。
- 未发现新的产品反例；开发过程中修正的是测试生成器/断言自身的 4 个错误，不计入产品
  反例。

## 6. 未覆盖与限制

- **属性不是证明。** rapid 只探索生成器覆盖的空间；默认 100 组/测试不构成穷举。
  阶段 4 对 I1/I5/I8/I12 等核心不变量做形式化建模。
- **多进程/进程生命周期**（B008/B010/B048）：属性测试是单进程；依赖现有
  `multiprocess_test.go` 与真实二进制测试。
- **故障注入**（B001/B003/B063/B099）：事件发布失败、SQLITE_BUSY、备份并发写等
  需要可控故障点；现有回归测试覆盖，阶段 3/4 补。
- **API 状态码/桌面 UI**：属表示层契约，由 handler/桌面测试覆盖，不在此包重复。
- **性能路径**：本阶段不优化；属性测试作为阶段 3 的正确性门禁。

## 7. 门禁 1 验收

| 验收项                              | 证据                                                             | 结论 |
| ----------------------------------- | ---------------------------------------------------------------- | ---- |
| 高风险历史 Bug 有属性测试或合理豁免 | 60/60 已映射：16 属性、40 替代回归、3 豁免、1 间接（见 bug-map） | 通过 |
| 不变量候选有明确来源                | 20 条，逐条给代码位置与状态（第 4 节）                           | 通过 |
| 反例已复现                          | ISS-096、ISS-085 在父版本上失败，当前版本通过（第 5 节）         | 通过 |
| 安全网本身可运行                    | 属性套件 32 测试全绿；race 全绿；全量测试通过                    | 通过 |
| 未删除/弱化测试                     | 既有测试全部保留；只新增 `properties/` 与一个测试依赖            | 通过 |

**门禁 1 判定：通过。** 允许进入阶段 2（极简重构）。阶段 2 的每一步删除/合并都必须
先跑 `go test ./properties/`，再跑全量测试与关键路径基准。
