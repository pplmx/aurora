# 阶段 16：基准稳定性复验（headline 子集）

**日期：** 2026-12-12
**被测提交：** `33a83b52`（`main`；用 `git archive` 导出到 `/tmp/aurora-bench/head`，与测量时刻的 HEAD 逐字节一致）
**复验对象：** docs/quality 的 headline 数字：投票结果 107x/369x、100k 搜索 127–859x、10k 导入 5.5x、服务端 JSON、token 审计原子写
**未做：** 不跑全量 `just bench`；不改代码/测试/bench/共享文档；不提交、不推送。本文件是本任务唯一的仓库写入。
**原始产物：** `/tmp/aurora-bench/`：`raw/r1.log`、`raw/r2.log`、`raw/r3.log`、`raw/supp-*.log`、`load-samples.log`、`run-rounds.sh`、`parse.py`、`analyze.py`

## 1. 结论

先说明条件：本机不是空载专用机。整个测量窗口内有另一个仓库的基准任务持续占用 18–21 个核（见第 2 节），`load1` 在 6.4–47.8 之间。按 lead 的要求，**本文所有绝对值一律视为“负载下测得、与文档条件不可严格比较”**，不作为“稳定”的结论；可以判定的是同一次运行内、相邻调用之间的**比值**（FTS vs LIKE、旧代码 vs 新代码、baseline vs atomic），以及结构性证据（分配次数、提交次数、索引读取路径）。

| 声明                                                                      | 文档值（来源）                                 | 本机 3 轮结果                                                                                                      | 判定                                                                                   |
| ------------------------------------------------------------------------- | ---------------------------------------------- | ------------------------------------------------------------------------------------------------------------------ | -------------------------------------------------------------------------------------- |
| 投票结果 API                                                              | 191.2ms → 1.79ms，107x，load 10.7（phase3）    | 旧码 196.104/195.211/195.854ms；新码 1.596/1.585/1.610ms；配对比值 122.9/123.2/121.6x（中位 122.9x，极差 1.2%）    | **复现（方向与量级）**；比值比文档高 15%，新臂比文档低约 11%，都在共享机日间波动范围内 |
| 投票结果 repo                                                             | 1.974s → 5.34ms，369x，load 10.7（phase3）     | 旧码 2049.663/2073.835/2087.694ms；新码 5.361/5.352/5.328ms；配对比值 382.4/387.5/391.8x（中位 387.5x，极差 2.4%） | **复现**（+5%）                                                                        |
| 100k 搜索（token/NFT/oracle/sessions/candidates/voters × 3 种选择性词型） | 127–859x（phase6）                             | 125.7–857.1x（18 组同 run 配对；中位比值 129.2–834.2x）                                                            | **复现**                                                                               |
| 100k lottery 搜索 225x                                                    | 355.6ms → 1.583ms，224.7x（phase6）            | FTS 侧 1.608/1.624ms（两次补充测量，`ListMatching_100000`）；LIKE 355.6ms 来自阶段 5 记录，`bench/` 无配对 LIKE 臂 | **方向成立，比值不可独立复现**（缺配对臂）                                             |
| 10k 搜索 6–79x                                                            | 6–79x（phase6）                                | 6.0–77.7x（token/NFT 与文档逐项接近）                                                                              | **复现**                                                                               |
| 10k 导入 5.5x                                                             | 7.34s → 1.34s，约 5.5x（final-report/phase13） | 旧码 7566.3/7525.6/7642.1ms；新码 1464.3/1427.0/1446.4ms；配对比值 5.17/5.27/5.28x（中位 5.27x，极差 2.2%）        | **方向成立**（幅度 −4%）；文档的 1.34s 来自 ftsx harness，同机 bench 侧新臂为 1.45s    |
| 服务端 JSON（history/token balance/NFT list）                             | 380.9µs / 81.6µs / 174.0µs（phase0）           | 387.5 / 82.2 / 177.7µs（中位，+0.7%–+2.1%）；分配 76,843B/1110、13,842B/162、41,437B/691，与文档差 ≤1 次分配       | **复现**                                                                               |
| token 审计原子写                                                          | p50 −6.2%…−7.6%，均值 −6.3%…−8.2%（phase12）   | p50 −6.8%/−7.6%/−8.1%（中位 −7.6%）；均值 −7.9%/−17.8%/−8.5%                                                       | **复现**（方向 3 次一致；第 2 轮均值被 load 42 下的单次 fsync 抖动放大）               |

一句话：结构性比值全部复现，且 3 轮之间高度一致；绝对值的偏差可归因于共享机负载，不能据此声称“稳定”，需要按第 8 节协议在空载机复跑。两个例外要单独说明：lottery 100k 的 225x 缺少可复跑的配对 LIKE 臂；10k 导入的 5.5x 混用了两个不同 harness 的数字。

## 2. 环境与干扰

### 2.1 机器与软件

