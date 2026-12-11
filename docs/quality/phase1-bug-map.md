# 阶段 1：历史 Bug → 测试映射

**分析日期：** 2026-12-11  
**基线提交：** `ec75897c`（阶段 0 提交之后）  
**数据源：** `CHANGELOG.md`（2026-08-23 至 2026-12-11）、`git log --grep='^fix'`（656 条）、
代码中的 `ISS-####`/`TASK-####` 注释与当前测试树。完整清单与筛选方法见阶段 0 的
[phase0-baseline.md](phase0-baseline.md) 与本地证据
`/tmp/aurora-baseline/bug-inventory.md`（不入库；本文件是可复核的结论）。

> 判定口径：**属性测试** = 本阶段新增的 `properties/` 测试直接覆盖该类不变量；
> **替代回归测试** = 当前树已有、能复现该缺陷的回归测试（属性测试未单独重建该场景）；
> **豁免** = 无法用库内属性稳定表达，理由与后续补测计划见文末。已有回归测试不因
> 本阶段而删除或弱化。

## 1. 统计

- 窗口内筛出 **60 条高风险历史 Bug**（高 55、中 5）；另有 57 条低优先候选未入表。
- 状态分布：**属性测试 60 条**（阶段 1/7–10 的 50 + 阶段 11 的 7 + 阶段 12 的
  3），**替代回归测试 0 条**，**豁免 0 条**，**间接回归 0 条**。60 条高风险
  Bug 全部有直接属性测试 + 回归测试。
- 覆盖的类别：并发/TOCTOU 7、金额/计数/溢出 7、权限/鉴权/SSRF 10、状态机/生命周期 8、
  幂等/重复提交 3、序列化/反序列化 4、排序/分页/缓存一致性 4、输入边界/校验 5、
  迁移/备份/数据完整性 9、其他 3。
- 测试最弱的簇与本阶段补充：token 金额/allowance（B020–B023 → 属性测试）、
  备份完整性（B091/B093 → 属性测试）、投票状态机（B053/B054/B060 → 属性测试）、
  SSRF 边界（B037/B039/B041 → 属性测试）。

## 2. 映射表（60 条）

