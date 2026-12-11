# 阶段 7：抽奖导入与 FTS5 写放大基准

**日期：** 2026-12-11
**测量代码：** `bench/import_bench_test.go`（本任务新增；未改生产代码）
**测量提交：** `7c0394ea`（任务分配时的 HEAD）。测量期间 `main` 由其他协作任务前进到 `929872af`；`git diff 7c0394ea..929872af -- internal/infra/sqlite/lottery.go internal/app/lotteryapp internal/domain/lottery` 为空，抽奖写路径与测量基线相同。
**环境：** AMD EPYC 7742（`nproc=128`），内存 2003 GiB，Linux 5.15 x86_64；Go 1.27.4，`CGO_ENABLED=0`，`modernc.org/sqlite v1.62.0`；`/workspace` 为 xfs，临时库在 `/tmp`（overlay）。共享机器，11 次运行的 load average 见第 3.3 节。
**结论先行：** 当前导入路径没有单一瓶颈。10k 条约 7.24 s；写路径占 54.3%，其中每记录事务提交 21.1%、FTS5 三角索引写放大 28.8%；`VerifyRecord` 占 33.7%。批处理（未实现）预计把导入降到约 4.9–5.1 s。

## 1. 结论

1. `lotteryapp.ImportRecords` 对每条记录依次执行 `Validate` → `VerifyRecord` → `GetByID`
   冲突检查 → `repo.Save`（`internal/app/lotteryapp/portability.go:279`）。SQLite 仓储的
   `Save` 每条记录 `Begin` + `Commit` 一次（`internal/infra/sqlite/lottery.go:177`），
   没有批量或整导入事务路径。`lottery.Repository` 接口
   （`internal/domain/lottery/repo.go:3`）没有批量方法；具体类型上的
   `WithTx`/`WithTransaction` 未被导入路径使用。
2. 10,000 条导入：**7.242 s**（3 次迭代均值，1,381 records/s，724 µs/record）。
   1,000 条：**0.704 s**（1,420 records/s，704 µs/record，复测 B；九次 1x 运行中位数
   0.702 s）。
3. 写路径（`repo.Save` 循环，10k）3.931 s，占导入 54.3%，可分解为：
    - 每记录事务提交的固定开销 **1.530 s（导入的 21.1%）**，约 153 µs/record；
    - FTS5 三角索引写放大 **2.088 s（28.8%）**，其中事务内 CPU 约 1.385 s（19.1%），
      其余约 0.703 s（9.7%）是每次提交为更大的 WAL 多付的提交时间；
    - 基础 INSERT（含 vrf-key upsert）0.199 s（2.7%），`Save` 内的 JSON 编码 0.115 s（1.6%）。
4. 其余成本：`VerifyRecord` **2.441 s（33.7%）**，`GetByID` 冲突检查 0.317 s（4.4%），
   JSON 解码 0.068 s（0.9%），`Validate` 0.079 s（1.1%），未归入分项的循环/分配残差
   0.406 s（5.6%）。
5. FTS 三角索引同时是字节写放大：10k 库 20,448 KiB vs 去掉索引 9,956 KiB，**2.05x**；
   每条记录多约 1.05 KiB，索引约占最终库容的 51.3%。
6. 逐记录提交是最大的单项可移除成本（21.1%，另加 FTS 造成的 9.7% 提交放大）。分块
   批处理可把 10k 导入预计降到约 **4.9–5.1 s（约 1.4–1.5x）**，提交次数从 10,000
   降到 10–20。但批处理不改变 `VerifyRecord`（33.7%）和 FTS CPU（19.1%），二者在批处理
   后合计仍占约三分之二，下一轮优化应针对 CPU 而非 I/O。
7. 方向在 11 次运行（9 次 `-benchtime=1x` + 2 次 `-benchtime=3x`）中一致。共享机器上
   外部 I/O 突发会把“每记录提交”组抬高 1.2–1.7x；纯 CPU 组波动小得多
   （`VerifyRecord` 极差约 5%，整包 FTS 事务约 10%）。

