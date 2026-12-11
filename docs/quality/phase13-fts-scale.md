# 阶段 13：抽奖批量导入的 FTS 补索引按块 rowid 收敛

**日期：** 2026-12-11
**基线提交：** `24e627b8`（任务开始时 main，工作区干净；测量期间 main 被并行任务推进，
本次改动只有 [lottery.go](../../internal/infra/sqlite/lottery.go)、新增
[lottery_bulk_chunk_index_test.go](../../internal/infra/sqlite/lottery_bulk_chunk_index_test.go)
与本文件）
**测量工具：** `/tmp/aurora-fts-extreme`（阶段 12 保留的独立 Go 模块，
`replace github.com/pplmx/aurora => /workspace/aurora`；只经真实
`lotteryapp.ImportRecords`、`sqlite.LotteryRepository` 与 `domain/lottery` 调用生产代码）。
同一 harness 在改动前后各编译一个二进制：`ftsx-old`（基线 `24e627b8` 的代码）与
`ftsx-new`（本文件描述的代码），两臂只差仓库代码，其余编译参数相同。
**环境：** AMD EPYC 7742（128 vCPU，2 socket），内存 2003 GiB，Linux 5.15 x86_64；
Go 1.27.4，`CGO_ENABLED=0`，`modernc.org/sqlite v1.62.0`；overlay 文件系统，测量时
`/` 余 74 GiB；共享机器，各轮 load average（1/5/15 分钟）见 §4.6。
**结论先行：** **GO**。72,000 条经真实 `ImportRecords` 导入：中位 **19,284.8 → 11,649.2 ms
（1.66x，-39.6%）**；每块写锁 p50 **117.7 → 53.5 ms**、p95 **180.3 → 85.2 ms**、
max **202.9 → 95.0 ms**，旧实现"块越靠后越慢"的增长消失（首 10 块均值 37.2 → 183.3 ms，
新实现 34.1 → 66.9 ms，且 0 块超过 100 ms）。10,000 条：中位 **1,376.7 → 1,347.2 ms
（-2.1%）**，没有回归。72k 全量正确性通过：base==fts==72,000、索引文本逐字等于 `lower()`
投影、触发器 3 个、`integrity_check=ok`、112/112 搜索 oracle 相等；库大小
137,524 → 137,168 KiB。唯一的语义变化是批量块不再"顺便修复"本块之外缺失的索引行
（§2.4、§6）。

## 1. 结论

1. **实现**：`bulkSaveLotteryRecords` 的第 5 步由全局
   `INSERT ... WHERE rowid NOT IN (SELECT rowid FROM lottery_records_fts)` 改为块内两步：
   先 `SELECT rowid FROM lottery_records WHERE id IN (...)` 取本块 id 的当前基表 rowid，
   再 `INSERT INTO lottery_records_fts ... SELECT ... WHERE rowid IN (...)`。占位符按每
   400 个 id/rowid 一条语句分批；块内重复 id 先由 `INSERT OR REPLACE` 收敛，再按 rowid
   唯一写入。摘触发器、清理被替换索引行、写入、清理复用 rowid、重建触发器的事务顺序和
   `>=16` 记录 / `WithTx` / 小块的路径选择均未改动。
2. **72k 端到端**：同一 63,636,895 B 文档（`unique` 形状）三次交错测量，旧实现
   19,813.2 / 19,284.2 / 19,284.8 ms，新实现 11,458.7 / 11,649.2 / 11,680.1 ms；
   中位 19,284.8 → 11,649.2 ms，**1.66x / -39.6%**，明确低于阶段 12 的 19.3–19.6 s。
3. **10k 不回归**：1,370.2 / 1,387.1 / 1,376.7 ms → 1,347.2 / 1,348.1 / 1,323.3 ms，
   中位 **-29.5 ms（-2.1%）**；每块锁求和 834.3 → 797.4 ms，总时间差与锁内成本差一致。
