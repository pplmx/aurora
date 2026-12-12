# 阶段 0：基线与可观测性报告

**分析日期：** 2026-12-11  
**基线提交：** `44aba9f6`（`v2.0.0-6-g44aba9f6`，`main`）  
**工作目录：** `/workspace/aurora`  
**风险与回滚：** [risk-register.md](risk-register.md)

> 这份报告是阶段 1–5 的比较基准。复跑命令、环境、数据集规模都写在文中；换机器或
> 换数据集后，数字不能与本文直接比较。性能数据保留三次原始运行，正文取中位数。

## 0. 结论摘要

1. **行为基线全绿**：根模块 40 个包的 `go test ./...`、随机顺序测试、`gofmt`/`goimports`/
   `go vet`、`golangci-lint`、Domain/App 覆盖率底线（80%）、桌面 build/vet/lint/test
   与覆盖率底线（70%）全部通过；两个模块 `go mod tidy -diff` 均无差异。
2. **性能基线可重复**：同一命令连跑三次，中位数与单次值偏差通常 <5%；`AddBlock`
   与 `BlockchainLoad` 受首次冷缓存影响约 1.5 倍，已在原始数据中保留。
3. **最严重的性能缺陷是算法性的**：投票结果接口按候选人逐个扫描整个会话的选票，
   `GetResults`（100 名候选人、2 万张选票）中位数 **1.974s**；单次
   `CountVotesBySession` 就要 **19.7ms**。这属于可以安全消除的 O(C×V) 复杂度。
4. **100x 只对特定路径成立**：CLI 单次启动地板 12.2ms，`lottery create` 17.5ms，
   Amdahl 上限约 1.4x；`blockchain verify` 的下限是启动 + 载入 + 校验。把“100x”
   写成全系统承诺会与基线矛盾。可追求 100x 的路径是“结果聚合”和“LIKE 全表搜索”。
5. **死代码余量不足以“删一半”**：生产代码 49,085 行、测试代码 89,215 行（测试占
   64.5%，硬约束禁止删除或弱化）。当前可安全删除候选见第 4 节；按总行数删一半在
   不改变行为、不删测试的约束下不成立，阶段 2 将按证据删除并报告差距。

## 1. 环境与可重复性

| 项目          | 值                                                         |
| ------------- | ---------------------------------------------------------- |
| 主机 / 虚拟   | AMD EPYC 7742 64-Core Processor，128 vCPU，Linux amd64     |
| 内存          | 2,003 GiB（基准运行时可用约 1.9 GiB）                      |
| 文件系统      | `/workspace` 1.8T，已用 95%                                |
| Go            | go1.27.4 linux/amd64（`CGO_ENABLED=0` 为默认门槛）         |
| golangci-lint | 2.15.0（go1.27.0 构建）                                    |
| 负载          | 基准运行期间 load average 8.8–16.5（128 vCPU 的约 7%–13%） |
| 提交          | `44aba9f6`，工作区在阶段 0 开始前干净                      |

**复跑约定**

- 行为门槛：`just check-verify`、`just test`、`just test-shuffle`、`just lint`、
  `just coverage-floor`、`just desktop-check`、`just desktop-coverage-floor`。
- 性能基线：`just bench`（等价于 `go test ./bench/ -run '^$' -bench . -benchmem`），
  额外参数直接透传，例如 `just bench -benchtime=3x`、`just bench -cpuprofile=/tmp/cpu.out`。
- 每次性能结论至少跑三次；比较优化前后必须同机、同命令、同 `-benchtime`、同数据集。
  原始输出保留在 `/tmp/aurora-baseline/`（不入库，报告记录关键值）。

## 2. 行为基线

### 2.1 门槛结果