## 2. 方法

### 2.1 数据集

- 每条记录用生产路径 `lottery.NewService().DrawWinners` 生成：10 个参与者
  （`participant-%06d`）、3 个中奖者（`DefaultWinnerCount`）、seed
  `import-bench-seed-%06d`、block height 1..N；`DrawWinners` 按生产实现每次生成新的
  Ed25519 密钥对并证明，因此每条记录的 VRF 公钥、证明、中奖者、中奖地址都真实有效。
- `lottery.CreateLotteryRecord` 计算 ID 与十六进制字段，再把 `Timestamp` 改为
  `2026-01-01 UTC + i`，让每条记录的时间戳不同（`CreateLotteryRecord` 原本统一写
  `time.Now()`）。
- 按 `aurora lottery export` 的格式序列化为 JSON 数组（每条 927 B，10k 文档约
  9.3 MB / 8.8 MiB，远低于 `MaxImportFileSize` 64 MiB）；序列化的 `Verified` 为
  `true`（真实导出中已验证记录的值），`ImportRecords` 仍按证明重新推导而不是信任该位。
- 数据集每个测试进程只生成一次，位于计时之外。基准自身断言
  `result.Imported == N` 且无拒绝记录；`TestImportBenchDatasetIsValid` 另外用
  `Validate` + `VerifyRecord` 复核 1,000 条记录，执行真实导入并断言全部入库，第二次
  导入全部以 `exists` 拒绝且不覆盖（证据见第 5.3 节）。没有跳过校验、也没有伪造记录。

### 2.2 测量臂

| 基准                            | 测量内容                                                                           |
| ------------------------------- | ---------------------------------------------------------------------------------- |
| `ImportEndToEnd`                | `lotteryapp.ImportRecords` 全流程：解码 + Validate + VerifyRecord + GetByID + Save |
| `ImportDocumentDecode`          | 只做 `json.Unmarshal`（端到端中的解码项）                                          |
| `ImportVerify/VerifyRecord`     | 只做 `VerifyRecord`，无数据库访问                                                  |
| `ImportVerify/Validate`         | 只做 `Record.Validate`                                                             |
| `ImportCollisionCheck`          | 空库上逐条 `GetByID`，即导入的冲突检查读                                           |
| `ImportRepositorySave`          | 逐条 `repo.Save`（每条一个事务和一个提交）                                         |
| `ImportRawInsert/WithFTS`       | 内联 `saveLotteryRecord` 的两条 SQL，逐记录事务，FTS 触发器生效                    |
| `ImportRawInsert/NoFTS`         | 同上，但先删除三个 FTS 触发器与 FTS 表；其余 schema 相同                           |
| `ImportRawInsertBulkTx/WithFTS` | 同样两条 SQL，预编译后整包一个事务（诊断投影，非生产实现）                         |
| `ImportRawInsertBulkTx/NoFTS`   | 整包一个事务且去掉 FTS，用于分离事务内 CPU                                         |

- 每个写基准的每次迭代都使用全新数据库；打开仓储、建表、必要时 `DROP` FTS、
  关闭仓储与统计库文件都在 `b.StopTimer`/`b.StartTimer` 区间外。`ns/op` 是 N 条记录的
  单次操作，`ns/record` 与 `records/s` 是同一时长的归一化值（`b.ReportMetric`）。
  `db-KiB/op` 是干净关闭后该次迭代数据库文件（含仍存在的 WAL/SHM 边车）的 KiB 大小。
- Raw INSERT 两条语句逐字复制 `saveLotteryRecord`：`INSERT OR REPLACE INTO
  lottery_records(...)` 与 `lottery_vrf_keys` 的 `ON CONFLICT ... DO UPDATE`。
  `RepositorySave` 与 `ImportRawInsert/WithFTS` 的差就是 `Save` 内三次
  `arrayToJSON` 的成本，两者互相校验。
- `NoFTS` 臂在计时前执行迁移 000010 的回滚语句：删除
  `lottery_records_fts_ai/ad/au` 三个触发器与 `lottery_records_fts` 表
  （`migrations/000010_lottery_search_index.up.sql`）。这是两组写放大臂唯一的 schema 差异。