4. **写锁按块收敛**（72k，141 块 = 140×512 + 320）：旧实现 p50 117.7 ms、p95 180.3 ms、
   max 202.9 ms，末 10 块均值 183.3 ms；新实现 p50 53.5 ms、p95 85.2 ms、max 95.0 ms，
   末 10 块均值 66.9 ms。锁内总时间 15,406 → 7,709 ms（-50%）。
5. **正确性**：72k 库未自举直接检查 base=72,000、fts=72,000、missing/orphan/index-text 全 0、
   触发器 SQL 与自举快照一致、`integrity_check=ok`、`foreign_key_check` 0 行；全量逐字段
   比较（含重新推导 `Verified`）0 差异，搜索 112/112 与 LIKE oracle 逐 id、逐顺序相等。
   旧实现同一校验也通过，两臂结果一致。
6. **库大小**：72k 主库 137,524 → 137,168 KiB（-356 KiB，-0.26%）；页数 34,381 → 34,292，
   freelist 217 → 118 页；`dbstat` 对象总字节 139,935,744 → 139,976,704（+40,960）。
   差异是空闲页/布局分布，不是索引结构或行内容变化。10k 为 19,888 → 19,576 KiB。
7. **测试与门禁**：新增 5 个 sqlite 测试与 1 个 1:1/文本/orphan 断言 helper；既有
   bulk、属性、迁移、替换测试未改且通过。全仓 `golangci-lint` 0 issues；race 与全量
   测试结果见 §5.4（未跳过、未削弱任何测试）。
8. **唯一语义差异**（已论证、见 §2.4）：旧全局 `NOT IN` 会顺带给"本块之外、基表有行但
   索引无行"的任意 rowid 补索引；新实现只保证本块 rowid 1:1。仓储打开时的
   `ensureSearchIndex` 仍会全量回填（[search.go](../../internal/infra/sqlite/search.go) 未改），
   所有经仓储 API 可达的状态都不存在这种缺失行，因此这不是可观察行为变化；仅在手工破坏
   索引后不重开仓储的非常规场景下少一次偶然修复。

## 2. 实现

### 2.1 SQL 前后对照

旧实现每块执行一条全表/全索引语句：

```sql
INSERT INTO lottery_records_fts (rowid, id, seed, participants, winners)
SELECT rowid, lower(id), lower(seed), lower(participants), lower(winners)
FROM lottery_records
WHERE rowid NOT IN (SELECT rowid FROM lottery_records_fts)
```

新实现每块执行两条（512 条块按 400 上界拆成 2+2 条）：

```sql
-- 1) 本块 id 的当前基表 rowid（主键查找，≤400 个 id）
SELECT rowid FROM lottery_records WHERE id IN (?, ?, ...);

-- 2) 只给这些 rowid 写索引行（≤400 个 rowid）
INSERT INTO lottery_records_fts (rowid, id, seed, participants, winners)
SELECT rowid, lower(id), lower(seed), lower(participants), lower(winners)
FROM lottery_records
WHERE rowid IN (?, ?, ...)
```

`bulkSaveLotteryRecords` 的步骤保持原样，只有第 5 步替换：

1. DROP 三个 FTS 触发器；
2. 按 id 删除被替换记录的旧索引行；
3. prepared 写入记录与 VRF key（与 `saveLotteryRecord` 同一组 SQL 常量）；
4. 再按 id 删除新 rowid 上的旧索引行（覆盖 rowid 复用留下的陈旧行）；
5. **块内 rowid 补索引**（上面的两条语句）；
6. 重建三个触发器并提交。

`lotteryFTSMaintenanceStatements` 随之改名为 `lotteryFTSTriggerStatements`，只生成触发器
DDL；`ftsBulkDeleteIDsPerStatement` 改名为 `ftsBulkIDsPerStatement`，同时约束删除与
补索引的参数个数。

### 2.2 只索引本块 rowid 的语义论证

事务开始时，既有行的索引是完整的：仓储打开时 `ensureSearchIndex` 回填所有"基表有行、
索引无行"的 rowid，此后每次 `Save`/`SaveBatch`/触发器都维护它，不会留下缺失行。旧版本
逐条替换可能留下**多余**的陈旧索引行（阶段 12 D1，基线 `8401278e` 已修，逐条路径现在
也会先删旧索引行），旧库里的这类残留由第 4 步在 rowid 被复用时清掉。

