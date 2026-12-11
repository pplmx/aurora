# 阶段 10：抽奖导入的 FTS5 批量索引构建原型

**日期：** 2026-12-11
**基线提交：** `de2b3e3f`（main；本文只新增文档，未改生产/测试代码、未提交）
**原型位置：** `/tmp/aurora-fts-bulk`（不入库；通过 `replace` 复用仓库模块的
`lottery`/`lotteryapp`/`sqlite`/`migrate` 包，schema 由真实仓储创建、关键 DDL
逐字复制自仓库）
**范围：** `lottery_records_fts` 的导入写入路径；不改 search 查询、LIKE oracle、
`Save`、迁移文件、`bench/`、`formal/`、`justfile` 或其它文档
**环境：** AMD EPYC 7742（`nproc=128`），Linux 5.15 x86_64；Go 1.27.4，
`CGO_ENABLED=0`，`modernc.org/sqlite v1.62.0`；共享机器，最终 3x 主测期间
load average 18.6–28.6（见 §3.5）
**结论先行：** **GO**。在 `SaveBatch` 的事务内先 `DROP` 三个 FTS 触发器、批量插入
本块记录、用一条 `INSERT INTO lottery_records_fts ... SELECT lower(...) ... WHERE
rowid NOT IN (...)` 补建索引、再重建触发器，10,000 条导入从 **2,607.3 ms 降到
1,372.9 ms（1.90x，3 次中位数）**；若保留现有逐条 `Exec`、只改 FTS 维护，则降到
**1,715.2 ms（1.52x）**。块仍是现有的 512 条 / 1 MiB，写锁最大值从 155.9 ms 降到
58.8 ms，不需要改 app↔repository 接口。外部内容/整批重建、单事务整导入均测得明确
代价，**不建议**。

## 1. 结论

1. **建议实现按 `SaveBatch` 分块的批量索引（方案 b），不要求 API 变更。**
   `ImportRecords` 已经把 10k 导入切成 20 个 `SaveBatch` 事务（
   [phase8-import-batch.md](phase8-import-batch.md)）；把“触发器逐行维护”换成
   “本块内先摘触发器、写入后补索引、提交前装回”，事务边界、512 条/1 MiB 分块、
   `batchWriter` 能力探测和失败回退路径全部保持不变。
2. **10,000 条端到端：2,607.3 → 1,372.9 ms（1.90x），1,000 条：230.6 → 107.5 ms
   （2.15x）。** 每个臂 3 次运行取中位数，见 §4.1、§4.2。10k 省下的 1,234.4 ms 可精确
   拆成：FTS 维护 **907.9 ms**（触发器 1,497.7 ms → 批量补索引 589.8 ms）+
   批量插入时复用 prepared statement **326.5 ms**。只做前者（保留现有逐条
   `Exec`）是 1,715.2 ms 的 **1.52x**。
3. **FTS 写成本从导入的约 57% 降到约 43%，绝对值降约 61%。** 当前路径
   `a-baseline` 与“同事务、同条数、无 FTS”的 `d-no-fts-prod` 差 1,497.7 ms
   （占 10k 导入 57.4%），与阶段 7 的 2.088 s 写放大、阶段 9 的 FTS CPU 约 1.38 s
   方向一致；批量后 `b-bulk-chunk-safe` 与 prepared-insert 控制组的差是 589.8 ms
   （占 43.0%）。
4. **写锁没有变差，反而变短。** 512 条块的写锁持有时间：baseline 最大 155.9 ms，
   批量路径最大 58.8 ms（中位 43.2 ms），无 FTS 控制组最大 34.1 ms。原因是触发器在
   每行写入时做的 FTS 工作被移出了锁内热路径，锁内只剩一次批量索引。距离 DSN 的
   `_busy_timeout=5000` 仍有约 85 倍余量。
5. **正确性与失败原子性通过原型验证。** 1k/10k 两个规模、19 个搜索词 × 5 种
   `limit/offset` 的 `ListMatching` 结果与 LIKE oracle 完全一致；触发器在提交后
   恢复，后续单条 INSERT/UPDATE/DELETE 继续维护索引；DDL 在事务内 commit/rollback
   均正确；注入失败、导入中途块失败回退、`SIGKILL` 强杀后重开数据库都只留下
   “旧状态”或“完整块前缀”，索引行数始终等于基表行数。
6. **方案 c（external-content / 整批 rebuild）不划算。** 逐块整表重建在 10k 时
   9,173.6 ms（基线的 3.52x），库 34,460 KiB（+68.4%）；external-content 直接指向
   基表时 `lower()` 语义被破坏（1k 探针：FTS 0 行 vs LIKE oracle 1 行）；
   指向 `lower()` 视图在技术上可行，但需要新增持久视图、重写触发器/迁移/自举 DDL，
   不能“无迁移”落地。详见 §4.6。
7. **整导入单事务（诊断臂）更快但不可取。** 10k 1,162.0 ms（2.24x），但写锁
   覆盖整个导入并已到 631.0 ms；导入越大持有越久，需要 app↔repository 新接口/
   新事务边界。现有 512 条分块的设计目的就是限制写锁，故不推荐。详见 §4.1、§6.2。
8. **库容量的代价是 +668 KiB（10k，+3.3%）**（20,464 → 21,132 KiB），1k 反而
   小 48 KiB。`INSERT INTO fts(fts) VALUES('optimize')` 实测 125.6 ms、checkpoint 后
   主库 24,508 KiB（比不 optimize 的 21,132 KiB 更大），不应顺手加入。
9. **只报告测过的数。** 原型没有实现生产改动，没有跑 64 MiB 最大文档（约 72k 条
   927 B 记录）、没有跑 race detector、没有对 `WithTx` 作用域下的 `SaveBatch` 做
   端到端基准；这些限制见 §7。