- 整包单事务臂不是生产代码，只是诊断：它把提交次数固定为 1，用来判断剩余成本是 CPU
  还是每次提交的 I/O；`NoFTS` 整包事务值即批处理写路径的下界投影。

### 2.3 判据

- 主测采用 `-benchtime=3x` 的均值（每次 `1x` 只采一个样本，fsync 延迟在共享机器上
  方差很大）；同时记录 9 次 `-benchtime=1x` 的中位数与范围，只看方向。
- 同机、同数据、同临时库初始化；先核对运行前后的 `uptime`/load。
- 代码或文档中的倍数都能由第 7 节的命令复算。

### 2.4 与既有基准交叉核对

现有 `BenchmarkLotteryRepository/Save`（`bench/repo_bench_test.go:395`）在 load 7.8–20.9 时
实测 410.7 µs/record（100 次 Save，每次一条记录、一个事务）。本基准的
`ImportRawInsert/WithFTS` 在 10k 时 381.6 µs/record、`RepositorySave` 393.1 µs/record，
量级一致；差异来自记录带 VRF 公钥（多一条 vrf-key upsert）与负载。两个独立基准给出
同一个结构量级，说明测量结果不是单一实现细节的巧合。

## 3. 结果

### 3.1 10,000 条（主测）

主测 A：`-benchtime=3x`，16:59:57 起，load average 103.31 → 31.69，时长 99.5 s。
复测 B：`-benchtime=3x`，17:04:57 起，load average 82.32 → 78.26。
1x 列：9 次 `-benchtime=1x` 运行（运行前后的 load 见 3.3）的中位数与范围。

| 基准                            | A (ms/op) | B (ms/op) |   9x1x 中位数 [最小–最大] | ns/record (A) | records/s (A) | db-KiB/op (A) |
| ------------------------------- | --------: | --------: | ------------------------: | ------------: | ------------: | ------------: |
| `ImportEndToEnd`                |   7,242.0 |   7,272.7 | 7,512.2 [7,161.8–9,487.3] |       724,204 |         1,381 |        20,448 |
| `ImportDocumentDecode`          |      67.8 |      64.7 |          74.5 [69.0–81.4] |         6,776 |       147,582 |             — |
| `ImportVerify/VerifyRecord`     |   2,441.1 |   2,449.5 | 2,511.7 [2,425.0–2,548.8] |       244,115 |         4,096 |             — |
| `ImportVerify/Validate`         |      79.4 |      79.9 |          81.7 [78.5–84.6] |         7,940 |       125,953 |             — |
| `ImportCollisionCheck`          |     316.5 |     311.1 |       320.2 [310.0–335.4] |        31,651 |        31,595 |             — |
| `ImportRepositorySave`          |   3,931.2 |   4,629.4 | 5,289.3 [3,924.6–6,588.0] |       393,117 |         2,544 |        20,448 |
| `ImportRawInsert/WithFTS`       |   3,816.4 |   4,243.0 | 4,916.1 [3,798.8–5,542.6] |       381,642 |         2,620 |        20,448 |
| `ImportRawInsert/NoFTS`         |   1,728.6 |   1,909.8 | 1,774.6 [1,644.9–2,433.4] |       172,856 |         5,785 |         9,956 |
| `ImportRawInsertBulkTx/WithFTS` |   1,583.5 |   1,687.1 | 1,669.0 [1,647.6–1,752.1] |       158,353 |         6,315 |        20,448 |
| `ImportRawInsertBulkTx/NoFTS`   |     199.0 |     295.4 |       202.6 [195.4–215.3] |        19,898 |        50,257 |         9,956 |

### 3.2 1,000 条

列含义同 3.1；A 的 1,000 条端到端样本偏高（run 内首个臂的冷启动/调度），B 与 1x 中位数
基本一致，正文用 B（0.704 s）作为该规模的记录值。