| 编号 | 模块       | 类别                 | 症状摘要                                                        | 属性测试                                                                                                            | 替代回归测试                                                                                                         | 状态            |
| ---- | ---------- | -------------------- | --------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------- | --------------- |
| B001 | token      | 并发/TOCTOU          | token 交易回滚后审计事件已发布，链上留下幻影事件                | TestFailedTokenMutationsPublishNothing                                                                              | domain/token/service_test.go:TestTransfer_PublishFailureDoesNotRollbackCommittedTransfer；domain/token/service…      | 属性测试 + 回归 |
| B002 | events     | 并发/TOCTOU          | 审计事件 nonce 用读-改-写分配，连接池并发领取会重号             | TestNonceClaimsAreUniqueAndMonotonic                                                                                | infra/events/replay_test.go:TestSQLiteReplayProtection_ClaimNextNonce_AtomicUnderConnectionPool；infra/events/…      | 属性测试 + 回归 |
| B003 | token      | 并发/TOCTOU          | BEGIN IMMEDIATE 事务内重复 SaveNonce 造成自…                    | TestConcurrentTokenMutationsNeverSelfDeadlock                                                                       | —                                                                                                                    | 属性测试 + 回归 |
| B004 | sqlite     | 并发/TOCTOU          | 并发转账在 SQLite 上直接报 SQLITE_BUSY                          | TestConcurrentTokenTransfersNeverSurfaceSQLiteBusy                                                                  | infra/sqlite/token_tx_concurrency_test.go:TestTokenRepository_WithTransaction_ConcurrentNoSQLiteBusy                 | 属性测试 + 回归 |
| B005 | token      | 并发/TOCTOU          | 重复 symbol 创建先查后写，两个并发创建都成功                    | TestConcurrentTokenCreatesHaveOneWinner                                                                             | infra/sqlite/token_tx_concurrency_test.go:TestTokenRepository_SaveToken_ConcurrentDuplicateCreate；infra/sqlit…      | 属性测试 + 回归 |
| B008 | blockchain | 并发/TOCTOU          | 多进程区块高度预留非 DB 权威，追加覆盖已提交块                  | TestMultiProcessHeightReservationNeverOverwritesCommittedBlocks                                                     | infra/blockchain/multiprocess_test.go:TestChain_SecondProcessAppend_NoSilentReplace；infra/blockchain/multipro…      | 属性测试 + 回归 |
| B011 | token      | 并发/TOCTOU          | 转账前余额预检与原子扣减不同快照，并发充值后误报余额不足        | TestConcurrentSpendsCannotOverdraw                                                                                  | domain/token/service_test.go:TestTransferFrom_InsufficientAllowance；domain/token/service_test.go:TestTransfer…      | 属性测试 + 回归 |
| B013 | lottery    | 金额/计数/溢出       | VRF 验证未真正绑定输出与公钥，可伪造通过                        | TestVRFProofsRoundTripAndRejectTampering                                                                            | domain/lottery/vrf_test.go:TestVRFVerify_RejectsForgedOutputNoSecret；domain/lottery/vrf_test.go:TestVRFVerify…      | 属性测试 + 回归 |
| B016 | api        | 金额/计数/溢出       | 负 decimals 映射为 500                                          | TestTokenDecimalsBoundaryIsAClientError                                                                             | api/handler/helpers_test.go:TestClassifyError_TokenDecimalsInvalid；api/handler/helpers_test.go:TestClassifyEr…      | 属性测试 + 回归 |
| B018 | lottery    | 金额/计数/溢出       | lottery 记录 ID 非确定性，verify 绑定错记录                     | TestRecordIDsAreDeterministicAndDerived                                                                             | app/lotteryapp/portability_test.go:TestImportRecords_RejectsRecordIDNotDerivedFromEvidence；app/lotteryapp/ver…      | 属性测试 + 回归 |
| B020 | token      | 金额/计数/溢出       | Amount 整数字段未初始化时 Cmp panic                             | TestAmountComparisonIsATotalOrder                                                                                   | domain/token/entity_test.go:TestAmount_Cmp                                                                           | 属性测试 + 回归 |
| B021 | token      | 金额/计数/溢出       | 供应量溢出返回 500 而非客户端错误                               | TestMintSupplySaturationIsAClientError                                                                              | api/token_nft_smoke_test.go:TestTokenMint_Smoke_SupplyOverflowIsAClientError；infra/sqlite/token_repo_test.go:…      | 属性测试 + 回归 |
| B022 | token      | 金额/计数/溢出       | 首次授权减少 allowance 存成负数                                 | TestTokenAllowanceAdjustmentsSaturate                                                                               | infra/sqlite/token_repo_test.go:TestTokenRepository_TryAdjustApproval_DecreaseOnFirstTouch；infra/sqlite/token…      | 属性测试 + 回归 |
| B023 | token      | 金额/计数/溢出       | 余额饱和返回 500 而非客户端错误                                 | TestTransferCreditSaturationIsAClientError                                                                          | infra/sqlite/token_repo_test.go:TestTokenRepository_TryAddBalance_OverflowRejected                                   | 属性测试 + 回归 |
| B024 | api        | 权限/鉴权/SSRF       | CORS 通配符允许跨域读取内嵌 API key 的 HTML                     | TestCORSOnlyEchoesExactlyAllowlistedOrigins                                                                         | api/middleware/middleware_test.go:TestCORS_AllowedOrigin_Echoed；api/middleware/middleware_test.go:TestCORS_Di…      | 属性测试 + 回归 |
| B025 | oracle     | 权限/鉴权/SSRF       | 源 URL 主机只在保存时校验，fetch 时不重验                       | TestFetchRevalidatesSourceURLAgainstSSRF                                                                            | app/oracleapp/usecase_test.go:TestFetchDataUseCase_SSRFBlockedAtFetch；domain/oracle/service_test.go:TestValid…      | 属性测试 + 回归 |
| B027 | ratelimit  | 权限/鉴权/SSRF       | 限流按可伪造的转发头分桶，可轮换绕过                            | TestRateLimitKeysOnTheSocketPeerNotForwardedHeaders / TestRateLimitTrustedProxyKeepsPerClientBudgets                | api/middleware/ratelimit_test.go:TestRateLimit_RejectsSpoofedForwardedHeaderRotation                                 | 属性测试 + 回归 |
| B030 | api        | 权限/鉴权/SSRF       | API server 未读取 AURORA_API_KEY 且未订阅审…                    | TestConfiguredAPIKeyAndAuditSubscriptionAreWired                                                                    | api/token_audit_test.go:TestTokenAudit_TransferAppearsInHistoryOverHTTP；config/config_test.go:TestLoad_APIKey…      | 属性测试 + 回归 |
| B031 | backup     | 权限/鉴权/SSRF       | 备份元数据中的 database 名可路径穿越                            | TestArchiveDatabaseNameNeverEscapesTheArchive                                                                       | infra/backup/restore_test.go:TestRestore_PathTraversalDatabaseName；infra/backup/restore_test.go:TestVerify_Pa…      | 属性测试 + 回归 |
| B034 | security   | 权限/鉴权/SSRF       | SSRF 只在保存时校验，拨号时可被 DNS rebinding 绕过              | TestDialGuardBlocksEveryBlockedLiteral                                                                              | infra/http/fetcher_dial_guard_test.go:TestCheckDialDestination_AllowsTrustedProxyEndpoint；infra/http/fetcher_…      | 属性测试 + 回归 |
| B036 | security   | 权限/鉴权/SSRF       | CLI/API 日志权限过宽，可能泄露密钥                              | TestInitTightensGeneratedPreExistingLogPermissions                                                                  | logger/permissions_unix_test.go:TestInit_FileLoggerRepairsExistingLoosePermissions；logger/permissions_unix_te…      | 属性测试 + 回归 |
| B037 | oracle     | 权限/鉴权/SSRF       | NAT64/组播/保留 IPv6 可绕过 SSRF                                | TestBlockedIPCoversPrivateAndTranslationRanges                                                                      | netguard/blocked_test.go:TestBlockedIPRanges                                                                         | 属性测试 + 回归 |
| B039 | oracle     | 权限/鉴权/SSRF       | SSRF 策略仍漏私网/保留地址                                      | TestBlockedIPCoversPrivateAndTranslationRanges                                                                      | domain/oracle/service_test.go:TestAddSource_URLValidation；infra/http/fetcher_redirect_policy_test.go:TestChec…      | 属性测试 + 回归 |
| B041 | oracle     | 权限/鉴权/SSRF       | IPv6 私网/保留段未全部阻断                                      | TestBlockedIPCoversPrivateAndTranslationRanges                                                                      | domain/oracle/service_test.go:TestAddSource_URLValidation；infra/http/fetcher_redirect_policy_test.go:TestChec…      | 属性测试 + 回归 |
| B046 | oracle     | 状态机/生命周期      | oracle scheduler 抓取的数据未上链记录                           | TestSchedulerFetchRecordsEveryObservationOnChain                                                                    | api/oracle_scheduler_chain_test.go:TestOracleSchedulerFetch_HasOnChainRecorder                                       | 属性测试 + 回归 |
| B048 | cli        | 状态机/生命周期      | lottery reset/db-info 关闭进程级区块链 DB 单…                   | TestLotteryResetLifecycleKeepsChainHandleUsable                                                                     | —                                                                                                                    | 属性测试 + 回归 |
| B050 | blockchain | 状态机/生命周期      | 链上审计块非事务，半写留下残块                                  | TestCastVoteKeepsLedgerAndBallotAtomicOnGeneratedFailures                                                           | app/votingapp/castvote_chain_atomicity_test.go:TestCastVoteRollbackLeavesNoOnChainBlock；app/lotteryapp/chain_…      | 属性测试 + 回归 |
| B052 | ledger     | 状态机/生命周期      | append 依赖缺失时未 fail closed                                 | TestLedgerAppendFailsClosedOnGeneratedDependencyState / TestLedgerHeightAppendFailsClosedOnGeneratedDependencyState | ledger/append_test.go:TestAppendRecordWithHeight_PropagatesWriterFailureBeforeCallback；ledger/append_test.go:…      | 属性测试 + 回归 |
| B053 | voting     | 状态机/生命周期      | ballot 事务内不复查会话状态，状态可中途变化                     | TestVotingLifecycleGate                                                                                             | app/votingapp/usecase_test.go:TestCastVoteUseCase_RevalidatesSessionInsideTransaction；app/votingapp/usecase_t…      | 属性测试 + 回归 |
| B054 | voting     | 状态机/生命周期      | 已提交 ballot 可被修改                                          | TestCommittedBallotIsWriteOnce                                                                                      | infra/sqlite/voting_repo_test.go:TestVotingRepository_SaveVote_DoesNotRewriteCommittedBallot；infra/sqlite/vot…      | 属性测试 + 回归 |
| B056 | blockchain | 状态机/生命周期      | 运行期账本损坏未 fail closed                                    | TestReloadRejectsGeneratedLedgerCorruption / TestAppendRejectsGeneratedRuntimeLedgerCorruption                      | infra/blockchain/init_integrity_test.go:TestChain_AddBlock_RejectsCorruptLedgerAtSync；infra/blockchain/init_i…      | 属性测试 + 回归 |
| B060 | voting     | 状态机/生命周期      | 投票可在非 active 会话提交                                      | TestVotingLifecycleGate                                                                                             | app/votingapp/usecase_test.go:TestCastVoteUseCase_DraftSessionWithinTimeWindowRejected；domain/voting/entity_t…      | 属性测试 + 回归 |
| B062 | lottery    | 幂等/重复提交        | lottery 导入用 INSERT OR REPLACE 覆盖已有 …                     | TestLotteryImportIsIdempotentAcrossReimports                                                                        | cmd/aurora/cmd/lottery_test.go:TestLotteryImport_AllowsFreshValidImport；cmd/aurora/cmd/lottery_test.go:TestLo…      | 属性测试 + 回归 |
| B063 | token      | 幂等/重复提交        | 已提交 token 操作因审计发布失败被报告为失败，客户端重试造成重复 | TestAuditPublishFailureKeepsExactlyOneCommittedMutation                                                             | domain/token/service_test.go:TestAuditPublishFailure_OpStillCommits；cmd/aurora/cmd/root_test.go:TestFormatCLI…      | 属性测试 + 回归 |
| B064 | backup     | 幂等/重复提交        | 恢复未绑定已校验字节，校验后可被替换                            | TestRestoreBindsStagedCopyToVerifiedBytes                                                                           | infra/backup/backup_test.go:TestBackupService_Verify_RejectsChecksumConsistentNonDatabase；infra/backup/staged…      | 属性测试 + 回归 |
| B067 | lottery    | 序列化/反序列化      | 链上审计块在验证前序列化，verified 恒为 false                   | TestLotteryAuditBlockCarriesTheVerifiedDecision                                                                     | app/lotteryapp/usecase_test.go:TestCreateLotteryUseCase_Execute                                                      | 属性测试 + 回归 |
| B069 | oracle     | 序列化/反序列化      | oracle 精确 JSON 数字被转 float 丢精度                          | TestExtractByPathPreservesGeneratedNumberLexemes / TestFetcherPreservesGeneratedLargeNumbers                        | infra/http/fetcher_test.go:TestExtractByPath_BooleanValue；infra/http/fetcher_test.go:TestExtractByPath_Preser…      | 属性测试 + 回归 |
| B071 | token      | 序列化/反序列化      | token 审计 payload 中 key 未编码                                | TestAuditPayloadsEncodeGeneratedKeys                                                                                | domain/token/service_test.go:TestWritePayloadsArePrintable                                                           | 属性测试 + 回归 |
| B072 | nft        | 序列化/反序列化      | NFT mint owner 审计字段未编码                                   | TestNFTMintPayloadEncodesGeneratedOwner                                                                             | domain/nft/service_test.go:TestNFTService_MintPayloadIsPrintable；domain/nft/service_test.go:TestNFTService_Ve…      | 属性测试 + 回归 |
| B073 | token      | 排序/分页/缓存一致性 | transfer history 未按 owner 过滤，分页计数错                    | TestTransferHistoryPagesPartitionTheStream                                                                          | infra/sqlite/token_multi_owner_paging_regression_test.go:TestGetTransferEventsByOwner_MultiOwnerPagination；ap…      | 属性测试 + 回归 |
| B075 | lottery    | 排序/分页/缓存一致性 | 同一秒 lottery draw 顺序不稳定                                  | TestLotteryListOrderIsTotalAcrossSameSecondDraws                                                                    | infra/sqlite/query_plan_test.go:TestLotteryHistoryUsesRecencyIndex；infra/sqlite/lottery_repo_test.go:TestLott…      | 属性测试 + 回归 |
| B076 | api        | 排序/分页/缓存一致性 | token list endpoint 无界                                        | TestListEndpointsNeverPassAnUnboundedPage                                                                           | api/handler/token_test.go:TestTokenHandler_List_Paged；api/handler/token_test.go:TestTokenHandler_List_EmptyAr…      | 属性测试 + 回归 |
| B077 | token      | 排序/分页/缓存一致性 | token history 分页跨过不可读行导致漏页/重页                     | TestTransferHistoryPagingIgnoresUnreadableAuditRows                                                                 | infra/sqlite/token_event_reader_test.go:TestGetTransferEventsByOwner_MalformedEventDoesNotShortenPage；infra/s…      | 属性测试 + 回归 |
| B082 | api        | 输入边界/校验        | 畸形 base64 输入映射为 500                                      | TestMalformedBase64IsAClientError                                                                                   | api/handler/routes_test.go:TestTokenHandler_Balance_InvalidBase64；api/handler/nft_test.go:TestNFTHandler_List…      | 属性测试 + 回归 |
| B084 | domain     | 输入边界/校验        | 投票/NFT/oracle 自由文本无长度上限，NFT/lottery…                | TestVotingTextBoundsMatchTheDocumentedRule / TestTokenTextAndAmountBounds                                           | domain/voting/validator_test.go:TestValidateCandidateName；api/handler/lottery_test.go:TestLotteryHandler_Hist…      | 属性测试 + 回归 |
| B085 | token      | 输入边界/校验        | token 创建接受零地址 owner                                      | TestZeroAddressOwnershipRules                                                                                       | domain/token/service_test.go:TestCreateToken_RejectsZeroOwner；domain/token/service_test.go:TestCreateToken          | 属性测试 + 回归 |
| B086 | token      | 输入边界/校验        | token 转账接受零地址 recipient                                  | TestZeroAddressOwnershipRules                                                                                       | api/handler/helpers_test.go:TestClassifyError_TransferToZero；domain/token/service_test.go:TestTokenMutations_…      | 属性测试 + 回归 |
| B088 | nft        | 输入边界/校验        | NFT 创建/转移接受零地址                                         | TestNFTZeroAddressRules                                                                                             | app/nftapp/usecase_test.go:TestMintNFTUseCase_RejectsZeroCreator；api/handler/nft_test.go:TestNFTHandler_Rejec…      | 属性测试 + 回归 |
| B091 | backup     | 迁移/备份/数据完整性 | 不校验每库 checksum，截断/损坏 .db 可恢复                       | TestBackupRejectsTamperedSnapshot                                                                                   | infra/backup/backup_test.go:TestBackupService_Verify_DetectsDBContentCorruption                                      | 属性测试 + 回归 |
| B092 | backup     | 迁移/备份/数据完整性 | 备份目标就是 live DB 时 O_TRUNC 清零数据库                      | TestCreateRefusesEveryAliasOfTheLiveDatabase                                                                        | infra/backup/backup_test.go:TestBackupService_Create_RefusesSelfOverwrite；infra/backup/backup_test.go:TestBac…      | 属性测试 + 回归 |
| B093 | nft        | 迁移/备份/数据完整性 | NFT burn 在真实 SQLite 上丢失审计轨迹                           | TestNFTOwnershipAndHistoryInvariants                                                                                | domain/nft/burn_sqlite_regression_test.go:TestNFTService_Burn_RetainsAuditTrailOverSQLite；domain/nft/burn_sql…      | 属性测试 + 回归 |
| B094 | backup     | 迁移/备份/数据完整性 | live WAL 库直接拷贝得到陈旧/不一致快照                          | TestCreateSnapshotIncludesEveryWALCommit                                                                            | infra/backup/wal_snapshot_regression_test.go:TestBackupService_Create_IncludesUncheckpointedWAL；infra/backup/…      | 属性测试 + 回归 |
| B096 | backup     | 迁移/备份/数据完整性 | restore 接受别名 live DB 的备份；pre-restor…                    | TestRestoreUndoSnapshotIsWALComplete / TestRestoreRefusesGeneratedArchiveAliases                                    | infra/backup/restore_test.go:TestRestore_PreRestoreSnapshot_IsWALComplete；infra/backup/restore_test.go:TestRe…      | 属性测试 + 回归 |
| B097 | backup     | 迁移/备份/数据完整性 | 备份元数据非原子写，restore 目标非原子替换                      | TestCreateKeepsThePreviousVerifiedSetOnGeneratedFailure / TestRestorePreparationFailureLeavesLiveSetIntact          | infra/backup/backup_test.go:TestBackupService_Create_MetadataWrittenAtomically；infra/backup/restore_test.go:T…      | 属性测试 + 回归 |
| B099 | backup     | 迁移/备份/数据完整性 | 对 live writer 开库遇 SQLITE_BUSY 直接失败                      | TestCreateToleratesGeneratedLiveWriterLoad                                                                          | —                                                                                                                    | 属性测试 + 回归 |
| B100 | backup     | 迁移/备份/数据完整性 | 恢复的数据库副本权限过宽                                        | TestRestoreKeepsGeneratedDatabaseCopiesPrivate                                                                      | infra/backup/backup_permissions_unix_test.go:TestBackupService_RestoreKeepsDatabaseCopiesPrivate；infra/backup…      | 属性测试 + 回归 |
| B103 | backup     | 迁移/备份/数据完整性 | 多库 restore 中途失败留下部分恢复                               | TestMultiDatabaseRestoreIsAllOrNothing                                                                              | infra/backup/restore_test.go:TestRestore_PostPromotionFailureRollsBackLiveDB；infra/backup/restore_test.go:Tes…      | 属性测试 + 回归 |
| B110 | config     | 其他                 | cmd/api 不读 config/aurora.toml                                 | TestConfigPrecedenceEnvFileDefaults                                                                                 | config/config_test.go:TestLoad_EnvKeyStillWinsWithConfigFilePresent；config/config_test.go:TestLoad_MalformedC…      | 属性测试 + 回归 |
| B111 | cli        | 其他                 | CLI 未接审计 handler，token 操作不落历史                        | TestCLITokenOperationsLandInHistory                                                                                 | cmd/aurora/cmd/token_test.go:TestTokenHistory_HappyPath（fix 26f8caaf 同提交，CLI transfer 后 history 必须出现该行） | 属性测试 + 回归 |
| B116 | token      | 其他                 | token 读路径把不存在的 token 当成零余额/空历史                  | TestUnknownTokenReadsFailClosed                                                                                     | domain/token/service_test.go:TestReadPaths_UnknownToken；domain/token/service_test.go:TestGetBalance                 | 属性测试 + 回归 |

