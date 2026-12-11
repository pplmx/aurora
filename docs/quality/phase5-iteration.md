# 阶段 5 迭代报告：FTS 搜索、豁免补测与 I10 形式化

**日期：** 2026-12-11  
**起点：** `51986b55`（四目标首次交付）  
**本次迭代提交：** `82a7f442`、`89039beb`、`ddaa5f94`（搜索）、豁免与形式化提交见文末  
**关联：** [phase3-performance.md](phase3-performance.md) 第 6 节（FTS 后续方案） · [phase1-bug-map.md](phase1-bug-map.md) 第 3 节（豁免）

## 1. 结论

1. **FTS5 搜索在 100k 行上达到 226x**：单匹配搜索从 355.6/353.4ms 降到
   1.57/1.57ms；10k 行从 35.2/34.4ms 降到 0.56/0.58ms（61x）。结果集与排序由
   一个逐项对照原 LIKE 查询的属性测试锁定，包括通配符、转义、引号、Unicode、
   短词和分页。
2. **密集词是有界的权衡**：一个匹配全表的词从 0.34ms 变成 0.51ms（+0.18ms
   绝对值）。FTS 对密集词要排序同样的页，因此实现先做 33 条探测，超过
   `maxFTSPageMatches=32` 就回退 LIKE；这个上限和成本已写入报告，不隐藏。
3. **三处历史豁免已补回归**：B003（16 路并发转账不出现锁自死锁）、B048
   （同一进程 reset→create→verify）、B099（持锁写者存在时备份不 busy 失败）。
4. **I10 从“部分覆盖”升级为模型证明**：Voting 模型在 End 时冻结该会话的选票集，
   `FrozenBallots` 状态不变量使“结束后再投票”立即违例；TLC 361 状态无违例，
   故意放开 ended 后 Cast 的变体被 TLC 抓到。
5. 本次只给 lottery 搜索建索引；NFT/token/oracle/voting 的 LIKE 路径仍在，
   方案可复用但未在本轮执行（第 6 节）。

## 2. FTS5 搜索加速

### 2.1 先钉语义，再改实现