| 基准                            | A (ms/op) | B (ms/op) | 9x1x 中位数 [最小–最大] | ns/record (A) | records/s (A) | db-KiB/op (A) |
| ------------------------------- | --------: | --------: | ----------------------: | ------------: | ------------: | ------------: |
| `ImportEndToEnd`                |     788.4 |     704.4 |     702.1 [675.0–757.0] |       788,440 |         1,268 |         2,136 |
| `ImportDocumentDecode`          |       7.0 |       6.6 |          8.8 [7.3–11.4] |         6,964 |       143,604 |             — |
| `ImportVerify/VerifyRecord`     |     241.4 |     244.9 |     249.2 [244.2–256.8] |       241,424 |         4,142 |             — |
| `ImportVerify/Validate`         |       8.0 |       8.0 |           8.2 [7.9–8.4] |         7,951 |       125,768 |             — |
| `ImportCollisionCheck`          |      30.9 |      30.6 |        32.3 [31.2–41.6] |        30,944 |        32,316 |             — |
| `ImportRepositorySave`          |     357.1 |     353.2 |     457.1 [361.2–673.9] |       357,052 |         2,801 |         2,136 |
| `ImportRawInsert/WithFTS`       |     347.9 |     372.7 |     440.7 [356.6–905.1] |       347,882 |         2,875 |         2,136 |
| `ImportRawInsert/NoFTS`         |     171.4 |     234.4 |     181.0 [173.9–290.6] |       171,351 |         5,836 |         1,016 |
| `ImportRawInsertBulkTx/WithFTS` |     112.8 |     115.0 |     117.9 [113.1–134.5] |       112,806 |         8,865 |         2,136 |
| `ImportRawInsertBulkTx/NoFTS`   |      16.7 |      17.8 |        17.4 [16.7–25.3] |        16,716 |        59,823 |         1,016 |

### 3.3 复跑与稳定性

| 运行      | 时刻     | benchtime | load average（起 → 止） |
| --------- | -------- | --------: | ----------------------: |
| r1        | 16:53:23 |        1x |           47.38 → 33.76 |
| r2        | 16:54:47 |        1x |           28.41 → 23.96 |
| r3        | 16:55:17 |        1x |           22.53 → 17.97 |
| f1        | 16:57:46 |        1x |           12.74 → 48.74 |
| f2        | 16:58:31 |        1x |           59.31 → 69.50 |
| f3        | 16:59:04 |        1x |           69.50 → 88.65 |
| A（主测） | 16:59:57 |        3x |          103.31 → 31.69 |
| g1        | 17:13:04 |        1x |           44.70 → 54.79 |
| g2        | 17:13:35 |        1x |           54.79 → 58.98 |
| g3        | 17:14:06 |        1x |           58.98 → 81.35 |
| B（复测） | 17:04:57 |        3x |           82.32 → 78.26 |

- r1–r3（load ≤47）与 A 在 10k 的主臂上相差不超过约 6%：10k 端到端
  7.226/7.394/7.512 s vs A 7.242 s，`RepositorySave` 3.925/4.014/4.017 s vs A 3.931 s，
  `RawInsert/NoFTS` 1.725/1.737/1.775 s vs A 1.729 s。毫秒级的解码项和 1k 小组件波动
  更大（A 的 1k 端到端本身偏高；B 与 1x 中位数一致）。A 的 10k 分解因此不是单次偶然。
- f1–f3 期间机器出现外部 I/O 突发（同一宿主机上的其他任务），每记录提交组被抬高：
  10k `RepositorySave` 4.851–6.176 s（最高 1.57x A），`RawInsert/WithFTS` 3.849–5.543 s。
  纯 CPU 组基本不动：`VerifyRecord` 2.512–2.549 s，`BulkTx/WithFTS` 1.661–1.743 s。
- B 复测：端到端 7.273 s（与 A 差 0.4%）、`VerifyRecord` 2.450 s、`BulkTx/WithFTS`
  1.687 s 与 A 一致；但 `RepositorySave` 4.629 s、`RawInsert/WithFTS` 4.243 s 偏高，
  且这两项与同次运行里的其他分项之和（7.54 s）已超过端到端总量 7.273 s。说明**同一
  次运行内跨臂比较也会受负载漂移影响**。因此第 4 节的分解采用内部自洽的主测 A；
  B 只用于确认方向与 CPU 组稳定性。