## 2. 当前路径

1. `ImportRecords` 解码文档后，先并行做 `Validate`+`VerifyRecord` 预检，再按文档
   顺序做 `seen` 去重与 `GetByID` 存在性检查，把 accepted 记录按 512 条或 1 MiB
   估算 FTS 文本分块（[portability.go](../../internal/app/lotteryapp/portability.go)
   第 265–275 行、第 426 行、第 512–558 行）。
2. 每个块调用 `(*sqlite.LotteryRepository).SaveBatch`；后者开一个事务，循环执行
   `saveLotteryRecord` 的两条 SQL（`INSERT OR REPLACE INTO lottery_records`、
   `lottery_vrf_keys` 的 upsert），成功提交、任一失败回滚
   （[lottery.go](../../internal/infra/sqlite/lottery.go) 第 201–263 行）。
3. `lottery_records` 上的三个触发器（`_ai`/`_ad`/`_au`）在每一行写入时把
   `lower(new.id/seed/participants/winners)` 写进 FTS5 trigram 表
   （[000010_lottery_search_index.up.sql](../../migrations/000010_lottery_search_index.up.sql)
   第 13–31 行）。`ensureSearchIndex` 在仓储启动时做同样的幂等 DDL 与缺失行回填
   （[lottery.go](../../internal/infra/sqlite/lottery.go) 第 421–428 行、
   [search.go](../../internal/infra/sqlite/search.go) 第 91–128 行）。
4. 查询路径先取 FTS 候选 rowid，再用 LIKE 谓词对基表行复检；候选超过 32 行或词
   不可索引时退回 LIKE 全表扫描
   （[search.go](../../internal/infra/sqlite/search.go) 第 60–89 行、第 134–138 行、
   [lottery.go](../../internal/infra/sqlite/lottery.go) 第 322–341 行）。因此“索引
   内容正确”最终由 LIKE oracle 与复检共同保证。
5. 阶段 7 测得 10k 导入 7.242 s，其中 FTS 写放大 2.088 s、库 9,956→20,448 KiB
   （[phase7-import.md](phase7-import.md)）；阶段 8 引入 512 条分块，阶段 9 并行化
   预检后 10k 为 2.76 s、FTS CPU 约 1.38 s（[phase9-import-parallel.md](phase9-import-parallel.md)）。
   本阶段只处理这块剩余的 FTS 写成本。

## 3. 方法

### 3.1 数据集与模块

- 每条记录用生产路径生成：`lottery.NewService().DrawWinners` 生成 10 个参与者、
  3 个中奖者、真实 Ed25519/VRF 证明与地址，再用 `CreateLotteryRecord` 生成 ID 与
  十六进制字段；时间戳改为 `2026-01-01 UTC + i`，使每条记录的时间戳不同。
  这与 `bench/import_bench_test.go` 的 `buildImportBenchDataset`
  （[import_bench_test.go](../../bench/import_bench_test.go) 第 125 行）同一形状。
- 生成一次 10k 记录，缓存到 `/tmp/aurora-fts-bulk/corpus-10000.json`；1k 是同一
  数据的前缀。数据集生成在计时之外。
- 原型模块 `github.com/pplmx/aurora/prototype`（位于 `/tmp/aurora-fts-bulk`）通过
  `replace github.com/pplmx/aurora => /workspace/aurora` 复用：
    - `lotteryapp.ImportRecords`：真实端到端导入（解码、预检、GetByID、分块）；
    - `sqlite.NewLotteryRepository`：真实建表、WAL、DSN、FTS 自举；
    - `lottery`、`migrate`：真实领域/迁移包。
  只把 `saveLotteryRecord` 的两条 SQL、三个触发器的 DDL 和批量补索引 SQL 逐字
  复制进 `/tmp` 原型（生产 helper 未导出，原型不修改仓库）。

### 3.2 测量臂

| 臂                       | 写路径                                                 | FTS 维护             | 用途                                |
| ------------------------ | ------------------------------------------------------ | -------------------- | ----------------------------------- |
| `a-baseline`             | 生产 `SaveBatch`（逐条 `Exec`，每块一个事务）          | 三个触发器逐行维护   | 当前基线                            |
| `b-bulk-chunk`           | 原始“摘触发器 + 批量插入 + 补索引 + 装回”              | 每块一次批量索引     | 方案 b（不含替换语义清理）          |
| `b-bulk-chunk-safe`      | 同 b，另在插入前按本块 id 清理被替换行的 FTS 行        | 每块一次批量索引     | 方案 b 的安全版本（推荐）           |
| `b-bulk-chunk-safe-exec` | 同 safe，但插入仍逐条 `Exec`（不 prepare）             | 每块一次批量索引     | 只隔离 FTS 收益                     |
| `b-bulk-single-tx`       | 整个 10k 一个事务，只摘/装一次触发器                   | 整个导入一次批量索引 | 事务边界的诊断上界                  |
| `c-rebuild-chunk`        | 每块摘触发器、插入，然后 `DELETE FROM fts` + 整表重插  | 每块整表重建         | 方案 c 的逐块 rebuild               |
| `d-no-fts-prod`          | 生产 `SaveBatch`，但启动时删掉 FTS 表与触发器          | 无                   | FTS 成本的分母，插入方式同 baseline |
| `d-no-fts`               | prepared 批量插入（同 b 的插入器），FTS 表与触发器已删 | 无                   | 与 b 同插入方式的控制组             |

`b-bulk-chunk-safe` 的事务内顺序（与 §6.1 的实现草图一致）：