块内：

- 第 2 步删除本块 id 在**当前**基表中所对应 rowid 的索引行，覆盖 `INSERT OR REPLACE`
  将要删除的旧行；
- 第 3 步写入后，本块每个 id 在基表恰有一行；重复 id 由 `INSERT OR REPLACE` 收敛到最后
  一条，rowid 可能新分配或复用；
- 第 4 步删除这些 rowid 上的任何索引行。正常情况是空操作；rowid 复用时清掉陈旧文本。
  它同时保证第 5 步的普通 `INSERT` 不会与已存在的 FTS rowid 冲突；
- 第 5 步按 id 解析出**唯一**的 rowid 集合（重复 id 只解析到同一行），再用基表自己的
  `lower()` 投影写索引。文本生成方式与 `_ai` 触发器逐字相同，不经过 Go 侧 Unicode
 折叠，因此 ASCII 大小写折叠与触发器一致；
- 本块之外的基表行不被读写索引行。

因此提交后本块每个基表 rowid 恰有一条正确索引行，本块之外的既有索引行不被触碰；
事务失败时数据与 DDL 一起回滚，`SaveBatch` 的"旧状态或完整块"契约不变。

### 2.3 参数上界与块内重复 id

- `ftsBulkIDsPerStatement = 400`，两种 `IN (...)` 都不会接近 SQLite 的 host 参数上限；
  512 条导入块产生 2 条 rowid 查询 + 2 条索引插入，仍在同一事务/同一把写锁内。
- 重复 id：`SELECT rowid ... WHERE id IN (...)` 由 `id` 主键保证每个 id 至多返回一行，
  `rowid IN (...)` 再按 rowid 去重；不会出现一条基表行对应两条索引行。块内重复 id 的
  最终文本取最后一条记录，与逐条路径一致。
- 空 id 子集只会出现在空块（不会走 `SaveBatch` 的 `>=16` 分支），写出 0 行。

### 2.4 与旧实现的结构性差异

旧语句的条件是"基表 rowid 不在索引里"，所以它除了补本块还顺带修好任意历史缺失行。
新语句只覆盖本块。可达状态分析见 §2.2：仓储打开时的全量回填 + 所有写路径的维护使得
"本块之外缺失索引行"只能由手工破坏（例如关掉触发器直接写基表）产生，不属于受支持状态；
一旦重开仓储，`ensureFTSTable` 的全局回填仍会修复（该函数在 `search.go`，本次未改）。
两种实现都**不**清理本块之外的多余陈旧索引行，这一点没有变化。该差异在 §6 作为限制保留。

## 3. 测量方法

### 3.1 两臂与计时口径

- `ftsx-old` 在改动源码**之前**从基线 `24e627b8` 编译；`ftsx-new` 在改动之后编译。
  两者使用同一 harness、同一 Go 1.27.4、同一 `modernc.org/sqlite` 版本，只有 `replace`
  指向的仓库代码不同。
- 计时对象是 `lotteryapp.ImportRecords(repo, document)` 的整次调用（JSON 解码、字段校验、
  exists 检查、512 条/1 MiB 分块、`SaveBatch` 写入），与 `bench/import_bench_test.go`
  的端到端口径一致；文档读取与仓储打开在计时之外。
- 每块写锁/事务耗时由 harness 包装真实仓储的 `SaveBatch` 记录：`sql.DB.Begin()`
  （DSN `_txlock=immediate`）到 `Commit` 返回的墙钟，单进程时等于本块持有写锁的时间。
- 每轮用全新数据库；两臂交错顺序固定为 old72 → new72 → old10 → new10，共 3 轮，
  全程串行，不与其他测量并行。

### 3.2 数据集