| 项目            | 值                                                                                                                      |
| --------------- | ----------------------------------------------------------------------------------------------------------------------- |
| 主机 / CPU      | AMD EPYC 7742 64-Core Processor，2 socket，`nproc=128`                                                                  |
| 内存            | 2003 GiB（`free -g`）。**文档口径不一致：** phase0-baseline.md 写“2,003 MiB”，phase7/13/14 报告写“2003 GiB”，实测为 GiB |
| 内核 / 文件系统 | Linux 5.15.0-191-generic x86_64；`/` 为 overlay，测量时余 57 GiB（用量 100%）；`/workspace` 为 xfs，95%                 |
| Go / 构建       | go1.27.4 linux/amd64；`CGO_ENABLED=0`；纯 Go `modernc.org/sqlite`                                                       |
| CPU 调频        | `scaling_governor=performance`（cpufreq 存在且非省电模式）                                                              |
| 被测提交        | `33a83b52`（HEAD，本地 `main`；测量时工作区有其他 agent 的未提交改动，见 2.3）                                          |
| 快照            | `git archive 33a83b52` → `/tmp/aurora-bench/head`；旧臂另见第 3.1 节                                                    |
| 计时口径        | 每个命令独立进程；`go test -c` 产物直接运行（不再经 `go test` 重建）；`-test.run '^$'`                                  |

### 2.2 外部干扰（关键条件）

测量窗口内存在与本仓库无关的基准任务，来源已用 `/proc/<pid>/cwd` 确认：

- `/workspace/orbix/internal/llama` 的 `llama.test -test.bench BenchmarkDecodeStepQuantized -benchtime=2s`：
  先是 `-count=3`，r2 中段起换成 `-count=5 -timeout=40m`，持续占用约 1,800–2,100% CPU（≈18–21 个核）；
  另有 `/tmp/orbix-p3-base/internal/llama` 的同一基准。
- 零星任务：`/workspace/x-blog` 的 nuxt build 与 pytest、`/workspace/llm` 的 pytest，以及另一个 Go 测试进程
  `properties.test`（仓库未核实）。这些都计入下面的 load，但不是本任务的测量负载。

5 秒采样（`load-samples.log`）给出的每轮负载：

| 轮次 | 时间窗（+08:00）  | load1 中位 | load1 最小 | load1 最大 | 主要干扰                                   |
| ---- | ----------------- | ---------: | ---------: | ---------: | ------------------------------------------ |
| r1   | 10:19:39–10:23:49 |      21.44 |       6.37 |      38.61 | orbix `-count=3`；其结束使 r1 末尾降到 6.4 |
| r2   | 10:23:49–10:28:06 |      23.09 |       6.66 |      43.75 | 低负载起步；r2 中段起 orbix `-count=5`     |
| r3   | 10:28:06–10:32:19 |      35.00 |      22.17 |      47.77 | orbix `-count=5` 持续                      |
| supp | 10:32:20–10:35:40 |      23.34 |      17.93 |      31.99 | 同上，补充测量                             |

各命令结束时的 `load1`：r1 21.99–34.57（另有 r1 末尾 oracle/voting 搜索结束时 6.37）；r2 6.66–43.75；r3 22.17–45.59（含轮次起止的 5 秒采样）。原始值在 `raw/r*.log` 的 `### exit=` 行与 `load-samples.log`。

**结论：** 按 lead 要求，这些是“负载下”的测量。文档的条件是 phase0 load 8.8–16.5、phase6 约 5–20、phase14 2–18；本机中位 21–35、峰值 47.8，严格来说**绝对值不可比**。比值（同一进程内或相邻两次调用）不受绝对负载左右，见第 4、5 节。

### 2.3 工作区状态

测量时 `/workspace/aurora` 工作区有**其他 agent 的未提交改动**（`cmd/aurora/cmd/`、`config/`、`docs/api.md`、
`internal/config/`、`internal/domain/token/`、`internal/infra/sqlite/lottery.go` 等）与未跟踪文件
（`docs/quality/phase16-audit-config.md` 等）。这些不是本任务的改动，也没有进入任何测量：所有测量都从
`git archive 33a83b52` 的快照二进制运行，仓库 HEAD 在测量前后均为 `33a83b52`。

## 3. 方法

### 3.1 代码快照与旧臂

新旧对比必须“两边在同样条件下跑”（全局测量规则），因此旧臂不引用历史表格，而是在本机用同版本 Go 编译：

| 臂         | 提交       | 用途                                                | 为什么是它                                                                                                                                                                 |
| ---------- | ---------- | --------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 新（head） | `33a83b52` | 全部当前指标                                        | 被测提交                                                                                                                                                                   |
| 投票旧     | `6cde8357` | `APIVotingResults`、`VotingRepository/GetResults_*` | `dfda49fe`（投票索引化）的父提交，phase3 的“优化前”                                                                                                                        |
| 导入旧     | `46689fab` | `LotteryImportEndToEnd/10000`、`/1000`              | phase7 的导入基准提交；比 `7c0394ea` 多出的只是 `bench/import_bench_test.go` 与测试/文档，抽奖导入生产路径与 `7c0394ea` 相同（`git diff 7c0394ea 46689fab --stat` 已核对） |

```bash
cd /workspace/aurora
git archive 33a83b52 | tar -x -C /tmp/aurora-bench/head
git archive 6cde8357 | tar -x -C /tmp/aurora-bench/voting-old
git archive 46689fab | tar -x -C /tmp/aurora-bench/import-old
(cd /tmp/aurora-bench/head      && CGO_ENABLED=0 go test -c -o /tmp/aurora-bench/bin/bench-head.test ./bench/)
(cd /tmp/aurora-bench/voting-old && CGO_ENABLED=0 go test -c -o /tmp/aurora-bench/bin/bench-voting-old.test ./bench/)
(cd /tmp/aurora-bench/import-old && CGO_ENABLED=0 go test -c -o /tmp/aurora-bench/bin/bench-import-old.test ./bench/)
```