1. `BEGIN`（DSN 的 `_txlock=immediate`，与生产相同）；
2. `DROP TRIGGER IF EXISTS` 三个触发器；
3. `DELETE FROM lottery_records_fts WHERE rowid IN (SELECT rowid FROM
   lottery_records WHERE id IN (...本块 id...))`——只清可能被 `INSERT OR REPLACE`
   替换掉的旧索引行；
4. 用预处理语句插入本块记录与 VRF key（`INSERT OR REPLACE` 语义不变）；
5. 执行
   `INSERT INTO lottery_records_fts (rowid,id,seed,participants,winners) SELECT
   rowid, lower(id), lower(seed), lower(participants), lower(winners) FROM
   lottery_records WHERE rowid NOT IN (SELECT rowid FROM lottery_records_fts)`；
6. 用与 `ensureSearchIndex` 完全相同的三条 `CREATE TRIGGER IF NOT EXISTS` 装回；
7. `COMMIT`；任一步失败则 `ROLLBACK`，DDL 与数据一起撤销。

### 3.3 指标与计时

- **端到端**：`lotteryapp.ImportRecords` 的墙钟时间，包含 decode、并行
  `Validate`+`VerifyRecord`、`GetByID`、`SaveBatch`、提交；这正是 CLI/桌面 import
  的命令层以下的路径（不含进程启动、配置解析和读文件）。
- **CPU**：每次 import 前后 `getrusage(RUSAGE_SELF)` 的 user+sys 差；并行预检会让
  CPU 大于墙钟，这是预期的。
- **事务/写锁**：`SaveBatch` 调用前后的墙钟时间，`lock_sum` 为各块之和，
  `lock_max` 为最慢一块；`b-bulk-single-tx` 的 `lock_max` 就是整个导入的事务时长。
- **库大小**：`PRAGMA wal_checkpoint(TRUNCATE)` 后统计 `path`、`path-wal`、
  `path-shm` 之和，再 `Close`；与阶段 7 的 `db-KiB/op` 口径一致。最终数据里
  WAL 均为 0 KiB，`db_kib` 即主库文件。
- **步骤耗时**：批量路径分别累计 drop、insert（safe 的清理也计入 insert）、
  index、recreate、commit 的耗时，用于解释总时间。
- 每个样本使用全新数据库；打开仓储、建表、删 FTS（控制组）在计时之外。每个
  臂先做一次 1k warm-up（不计入），再按 run→size→arm 交错执行 3 次；主表取
  3 次中位数，同时给 min–max。`c-rebuild-chunk` 只跑 1 次，用于看斜率。
- 共享机器，未做 CPU 绑核；主测期间 load 见 §3.5。所有绝对值都是本机、本时段的
  数；方向性和同 run 内的相对差更可靠。

### 3.4 与仓库基准交叉核对

同一时段用仓库自己的基准（不改文件，只运行）：

```bash
cd /workspace/aurora
CGO_ENABLED=0 go test ./bench -run '^$' \
  -bench 'BenchmarkLotteryImportEndToEnd/10000' -benchtime=1x -count=1
```

结果 `2601.3 ms/op`、`20464 db-KiB/op`（`260133 ns/record`、3,844 records/s）。
本原型 `a-baseline` 的 3 次中位数是 `2607.3 ms`、`20,464 KiB`，差 0.2%；说明
原型的基线、数据集和库大小口径没有系统性偏差。

### 3.5 运行与 load

最终主测（3x，1k/10k，全部臂）在 19:22 左右开始，开始 load
`19.19 28.62 25.86`，结束 `18.58 27.07 25.46`；总耗时约 44 s。之前的
2 次 3x 运行 load 在 9–33 之间，方向和本次一致；本报告采用最后一次完整
运行（含 safe/exec 两个新臂）的原始文件
`results/bench-1796988331.json`。

## 4. 结果

### 4.1 10,000 条

3 次中位数，单位 ms（除特别说明）；`lock max` 是单块最大写锁持有时间。

| 臂                       | 中位 ms |         min–max | CPU ms | 事务数 | lock 和 ms | lock max ms | 库 KiB | fts 行数 | 索引步骤 ms |
| ------------------------ | ------: | --------------: | -----: | -----: | ---------: | ----------: | -----: | -------: | ----------: |
| `a-baseline`             | 2,607.3 | 2,586.3–2,607.8 |  5,049 |     20 |    2,041.5 |       155.9 | 20,464 |   10,000 |           — |
| `b-bulk-chunk`           | 1,362.5 | 1,350.3–1,396.2 |  3,831 |     20 |      818.8 |        56.2 | 21,132 |   10,000 |       384.9 |
| `b-bulk-chunk-safe`      | 1,372.9 | 1,359.3–1,411.0 |  3,864 |     20 |      829.5 |        58.8 | 21,132 |   10,000 |       379.9 |
| `b-bulk-chunk-safe-exec` | 1,715.2 | 1,691.1–1,738.5 |  4,193 |     20 |    1,177.5 |        79.7 | 21,132 |   10,000 |       381.5 |
| `b-bulk-single-tx`       | 1,162.0 | 1,158.6–1,191.8 |  3,622 |      1 |      631.0 |       631.0 | 21,708 |   10,000 |       368.6 |
| `d-no-fts-prod`          | 1,109.6 | 1,102.6–1,147.4 |  3,592 |     20 |      570.2 |        34.1 |  9,972 |        — |           — |
| `d-no-fts`（prepared）   |   783.1 |     759.3–784.3 |  3,264 |     20 |      239.4 |        18.6 |  9,972 |        — |           — |
| `c-rebuild-chunk`        | 9,173.6 |            单次 | 11,589 |     20 |    8,636.7 |       943.2 | 34,460 |   10,000 |     7,867.8 |

倍率与差值：