| 门槛                            | 命令                            | 结果                                      | 实测耗时 |
| ------------------------------- | ------------------------------- | ----------------------------------------- | -------- |
| 根模块测试                      | `just test`（`-p 4`）           | 通过                                      | 26.7s    |
| 随机顺序测试                    | `just test-shuffle`             | 通过                                      | 10.8s    |
| 格式 + vet（只读）              | `just check-verify`             | 通过                                      | 18.3s    |
| lint                            | `just lint`                     | 通过，0 issues                            | 25.2s    |
| Domain/App 覆盖率底线（80%）    | `just coverage-floor`           | 13 个包全部 ≥80%，最低 NFT 80.6%          | 8.0s     |
| 桌面门槛（build/vet/lint/test） | `just desktop-check`            | 通过，lint 0 issues；nativeui 测试 115.6s | 148.5s   |
| 桌面覆盖率底线（70%）           | `just desktop-coverage-floor`   | deskapp 86.2%，nativeui 95.6%             | 0.3s     |
| CLI 构建                        | `just build-current`            | 通过                                      | 18.9s    |
| API 构建                        | `just api`                      | 通过                                      | 1.5s     |
| 桌面构建                        | `just desktop`                  | 通过                                      | 7.7s     |
| 依赖整洁                        | `go mod tidy -diff`（两个模块） | 无差异                                    | —        |
| race 检测                       | 见 2.4                          | 见 2.4                                    | —        |

覆盖率实测（`just coverage-floor` 输出）：

| 包                              | 覆盖率 | 包                              | 覆盖率 |
| ------------------------------- | ------ | ------------------------------- | ------ |
| `internal/domain/errdetail`     | 100.0% | `internal/domain/events`        | 91.9%  |
| `internal/domain/lottery`       | 94.2%  | `internal/domain/nft`           | 80.6%  |
| `internal/domain/oracle`        | 84.8%  | `internal/domain/token`         | 91.1%  |
| `internal/domain/voting`        | 93.1%  | `internal/app/container`        | 87.1%  |
| `internal/app/lotteryapp`       | 89.3%  | `internal/app/nftapp`           | 81.6%  |
| `internal/app/oracleapp`        | 91.1%  | `internal/app/tokenapp`         | 91.2%  |
| `internal/app/votingapp`        | 84.1%  |                                 |        |

### 2.2 代码规模与测试规模

| 范围                        | 生产代码行 | 测试代码行 | 测试/生产 |
| --------------------------- | ---------- | ---------- | --------- |
| 根模块 `cmd/` + `internal/` | 29,868     | 61,492     | 2.06      |
| 桌面模块 `desktop/`         | 19,217     | 27,723     | 1.44      |
| 合计                        | 49,085     | 89,215     | 1.82      |

- 根模块 40 个 Go 包；桌面模块为独立嵌套模块。
- 测试文件 369 个，`Test*`/`Fuzz*` 函数 2,829 个；**当前没有任何 `Fuzz*` 目标**，
  属性测试与 fuzz 属阶段 1 新增安全网。
- 主要包生产代码：`internal/infra` 7,935 行、`internal/domain` 4,505 行、
  `internal/app` 3,905 行、`internal/api` 2,902 行、`internal/i18n` 2,695 行、
  `cmd/aurora` 5,223 行；桌面 `nativeui` 14,986 行、`deskapp` 3,127 行。

### 2.3 关键路径清单

“关键路径”指同时满足以下条件的路径：有 CLI/REST/桌面入口、写数据库或账本、或参与
审计/金额/权限判断。性能基线对其中可度量者给出了数字。