- g1–g3 是最终文件上的 1x 复跑：10k 端到端 7.162/7.319/7.691 s、`VerifyRecord`
  2.460/2.518/2.546 s、`BulkTx/WithFTS` 1.658/1.648/1.752 s，与 A 一致；提交组
  `RepositorySave` 5.342–6.588 s、`RawInsert/WithFTS` 4.916–4.988 s，再次显示外部
  I/O 对提交臂的影响。9 次 1x 的中位数因此高于低负载子集，表中同时给出最小–最大范围。
- 结论的判据是方向和量级：提交组在低负载下稳定在 3.8–4.0 s（10k），外部 I/O 突发时
  可到 5.3–6.6 s；“批处理去掉提交”这一结论在任何一次运行中都成立；CPU 组（验证、
  整包 FTS 事务）跨运行波动不超过约 10%。

### 3.4 FTS5 字节写放大

| 数据集      | WithFTS 库（KiB） | NoFTS 库（KiB） |  倍数 | FTS 额外字节/记录（KiB） | FTS 占库容 |
| ----------- | ----------------: | --------------: | ----: | -----------------------: | ---------: |
| 10,000（A） |            20,448 |           9,956 | 2.05x |                     1.05 |      51.3% |
| 10,000（B） |            20,464 |           9,972 | 2.05x |                     1.05 |      51.3% |
| 1,000（A）  |             2,136 |           1,016 | 2.10x |                     1.12 |      52.4% |

逐记录事务与整包单事务的库容相同（10k 都是 20,448 KiB），即**批处理只减少提交次数，
不改变 FTS 的字节写放大**。

## 4. 瓶颈分解

### 4.1 写路径（10k，主测 A）

| 组成                                 | 由哪两个实测值相减                      | 时间（ms） | 占写路径 | 占导入 |
| ------------------------------------ | --------------------------------------- | ---------: | -------: | -----: |
| 单记录事务提交固定开销               | `RawInsert/NoFTS` − `BulkTx/NoFTS`      |    1,529.6 |    38.9% |  21.1% |
| FTS5 三角索引写放大                  | `RawInsert/WithFTS` − `RawInsert/NoFTS` |    2,087.9 |    53.1% |  28.8% |
| 基础 INSERT CPU（含 vrf-key upsert） | `BulkTx/NoFTS`                          |      199.0 |     5.1% |   2.7% |
| `repo.Save` 的 JSON 数组编码         | `RepositorySave` − `RawInsert/WithFTS`  |      114.7 |     2.9% |   1.6% |
| 合计（等于 `RepositorySave`）        |                                         |    3,931.2 |     100% |  54.3% |

- 单记录事务提交 = `BEGIN IMMEDIATE` + 两条语句后的 `COMMIT`。DSN 使用
  `_txlock=immediate`（`internal/infra/sqlite/dsn.go`），WAL 模式下 SQLite 默认
  `synchronous=FULL`，每次提交要同步 WAL；本报告把“begin + WAL 追加 + fsync + commit
  记账”合称提交开销，未再拆开。它由“同样两条 SQL、同样 FTS，只把 10,000 次提交换成
  1 次”的差测得（约 153 µs/record）。
- FTS 的 2.088 s 还可再分：整包事务内 WithFTS/NoFTS 之差 1.3845 s（10k，
  138 µs/record）是三角索引的 CPU（tokenizer、posting 写入与 FTS b-tree 维护）；
  剩余 0.703 s 是逐记录提交时 FTS 让每次 WAL 更大而多付的提交/fsync 时间。两次 3x
  运行的“整包 FTS CPU”分别为 1.3845 s 与 1.3921 s，几乎不动，可信度高。