| 形状     | 条数   | 压缩文档字节 | 分块                                          |
| -------- | ------ | ------------ | --------------------------------------------- |
| `unique` | 10,000 | 8,828,895    | 20 块（19×512 + 272）                         |
| `unique` | 72,000 | 63,636,895   | 141 块（140×512 + 320），低于 64 MiB 导入上限 |

两个文档与阶段 12 的同一形状字节数一致，可直接对照阶段 12 的旧实现数字。

### 3.3 指标

- **总时间**：`ImportRecords` 墙钟（ms）。
- **每块写锁**：各块 `SaveBatch` 墙钟的 min/p50/p95/max 与求和；p95 用
  `sorted[int(0.95*(n-1))]`，与 harness 阶段 12 的 `summarize` 相同。
- **库大小**：干净关闭后的主库 + `-wal` + `-shm`；`dbsize` 另做
  `wal_checkpoint(TRUNCATE)` 与 `dbstat` 分解。
- **正确性**：`inspect`（不经过仓储自举，直接驱动层检查）+ `verify -full -dense runner`
  （逐字段比较、重新推导 `Verified`、搜索词去重后 28 个 × 4 种窗口 = 112 组与 LIKE
  oracle 比较）。

## 4. 数据

### 4.1 端到端总时间

| 轮次 | 旧 72k ms | 新 72k ms | 旧 10k ms | 新 10k ms |
| ---- | --------- | --------- | --------- | --------- |
| 1    | 19,813.2  | 11,458.7  | 1,370.2   | 1,347.2   |
| 2    | 19,284.2  | 11,649.2  | 1,387.1   | 1,348.1   |
| 3    | 19,284.8  | 11,680.1  | 1,376.7   | 1,323.3   |
| 中位 | 19,284.8  | 11,649.2  | 1,376.7   | 1,347.2   |

72k 中位 1.66x（-39.6%）；10k 中位 -2.1%。阶段 12 的旧实现 72k 为 19,280.0–19,645.6 ms，
与本轮旧臂同量级，说明本轮条件与阶段 12 可比。

### 4.2 每块写锁（72k，141 块）

| 臂   | 轮 | p50 ms | p95 ms | max ms | sum ms |
| ---- | -- | ------ | ------ | ------ | ------ |
| 旧   | 1  | 117.7  | 180.3  | 202.9  | 15,809 |
| 旧   | 2  | 116.7  | 179.8  | 196.7  | 15,406 |
| 旧   | 3  | 118.6  | 176.2  | 191.6  | 15,414 |
| 新   | 1  | 52.5   | 82.7   | 90.0   | 7,583  |
| 新   | 2  | 53.8   | 84.4   | 95.0   | 7,709  |
| 新   | 3  | 53.5   | 85.2   | 94.8   | 7,769  |

- 旧实现首 10 块均值 37.2 ms、末 10 块均值 183.3 ms（第 1 轮），锁时间随已索引行数增长；
  新实现 34.1 → 66.9 ms（第 1 轮），增长主要来自固定单块成本与 WAL 自动 checkpoint。
- 旧实现 141 块中 85 块 >100 ms、27 块 >150 ms；新实现 0 块 >100 ms。
- 新实现 p95 - p50 ≈ 32 ms；[INFERENCE] 这是 WAL 每约 1000 页自动 checkpoint 的周期性尖峰，
  不是补索引扫描，未单独用 `wal_autocheckpoint=0` 对照验证。
- 10k 每块锁：旧 p50 39.0/40.9/39.1、p95 56.5/57.3/55.6、max 58.7/60.7/59.0、sum
  830.8/847.2/834.3 ms；新 p50 36.1/36.2/35.7、p95 56.3/54.5/53.6、max
  67.3/67.1/69.7、sum 803.8/797.4/778.4 ms。p50 与总和下降，单块 max 略高（单块噪声）。

### 4.3 锁内/锁外成本拆分

| 臂 | 轮 | 总时间 ms | 锁求和 ms | 锁外 ms |
| -- | -- | --------- | --------- | ------- |
| 旧 | 2  | 19,284.2  | 15,406    | 3,878   |
| 新 | 2  | 11,649.2  | 7,709     | 3,940   |