| #   | 路径                    | 入口 → 应用 → 领域/存储                                                                                                   | 关键风险点                                    | 基线指标                                                   |
| --- | ----------------------- | ------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------- | ---------------------------------------------------------- |
| 1   | 抽奖创建                | `aurora lottery create` / `POST /api/v1/lottery/create` → `lotteryapp.Create` → VRF + `SelectWinners` + 账本事务 → SQLite | 随机性、重复记录、链上高度戳记                | API 0.94ms；CLI 17.5ms；near-all 选择 30.4ms               |
| 2   | 抽奖校验与历史          | `lottery verify/history/export/import`、`GET /lottery/{id}/verify`、`/history` → `lotteryapp`/repo                        | VRF 公钥绑定、ID 重算、分页顺序、导入去重     | 历史页 0.38ms（API）/0.27ms（repo）                        |
| 3   | 投票生命周期            | `voting session/*`、`/api/v1/voting/session/*` → `votingapp` → 会话状态机 + 链上记录                                      | draft/active/ended 状态门、窗口时间、重复投票 | 状态机测试全绿                                             |
| 4   | 投票与计票              | `voting vote`、`POST /vote`、`GET /results/{id}` → `votingapp` → claims/votes 聚合                                        | 会话范围计数、并发重复票、候选人复用          | 结果 191ms（API，50 候选人/5k 票）；repo 1.974s（100/20k） |
| 5   | NFT 铸造/转移/销毁      | `nft mint/transfer/burn`、`/api/v1/nft/*` → `nftapp` → Ed25519 + 原子所有权原语                                           | 双花、TOCTOU、审计操作不可丢                  | 列表 174µs（API）/97.6µs（repo）；操作历史 122µs           |
| 6   | 代币创建/转账/授权/销毁 | `token *`、`/api/v1/token/*` → `tokenapp` → 余额/授权/供应量原子更新 + 审计事件                                           | 供应量守恒、授权扣减、事件 outbox 不丢        | 余额 82µs（API）/17.7µs（repo）；扣款写 92.8µs             |
| 7   | 预言机来源与抓取        | `oracle source/fetch/latest/data`、`/api/v1/oracle/*` → `oracleapp` + fetcher/scheduler                                   | SSRF、私网地址、超时、调度重试                | latest 26.5µs；历史页 162µs                                |
| 8   | 账本完整性              | `blockchain verify/blocks`、`GET /blockchain/verify` → `blockchain.Chain`                                                 | 链上数据不可覆盖、跨进程高度、启动即校验      | 10k 块启动载入 38.0ms；追加 465µs/块                       |
| 9   | 迁移与备份              | `aurora migrate up/down/status/repair`、`backup create/verify/restore`                                                    | 不可逆变更、备份完整性、恢复后可用            | 功能测试全绿（无专用性能指标）                             |
| 10  | 桌面窗口                | 8 个页面（dashboard/lottery/voting/token/oracle/nft/blockchain/settings）+ 深链 + 文件导入导出                            | 渲染、分页、错误态、语言回退                  | `desktop-check` 148.5s（含 115.6s 渲染测试）               |

### 2.4 失败可复现性

基线当前没有已知失败。为证明门槛会拒绝真实回归，阶段 0 做了故障注入（在
`git worktree add /tmp/aurora-fault 44aba9f6` 创建的临时 worktree 中修改，不触碰
主工作区）：

```bash
git worktree add /tmp/aurora-fault HEAD
# 在 worktree 中把 VRFVerify 改为对 32 字节 output 恒返回 false
cd /tmp/aurora-fault && CGO_ENABLED=0 go test ./internal/domain/lottery -run 'VRF' -count=1
# exit=1
#   --- FAIL: TestVRFVerify_ValidProof
#       vrf_test.go:99: VRFVerify() should return true for valid proof
#   --- FAIL: TestVRFVerify_OutputAndProofConsistency
git worktree remove --force /tmp/aurora-fault
```

结论：门槛能捕获真实行为回归；故障注入未改变主工作区，清理后 `git status` 与
基线一致。

race 检测：

- 根模块 `CGO_ENABLED=1 GOMAXPROCS=8 go test -race -count=1 -p 2 ./...` 需要 cgo；
  本机有 gcc，阶段 0 执行该命令，结果补录在第 6 节。
- 桌面 race 按 justfile 注释约 19 分钟；日常门槛用 `just desktop-check`，触及并发/
  窗口包时执行 `just desktop-race-window`。不把未执行的 race 写成已通过。

## 3. 性能基线

### 3.1 方法

- 基准代码在 `bench/`，使用生产入口与真实 SQLite 临时库；数据集规模写在 benchmark
  名称里（如 `ListPage20_10000`）。
- CLI 基准执行真实二进制（`go build` 在计时之外完成），因此包含进程启动、配置解析、
  数据库引导与输出格式化。
- 每个基准前 `b.ResetTimer()`；建库、灌数据等准备不计入 ns/op。
- `just bench -benchtime=1s -count=1` 连跑三次；下表为中位数（单位 ns/op）。

### 3.2 结果（中位数，三次）

**端到端**

| benchmark                              | 中位数         | 分配                 |
| -------------------------------------- | -------------- | -------------------- |
| `APILotteryCreate`                     | 941,604 ns     | 53 KB / 502 allocs   |
| `APILotteryHistory`（10k 条，第 1 页） | 380,869 ns     | 77 KB / 1111 allocs  |
| `APIVotingResults`（50 人/5k 票）      | 191,220,552 ns | 137 KB / 3374 allocs |
| `APITokenBalance`（10k 账户）          | 81,598 ns      | 14 KB / 162 allocs   |
| `APINFTList`（10k，第 1 页）           | 174,030 ns     | 41 KB / 691 allocs   |
| `CLIVersion`（启动地板）               | 12,215,268 ns  | 24 KB / 46 allocs    |
| `CLILotteryCreate`（累积库）           | 17,515,542 ns  | 24 KB / 46 allocs    |
| `CLILotteryHistory`（10k 条）          | 14,347,555 ns  | 88 KB / 51 allocs    |
| `CLIBlockchainVerify`（10k 块）        | 59,169,620 ns  | 24 KB / 46 allocs    |