- baseline → `b-bulk-chunk-safe`：**1.90x**，省 **1,234.4 ms（47.3%）**。
- baseline → `b-bulk-chunk-safe-exec`（只改 FTS）：**1.52x**，省 **892.1 ms（34.2%）**。
- `b-bulk-single-tx`：**2.24x**，但写锁 631.0 ms，是 baseline 最大值的 4.0 倍；
  库也最大（21,708 KiB）。
- safe 比不清理替换行的 `b-bulk-chunk` 慢 10.4 ms（0.8%），在 3 次运行间
  （−3.2 / +14.7 / +22.7 ms）的噪声内；安全版是推荐版。

### 4.2 1,000 条

| 臂                       | 中位 ms |     min–max | CPU ms | 事务数 | lock 和 ms | lock max ms | 库 KiB | fts 行数 | 索引步骤 ms |
| ------------------------ | ------: | ----------: | -----: | -----: | ---------: | ----------: | -----: | -------: | ----------: |
| `a-baseline`             |   230.6 | 229.4–234.1 |    478 |      2 |      175.5 |        89.4 |  2,140 |    1,000 |           — |
| `b-bulk-chunk-safe`      |   107.5 | 106.6–109.6 |    356 |      2 |       52.7 |        27.1 |  2,092 |    1,000 |        24.1 |
| `b-bulk-chunk-safe-exec` |   140.7 | 139.0–141.0 |    382 |      2 |       86.0 |        43.4 |  2,092 |    1,000 |        24.1 |
| `b-bulk-single-tx`       |   102.5 | 101.8–108.0 |    380 |      1 |       46.8 |        46.8 |  2,076 |    1,000 |        23.1 |
| `d-no-fts-prod`          |   108.2 | 105.6–111.9 |    351 |      2 |       53.5 |        26.8 |  1,016 |        — |           — |
| `d-no-fts`（prepared）   |    74.1 |   72.1–75.2 |    318 |      2 |       19.5 |         9.8 |  1,016 |        — |           — |
| `c-rebuild-chunk`        |   130.7 |        单次 |    404 |      2 |       74.6 |        50.3 |  2,532 |    1,000 |        46.6 |

1k 的 safe 相对 baseline 是 **2.15x**，safe-exec 是 **1.64x**。这个规模下
`b-bulk-chunk-safe` 的端到端已经和 `d-no-fts-prod` 基本相同（107.5 vs 108.2 ms），
但库仍比无索引大 1,076 KiB，说明省掉的是触发器在锁内的 CPU/提交放大，不是索引本身
的字节。

### 4.3 成本分解

| 项                      |  10k ms | 占 baseline | 1k ms | 占 baseline | 说明                            |
| ----------------------- | ------: | ----------: | ----: | ----------: | ------------------------------- |
| 当前 FTS 触发器成本     | 1,497.7 |       57.4% | 122.4 |       53.1% | `a-baseline` − `d-no-fts-prod`  |
| 批量补索引后的 FTS 成本 |   589.8 |       22.6% |  33.4 |       14.5% | safe − prepared 无 FTS 控制组   |
| 只改 FTS 时的 FTS 成本  |   605.6 |       23.2% |  32.5 |       14.1% | safe-exec − `d-no-fts-prod`     |
| prepared 插入节省       |   326.5 |       12.5% |  34.1 |       14.8% | `d-no-fts-prod` − `d-no-fts`    |
| 总节省（safe）          | 1,234.4 |       47.3% | 123.1 |       53.4% | 907.9 FTS 相关 + 326.5 插入相关 |

10k 的 FTS CPU 也同向：baseline 的 CPU 比无 FTS 控制组多 1,457 ms
（5,049 − 3,592），safe 比 prepared 控制组多约 600 ms（3,864 − 3,264）。
墙钟和 CPU 的分解一致，不是单个计时口径造成的。

### 4.4 批量路径的步骤耗时（10k，safe）

取 3 次运行的中位样本（run 2），单位 ms；这 5 项相加等于该样本的写锁时间
828.9 ms，不是端到端。

| 步骤                  |        ms | 说明                                 |
| --------------------- | --------: | ------------------------------------ |
| `DROP TRIGGER` × 20   |       1.7 | 每块 3 条 DDL                        |
| 清替换行 + 批量插入   |     201.5 | 20 块 prepared insert                |
| 批量补索引            |     379.9 | 20 条 `INSERT ... SELECT ... NOT IN` |
| `CREATE TRIGGER` × 20 |       4.0 | 每块 3 条 DDL                        |
| `COMMIT`              |     241.8 | 含 WAL 写                            |
| **写锁合计**          | **828.9** | 端到端 1,372.9，其余是预检/读取/切块 |

与 prepared 无 FTS 控制组的 `COMMIT`（50.7 ms）相比，批量路径每次提交多写
约 191 ms 的 WAL；这段提交放大是方案 b 的固定成本，已经包含在 589.8 ms 的
FTS 残差里。DDL 本身只有 5.7 ms，不是瓶颈。

### 4.5 小批次阈值

单次 `SaveBatch`（一个事务）在全新库上的中位耗时；21 次重复，load 19.5。
这是为了决定“最后一块只有几条记录时是否还值得摘/装触发器”。

| 条数 | baseline ms | 批量 ms | 批量/baseline |
| ---: | ----------: | ------: | ------------: |
|    1 |       0.440 |   0.783 |         1.78x |
|    2 |       0.590 |   0.764 |         1.30x |
|    4 |       0.848 |   0.887 |         1.05x |
|    8 |       1.372 |   1.088 |         0.79x |
|   16 |       2.796 |   1.416 |         0.51x |
|   32 |       5.251 |   2.128 |         0.41x |