锁外成本（JSON 解码、校验、exists 检查、分块）两臂都在 3.87–4.00 s，本次改动只影响
写事务内部：写事务从约 15.4 s 降到约 7.7 s（-50%），端到端因此少约 7.6 s。

### 4.4 库大小与索引布局

| 库     | 主库 KiB | 页数   | freelist 页 | dbstat 对象字节 |
| ------ | -------- | ------ | ----------- | --------------- |
| 72k 旧 | 137,524  | 34,381 | 217         | 139,935,744     |
| 72k 新 | 137,168  | 34,292 | 118         | 139,976,704     |
| 10k 旧 | 19,888   | —      | —           | —               |
| 10k 新 | 19,576   | —      | —           | —               |

72k 的 `dbstat` 分项：`lottery_records` 59,129,856 两臂相同；`lottery_records_fts_data`
43,982,848 → 44,019,712（+36,864）；`_fts_content` 21,123,072 相同；`_fts_docsize`
999,424 相同；`_fts_idx` 69,632 → 73,728（+4,096）。新实现对象字节多 40,960、空闲页少
405,504，最终主库小 364,544 字节；这是 B 树/空闲页布局差异，不是索引行数或内容差异
（§4.5 的 1:1 与逐字比较可证）。

### 4.5 正确性（72k）

`ftsx inspect`（驱动层，不执行仓储自举）对两臂输出相同：

```text
base=72000 fts=72000 mod512=320 triggers=[lottery_records_fts_ad lottery_records_fts_ai lottery_records_fts_au]
integrity=ok index_mismatch=0 missing=0 orphan=0
```

`ftsx verify -full -dense runner`：

```text
VERIFY db=... pass=true base=72000 fts=72000 missing_rows=0 extra=0 field_mismatch=0
       verify_fail=0 oracle=112/112 failures=[]
```

即：72,000 行逐字段（含 VRF key、JSON 数组、`Verified`）与源文档一致；搜索词去重后
28 个 × 4 种 `limit/offset`（112 组）全部与 LIKE oracle 逐 id、逐顺序相等；索引文本、
缺失行、孤儿行全 0；
`integrity_check=ok`、`foreign_key_check` 0 行。10k 同样全量通过（112/112 oracle）。

### 4.6 CPU、内存与负载

| 臂     | 轮  | CPU user ms | CPU sys ms | VmHWM KiB | 累计分配 MiB | load 开始（1/5/15） | load 结束      |
| ------ | --- | ----------- | ---------- | --------- | ------------ | ------------------- | -------------- |
| 旧 72k | 1   | 32,908      | 4,073      | 316,784   | 615.7        | 9.49/6.01/7.56      | 8.61/6.04/7.54 |
| 新 72k | 1   | 27,003      | 2,320      | 315,704   | 630.7        | 8.61/6.04/7.54      | 7.83/5.96/7.50 |
| 旧 10k | 1   | 3,729       | 127        | 59,316    | 85.8         | 7.83/5.96/7.50      | 7.83/5.96/7.50 |
| 新 10k | 1   | 3,709       | 149        | 58,460    | 87.9         | 7.83/5.96/7.50      | 7.52/5.93/7.48 |

72k CPU 时间（user+sys）37.0 → 29.3 s（-21%），VmHWM 基本不变（309–317 MiB）；10k CPU
3.86 s 两臂相同。各轮 1/5/15 分钟 load 在 6.5–9.5 之间，单轮内最大漂移约 1/5 分钟 1.4；
测量顺序交错，结论取 3 轮中位与方向，不依赖单个绝对值。共享机器上的绝对毫秒会漂移。

## 5. 测试

### 5.1 新增测试

`internal/infra/sqlite/lottery_bulk_chunk_index_test.go`（同包）：