**领域（纯计算）**

| benchmark                          | 中位数        | 分配                     |
| ---------------------------------- | ------------- | ------------------------ |
| `SelectWinners/10000_of_10`        | 3,791 ns      | 2.1 KB / 34 allocs       |
| `SelectWinners/10000_nearall`      | 30,404,946 ns | 15.2 MB / 271,514 allocs |
| `VRFProve`                         | 199,798 ns    | 896 B / 9 allocs         |
| `VRFVerify`                        | 240,698 ns    | 704 B / 6 allocs         |
| `VRFKeyPair`                       | 18,074 ns     | 192 B / 2 allocs         |
| `NameToAddress`                    | 273 ns        | 144 B / 3 allocs         |
| `LotteryRecordJSON`（1000 参与者） | 76,713 ns     | 44.7 KB / 7 allocs       |
| `RecordsParse/token_transfer`      | 532 ns        | 336 B / 5 allocs         |
| `RecordsParse/lottery_draw`        | 4,922 ns      | 982 B / 22 allocs        |
| `RecordsParse/oracle_value`        | 2,989 ns      | 652 B / 13 allocs        |
| `ProofOfWorkRun`                   | 804 ns        | 536 B / 13 allocs        |

**存储与账本**

| benchmark                                    | 中位数           |
| -------------------------------------------- | ---------------- |
| `LotteryRepository/ListPage20_10000`         | 271,694 ns       |
| `LotteryRepository/ListMatching_10000`       | 21,277,694 ns    |
| `LotteryRepository/Save`                     | 153,547 ns       |
| `NFTRepository/ListPage20_10000`             | 97,636 ns        |
| `NFTRepository/OperationsPage20_10000`       | 122,192 ns       |
| `NFTRepository/SaveNFT`                      | 83,351 ns        |
| `TokenRepository/GetBalance_10000`           | 17,736 ns        |
| `TokenRepository/TrySubtractBalance_10000`   | 92,805 ns        |
| `VotingRepository/CountVotesBySession`       | 19,712,914 ns    |
| `VotingRepository/GetResults_100_candidates` | 1,973,669,473 ns |
| `OracleRepository/Latest_100000`             | 26,477 ns        |
| `OracleRepository/HistoryPage50_100000`      | 162,267 ns       |
| `BlockchainAppendPersisted`                  | 465,077 ns       |
| `BlockchainLoad`（10k 块）                   | 38,043,827 ns    |

三次原始值（ns/op）：

| benchmark                                    |       第 1 次 |       第 2 次 |       第 3 次 |
| -------------------------------------------- | ------------: | ------------: | ------------: |
| `APIVotingResults`                           |   191,344,432 |   189,514,814 |   191,220,552 |
| `VotingRepository/GetResults_100_candidates` | 1,952,129,038 | 1,973,669,473 | 2,005,240,820 |
| `VotingRepository/CountVotesBySession`       |    19,554,682 |    19,712,914 |    20,121,186 |
| `LotteryRepository/ListMatching_10000`       |    21,466,081 |    20,778,708 |    21,277,694 |
| `BlockchainAppendPersisted`                  |       465,077 |       457,736 |       466,884 |
| `BlockchainLoad`                             |    38,242,573 |    38,043,827 |    37,722,184 |
| `SelectWinners/10000_nearall`                |    30,404,946 |    31,617,812 |    30,128,885 |
| `CLIVersion`                                 |    11,603,218 |    12,280,600 |    12,215,268 |

### 3.3 热点与 profiling

**投票结果（`GetResults`）——算法性热点**

- CPU profile（3 次运行，总样本 9.93s）：`GetResults` 子树约 6.0s；其中
  `_sqlite3VdbeExec` 79.6% cum、`_sqlite3BtreeIndexMoveto` 40.8% cum、
  记录比较 `_vdbeRecordCompareString` 14.3%。