- 1–2 条时批量路径明显更慢（DDL 固定开销）；4 条基本打平；8 条开始批量更快，
  但亚毫秒样本方差大，16 条以上方向稳定。
- 实现建议用保守阈值 **`ftsBulkMinRecords = 16`**：低于 16 条走现有逐条触发器
  路径，高于等于 16 条走批量路径。导入的正常块是 512 条，只有最后一块可能
  受影响；阈值不会改变任何语义。

### 4.6 external-content / 整批 rebuild（方案 c）

在 1k 基线上做的四组探针（同一 schema、同一驱动）：

| 变体                                                                        | 结果                                         |     1k rebuild ms | 1k 库 KiB | 语义                                                            |
| --------------------------------------------------------------------------- | -------------------------------------------- | ----------------: | --------: | --------------------------------------------------------------- |
| 独立 FTS 表的 `INSERT INTO fts(fts) VALUES('rebuild')`                      | 命令可用                                     |              24.3 |         — | 只重建，不增行                                                  |
| external-content，`content='lottery_records'`                               | 可建、可 rebuild                             |              19.0 |     2,156 | **破坏 `lower()`**：混合大小写记录下 FTS 0 行、LIKE oracle 1 行 |
| external-content，`content='lottery_records_fts_content'`（`lower()` 视图） | 视图可被 FTS5 读取，rebuild/后续触发器均可用 |              19.6 |     2,156 | 大小写两种查询均为 1/1，语义正确                                |
| 逐块整表 `DELETE FROM fts` + 全量重插（10k）                                | 可运行                                       | 9,173.6（端到端） |    34,460 | 正确但慢 3.52x、库 +68.4%                                       |

解释：

- external-content 指向基表时，FTS 索引的是**原始大小写**文本；当前查询路径把
  term 交给 `ftsQueryTerm` 做 Go `strings.ToLower`，而索引的
  `case_sensitive 1` 不会折叠大小写，于是 `UPPER-Needle-999` 的混合大小写记录
  在 LIKE 下可命中、在 external-content 索引下不可命中。把内容换成 `lower()`
  投影的视图可以修正语义，但视图是新的持久 schema 对象；`ensureFTSTable` 的
  `CREATE VIRTUAL TABLE IF NOT EXISTS` 与 `INSERT ... WHERE rowid NOT IN`
  回填、migration 000010 的 up/down、自举路径都要重新设计/验证。这已经超出
  “无迁移”的范围，且没有 10k 下的收益证据。
- 逐块整表重建虽然正确，但每块都重写全部历史行，10k 时写 8.6 s、库 +68.4%；
  1k 时也只比 safe 慢 23 ms，没有可用的规模优势。
- 阶段 8 的分块本来就是为了限制写锁；把索引重建塞进同一个块只会放大锁内工作。

因此方案 c **no-go**，不建议为了省 589.8 ms 的批量补索引成本去换 schema 迁移、
语义风险和 10k 下 3.5x 的回归。

### 4.7 `optimize` 探针

在 10k `b-bulk-chunk` 导入后执行一次
`INSERT INTO lottery_records_fts(lottery_records_fts) VALUES('optimize')`：

- optimize 耗时 125.6 ms；
- checkpoint 后主库 24,508 KiB，比不 optimize 的 21,132 KiB 大 3,376 KiB；
- 没有做多次重复，单次结果只用于否决“顺手 optimize 收库容”的想法，不作为
  普适的 optimize 成本结论。

## 5. 正确性与安全分析

以下检查全部在原型中实际执行，`-mode verify` 输出 12/12 PASS；
`-mode crash` 的 6 个强杀场景全部恢复正确。仓库测试未改、未跑生产代码路径。

### 5.1 LIKE oracle 等价

- 对 1k 与 10k 两个规模，各用 19 个搜索词 × 5 个 `(limit, offset)` 组合比较
  `repo.ListMatching` 与直接 SQL LIKE oracle；两套数据库的数据形状相同，共
  190 组，全部逐 id、逐顺序相等。
- 词表覆盖：小写前缀、全大写、单条 seed 精确匹配、`participants` 子串、
  `%`、`_`、反斜杠、双引号、空白词、2 rune 短词、NUL 词、非 ASCII `中`。
  短词/NUL 走 LIKE 回退，长词走 FTS 候选；两条路径都被覆盖。
- 额外做了“索引确实被读”的反证：导入 1k 后手工删掉某条记录的 FTS 行，
  `ListMatching` 对该 seed 返回 0 行，而 LIKE oracle 仍为 1 行；说明查询不是
  只靠 LIKE，索引内容确实参与结果。

### 5.2 触发器恢复与后续单条写

批量导入 1k 后：

1. `repo.Save` 写入一条带 `PostBulk-Ünïcode-中-Needle` seed、混合大小写参与者的
   记录，`ListMatching` 对 `postbulk`、`POSTBULK`、`中`、`needle`、`böb`
   均返回该记录；
2. 直接 `UPDATE lottery_records SET seed='renamed-after-bulk'` 后，旧 seed
   查不到、新 seed 查得到；
3. 直接 `DELETE` 后查不到，基表与 FTS 行数相等。

这三步分别在三个触发器上验证了 INSERT/UPDATE/DELETE；提交后的触发器定义与
`ensureFTSTable` 的 DDL 相同，名称也相同。

### 5.3 DDL 事务性

- 手工事务内执行 drop/插入/补索引，事务内查基表 10、FTS 10、触发器 0；`ROLLBACK`
  后基表 0、FTS 0、触发器 3，旧 schema 完整。
- 同样的语句改为提交：基表 10、FTS 10、触发器 3。
- `repo.WithTransaction` 的调用方事务内执行同一组步骤：提交后 10/10/3；
  返回 sentinel 让外层回滚后仍是 10/10/3（回滚只撤销本次新行/DDL，不回滚之前
  已提交的数据）。