| 测试                                                             | 断言                                                                                                                                                                          |
| ---------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `TestLotteryBulkSaveBatchIndexesOnlyTheChunk`                    | 已有 8 条逐条写入的索引行之上再跑 32 条批量块：base==fts==40、索引文本逐字等于 `lower()` 投影、无缺失/孤儿行、触发器 DDL 与自举快照相同、LIKE oracle 相等                     |
| `TestLotteryBulkSaveBatchChunkLocalIndexDeduplicatesIDs`         | 20 条块中 4 个 id 再重复一次且文本不同：基表收敛为 16 行、索引 16 行、最后一条获胜、旧 seed 不再可搜索、oracle 相等                                                           |
| `TestLotteryBulkSaveBatchChunkLocalIndexBatchesLargeChunks`      | 807 条块（>2×400）走多条 id/rowid 语句：base==fts==807、索引文本 1:1、触发器恢复、oracle 相等                                                                                 |
| `TestLotteryBulkSaveBatchChunkLocalIndexKeepsLaterTriggerWrites` | 批量块之后 `UPDATE`/`DELETE`：旧文本移出索引、新文本可搜索、1:1 不变量保持                                                                                                    |
| `TestLotteryBulkSaveBatchChunkLocalIndexClearsStaleReusedRowID`  | 显式构造历史陈旧状态（删掉 `_ad` 触发器后删基表行，index row 留在禁用的 rowid；重开仓储自举只补缺失行、不删孤儿），再让批量块复用该 rowid：新文本入索引、无重复行、触发器恢复 |
| `assertLotteryIndexMatchesBase` helper                           | 双向检查：每个基表 row 有且仅有一条索引行、索引文本等于 `lower()` 投影、无孤儿索引行                                                                                          |

这些测试不依赖计时，默认 suite 中运行；没有新增 72k 慢测试（原因见 §6.9）。

### 5.2 既有测试

未修改这些文件，全部保持通过：

- `lottery_bulk_test.go`：批量/逐条逐字段一致、替换不泄漏索引行、rowid 复用清陈旧行、
  触发器恢复后 INSERT/UPDATE/DELETE、失败整块回滚、调用方事务原子性、路径选择、
  `WithTx` 大块、并发读者写者。
- `lottery_bulk_property_test.go`：100 组生成数据（含 NUL、通配符、反斜杠、Unicode、
  短词、空白）批量写入 + 批量改写，搜索与 LIKE oracle 全等、base==fts、触发器 3 个。
- `lottery_bulk_migration_test.go`：真实迁移到 12 后批量导入、回滚 000010–12 后重开回填、
  自举库再跑迁移，两方向都保持 1:1。
- `lottery_replace_index_test.go`：单条替换不留下陈旧索引行（逐条路径未改）。

### 5.3 变异对照（人工验证测试判别力）

| 变异                                                                  | 预期失败                                         | 实测                                                                                                                                                 |
| --------------------------------------------------------------------- | ------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------- |
| 在 `indexLotteryBatch` 子块循环末尾加 `break`，只索引第一个 ≤400 子块 | 807 条块的后 407 行没有索引行                    | **FAIL** `TestLotteryBulkSaveBatchChunkLocalIndexBatchesLargeChunks`：`missing index rows` 非 0，搜索 `Bulk-large-ID-806` 返回空                     |
| 删除第 4 步（插入后按 id 清理复用 rowid 的索引行）                    | 复用的 rowid 已有陈旧 FTS 行，普通 `INSERT` 冲突 | **FAIL** `TestLotteryBulkSaveBatchChunkLocalIndexClearsStaleReusedRowID`：`index lottery batch: insert lottery index rows: constraint failed (1555)` |

补充发现：既有 `TestLotteryBulkSaveBatchReindexesReusedRowIDs` 在当前基线上不再真正构造
陈旧索引行。阶段 12 的 D1 修复（`8401278e`）让逐条 `Save` 在 `INSERT OR REPLACE` 前先
按 id 删除旧索引行，所以"同一记录 save 两次"后基表只有 1 行（rowid 2）、索引只有 1 行，
删行后索引回到 0 行，没有遗留孤立行。该测试仍然通过，但第 4 步的用例由本次新增测试
显式构造（上面第二条变异证明它会失败）；本次按写入范围要求没有改既有测试文件。

### 5.4 门禁