- 根因：`votingapp.GetResultsUseCase.Execute` 对每个候选人调用
  `CountVotesBySession`；该查询从 `session_vote_claims` 取出整个会话的 claim
  （2 万行）再逐行回表 `votes` 过滤 candidate。复杂度 O(候选人数 × 会话选票数)。
- 证据：`EXPLAIN QUERY PLAN` 为 `SEARCH c USING INDEX(session_id=?)` +
  `SEARCH v USING INDEX(id=?)`，外层每候选人重复一次。

**抽奖选择（`SelectWinners` near-all）——分配与常数热点**

- CPU profile（50 次，4.31s 样本）：`SelectWinners` 1.42s cum；flat 最高的
  `runtime.(*lfstack).pop` 39.9%、`runtime.getempty` cum 42.9% 说明压力来自堆分配/
  GC，而不是 SHA-256（`sha256.blockSHANI` 仅 4.2%）。
- 内存 profile：`math/big.nat.make` 占 73.3% 分配空间，`SelectWinners` 自身 24.5%；
  每次迭代 `SetBytes`/`NewInt`/`Mod` 产生约 3 次分配，near-all 路径约 9.2 万次迭代。
- 瓶颈是每轮新建 `big.Int`，不是哈希本身；用固定宽度 256 位取模可以保持输出序列
  不变地消掉这些分配。

**LIKE 搜索——线性扫描热点**

- `ListMatching_10000` 21.3ms，而同一张表的索引点查约 17–27µs，差三个数量级；
  查询为 `lower(col) LIKE '%term%'`，无法用 B-tree 索引。
- 仓库已有 FTS5（`compile_options` 含 FTS5，临时库上 `tokenize='trigram'` 建表成功），
  但改用 FTS 会改变匹配语义，必须先用属性测试钉住现有 LIKE 行为。

**账本写入——持久化支配**

- 单块追加 465µs；PoW 只有 0.8µs（占 0.17%），`syncBeforeAppend` 的两次查询约
  30–50µs，其余为 SQLite 写事务提交/fsync。
- 在不改变“每次 `AddBlock` 返回即已持久化”语义的前提下，写入路径的加速空间是
  常数级（减少查询与提交次数），不是 100x。

### 3.4 Amdahl 上限与阶段 3 候选

| 路径                           |      当前 | 固定成本/不可约部分            |     理论上限 | 结论                                     |
| ------------------------------ | --------: | ------------------------------ | -----------: | ---------------------------------------- |
| `CLI lottery create`           |    17.5ms | 进程启动 12.2ms                |        ≈1.4x | 不做 100x 承诺；最多压缩启动与一次写事务 |
| `CLI blockchain verify`（10k） |    59.2ms | 启动 12.2ms + 载入/校验 38ms   |        ≈1.2x | 同上；载入优化可与 verify 共享           |
| `API lottery history`          |     381µs | SQLite 点查/分页约 27µs + JSON |        5–10x | 预编译语句/减少分配可做                  |
| `API voting results`（50/5k）  |     191ms | HTTP+JSON <1ms                 | **≈40–100x** | 合并为一次聚合查询；100x 目标路径        |
| `Voting GetResults`（100/20k） |    1.974s | 单次聚合查询约 20–30ms         | **≈70–100x** | 同上；候选批量读取进一步降低             |
| `Lottery ListMatching`（10k）  |    21.3ms | 若 FTS 可用，子毫秒级          | **≈20–200x** | 需先钉住 LIKE 语义；100x 目标路径        |
| `SelectWinners near-all`       |    30.4ms | 约 9.2 万次 SHA-256 + 取模     |       ≈6–15x | 去分配可做，达不到 100x                  |
| `Blockchain append`            |     465µs | 持久化提交                     |        ≈1.1x | 只能减少查询；批量提交需单独评审         |
| `Blockchain load`（10k）       |    38.0ms | 必须逐块校验                   |        ≈2–3x | 减少拷贝/分配，不做跳过校验              |
| VRF prove/verify               | 200/241µs | edwards25519 标量乘            |          ≈1x | 密码学常数，优化会改变协议假设           |

**阶段 3 的主攻顺序（暂定，门禁通过后才执行）：**

1. `GetResults` 批量化（算法 O(C×V) → O(V)）：先补“结果与逐候选人计数一致”的属性测试。
2. `ListMatching` 的 FTS5 trigram 加速（带 LIKE 回退与语义对照属性测试）：先证明等价。
3. `SelectWinners` 去 `big.Int` 分配（输出序列逐字节一致）。
4. SQLite 访问层减少往返（批量查询/预编译语句），以 pprof 证明收益。
5. 账本载入的去拷贝/分配（不跳过校验）。