### 3.2 运行命令

每个指标的命令如下（均为 `go test -c` 产物的直接参数；`-test.benchtime` 与文档口径一致）：

| 指标                     | 二进制            | 参数                                                                                                                             |
| ------------------------ | ----------------- | -------------------------------------------------------------------------------------------------------------------------------- |
| 投票 API                 | voting-old / head | `-test.run '^$' -test.bench '^BenchmarkAPIVotingResults$' -test.benchtime=1s`                                                    |
| 投票 repo                | voting-old / head | `-test.run '^$' -test.bench '^BenchmarkVotingRepository$' -test.benchtime=1s`                                                    |
| 导入 10k/1k              | import-old / head | `-test.run '^$' -test.bench '^BenchmarkLotteryImportEndToEnd$' -test.benchtime=2x`                                               |
| 搜索（token）            | head              | `-test.run '^$' -test.bench '^BenchmarkTokenSearchIndex$' -test.benchtime=1s`                                                    |
| 搜索（NFT）              | head              | `-test.run '^$' -test.bench '^BenchmarkNFTSearchIndex$' -test.benchtime=1s`                                                      |
| 搜索（oracle/voting）    | head              | `-test.run '^$' -test.bench '^BenchmarkOracleVotingSearchIndex$' -test.benchtime=1s`                                             |
| token 审计               | head              | `-test.run '^$' -test.bench '^BenchmarkTokenWriteAudit$' -test.benchtime=2s`                                                     |
| 服务端 JSON              | head              | `-test.run '^$' -test.bench '^(BenchmarkAPILotteryHistory|BenchmarkAPITokenBalance|BenchmarkAPINFTList)$' -test.benchtime=1s`    |
| repo 分项（补充）        | head              | `-test.run '^$' -test.bench '^(BenchmarkLotteryRepository|BenchmarkTokenRepository|BenchmarkNFTRepository)$' -test.benchtime=1s` |
| lottery FTS 100k（补充） | head              | `-test.run '^$' -test.bench 'BenchmarkLotteryRepository/(ListMatching_100000|ListMatchingDense_10000)' -test.benchtime=1s`       |
| API 分配（补充）         | head              | 同“服务端 JSON”，加 `-test.benchmem`                                                                                             |
| 审计单臂（补充）         | head              | `-test.run '^$' -test.bench 'BenchmarkTokenWriteAudit/(atomic_in_tx|baseline_post_commit)' -test.benchtime=2s`                   |

3 轮交错：`run-rounds.sh` 每轮把全部指标跑一遍，轮内旧/新臂相邻，轮间**改变顺序**（r1 投票→导入→审计→API→搜索；
r2 搜索→API→审计→导入→投票；r3 投票→搜索→导入→投票→搜索→审计→搜索→API），以抵消“轮内越往后越热”的顺序效应。
每轮一个全新进程，`-count` 固定为 1；每 5 秒采样 `/proc/loadavg`。

### 3.3 为什么不用 `-benchtime=1x`

搜索类基准的 FTS 侧是亚毫秒级。用 `-benchtime=1x` 单次计时时，token 100k 单匹配测得 1.45ms；同一命令改用
`-benchtime=1s`（约 2,000 次迭代）后为 0.57ms，差 2.5 倍。单次迭代把首次 prepare、页面冷启动和调度抖动都算进去，
会系统性抬高 FTS 时间、压低倍数。因此本轮搜索/API/投票一律 1s，导入 2x（单次导入 1.4–7.6s，2 次已足够），
审计 2s（与 phase12 文档一致）。这也是后面“可复现性问题”里的一条方法建议。

## 4. 数据

### 4.1 投票结果（旧/新配对）

| 轮次 |    旧 API |  新 API | API 倍数 |    旧 repo | 新 repo | repo 倍数 | 命令结束 load1 |
| ---- | --------: | ------: | -------: | ---------: | ------: | --------: | -------------- |
| r1   | 196.104ms | 1.596ms |   122.9x | 2049.663ms | 5.361ms |    382.4x | 22.8–28.5      |
| r2   | 195.211ms | 1.585ms |   123.2x | 2073.835ms | 5.352ms |    387.5x | 37.5–38.7      |
| r3   | 195.854ms | 1.610ms |   121.6x | 2087.694ms | 5.328ms |    391.8x | 39.3–45.6      |
| 中位 | 195.854ms | 1.596ms |   122.9x | 2073.835ms | 5.352ms |    387.5x | —              |
| 文档 |   191.2ms |  1.79ms |     107x |     1.974s |  5.34ms |      369x | load 10.7      |

- 比值极差：API 1.2%，repo 2.4%；旧/新两侧的绝对值极差分别为 0.5% 和 1.6%。
- 未优化路径的对照：`CountVotesBySession` 旧 20.29/20.73/20.99ms、新 19.96/20.64/20.80ms（约 1.0x），
  说明 3 轮里发生变化的只有被优化的聚合路径，而不是整机性能。
- 文档 phase3 说 `dfda49fe` 之后 `internal/app/votingapp`、`internal/api/handler`、`internal/infra/sqlite/voting.go`
  再无生产改动（`git log dfda49fe..HEAD --` 只命中测试/注释与搜索索引提交），因此新臂 1.79ms → 1.60ms 的差异是
  测量条件，不是代码变化。