| 命令                                                                                                  | 结果                                                          |
| ----------------------------------------------------------------------------------------------------- | ------------------------------------------------------------- |
| `CGO_ENABLED=0 go test ./internal/infra/sqlite -count=1`                                              | PASS（15 s 量级）                                             |
| `CGO_ENABLED=0 go test ./... -count=1`                                                                | PASS，exit 0，40 个包 ok（root module；并行任务改动同轮存在） |
| `CGO_ENABLED=1 go test -race -count=1 ./internal/infra/sqlite ./internal/app/lotteryapp ./properties` | PASS：sqlite 121.0 s、lotteryapp 9.3 s、properties 177.4 s    |
| `golangci-lint run`（全仓）                                                                           | 0 issues                                                      |
| `gofmt -l -s` / `goimports -l`（本次两个 Go 文件）                                                    | 无输出                                                        |
| `rumdl check docs/quality/phase13-fts-scale.md`                                                       | PASS                                                          |

## 6. 限制

1. **`WithTx` 作用域仍是逐条路径**（本次未改）：调用方事务里的 72k `SaveBatch` 仍付
   逐条触发器成本并全程持锁，阶段 12 测得 19.6 s；本次没有重测，也不应把 11.6 s 套到
   这条路径上。
2. **207k 最小记录上限未重测。** [INFERENCE] 块数更多、旧实现 O(块×已索引行) 成本占比
   更高，新实现的相对收益应更大，但没有实测数据，不写成结论。
3. **并发导入未重测。** 本次只测单进程；双写者 busy 后的逐条回退、`base==fts` 陈旧行
   缺陷（阶段 12 D1，基线 `8401278e` 已修）路径未改动，但没有在新实现上重跑并发实验。
4. **WAL 自动 checkpoint 尖峰仍在。** 新实现 72k 有 0 块 >100 ms，但 p95 比 p50 高约
   32 ms；若要进一步压平，可在批量事务内调整 autocheckpoint，这属于新的取舍，本次未做。
5. **搜索延迟未重测。** 索引文本与行数在 72k 上与旧实现完全一致（§4.5），
   `ListMatching` 的候选/回退逻辑未改；搜索绝对值仍以阶段 12 的 72k 数据为准。
6. **库大小差不是结构结论。** 72k 主库小 356 KiB 来自空闲页/布局分布（§4.4），
   不应解读为索引缩水。
7. **语义差异：不回填本块之外的缺失行**（§2.4）。经仓储 API 可达状态不存在这种缺失；
   手工破坏索引后需重开仓储让 `ensureSearchIndex` 回填。
8. **共享机器噪声。** load 6.5–9.5、单轮内漂移约 1.4；绝对毫秒会漂，结论依赖同条件的
   交错两臂和 3 轮中位。
9. **没有新增 72k 慢测试。** 端到端 72k 在当前机器上约 11.6 s、文档 64 MiB、建库 137 MiB，
   放进默认 suite 会拖慢并可能因共享机器负载波动而误报；墙钟断言在共享机器上不稳定。
   复现路径保留在 §7 的真实 `ImportRecords` harness 命令里，未在仓库内新增重测试。
10. **`NOT IN` 只留在打开路径。** [search.go](../../internal/infra/sqlite/search.go) 的
    `ensureFTSTable` 仍用一次 `rowid NOT IN (SELECT rowid FROM fts)` 做打开时全量回填
    （本次不在写入范围）。它是每次打开执行一次、不是每块执行；72k 库上的打开成本未单独
    测量，不计入 §4.1 的导入时间。若要继续优化打开延迟，可给该回填加
    `SELECT COUNT(*)` 相等短路或迁移到 `user_version` 标记，本次未做。
11. **未采用的备选**：把补索引写成一条 `INSERT ... SELECT ... WHERE id IN (...)`（少一次
    rowid 往返，语义相同，但看不到 rowid 列表）；或在 Go 侧计算列值直接插入（会改变
    SQLite `lower()` 的 ASCII-only 折叠语义，拒绝）；或整批一个事务（阶段 12 测得 72k
    约 6.5 s，但写锁覆盖整个导入，超过 5 s busy timeout，阶段 10 已否决）。