- 10k 的 FTS 单条成本高于 1k（整包事务内 1k 为 112.8 µs/record、10k 为 158.4 µs/record），
  因为索引在事务内持续变大；因此导入到已有大库会比这里的空库数字更贵，本报告给出的
  是空库下界场景。

### 4.2 导入整体（10k，主测 A）

| 分项                                          | 时间（ms） | 占导入 |
| --------------------------------------------- | ---------: | -----: |
| JSON 解码                                     |       67.8 |   0.9% |
| `Validate`                                    |       79.4 |   1.1% |
| `VerifyRecord`（VRF 证明 + 确定性与地址校验） |    2,441.1 |  33.7% |
| `GetByID` 冲突检查                            |      316.5 |   4.4% |
| `repo.Save`（逐记录事务）                     |    3,931.2 |  54.3% |
| 未归入分项的循环/分配/测量残差                |      406.1 |   5.6% |
| 合计                                          |    7,242.0 |   100% |

各项之和比端到端少 0.406 s（5.6%）：分项基准各自独立运行，无法覆盖 `ImportRecords`
循环内的分配、GC 与调用开销；这个残差量级与 `GetByID` 一项相当，不应忽略。

### 4.3 判断

- **没有单一支配项。** 写路径 54.3% 与 VRF 验证 33.7% 是两大块；写路径内部提交
  21.1%、FTS 28.8% 也接近。
- 逐记录提交与 FTS 造成的提交放大合计约 30.8%（1.530 + 0.703 s），是**最大的单项
  可移除成本**，且只影响写路径——这是批处理提案的依据。
- `VerifyRecord`（33.7%）是 CPU 密集的密码学校验，批处理无法降低；`SelectWinners`
  在 10 人名单上也已走定长路径。若要继续降低，需要并行验证/批量验签或调整导入策略
  （例如先完成写再异步验证，但会改变“导入即可信”的安全语义，不在此报告建议范围内）。
- FTS CPU 19.1% 同样与提交次数无关；只有改动索引/触发器策略（例如延迟合并、外部
  索引或改变搜索能力）才能消除，会牵动搜索语义，需另立任务。

## 5. 批处理提案（未实现，供决策）

### 5.1 现状

`ImportRecords` 的写路径是逐条 `repo.Save`，SQLite `Save` 逐条提交；仓储接口没有
批量能力。10k 导入因此产生 10,000 次 `BEGIN IMMEDIATE`/`COMMIT`，实测固定提交开销
1.53 s、另有 FTS 带来的 0.70 s 提交放大。

### 5.2 接口

在 `internal/domain/lottery` 增加一个**可选**接口（不修改现有 `Repository`，所有
fake/内存实现不受影响，调用方用类型断言探测）：

```go
// BatchWriter is implemented by repositories that can store several records in
// one transaction. It is optional: a Repository that does not implement it keeps
// the existing per-record save path.
type BatchWriter interface {
    // SaveBatch stores records in one transaction. stored[i] reports whether
    // records[i] was inserted; false means its id already existed and the
    // existing row (including its audit fields) was left untouched.
    SaveBatch(records []*LotteryRecord) (stored []bool, err error)
}
```

SQLite 实现：一次 `db.Begin()`（连接已是 `_txlock=immediate`），循环调用
`saveLotteryRecord` 的单记录写入（拆成 `insertLotteryRecord(exec, record)`），一次
`Commit`。导入专用的写入使用 `INSERT ... ON CONFLICT(id) DO NOTHING` 而不是
`INSERT OR REPLACE`：既有 ID 的行一个字节都不改（保持 TASK-069/ISS-061 的审计语义），
用 `RowsAffected` 判断 `stored=false`，并跳过对应的 `lottery_vrf_keys` upsert。

### 5.3 部分失败与冲突语义

`ImportRecords` 的流程：

1. 解码文档；逐条 `Validate` + `VerifyRecord`。无效记录仍按原索引记
   `invalid`/`proof` 拒绝，不进入写阶段。