### 4.2 10k / 1k 导入（旧/新配对）

| 轮次 |   旧 10k |   新 10k | 10k 倍数 |   旧 1k |        新 1k |  1k 倍数 | 命令结束 load1 |
| ---- | -------: | -------: | -------: | ------: | -----------: | -------: | -------------- |
| r1   | 7566.3ms | 1464.3ms |    5.17x | 712.0ms |      119.2ms |    5.97x | 30.7–34.6      |
| r2   | 7525.6ms | 1427.0ms |    5.27x | 721.0ms |      117.8ms |    6.12x | 35.6–37.1      |
| r3   | 7642.1ms | 1446.4ms |    5.28x | 747.4ms |      115.4ms |    6.48x | 42.6–43.8      |
| 中位 | 7566.3ms | 1446.4ms |    5.27x | 721.0ms |      117.8ms |    6.12x | —              |
| 文档 |    7.34s |    1.34s |     5.5x |  0.704s | 0.111–0.114s | 6.2–6.3x | load 5–20      |

- 旧臂 7.53–7.64s 与 phase7 的 7.242s/7.341s 相差 +2.5%–5.5%；新臂 1.427–1.464s 与 phase11 的 1.432–1.501s 一致，
  但比 final-report 的 1.339s 高 7–9%。后者来自 phase13 的 ftsx harness（见 7.2），不是 `bench/` 的同一条命令。
- 库大小：新臂 10k 每操作 20,572 KiB，旧臂 20,456 KiB，与 phase7 的 20,448 KiB 同量级（FTS 写放大本来就存在）。

### 4.3 100k 搜索（同一 run 内 FTS 与 raw LIKE 配对，limit 20）

FTS / LIKE 为中位绝对值（3 轮）；“r1/r2/r3”是三轮各自算出的倍数；“文档”是 phase6 §3.2–3.3 的倍数。

| 表面       | 词型      |     FTS |     LIKE |     r1 |     r2 |     r3 | 中位倍数 | 文档倍数 |
| ---------- | --------- | ------: | -------: | -----: | -----: | -----: | -------: | -------: |
| token      | 单匹配 id | 580.7µs | 150.89ms | 260.9x | 261.2x | 259.8x |   260.9x |     259x |
| token      | 名称      | 471.7µs | 136.63ms | 289.6x | 290.3x | 262.9x |   289.6x |     297x |
| token      | 三字词    | 184.4µs | 137.86ms | 738.8x | 770.3x | 662.5x |   738.8x |     744x |
| NFT        | 单匹配 id | 502.5µs |  65.37ms | 125.7x | 129.2x | 131.5x |   129.2x |     127x |
| NFT        | 名称      | 400.0µs |  61.41ms | 149.6x | 154.5x | 152.4x |   152.4x |     155x |
| NFT        | 三字词    | 161.1µs |  60.16ms | 379.1x | 373.5x | 376.3x |   376.3x |     383x |
| oracle     | 单匹配    | 580.9µs | 169.60ms | 293.5x | 291.0x | 293.5x |   293.5x |     295x |
| oracle     | 名称      | 490.2µs | 164.88ms | 332.8x | 336.4x | 339.8x |   336.4x |     334x |
| oracle     | 三字词    | 194.1µs | 163.12ms | 834.2x | 857.1x | 731.2x |   834.2x |     859x |
| sessions   | 单匹配    | 661.1µs | 145.85ms | 218.9x | 219.9x | 220.6x |   219.9x |     224x |
| sessions   | 名称      | 491.4µs | 137.04ms | 279.5x | 278.9x | 280.8x |   279.5x |     281x |
| sessions   | 三字词    | 194.2µs | 138.44ms | 710.4x | 714.9x | 712.7x |   712.7x |     723x |
| candidates | 单匹配    | 652.0µs | 171.40ms | 263.9x | 264.7x | 262.9x |   263.9x |     268x |
| candidates | 名称      | 485.0µs | 159.64ms | 330.6x | 328.3x | 335.7x |   330.6x |     327x |
| candidates | 三字词    | 199.9µs | 159.87ms | 799.1x | 805.0x | 799.6x |   799.6x |     794x |
| voters     | 单匹配    | 731.1µs | 121.49ms | 168.1x | 164.2x | 167.2x |   167.2x |     163x |
| voters     | 名称      | 510.9µs | 111.29ms | 215.2x | 220.7x | 217.8x |   217.8x |     215x |
| voters     | 三字词    | 185.7µs | 112.05ms | 594.4x | 603.0x | 603.5x |   603.0x |     594x |

- 18 组选择性词全部落在 125.7–857.1x，与文档的 127–859x 一致；单组极差 0.5%–15.1%，其中
  三字词组（token 14.6%、oracle 15.1%）最大，因为 FTS 侧只有约 0.16–0.20ms，绝对值更易受调度影响。
- 密集词（匹配大部分行）是刻意回退：6 个表面 FTS 343–653µs、LIKE 99–144µs，比值 0.2–0.4x，
  与 phase6 §3.4 的 0.22–0.39x 一致；这些词本来就不是 100x 的适用面。

### 4.4 10k 搜索