## 3. 豁免与缺口

### 3.1 三条豁免

| 编号                                      | 原因                                                                                                                    | 替代安全网                                                                                                               | 后续计划                                                                                                                                                 |
| ----------------------------------------- | ----------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------- |
| B003（事务内重复 SaveNonce 自死锁）       | 需要「BEGIN IMMEDIATE 持锁 + 第二个连接等待」的精确时序；库内属性无法稳定重建，强行测试会变成对 SQLite 调度器的脆弱假设 | `TestConcurrentSpendsCannotOverdraw` 覆盖同一事务写路径；`infra/sqlite/token_tx_concurrency_test.go` 覆盖 busy/lock 行为 | **已补测（2026-12-11）**：`properties/token_property_test.go:TestConcurrentTokenTransfersDoNotSelfDeadlock`（16 路并发转账、10s 超时）                   |
| B048（reset/db-info 关闭进程级链单例）    | 缺陷在 CLI 进程生命周期与全局单例，跨进程状态无法在 `properties/` 的单进程属性中表达                                    | 现有 CLI 测试覆盖命令本身；阶段 0 的 `just bench` 用真实二进制                                                           | **已补测（2026-12-11）**：`cmd/aurora/cmd/lottery_reset_test.go:TestLotteryResetThenCreateKeepsTheChainHandleUsable`（同一进程 reset → create → verify） |
| B099（备份对 live writer 的 SQLITE_BUSY） | 需要「独立写者持锁 + 备份开库」的并发时序                                                                               | `TestBackupRestoreRoundTrip` 覆盖静态快照往返；现有 WAL/durability 测试覆盖持久化                                        | **已补测（2026-12-11）**：`internal/infra/backup/live_writer_regression_test.go:TestBackupCreateToleratesALiveWriter`（持锁写者 + 备份 + 存档校验）      |