- 在 `saveBulkChunk` 的“补索引后、装回触发器前”注入错误：返回错误后基表 0、
  FTS 0、触发器 3；同一仓储随后重试成功，最终 10/10/3 且搜索命中。证明失败不会
  留下“没触发器的库”。
- 1,000 条文档的第 2 个块（512 条）注入失败：`ImportRecords` 按现有契约回退到
  逐条路径，最终 `Imported=1000`、基表/FTS 各 1,000、触发器 3，LIKE oracle 等价。
  这与阶段 8 的“第一块失败整篇重放、后续块只重放未提交后缀”一致。

### 5.4 崩溃/强杀

用子进程执行 `lotteryapp.ImportRecords`，在导入中途 `SIGKILL`，重新打开数据库：

| 臂        | 强杀延迟 | 事后基表/FTS | 触发器 | `integrity_check` |
| --------- | -------: | -----------: | -----: | ----------------- |
| chunk     |   150 ms |          0/0 |      3 | ok                |
| chunk     |   500 ms |          0/0 |      3 | ok                |
| chunk     |   900 ms |  3,072/3,072 |      3 | ok                |
| single-tx |   150 ms |          0/0 |      3 | ok                |
| single-tx |   500 ms |          0/0 |      3 | ok                |
| single-tx |   900 ms |          0/0 |      3 | ok                |

- chunk 的 3,072 = 6 × 512，是完整提交的块前缀，没有半块；重开后
  `journal_mode` 仍为 `wal`，LIKE oracle 对已提交前缀等价。
- 强杀落在哪个块取决于时点；重复运行时 900 ms 也可能留下 1,536（3 × 512）等
  不同前缀。判据是 `base == fts` 且前缀条数是 512 的整数倍，不是固定值。
- single-tx 的 0 行说明整个导入事务尚未提交；强杀后 WAL 恢复，旧状态完整。
- 该测试没有精确命中“commit 正在写”的瞬间；它验证的是 SQLite 事务原子性在
  本 schema/DDL 组合下的结果，不能替代形式化证明。

### 5.5 WAL、并发读者/写者与 busy timeout

- DSN 仍是生产 DSN：`_txlock=immediate`、`_busy_timeout=5000`、WAL；重开/强杀后
  `journal_mode=wal`，`busy_timeout=5000`。
- **读者（单事务）**：另一个连接在 10k 单事务导入期间循环执行一条
  `SELECT (SELECT COUNT(*) FROM lottery_records), (SELECT COUNT(*) FROM
  lottery_records_fts)`；1,086 个样本，0 错误，每个样本两数相等，并且同时看到
  commit 前的 0 行和 commit 后的 10,000 行。WAL 下读者不被写锁阻塞，也不会看到
  “基表已换、索引未换”的撕裂状态。
- **读者（推荐的分块路径）**：同一采样在 `b-bulk-chunk-safe` 的 10k 导入期间
  执行，得到 776 个样本、21 个不同的行数前缀（0 + 19 个 512 块 + 最后的 272 块），
  每个样本基表/FTS 行数相等，没有半块，也没有 `database is locked` 或 schema 错误。
- **写者**：单事务导入持有写锁时，另一连接尝试插入，等待 **731.7 ms**（与
  631.0 ms 的单事务写锁同量级）后成功；插入行由恢复后的触发器索引，搜索命中。
- **超时上界**：一个连接持有写锁 6 s，第二连接在 **5,005.1 ms** 后返回
  `database is locked (5) (SQLITE_BUSY)`。这证明 5 s 是硬上界，也说明把批量
  路径控制在 512 条/1 MiB 分块内是必要的；整导入单事务的锁随时长增长，但本文
  没有测到它在更大文档上越过 5 s 的具体规模，不把它写成结论。

### 5.6 替换语义（唯一发现的额外约束）

不带清替换行步骤的 `b-bulk-chunk` 在“同一 id 已存在”场景会让 FTS 行数变成
2（基表 1）：旧 rowid 的索引行没有被删除触发器清理。查询结果仍与 LIKE oracle
一致，因为候选会用基表 rowid 复检并丢弃不存在的行；但索引会泄漏，长期重复
替换会无限增长。`b-bulk-chunk-safe` 在摘触发器后先按本块 id 删除旧 FTS 行，
同一场景恢复为 1/1、oracle 等价。

导入路径本身不会触发替换：`ImportRecords` 在写之前用 `GetByID` 拒绝已存在的
id，文档内重复由 `seen` 拒绝（[portability.go](../../internal/app/lotteryapp/portability.go)
第 529–541 行）。但 `SaveBatch` 是仓储方法，SQL 是 `INSERT OR REPLACE`；
实现草图把这一步作为**必须项**，不依赖“调用方不会替换”的隐含假设。

### 5.7 迁移/自举兼容

- 真实迁移 1–12 全量应用到新库，批量导入 1k，再关闭仓储、重跑 `Up(0)`
  （无变更）；再 `Down(3)` 回滚 000012–000010，再 `Up(0)` 重放；重开仓储后
  基表/FTS 各 1,000、触发器 3、LIKE oracle 等价。000010 的回填是幂等的，
  没有重复索引。
- 自举路径：先 `Up(9)`（停在 000010 之前），打开仓储触发
  `createTables` + `ensureSearchIndex`（自建 FTS/触发器/回填），批量导入 1k，
  关闭后再 `Up(0)` 应用 000010–000012；重开仓储仍是 1,000/1,000、触发器 3。
- 因此方案 b 无需改 migration；它只在运行时临时改变触发器存在性，提交后恢复成
  migration/`ensureSearchIndex` 期望的同一组 DDL。