| 表面       | 单匹配 |  名称 | 三字词 | 文档（有对应项时）    |
| ---------- | -----: | ----: | -----: | --------------------- |
| token      |  16.8x | 30.7x |  68.9x | 16.4x / 30.8x / 73.1x |
| NFT        |   6.0x | 12.2x |  32.8x | 6.0x / 12.3x / 34.1x  |
| oracle     |  29.1x | 32.9x |  77.7x | —                     |
| sessions   |  10.7x | 20.5x |  62.4x | —                     |
| candidates |  26.0x | 32.0x |  74.4x | —                     |
| voters     |   8.6x | 22.3x |  54.8x | —                     |

整体 6.0–77.7x，与 phase6 的“10k 只有 6–79x”一致。它支持 phase6 的结论边界：倍数由数据集规模决定，
FTS 近似常数（0.15–0.75ms）、LIKE 随行数线性增长，不能把 100k 的倍数写成 10k 的性质。

### 4.5 服务端 JSON（REST 端到端）

| 指标                                |      r1 |      r2 |      r3 |    中位 |      文档 | 相对文档 | 分配（本机）            | 分配（文档）        |
| ----------------------------------- | ------: | ------: | ------: | ------: | --------: | -------: | ----------------------- | ------------------- |
| `APILotteryHistory`（10k，第 1 页） | 387.5µs | 388.2µs | 373.4µs | 387.5µs | 380.869µs |    +1.7% | 76,843 B / 1,110 allocs | 77 KB / 1111 allocs |
| `APITokenBalance`（10k 账户）       |  83.2µs |  80.5µs |  82.2µs |  82.2µs |  81.598µs |    +0.7% | 13,842 B / 162 allocs   | 14 KB / 162 allocs  |
| `APINFTList`（10k，第 1 页）        | 177.7µs | 182.4µs | 174.5µs | 177.7µs | 174.030µs |    +2.1% | 41,437 B / 691 allocs   | 41 KB / 691 allocs  |

补充测量把 API 时间拆成“repo 读取 + HTTP/JSON”（补充轮 load 23.3）：

| API             | API 中位 |                           repo 读取（同机补充） | 差（HTTP+JSON） | 文档口径                                    |
| --------------- | -------: | ----------------------------------------------: | --------------: | ------------------------------------------- |
| lottery history |  387.5µs | 261.3µs（`LotteryRepository/ListPage20_10000`） |         126.2µs | phase0/3 写“SQLite 点查/分页约 27µs + JSON” |
| token balance   |   82.2µs |    18.3µs（`TokenRepository/GetBalance_10000`） |          63.9µs | phase3 写“17.7µs 点查 + 中间件/JSON”        |
| NFT list        |  177.7µs |      98.6µs（`NFTRepository/ListPage20_10000`） |          79.1µs | —                                           |

token/NFT 的分项与文档一致；lottery history 的“27µs”与 bench 里的 261µs 页查询相差约 10 倍（见 7.6）。

### 4.6 token 审计原子写（同一 run 内 baseline vs atomic）

| 轮次                 | baseline 均值 |  baseline p50 |   atomic 均值 |    atomic p50 |      均值差 |      p50 差 | 命令结束 load1 |
| -------------------- | ------------: | ------------: | ------------: | ------------: | ----------: | ----------: | -------------- |
| r1                   |       683.1µs |       621.0µs |       629.1µs |       578.6µs |       −7.9% |       −6.8% | 32.8           |
| r2                   |       791.3µs |       627.0µs |       650.8µs |       579.3µs |      −17.8% |       −7.6% | 37.9           |
| r3                   |       682.5µs |       610.7µs |       624.8µs |       561.1µs |       −8.5% |       −8.1% | 42.2           |
| 文档（3 次独立运行） | 664.2–684.0µs | 601.3–620.7µs | 609.8–641.2µs | 557.5–575.8µs | −6.3%…−8.2% | −6.2%…−7.6% | load 7.5–9.1   |

- p50 比值中位 0.924（三轮 0.919/0.924/0.919，极差 1.4%）；均值比值中位 0.915，但 r2 的 baseline 均值
  被一次 fsync 抖动抬高到 791µs，说明均值不是稳定统计量，结论应看 p50 与同轮比值。
- 顺序偏差对照：把两个变体分别**单独**在独立进程里跑（顺序反转，先 atomic）：atomic 637.6µs / p50 577.9µs，
  baseline 671.8µs / p50 609.7µs（−5.1% / −5.2%，load 20–21）。方向不变，说明固定的 baseline→atomic 顺序
  不是唯一原因；但严格 A/B 仍应双向各跑一次（见第 8 节）。

### 4.7 绝对值的轮间漂移（用于说明“不是稳定结论”）

| 指标                   |       r1 |       r2 |       r3 | 极差 / 中位 |
| ---------------------- | -------: | -------: | -------: | ----------: |
| token 100k FTS 单匹配  |  573.5µs |  581.6µs |  580.7µs |        1.4% |
| token 100k LIKE 单匹配 | 149.61ms | 151.90ms | 150.89ms |        1.5% |
| NFT 100k LIKE 单匹配   |  61.62ms |  65.37ms |  66.08ms |        7.3% |
| `APILotteryHistory`    |  387.5µs |  388.2µs |  373.4µs |        4.0% |
| 导入新臂 10k           | 1464.3ms | 1427.0ms | 1446.4ms |        2.6% |
| 投票新 API             |  1.596ms |  1.585ms |  1.610ms |        1.6% |
| 投票旧 API             |  196.1ms |  195.2ms |  195.9ms |        0.5% |