## 4. 死代码与依赖分析摘要

完整清单、证据命令与三档分类见
[phase0-deadcode.md](phase0-deadcode.md)，判定标准沿用
[ablation.md](../ablation.md)：导出符号在 `internal/`、`cmd/`、`desktop/`、`e2e/` 的
非测试代码中是否有真实调用者。核心结论：**未用依赖 0 个**；函数级生产死代码只剩
`FixedWindowLimiter.Reset`（5 行）与 desktop `colonText`（4 行）；最大可评审项是
生产零引用的事件类型模型（326 行）与未接线的 i18n 语言文件功能（38 行）。

### 4.1 依赖

- 两个模块 `go mod tidy -diff` 均无差异；没有未使用到需要 tidy 的直接依赖。
- `github.com/spf13/pflag` 只在两个测试文件里直接使用（cobra 的间接依赖）；属于测试
  依赖，不是生产冗余。

### 4.2 候选分类（阶段 2 逐项复核）

| 类别                                    | 例子（需逐项确认）                                                               | 处理                              |
| --------------------------------------- | -------------------------------------------------------------------------------- | --------------------------------- |
| 确定安全（测试基础设施/无调用私有函数） | 仅测试使用的构造器、私有 helper                                                  | 删除或合并，跑全量测试            |
| 需评审（导出 API、事件 getter）         | `domain/events` 中无人读取的 getter、`NewCastVoteUseCaseWithoutTx`               | 查调用点/兼容性后决定             |
| 不可删（接口实现、桌面使用）            | `container.Services` 访问器、`api.Server.Services/MetricsHandler`、`events` 类型 | 保留；`deadcode` 对接口分发会误报 |

**规模判断：** 确定安全约 9 行，需评审约 427 行（生产代码的 0.9%），远低于 50%
（约 24.5k 行）。阶段 2 将删除全部有证据项，并把“剩余不可删原因”逐类列出；不会为了
达到比例删除可达功能或测试。

## 5. 门禁 0 验收

| 验收项           | 证据                                                           | 结论 |
| ---------------- | -------------------------------------------------------------- | ---- |
| 基线可重复运行   | 三次 benchmark 中位数稳定；行为门槛可复跑                      | 通过 |
| 指标可对比       | 数据集规模写入 benchmark 名；同命令同机；中位数与原始值留档    | 通过 |
| 失败可复现       | 临时 worktree 注入 `VRFVerify=false`，对应测试失败；恢复后通过 | 通过 |
| 行为基线齐备     | 测试/构建/关键路径/模块清单见第 2 节                           | 通过 |
| 性能基线齐备     | 负载、profiling、热点、吞吐/延迟/内存/CPU、Amdahl 见第 3 节    | 通过 |
| 依赖与死代码分析 | tidy 无差异；候选清单与三档分类见第 4 节                       | 通过 |
| 风险与回滚       | [risk-register.md](risk-register.md)                           | 通过 |

**门禁 0 判定：通过。** 允许进入阶段 1（属性测试与轻量不变量探索）。阶段 1 不修改
生产行为；任何性能优化必须等阶段 1 的安全网落地并通过门禁 1。

## 6. 补充记录（race 与后续更新）

### 6.1 根模块 race（2026-12-11）

```bash
CGO_ENABLED=1 GOMAXPROCS=8 go test -race -count=1 -p 2 ./...
# 40 个包中 38 个有测试的包全部 ok，2 个无测试文件（cmd/aurora、internal/domain/repoerr）；
# 无 FAIL、无 WARNING: DATA RACE
# real 1m55.766s
```

### 6.2 桌面 race

本次未执行完整 `just desktop-race`（CLI 注释记录约 19 分钟；本机 2GB 内存且共享）。
触及窗口/并发包时执行 `just desktop-race-window`（跳过本地截图草稿），结果写回本节。
不把未执行的 race 写成已通过。

### 6.3 更新规则

- 本报告中的数字只对第 1 节环境有效；阶段 3 优化后的对比必须附同机复跑数据。
- 阶段 1–5 追加的基线/证明/报告不覆盖本文件，而是各自新增文件并在本节链接。