2. 通过校验的记录按原索引收集，按**块大小 512–1000** 分块。
3. 若 `repo` 实现 `BatchWriter`：
    - `SaveBatch(chunk)` 成功：`stored[i] == false` 的记录按原索引记 `exists` 拒绝；
      `stored[i] == true` 计入 `Imported`。
    - `SaveBatch` 返回错误（I/O、`SQLITE_BUSY` 超时、约束等）：该块回滚，然后对这一块
      回退到逐条 `repo.Save`，保持当前“单条写失败只拒绝该条”的语义；逐条仍失败的记录
      记 `write` 拒绝。
4. 若 `repo` 不实现 `BatchWriter`：完全走现有逐条路径，行为与今天一致。

- **冲突语义不变**：已有 ID 不覆盖、不更新、不改变 `Verified`/`verified`/审计字段；
  只是把“先 `GetByID` 再 `Save`”的 check-then-act 换成数据库唯一约束的原子判断。
  并发写入同一 ID 时，批路径由 `ON CONFLICT` 保证结果是“先到者保留，后到者记
  `exists`”，比现状更安全；因此批路径可以省掉逐条的 `GetByID`（10k 省约 0.32 s，
  见 4.2），但这属于实现后的可选优化，需要单独验证。
- **崩溃语义**：现在每条记录独立提交，进程崩溃保留已提交前缀；批处理按块提交，
  崩溃保留已提交块的前缀。两者都满足“已返回给调用方的结果准确”，`ImportResult`
  仍只在整次导入结束后返回。块的原子性使“块内部分写入”不会出现。
- **并发影响**：每块持写锁约 512 × 180 µs ≈ 92 ms（1000 条约 180 ms），远低于
  `_busy_timeout=5000`；WAL 下读者不受影响。10k 导入的提交次数从 10,000 降到 10–20，
  最终库容不变（3.4 节实测逐记录与整包事务相同）。
- **菜单/CLI 不变**：`lotteryapp.ImportRecords` 是 CLI
  （`cmd/aurora/cmd/lottery_portability.go:81`）与桌面
  （`desktop/internal/deskapp/intent.go:227`）共用入口，接口落地后两者自动受益，
  不需要改展示层。

### 5.4 预期收益与风险

- 按主测 A 的实测值投影：写路径 3.931 s → 1.584–1.7 s（整包单事务实测为乐观下界，
  分块提交与冲突处理会略高），导入 10k 从 7.242 s 降到约 4.9–5.1 s（约 1.4–1.5x，
  1,381 → 约 2,000 records/s）。投影假设批路径用 `ON CONFLICT` 取代逐条 `GetByID`
  （5.3 的可选优化）；若保留逐条冲突检查，再加约 0.3 s。错误回退路径也会增加少量成本，
  需要用同一基准复测确认。
- 批处理后剩余时间约 4.9 s，其中 `VerifyRecord` 2.44 s + FTS CPU 1.38 s ≈ 78%，
  下一轮优化的空间在 CPU。
- 风险：更大事务的写锁持有时间（已估算 <0.2 s/块）；旧的第三方/测试 `Repository`
  实现自动走回退路径；`SaveBatch` 的 `INSERT ... ON CONFLICT DO NOTHING` 需要补测
  `RowsAffected` 在 modernc 驱动上的行为；需要新增“批量导入中途单条失败回退”“重复
  导入全部 exists”“并发同 ID 导入不覆盖”的测试。**本任务不实现该提案。**

### 5.5 不在本提案内

- 不改 FTS schema、触发器或搜索语义；
- 不改导入文件格式、校验规则、`ImportResult` 结构；
- 不引入异步验证或跳过 `VerifyRecord`；
- 不宣称批处理能减少 FTS 的字节写放大（实测库容相同）。

## 6. 限制

1. **空库导入**：每次迭代都是新建库，FTS 索引从空增长；生产库已有数据时索引更大，
   单条插入更贵（整包事务内 1k→10k 单条成本 +40%）。这里的数字是“导入到空安装”的成本。
2. **固定数据形状**：10 个参与者、3 个中奖者、每条 927 B；名单越长、中奖者越多，
   FTS 三角索引的写放大越大。`MaxParticipants` 上限为 10,000，本数据集不代表最坏形状。