## 7. 复跑命令

```bash
# 仓库测试与门禁（本次改动范围）
cd /workspace/aurora
CGO_ENABLED=0 go test ./internal/infra/sqlite -count=1
CGO_ENABLED=0 go test ./internal/infra/sqlite \
  -run 'TestLotteryBulk|TestLotterySaveBatch|TestBulkSaveBatchOn|TestReplacingARecord' -count=1 -v
CGO_ENABLED=0 go test ./... -count=1
CGO_ENABLED=1 go test -race -count=1 ./internal/infra/sqlite ./internal/app/lotteryapp ./properties
golangci-lint run ./internal/infra/sqlite/...

# 测量 harness（阶段 12 保留的独立模块）
cd /tmp/aurora-fts-extreme
go build -buildvcs=false -o ftsx-new .            # 当前代码

# 旧臂：把基线检出到独立 worktree，复制 harness 并把 replace 指向它
git -C /workspace/aurora worktree add /tmp/aurora-p13-old 24e627b8
cp -a /tmp/aurora-fts-extreme /tmp/aurora-p13-oldharness
sed -i 's#replace github.com/pplmx/aurora => /workspace/aurora#replace github.com/pplmx/aurora => /tmp/aurora-p13-old#' \
  /tmp/aurora-p13-oldharness/go.mod
(cd /tmp/aurora-p13-oldharness && go build -buildvcs=false -o ftsx-old .)

# 语料（与阶段 12 同形状；72k 压缩文档 63,636,895 B）
./ftsx-new gen -dir gen/unique10000 -shape unique -n 10000
./ftsx-new gen -dir gen/unique72000 -shape unique -n 72000

# 3 轮交错：old72 → new72 → old10 → new10（每轮全新数据库）
for round in 1 2 3; do
  ./ftsx-old import -db "db/p13-old72-r${round}.db" -doc gen/unique72000/records.json \
    -result "results/p13-old72-r${round}.json" -label "old72-r${round}"
  ./ftsx-new import -db "db/p13-new72-r${round}.db" -doc gen/unique72000/records.json \
    -result "results/p13-new72-r${round}.json" -label "new72-r${round}"
  ./ftsx-old import -db "db/p13-old10-r${round}.db" -doc gen/unique10000/records.json \
    -result "results/p13-old10-r${round}.json" -label "old10-r${round}"
  ./ftsx-new import -db "db/p13-new10-r${round}.db" -doc gen/unique10000/records.json \
    -result "results/p13-new10-r${round}.json" -label "new10-r${round}"
done

# 每轮时间/锁/库大小；锁分位数直接取 chunk_lock
for f in results/p13-*.json; do
  jq -r '[.label, (.import_elapsed_ms|tostring), (.chunk_lock.p50_ms|tostring),
          (.chunk_lock.p95_ms|tostring), (.chunk_lock.max_ms|tostring),
          (.chunk_lock.sum_ms|tostring), (.db_files.total_kib|tostring)] | @tsv' "$f"
done

# 正确性：先 inspect（不经仓储自举），再全量 verify
./ftsx-new inspect -db db/p13-new72-r3.db -result results/p13-new72-r3-inspect.json
./ftsx-new verify -db db/p13-new72-r3.db -records gen/unique72000/records.json \
  -full -dense runner -result results/p13-new72-r3-verify.json
./ftsx-old verify -db db/p13-old72-r1.db -records gen/unique72000/records.json \
  -full -dense runner -result results/p13-old72-r1-verify.json

# 库大小与分表占用
./ftsx-new dbsize -db db/p13-new72-r3.db -result results/p13-new72-r3-dbsize.json
./ftsx-old dbsize -db db/p13-old72-r1.db -result results/p13-old72-r1-dbsize.json
```

本轮原始结果 JSON 在 `/tmp/aurora-fts-extreme/results/p13-*.json`（本地证据，不入库）；
两臂二进制分别由基线 `24e627b8` 与本次工作区编译。