### 5.8 app↔repository 接口

- **方案 b（按 `SaveBatch` 分块）不需要接口变更。** `ImportRecords` 已探测
  `batchWriter`（未导出的 `SaveBatch([]*lottery.LotteryRecord) error`），
  仓储实现内部怎么维护索引对 app 不可见；`ImportResult`、拒绝原因、失败回退、
  分块常量都不变。
- **整导入单事务需要新接口或改 app 的事务边界**（例如新增
  `ImportRecordsInTx`/仓储批量导入方法），因为当前 app 只能通过 `SaveBatch`
  的返回值判断每块是否提交，且每块本身就是一个事务。原型为了测这个上界，用
  “累计到预期条数才提交”的包装器；这不是现有 API 能表达的行为。
- 现有 `WithTx` 作用域仓储的 `ftsAvailable` 零值是 `false`，并且 `SaveBatch`
  走调用方执行器；实现草图建议只在 `r.exec == nil && r.ftsAvailable` 时走批量
  路径，`WithTx`/fake/无索引场景保持当前逐条路径，避免把 DDL 塞进调用方事务。

## 6. 推荐

### 6.1 GO：按 `SaveBatch` 分块实现方案 b（安全版）

验收目标是 10k 导入约 **1.37 s（1.90x）**；如果评审只接受 FTS 一项改动、
保留逐条 `Exec`，目标约 **1.72 s（1.52x）**。两者都不改 app 层和迁移。

实现草图（`internal/infra/sqlite/lottery.go`，未实现）：

```go
const ftsBulkMinRecords = 16 // 低于此值走既有逐条触发器路径

func (r *LotteryRepository) SaveBatch(records []*lottery.LotteryRecord) error {
    if r.exec != nil || !r.ftsAvailable || len(records) < ftsBulkMinRecords {
        return r.saveBatchPerRow(records) // 现有逻辑，原样保留
    }
    tx, err := r.db.Begin()
    if err != nil {
        return err
    }
    if err := bulkSaveLotteryRecords(tx, records); err != nil {
        _ = tx.Rollback()
        return err
    }
    return tx.Commit()
}

// bulkSaveLotteryRecords 在一个事务内完成：
//  1. DROP 三个 lottery_records_fts_* 触发器；
//  2. DELETE FROM lottery_records_fts
//       WHERE rowid IN (SELECT rowid FROM lottery_records WHERE id IN (...))；
//  3. prepared INSERT OR REPLACE 记录 + VRF key（沿用 saveLotteryRecord 的 SQL）；
//  4. INSERT INTO lottery_records_fts SELECT lower(...) ... WHERE rowid NOT IN (...)；
//  5. CREATE TRIGGER IF NOT EXISTS 三个触发器（DDL 与 ensureSearchIndex 共享常量）；
//  6. 返回，由调用方 Commit/Rollback。
func bulkSaveLotteryRecords(tx *sql.Tx, records []*lottery.LotteryRecord) error
```

- 推荐把 `ensureFTSTable` 里的触发器 DDL、批量补索引 SQL 抽成同一份常量/函数，
  避免 runtime 的 `CREATE TRIGGER` 文本与 migration 000010 漂移；如果不想动
  `search.go` 的生成器，至少在 `sqlite` 包内放一份共享字符串，并由测试对比
  `sqlite_master` 中的 `sql`。
- `DROP`/`CREATE` 必须与 `saveLotteryRecord` 的插入在同一 `*sql.Tx` 内；失败
  `Rollback` 会自动恢复触发器。不要用 `db.Exec` 在事务外做 DDL。
- 小批次回退到现有路径；`SaveBatch` 的“全有或全无”契约不变，app 的失败回退
  逻辑无需修改。
- 不需要改 `lottery.Repository`、`batchWriter`、`ImportRecords`、分块常量或
  `ImportResult`。

### 6.2 不做：整导入单事务、external-content、逐块 rebuild、optimize

- 单事务比按块批量快 210.9 ms，但写锁 631 ms 且覆盖整个导入；不满足现有
  512 条/1 MiB 分块对写锁的约束，且需要新 API。
- external-content 需要持久视图/表结构变更与迁移/自举重写；直接指向基表则
  `lower()` 语义不成立。
- 逐块 rebuild 9.17 s、库 +68.4%；`optimize` 让库更大；两者都没有收益证据。

### 6.3 预期实现后的测试计划

1. **仓储层**（`internal/infra/sqlite/lottery_batch_test.go` 扩展）：
    - 批量 `SaveBatch` 后基表/FTS 行数相等、触发器 3 个；
    - `ListMatching` 结果等于 LIKE oracle（可复用/扩展现有
      `TestLotterySearchMatchesLikeOracle`，增加一次批量写入）；
    - 批量后 `repo.Save`/`UPDATE`/`DELETE` 仍由触发器维护（现有
      `TestLotterySearchIndexIsUsedAndMaintained` 的路径重跑）；
    - 同一 id 的 `INSERT OR REPLACE` 经 `SaveBatch` 后 FTS 行数不增长；
    - 注入失败（例如抽一个可在补索引后返回错的测试钩子，或把同一组 helper 放进
      调用方事务再返回 sentinel）后基表/FTS/触发器均回到旧状态；
    - `WithTx` 作用域仍走现有逐条路径，不因批量路径改变调用方事务行为。
2. **app 层**（`internal/app/lotteryapp/portability_batch_test.go`）：
    - 真实仓储 + 512×2 文档，第 2 块失败（可用临时 `BEFORE INSERT` 触发器或测试
      钩子）后 `Imported=1000`、无重复、无半块；
    - 文档内重复、已存在 id、非法证明的拒绝顺序与逐条路径一致（现有测试已覆盖
      fake，补一个真实仓储的对照）。