本机 128 核下，load 21–48 对单线程为主的基准影响有限（除 fsync 相关项），但这只是这一次采样的事实，
不构成“稳定”的证明；文档条件与这里不同，绝对值差异（如导入 +8%）也主要来自条件而不是代码。

### 4.8 低负载 smoke（load ≈ 8，单次、短窗口）

10:40 外部 orbix 任务结束后补跑一次短 smoke（`load1` 7.5–8.5，落在文档 5–20 的区间内）。只用于检查
“轮次里的比值是否被外部负载扭曲”，**单次运行，不作为稳定性结论**：

| 指标                   |           旧臂 |  新臂 / FTS |                    倍数 |
| ---------------------- | -------------: | ----------: | ----------------------: |
| 投票 API               |      189.623ms |     1.554ms |                  122.0x |
| 投票 repo `GetResults` |     2025.201ms |     5.235ms |                  386.9x |
| token 100k 单匹配      | LIKE 144.194ms | FTS 562.6µs |                  256.2x |
| `APILotteryHistory`    |              — |     378.8µs | 文档 380.869µs（−0.5%） |

- 与 3 轮（load 21–48）的 122.9x / 387.5x / 260.9x 相差 <2%，说明前面轮次的比值不是外部负载造成的；
- 同一 smoke 里 `CountVotesBySession` 旧/新分别为 19.983ms / 19.983ms，仍保持 1.0x 对照；
- `APILotteryHistory` 在低负载下与文档相差 −0.5%，与第 4.5 节轮次的 +1.7% 同量级，进一步支持“服务端 JSON
  的时间差异来自负载，而非代码”。

## 5. 逐项判定

1. **投票结果 API 107x：复现。** 旧臂 195–196ms 与文档 191.2ms 相差 +2%；新臂 1.585–1.610ms 比文档 1.79ms
   低约 11%；配对比值 121.6–123.2x，高于文档 107x 但同为“约两个数量级”。结构原因（把每候选人一次
   `CountVotesBySession` 的 O(C×V) 扫描换成一次覆盖索引读）在源码与 `CountVotesBySession` 对照中成立。
   文档 load 106–139 的复跑给出 94–96x，与本机 122x 的差异说明该比值对负载/机器条件有 20–30% 量级的敏感度，
   但“≥100x 且来自索引而非缓存”这一方向成立。
2. **投票结果 repo 369x：复现。** 2049.7–2087.7ms → 5.328–5.361ms，387.5x（中位），比文档 369x 高 5%，
   3 轮极差 2.4%。这是本轮最稳的 headline 数字。
3. **100k 搜索 127–859x：复现。** 18 个可配对表面/词型组合全部复现（125.7–857.1x），单组极差 0.5%–15.1%；
   倍数主要由 LIKE 全表扫描的线性成本决定，FTS 侧近似常数。**lottery 的 225x 是例外**：`bench/` 里只有
   FTS 侧（`ListMatching_100000`，1.608–1.624ms，与文档 1.583ms 一致），没有 raw LIKE 臂；文档自己也写明
   “旧 LIKE 数取自阶段 5 同机配对记录”，因此该项只能判“方向成立、比值不可独立复现”。
4. **10k 搜索 6–79x：复现。** 6.0–77.7x；token/NFT 与文档逐项差 ≤5.7%。这条是“100x 只在 100k 规模成立”
   的边界证据，复验支持该边界。
5. **10k 导入 5.5x：方向成立，幅度略低。** 同机 bench 配对为 5.17–5.28x（中位 5.27x，极差 2.2%）；
   文档 5.5x 的分子 7.34s 来自 `bench/`（phase7），分母 1.34s 来自 ftsx harness（phase13 §4.1 / final-report §4
   的 1.339s），两者不是同一条命令。同 harness 的 bench 新臂在本机为 1.446s（phase11 文档为 1.432–1.501s），
   即“提交次数 10,000→20 + 并行校验 + 批量 FTS 索引”的结构性收益成立，但严格复现 5.5x 需要同 harness 复跑。
6. **服务端 JSON：复现。** 三个 API 的中位时间与文档差 +0.7%–+2.1%，分配字节/次数与文档在 ±1 次分配内（1110 vs 1111）。
   这组数受负载影响最小（load 22–36），且分配是结构性指标，不随负载变化。
7. **token 审计原子写：复现。** p50 差值 −6.8%/−7.6%/−8.1%，中位 −7.6%，落在文档 −6.2%…−7.6% 内；均值在
   r2 因一次 fsync 抖动到 −17.8%，不作为判据。单臂反转顺序复核方向不变（−5.2% p50）。
8. **不属于 headline 的 207k 导入 3.77x 未复验：** 它依赖 `/tmp/aurora-fts-extreme` 的外部 harness 与 69.9s
   旧臂，超出本次“headline 子集”的范围；见第 9 节。

## 6. 结构决定的数 vs 计算/IO 决定的数