新增 `internal/infra/sqlite/search_property_test.go`：随机记录（id/seed/participants/
winners 含 `%`、`_`、`\`、引号、空格、中文、é/ü、短词和大小写变体）与随机查询词，
用**原 LIKE SQL** 作为 oracle，比较 `ListMatching` 的 id 列表和顺序，覆盖
`limit=0`（无界）、分页、空词和短词。实现 FTS 后，该属性测试仍须通过；不是
“能找到一些结果”就算完成。

### 2.2 实现

- `lottery_records_fts`：FTS5 trigram，索引 `id/seed/participants/winners` 的
  SQL LOWER 折叠文本；`INSERT/UPDATE/DELETE` 触发器维护，包括 `INSERT OR REPLACE`。
- 查询只对有效 UTF-8、至少 3 个 rune 的词使用 FTS；引号按 FTS5 规则双写；短词、
  非法 UTF-8、NUL 回退 LIKE。词用与 `likeContains` 相同的 Go `strings.ToLower`
  折叠。
- 选择性探测：读最多 33 个 rowid；≤32 时直接用这些 rowid 取页（只扫一次索引）；
  >32 回退 LIKE，避免密集词排序成本。
- 自举 schema 与迁移 000010 都创建表/触发器并回填；两者都是幂等语句，自举库先
  建索引后再跑迁移也不会重复建表。down 迁移只删派生索引，记录与触发器依赖的
  审计数据不动。

### 2.3 配对基准（旧 HEAD `51986b55` vs 当前，同机同命令）

`-benchtime=300ms -count=1`，两轮交替；load 13–46：

| benchmark                                  |      旧（LIKE） |       新（FTS） |             倍数 |
| ------------------------------------------ | --------------: | --------------: | ---------------: |
| `ListMatching_10000`（单匹配 `0005000`）   |   35.2 / 34.4ms | 0.565 / 0.577ms |          **61x** |
| `ListMatching_100000`（同词）              | 355.6 / 353.4ms | 1.569 / 1.565ms |         **226x** |
| `ListMatchingDense_10000`（全匹配 `seed`） | 0.336 / 0.337ms | 0.511 / 0.516ms | 0.66x（+0.18ms） |

### 2.4 正确性证据

- `TestLotterySearchMatchesLikeOracle`（属性）：100 组生成输入，逐项对照 LIKE。
- `TestLotterySearchIndexIsUsedAndMaintained`：确认实际走 FTS；`INSERT OR REPLACE`
  与 DELETE 后旧词不再命中、新词命中。
- `TestLotterySearchIndexBackfillsLegacyRows`：旧库打开时补列/回填并命中历史记录。
- `TestLotterySearchDenseTermFallsBackToScan`：超过阈值仍返回全部匹配（不是探测页）。
- `TestRealMigrations_LotterySearchIndexUpgradeAndRollback`：迁移 up → down → up，
  记录保留、索引可重建并回填。
- `internal/infra/sqlite`、`internal/infra/migrate`、全量测试与 lint 通过。

### 2.5 代价

- 写放大：每条 lottery 记录多一份 FTS 文本与索引维护；lottery 写入不是热路径
  （一次抽奖一次提交），但批量 import 会变慢，需在阶段 3 类基准上复测。
- 磁盘：FTS 影子表额外占用；迁移/自举回填会扫描一次 `lottery_records`。
- 密集词 +0.18ms；只有 ≥3 rune 且 ≤32 匹配的词享受索引加速。
- FTS5 依赖 modernc 驱动的编译选项；当前驱动已验证可用，若未来换驱动需检查。

## 3. 三处豁免补测

| 编号 | 新回归                                                                                      | 结果                                                           |
| ---- | ------------------------------------------------------------------------------------------- | -------------------------------------------------------------- |
| B003 | `properties/token_property_test.go:TestConcurrentTokenTransfersDoNotSelfDeadlock`           | 16 路并发转账 10s 内全部成功，余额与供应量守恒                 |
| B048 | `cmd/aurora/cmd/lottery_reset_test.go:TestLotteryResetThenCreateKeepsTheChainHandleUsable`  | 同进程 reset → create → blockchain verify 全通过               |
| B099 | `internal/infra/backup/live_writer_regression_test.go:TestBackupCreateToleratesALiveWriter` | 持锁写者存在时备份成功、存档包含 live 记录；不出现 SQLITE_BUSY |

**B111 复核更正（2026-12-11）：** 该 Bug 已有直接回归
`cmd/aurora/cmd/token_test.go:TestTokenHistory_HappyPath`（与 fix 26f8caaf 同提交：
CLI transfer 后 `token history` 必须出现该行），此前映射为“间接”是分类错误；
计数改为 41 条替代回归、0 条间接。

## 4. I10：End 后不再接受选票

- `Voting.tla` 新增 `frozen : Sessions -> SUBSET ballots`；`End(s)` 时把该会话的
  选票集快照写入 `frozen[s]`，`FrozenBallots` 断言
  `status[s]="ended" => {b ∈ ballots : b[2]=s} = frozen[s]`。
- TLC：837 states generated / 361 distinct，无违例；原 `DraftHasNoBallots` 继续通过。
- 反例验证：把 Cast 守卫改成允许 `ended`，TLC 在 4 个状态内报 `Invariant Inv is
  violated`；证明该状态不变量不是装饰。
- 这仍是状态不变量表达的历史/冻结语义，不是 liveness/完整时序属性；范围已写明。

## 5. 桌面与全量门槛

- `just desktop-check`：通过（2m01s；nativeui 110.8s，lint 0 issues，gofmt clean）。
  运行前把本地未跟踪的 `zz_screenshot_test.go` 移出（它属于本地截图草稿，
  不在 git 中；不移出会把 gate 拖到超时）。
- `just desktop-shot`：
    - 空态：8 个页面全部 `ok`（dashboard/lottery/voting/token/oracle/nft/
      blockchain/settings），17.2s；
    - 有数据 + 浅色：8 页全部 `ok`，24.7s，输出 `/tmp/aurora-e2e-light/light/`；
    - 有数据 + 窄窗 900x600：dashboard/token 两页 `ok`，17.0s，输出
      `/tmp/aurora-e2e-narrow/900-600/`；抽查 dashboard 浅色有数据态与窄窗
      token 页，标题、侧栏、记录/空态文案都渲染正常。
- `just desktop-race-window`：使用 40m 超时重跑（见第 5.1 节）。
- 根模块：`just test` 通过；`just lint` 0 issues；`just coverage-floor` 13 包 ≥80%。
- 最终 `just verify`：**通过**（2m14s，含 desktop-check、覆盖率底线与全部根门槛）；
  `just formal` 五模型全绿。

### 5.1 窗口 race

`desktop-race-window` 原先没有设置超时，Go 默认 10m；在 race detector 下
nativeui 渲染测试需要更久，10m 会先触发测试超时（测试仍在推进）。已把该配方
改为与 `desktop-race` 一致的 `-timeout 40m`。

第一次 40m 运行（GOMAXPROCS=4，16m09s）在 nativeui 报了一个失败，但不是
data race：`TestFailedWriteOffPageSaysItFailed` 的 `app.busy` 断言在 race 调度
下与后台 fake 写入竞争，fake 在 `tester.Frame()` 前就完成了。已在 fake 上加
`createStarted/createRelease` 同步点，让测试在写入真正在飞时观察 busy，再切换
到 Dashboard 释放并验证 off-page 失败通知；单测和单测 race 均通过。随后重跑
整个窗口 race，结果见 5.2。

### 5.2 窗口 race 重跑

修复后以 `GOMAXPROCS=4` 重跑（默认 GOMAXPROCS=128 时 race 调度开销更大，
第一次 40m 运行在旧 flake 上失败，耗时 16m09s）：

```text
ok nativeui 931.357s
ok deskapp  10.262s
ok cmd/aurora-desktop 1.037s
ok cmd/automation-shot 1.015s
real 15m38.147s, exit 0
```

窗口 race 通过；其中 nativeui 是绝对大头，40m 超时是必要的。

## 6. 未完成与后续

- **其余搜索路径**：NFT、token、oracle、voting 仍走 LIKE；同一触发器/回填模式可
  复用，但需要各自的属性 oracle 与迁移，不在本轮一起改（避免一个提交跨五个表）。
  **后续（阶段 6 已完成）**：五个表面全部切到 FTS5，见
  [phase6-iteration.md](phase6-iteration.md)。
- **FTS 写入开销**：批量 import/迁移需基准；如果回填成为瓶颈，可考虑分批或
  只在首次打开时回填一次。
- **B111**：已由 `TestTokenHistory_HappyPath` 直接覆盖（见第 3 节），不再列为缺口。
- **桌面 race**：窗口 race 需要 40m 超时（默认 10m 会先超时），结果见 5.1；
  本地产物与截图草稿不入库。

## 7. 复跑命令

```bash
cd /workspace/aurora
CGO_ENABLED=0 go test ./properties/ -count=1
CGO_ENABLED=0 go test ./internal/infra/sqlite/ ./internal/infra/migrate/ ./internal/infra/backup/ -count=1
CGO_ENABLED=0 go test ./cmd/aurora/cmd/ -run 'TestLotteryReset' -count=1
CGO_ENABLED=0 go test ./bench/ -run '^$' -bench 'BenchmarkLotteryRepository/ListMatching' -benchtime=300ms
TLA2TOOLS=/tmp/tla2tools.jar just formal
just verify
```

## 9. 本次迭代提交

| 提交       | 内容                                                   |
| ---------- | ------------------------------------------------------ |
| `82a7f442` | lottery FTS5 索引 + LIKE oracle 属性测试 + 迁移 000010 |
| `89039beb` | 复用探测 rowid；32 条密集词回退阈值                    |
| `ddaa5f94` | selective/dense/100k 搜索基准                          |
| `14f77b05` | B003/B048/B099 豁免回归                                |
| `76cf2fbf` | Voting End 冻结选票集（I10）                           |
| `498a5163` | desktop-race-window 40m 超时                           |
| `2c0a480b` | 后台写入测试确定性同步                                 |
| 本文件     | 迭代报告与风险/报告更新                                |

## 8. 门禁

| 项           | 结果                                                                     |
| ------------ | ------------------------------------------------------------------------ |
| 搜索语义等价 | 属性测试逐项对照 LIKE，通过                                              |
| 搜索收益     | 10k 61x、100k 226x；密集词 +0.18ms 已披露                                |
| 迁移 up/down | 000010 up→down→up 通过；自举库回填测试通过                               |
| 豁免补测     | B003/B048/B099 均有新回归                                                |
| I10          | FrozenBallots + TLC；变体反例被捕获                                      |
| 桌面门槛     | desktop-check 2m01s；race 15m38s；shot 空态/浅色/窄窗均 ok（见 5.1/5.2） |
| 全量 verify  | 通过（2m14s，含桌面门槛；2026-12-11）                                    |