3. **全部记录带 VRF 公钥**：这是 v1.31 之后的记录，走完整 `VRFVerify`。旧的无公钥
   记录只做确定性中奖集合与地址校验，导入会明显更快；本基准没有覆盖该混合分布。
4. **不含的部分**：CLI 进程启动/配置解析/`ReadImportFile`（10k 约 9.3 MB 磁盘读）/
   打开仓储建表；这些都在 `ImportRecords` 之前。阶段 3 记录的 CLI 启动地板约 12.2 ms，
   相对 7.24 s 可忽略，但报告数值应理解为“应用层导入”。
5. **提交成本的解释**：SQLite WAL 默认 `synchronous=FULL` 且 DSN 未覆盖，因此提交包含
   fsync；本报告没有把 fsync 与 WAL 写拆开，二者的合计以“单记录事务提交固定开销”给出。
   不同文件系统（tmpfs/ext4）的 fsync 成本会不同。
6. **共享机器噪声**：load average 12.7–103.3，外部 I/O 突发使提交组最高膨胀 1.6x；
   绝对值带条件，比例与方向可复现。主测 A 用 3 次迭代均值以降低单次 fsync 方差，但
   同一运行内的跨臂比较仍可能漂移（见 3.3），因此分解只用内部自洽的 A。
7. **未做 profile**：FTS 的 CPU 内部结构（tokenizer/posting/btree）未用 pprof 拆分；
   如需继续优化，下一步应加 `-cpuprofile` 区分。
8. **单一平台/驱动**：Linux x86_64 + 纯 Go `modernc.org/sqlite`；不使用 cgo 驱动，也没有
   和系统 SQLite 对比。

## 7. 复跑命令

```bash
cd /workspace/aurora

# 任务要求口径：每个臂 1 次迭代（本报告 f1–f3、r1–r3），约 27–33 s
CGO_ENABLED=0 go test ./bench -run '^$' -bench 'Import' -benchtime=1x -count=1

# 主测口径：每个臂 3 次迭代取均值（本报告 A/B），约 100–105 s
CGO_ENABLED=0 go test ./bench -run '^$' -bench 'Import' -benchtime=3x -count=1

# 只看端到端（1k + 10k）
CGO_ENABLED=0 go test ./bench -run '^$' -bench 'ImportEndToEnd' -benchtime=3x -count=1

# 数据有效性：全部记录 Validate + VerifyRecord、真实导入、重复导入全部 exists
CGO_ENABLED=0 go test ./bench -run '^TestImportBenchDatasetIsValid$' -count=1 -v

# 本任务实际跑过的静态门槛（bench 包范围）
go vet ./bench/
gofmt -s -l bench/import_bench_test.go
goimports -l bench/import_bench_test.go
golangci-lint run ./bench/
```

`-bench 'Import'` 匹配本文件全部 7 个基准（10 个 sub-benchmark 组合）。`go test` 输出中的
`db-KiB/op` 与 `records/s` 是本文件用 `b.ReportMetric` 报告的自定义指标；`ns/op` 是
N 条记录的单次操作耗时。

## 8. 范围与验证记录

- 新增文件：`bench/import_bench_test.go`、`docs/quality/phase7-import.md`。
- 未修改生产代码、既有 bench 文件、既有测试、`docs/quality/final-report.md` 与
  `docs/quality/risk-register.md`；未执行 git commit/push。
- 已运行并通过：`go vet ./bench/`、`gofmt -s -l`（空）、`goimports -l`（空）、
  `golangci-lint run ./bench/`（0 issues）、
  `CGO_ENABLED=0 go test ./bench -run '^TestImportBenchDatasetIsValid$' -count=1 -v`
  （1,000 条全部验证/导入/重复拒绝通过）、上述 1x/3x 基准共 11 次运行（全部 exit 0）。
- 未跑全仓 `just check`/`just test`：本任务没有改动生产代码，且测量期间其他协作任务在
  同一工作区有未提交改动，全仓门禁由集成方在合并后统一执行。