3. **迁移/自举**（`internal/infra/migrate`）：
    - 真实迁移到 12 → 批量导入 → `Down(3)`/`Up(0)` 后数据与索引一致；
    - 停在 9 → 仓储自举 → 批量导入 → `Up(0)` 后回填不重复（原型已验证的路径）。
4. **并发/崩溃**：
    - 导入期间并发 `ListMatching` 读者不报错、每次读到的基表/FTS 行数相等；
    - 并发写者等待 ≤ 单块锁时间后成功；`-race` 跑导入/搜索组合；
    - 强杀子进程后重开：`integrity_check=ok`、触发器 3、行数是 512 的倍数或 0。
5. **门槛**：按仓库要求跑 `just check`、`just test`、`just lint`；涉及并发时
   `just race`；搜索/导入相关包至少
   `CGO_ENABLED=0 go test ./internal/infra/sqlite ./internal/app/lotteryapp -count=1`。
   bench 若要加臂，单独评审，不把 `/tmp` 原型代码入库。

## 7. 限制

- 原型是 `/tmp` 下的独立程序，不是生产实现的补丁；`saveLotteryRecord`/触发器
  DDL/补索引 SQL 是从仓库复制的，生产代码没有任何改动，也没跑仓库测试。
- 只测了 1k/10k；没有测 64 MiB 上限（约 72k 条 927 B 记录）。批量补索引的
  `WHERE rowid NOT IN (SELECT rowid FROM fts)` 是每块全表/全索引扫描，规模增大
  时是 O(块数 × 已索引行数) 的潜在成本；72k 条下是否仍低于 baseline 未测。
  备选优化是只索引本块插入的 rowid（例如记录插入前的 `max(rowid)`），但它对
  `INSERT OR REPLACE`/并发写入的适用条件需要单独证明，本文没有把它写成结论。
- 主测是共享机器上的 3 次交错运行（load 18.6–28.6），绝对值会漂；1k 的亚毫秒
  小批次更是如此。方向性由同 run 内的控制和仓库基准交叉核对支持，但不应把
  1.90x/1.52x 当成任何机器上的保证。
- CPU 用进程级 `getrusage`，包含并行预检；FTS 成本用“同插入方式的控制组相减”
  隔离，不是按函数计时。
- `c-rebuild-chunk` 只跑 1 次；`optimize`、external-content 只做 1k 探针。
  它们足以否决方案，但不足以给出这两个方向的精确成本曲线。
- 没有在原型上跑 race detector；批量写路径是单 goroutine，但 `ImportRecords`
  的并行预检和并发读者/写者的 race 检验要等生产实现后补。
- 没有实现后的迁移 000010–000012 之外的新迁移；没有验证多进程同时迁移/批量导入
  的锁竞争；没有验证 CLI/桌面/API 的端到端展示。
- 强杀测试没有精确命中 commit 写页的瞬间；SQLite 的 WAL 原子性由数据库保证，
  6 个场景只是抽样验证。
- 库大小是 checkpoint 后主库 + 侧车文件；不同文件系统/页缓存/自动 checkpoint
  时点可能让绝对 KiB 漂移，少量差异不应当作索引结构结论。

## 8. 复跑命令

原型（全部在 `/tmp`，不修改仓库）：

```bash
cd /tmp/aurora-fts-bulk

# 构建（模块通过 replace 指向 /workspace/aurora）
GOFLAGS=-mod=mod CGO_ENABLED=0 go build -buildvcs=false -o proto .

# 主测：1k + 10k，每个臂 3 次交错，输出原始 JSON 到 results/
./proto -mode bench -runs=3

# 正确性/事务/并发/migration 检查（11 项）
./proto -mode verify

# 小批次阈值（1–32 条，21 次重复）
./proto -mode small -records=32 -small-repeats=21

# 方案 c / external-content / rebuild 探针
./proto -mode external

# optimize 探针
./proto -mode optimize

# SIGKILL 恢复（6 个场景）
./proto -mode crash
```

产物在 `/tmp/aurora-fts-bulk/results/`：`bench-<unix>.json` 是原始样本，
`bench-final-<unix>.log` 是完整日志；直接看 JSON 的
`variant/n/run/elapsed_ms/lock_*/db_kib/index_ms` 字段复算表格。

仓库基准交叉核对（只运行，不改文件）：

```bash
cd /workspace/aurora
CGO_ENABLED=0 go test ./bench -run '^$' \
  -bench 'BenchmarkLotteryImportEndToEnd/10000' -benchtime=1x -count=1
```

生产实现落地后，建议再跑仓库门槛：

```bash
cd /workspace/aurora
CGO_ENABLED=0 go test ./internal/infra/sqlite ./internal/app/lotteryapp -count=1
CGO_ENABLED=1 go test -race ./internal/infra/sqlite ./internal/app/lotteryapp -count=1
just check
just test
just lint
```

## 9. 范围与验证记录

- 仓库写入：仅本文档。未改 `migrations/`、`internal/`、`bench/`、`formal/`、
  `justfile` 或共享文档；未执行 git commit/push。
- 原型写入：`/tmp/aurora-fts-bulk`（Go 源、缓存的 10k 数据集、`results/`）。
- 已运行：原型 `-mode bench -runs=3`（最终结果 `bench-1796988331.json`）、
  `-mode verify`（12/12 PASS）、`-mode small -records=32 -small-repeats=21`、
  `-mode external`、`-mode optimize`、`-mode crash`（6/6 场景）；仓库
  `BenchmarkLotteryImportEndToEnd/10000` 1x 交叉核对（2601.3 ms、20464 KiB）。