| 数字                          | 类型                                                                       | 本机证据                                                                      | 负载敏感度                                               |
| ----------------------------- | -------------------------------------------------------------------------- | ----------------------------------------------------------------------------- | -------------------------------------------------------- |
| 投票 API 107x / repo 369x     | 结构：O(C×V) 逐候选人扫描 → 一次覆盖索引读                                 | 3 轮配对 121.6–123.2x / 382.4–391.8x；未改的 `CountVotesBySession` 保持 ~1.0x | 比值中低；绝对时间中等（旧臂在新臂之外多出的扫描被消除） |
| 100k 搜索 127–859x            | 结构：trigram 候选 rowid + LIMIT + LIKE 重检 vs 全表 LIKE                  | 18 组配对，单组极差 0.5%–15.1%；10k 只有 6–78x                                | 比值低（同 run 配对）；LIKE 绝对值随数据规模线性         |
| 10k 导入 5.5x                 | 结构（提交 10k→20、并行校验、批量 FTS 索引）+ 计算/IO（VRF verify、fsync） | 5.17–5.28x；旧臂 7.53–7.64s、新臂 1.43–1.46s                                  | 比值低；绝对值对 fsync/负载敏感（本机比文档 +8%）        |
| token 审计原子写              | 结构：一次提交 vs 两次提交（业务事务 + 审计 autocommit）                   | p50 比值 0.919–0.924；均值受单次 fsync 放大                                   | p50 低；均值高                                           |
| 服务端 JSON                   | 结构（分配次数/字节固定）+ 计算（序列化、HTTP）                            | 分配逐项相同；时间 +0.7%–+2.1%                                                | 时间中等；分配不随负载变                                 |
| `CountVotesBySession`（对照） | 结构：未被优化                                                             | 旧 20.3–21.0ms，新 19.96–20.80ms                                              | 低；它的“不变”证明变化只发生在被优化路径                 |

判据：结构决定的数应当稳定（比值、分配次数、提交次数、路径选择）；计算/IO 决定的数会漂（绝对 µs/ms）。
本文把比值当作可判定的证据，把绝对值当作带条件的观测。**没有把“本机 3 轮绝对值相近”写成“稳定”**：
绝对值只覆盖一次 13 分钟的窗口，且共享机条件与文档不同。

## 7. 可复现性问题

1. **共享机外部负载（首要问题）。** 测量窗口内 `/workspace/orbix` 的 `BenchmarkDecodeStepQuantized`
   持续占 18–21 核，`load1` 6.4–47.8，而文档条件是 5–20（phase6）与 8.8–16.5（phase0）。按 lead 要求，
   所有绝对值标注“负载下、不可比”；比值仍可判定，但严格稳定性结论必须换空载机。
2. **10k 导入的 5.5x 混用了两个 harness。** 7.34s 来自 `bench/import_bench_test.go`（phase7，进程内
   `ImportRecords` 端到端）；1.34s 来自 `/tmp/aurora-fts-extreme` 的 `ftsx`（phase13 §3.1 声明计时口径与
   bench 端到端一致，但二进制、数据集生成与进程外壳不同）。同 harness 的 bench 配对是 5.27x；严格复现
   5.5x 应固定一个 harness 重跑两侧。final-report §4 的 1.339s 与 phase13 的 1,347.2ms 是 ftsx 数，不是 bench 数。
3. **lottery 100k 搜索 225x 没有配对臂。** `bench/` 只有 `BenchmarkLotteryRepository/ListMatching_100000`
   （FTS 侧），没有 raw LIKE 子基准；文档的 355.6ms 取自阶段 5 记录。本机复现了 FTS 侧（1.608–1.624ms），
   但无法用一条命令复算 224.7x。若要让该数可审计，需要把 LIKE 臂补进 bench（本轮不改 bench）。
4. **`-benchtime=1x` 会系统性抬高 FTS 时间。** token 100k 单匹配：1x 为 1.45ms，1s 为 0.57ms（2.5 倍差）。
   搜索类结论必须用 ≥1s 的 benchtime；文档的 FTS 绝对值（0.564ms 等）与 1s 口径一致，说明文档大概率没有踩这个坑（[INFERENCE]），
   但后续复跑者容易踩。
5. **phase0 的内存单位写错。** phase0-baseline.md 写“内存 2,003 MiB”，实测 `free -g` 为 2003 GiB，
   phase7/13/14 报告也写 2003 GiB。不影响基准结论，但会让复跑者误判机器条件。
6. **lottery history 的固定成本分解与 bench 不一致。** phase0 §5 / phase3 §5 写“API lottery history 381µs =
   SQLite 点查/分页约 27µs + JSON”；本机 bench 的 `LotteryRepository/ListPage20_10000` 为 261.3µs（文档
   phase0 的 271.7µs），API 与其差约 126µs。[INFERENCE] 27µs 更接近点查（如 `OracleRepository/Latest_100000` 的 26.5µs），
   不适用于 20 行分页查询。结论“JSON 占比小”方向可能仍对，但该行的算术不成立。
7. **token 审计的 A/B 顺序固定。** 基准先跑 baseline、再跑 atomic，且两者共享同一进程；本机用单臂反转顺序
   复核（atomic 先跑）仍快 5.2%，所以不是纯顺序效应，但严格信号应双向各跑一次或交替进程。
8. **导入数据集每次进程重新生成。** `buildImportBenchDataset` 用生产 `DrawWinners`（crypto/rand 生成 Ed25519
   密钥），记录 id/公钥每次不同；条数与形状固定，计时可比，但数据库不能逐字节对照。文档已说明这一点。
9. **Go 基准的 `ns/op` 是迭代均值，两侧置信度不对称。** 1s benchtime 下 FTS 侧有数千次迭代，LIKE 侧只有
   6–19 次；比值主要由 LIKE 的少数迭代决定。3 轮独立进程的中位数部分缓解了这一点，但单次运行不足以判定。