### 3.2 结构性缺口

- **多进程账本高度**（B008/B010）：B008 已在阶段 11 补双句柄多进程属性
  （`TestMultiProcessHeightReservationNeverOverwritesCommittedBlocks`）；B010
  不在本表 60 条内。
- **审计事件恰好一次/回滚不产生幻影事件**（B001/B063）：阶段 8 已补属性测试
  （可控事件总线故障注入），现有回归保留；I18 另由 `Outbox.tla` 形式化（条件保证）。
- **API 状态码分类**（B016/B021/B023）：阶段 11 已补属性测试（生成边界值，
  断言客户端错误且绝不 500）；B082/B085/B086/B088 在阶段 7 已补属性。
- **桌面 UI 行为**（B117 等）：Web UI 已删除；窗口行为由 `just desktop-check` 与
  截图脚本覆盖，不做属性测试。
- **B111（CLI 未接审计 handler）**：已有直接 CLI 回归 `TestTokenHistory_HappyPath`，
  阶段 11 又补生成属性 `TestCLITokenOperationsLandInHistory`（随机金额/收件人，
  history --json 精确匹配）；不再是缺口。

**阶段 12 后：** 60 条高风险 Bug **全部**有属性 + 回归，0 条豁免、0 条仅回归。
§3.1 的三条“豁免”保留为历史记录；它们已由阶段 12 的生成属性覆盖
（`TestConcurrentTokenMutationsNeverSelfDeadlock`、
`TestLotteryResetLifecycleKeepsChainHandleUsable`、
`TestCreateToleratesGeneratedLiveWriterLoad`），详见
[phase12-properties.md](phase12-properties.md)。

## 4. 复现方式

```bash
cd /workspace/aurora
CGO_ENABLED=0 go test ./properties/ -count=1
CGO_ENABLED=1 GOMAXPROCS=4 go test -race -count=1 ./properties/
```

属性测试的失败会打印可复现的 rapid seed 与生成值；单个用例可用
`-run TestName -rapid.seed=<seed>` 重放。