10. **207k/72k/59.5k 的大语料导入与 207k 搜索未复验。** 它们依赖外部 ftsx harness 与大语料（/tmp 中仍保留
    616MB），不在本次 headline 子集内；本轮只覆盖 `bench/` 可一条命令复跑的部分。

## 8. 稳定机器复跑协议（建议）

1. **机器窗口。** 专用机，或至少连续 10 分钟 `load1 < nproc × 5%`（本机即 <6.4），且 `ps -eo pcpu,args
   --sort=-pcpu` 前几名没有其他基准；记录 `uptime`、`nproc`、CPU 型号、内核、Go 版本、`scaling_governor`、
   `/tmp` 余量（导入类需 ≥20 GiB）。
2. **代码固定。** `git archive <sha> | tar -x -C /tmp/<name>` 快照，避免共享工作区里其他 agent 的未提交改动；
   旧臂也取对应父提交（投票 `6cde8357`、导入 `46689fab`），并核对父提交与目标提交之间生产代码无差异。
3. **二进制固定。** `CGO_ENABLED=0 go test -c -o .../bench.test ./bench/`，3 轮复用同一个二进制；直接运行
   测试二进制，不要再经 `go test` 触发重建。
4. **参数。** 搜索/API/投票 `-benchtime=1s`（禁止 1x 用于亚毫秒指标）；导入 `-benchtime=2x`（或 3x）；
   审计 `-benchtime=2s`；`-count=1`，每个命令独立进程；旧/新臂用同一组参数与同一数据集规模。
5. **交错。** 至少 3 轮，轮内旧/新相邻，轮间轮换顺序；每轮开始/结束记录 `load1/5/15`，每 5 秒采样一次
   `/proc/loadavg`。
6. **判定。** 以轮内配对比值为主：3 轮方向一致且比值极差 <5% 可判“复现”；极差 5–20% 判“方向成立”；
   绝对值只在同机同条件的配对里使用，跨日/跨负载的绝对值不比较。结构类指标（分配次数、提交次数、路径）
   与时间分开报告。
7. **A/B 类（审计、旧/新代码）双向。** 先 A 后 B 与先 B 后 A 各一次，或用交替进程，避免固定顺序与 fsync
   抖动带来的偏差；均值与 p50 同时报告，判据用 p50。
8. **产物。** 原始 stdout 存 `/tmp/<task>/raw/`，保留命令、`### exit=` 与 load 行；用脚本（如本任务的
   `parse.py`/`analyze.py`）生成表，不手工抄数。

## 9. 未覆盖与限制

- **未跑全量 `just bench`**：只选 headline 子集；CLI、blockchain、domain、其余 repo 指标未测。
- **绝对值不可比**：全部在共享机 load 21–48（峰值 47.8）下测得，文档条件为 load 2–20；按 lead 要求不据此
  声称稳定。比值的 3 轮一致性只是“在本窗口内一致”，不等于跨机稳定。
- **未复验 207k 导入 3.77x、72k/59.5k 导入、207k 搜索 267–689x**：需要外部 ftsx harness 与大语料，
  不在 headline 子集。
- **lottery 100k 搜索缺 LIKE 臂**：只能复现 FTS 侧，比值不可独立复算。
- **10k 导入的 1.34s 与 7.34s 不同 harness**：5.5x 只能判“方向成立”，不能判“精确复现”。
- **token 审计 A/B 顺序固定**：已用单臂反转复核，但未做严格的随机化/双向完整轮次。
- **低负载 smoke 只有 1 次、约 12 秒**：它只覆盖 3 个指标，不能替代 3 轮协议，也不作为稳定性结论。
- **未跑正确性/回归测试**：本任务只做基准复验，不重复 `just verify`/`just race`；阶段 0–15 的正确性证据
  不在本报告范围内。

## 10. 原始产物与复跑

- 快照：`/tmp/aurora-bench/head`（`33a83b52`）、`voting-old`（`6cde8357`）、`import-old`（`46689fab`）
- 二进制：`/tmp/aurora-bench/bin/bench-{head,voting-old,import-old}.test`
- 原始日志：`/tmp/aurora-bench/raw/r1.log`、`r2.log`、`r3.log`、`supp-*.log`（含低负载 smoke
  `supp-smoke-lowload.log`）；负载采样 `/tmp/aurora-bench/load-samples.log`
- 脚本：`/tmp/aurora-bench/run-rounds.sh`（3 轮编排）、`parse.py`（解析原始日志）、`analyze.py`（中位/极差/倍数）
- 复跑（单次示例）：

```bash
cd /workspace/aurora
git archive 33a83b52 | tar -x -C /tmp/aurora-bench/head
(cd /tmp/aurora-bench/head && CGO_ENABLED=0 go test -c -o /tmp/aurora-bench/bin/bench-head.test ./bench/)
/tmp/aurora-bench/bin/bench-head.test -test.run '^$' \
  -test.bench '^BenchmarkTokenSearchIndex$' -test.benchtime=1s
/tmp/aurora-bench/bin/bench-head.test -test.run '^$' \
  -test.bench '^(BenchmarkAPILotteryHistory|BenchmarkAPITokenBalance|BenchmarkAPINFTList)$' -test.benchtime=1s -test.benchmem
```

- 清理：`/tmp/aurora-bench/` 可在交付后删除；仓库内不保留任何原始产物。
