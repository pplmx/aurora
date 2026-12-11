# 阶段 12：抽奖导入批量 FTS 索引的 72k 极限测量

**日期：** 2026-12-11
**基线提交：** `e33c9f86`（任务开始时 main；测量期间其他并行任务把 main 推进到
`ac57fdce`、`70b8eaf9`。本次涉及的文件
[lottery.go](../../internal/infra/sqlite/lottery.go)、
[portability.go](../../internal/app/lotteryapp/portability.go)、
[search.go](../../internal/infra/sqlite/search.go)、
[entity.go](../../internal/domain/lottery/entity.go)、
[dsn.go](../../internal/infra/sqlite/dsn.go) 与迁移 000010 在上述提交间逐字节相同，
`git diff e33c9f86..70b8eaf9 -- <这些路径>` 为空）
**测量工具：** `/tmp/aurora-fts-extreme`（独立 Go 模块，`replace github.com/pplmx/aurora => /workspace/aurora`，
只调用生产 `lotteryapp.ImportRecords`、`sqlite.LotteryRepository` 与 `domain/lottery`，
未修改仓库代码、测试、基准或迁移；本文件是本次唯一的仓库写入）
**环境：** AMD EPYC 7742（128 vCPU，2 socket），内存 2003 GiB，Linux 5.15 x86_64；
Go 1.27.4，`CGO_ENABLED=0`，`modernc.org/sqlite v1.62.0`；overlay 文件系统，
测量时 `/` 余 79 GiB；共享机器，每轮 load average（1/5/15 分钟）见各表
**结论先行：** 功能**GO**，性能声明**NO-GO**。72k 条经真实 `ImportRecords` 导入：
`unique` 形状（压缩文档 63.64 MB）三次 19.3–19.6 s，`bench` 形状（66.88 MB）一次
20.7 s，两者都在 64 MiB 压缩文档内，全量正确性通过；但这不是 10k 的线性外推：10k 1.396 s × 7.2 =
10.05 s，实际慢 1.95 倍，相对阶段 11 前分块逐条基线的收益从 10k 的 1.84x 降到 72k 的
1.12x。72k 在**压缩 JSON** 口径下才在 64 MiB 内；应用自己的 `lottery export` 是缩进 JSON，
72k 的导出为 77.96 MB（bench 形状 81.20 MB），`ReadImportFile` 会直接拒绝，真实导出
格式下 bench 形状的上限是 59,503 条。并发导入同一文档**不是**串行导入：6 次双进程
72k 实验中每次都有一个进程的 `SaveBatch` 在 5 s busy timeout 上失败，`ImportRecords`
静默改用逐条重放；其中 3 次在库里留下 1 条陈旧 FTS 行（`base=72000, fts=72001`），
重开数据库不会自愈。搜索结果仍与 LIKE oracle 全等（116/116），缺陷是索引行泄漏与
不变量破坏，不是数据损坏。`WithTx` 作用域确认仍走逐条路径（未提交 DDL 的
`PRAGMA schema_version` 探针对照通过），72k 在调用方事务里耗时 19.6 s 且全程持锁。
SIGKILL 强杀 4 次（4/9/14/18 s）后重开：已提交前缀均为 512 的整数倍、base==fts、
触发器齐全、`integrity_check=ok`，重导入按 exists 语义补齐到 72,000 并通过全量校验。

> **缺陷 D1 已修复（lead，提交 `8401278e`）：** 并发 busy 后的逐条回退会走
> `saveLotteryRecord` 的 INSERT OR REPLACE；该语句不触发 FTS delete 触发器，
> 留下旧 rowid 的孤儿索引行。修复在同一函数 INSERT 前按 id 删除旧索引行；
> 新增 `TestReplacingARecordLeavesNoStaleIndexRow` 覆盖单条替换，本节下面的
> D1 数字是修复前的测量，保留为复现记录。

## 1. 结论

1. **72k 正确性 GO。** 72,000 条真实 VRF 记录的导入：基表 72,000、FTS 索引 72,000、
   索引行文本与 `lower()` 投影逐字相等、触发器 3 个、`PRAGMA integrity_check=ok`、
   `foreign_key_check` 0 行；72,000 行逐字段与源文档一致（含由 `VerifyRecord` 重新
   推导的 `Verified` 位），每行重新验证 `IntegrityOK`；29 个搜索词 × 4 种
   `limit/offset` = 116 组结果与 LIKE oracle 逐 id、逐顺序相等。
2. **性能声明 NO-GO（按阶段 11 的 1.8–1.9x/线性外推口径）。** 同形 72k 三次
   19,280.0 / 19,614.8 / 19,645.6 ms（中位 19,614.8，极差 1.9%）；同形 10k 为
   1,395.7 ms。批量路径相对"逐条 + 每块一个事务"基线的倍率从 10k 的 1.84x 降到
   72k 的 1.12x（三对 22,246.2 / 21,979.6 / 22,057.9 ms 对 19,645.6 / 19,614.8 /
   19,280.0 ms）；per-record 单事务写入（`WithTx`，72k）也要 19,599.7 ms。原因是每块
   补索引的 `rowid NOT IN (SELECT rowid FROM lottery_records_fts)` 扫描随已索引行数
   增长：单进程 72k 每块锁时间从首块的 ~28 ms 涨到末块的 ~190 ms（末 10 块均值
   187.1 ms），10k 只从 ~28 ms 涨到 ~48 ms。
3. **整批单事务（诊断臂）能把写入压到 6,486.7 ms，但写锁就是 6.49 s，超过
   `_busy_timeout=5000`，不满足现有 512 条/1 MiB 分块的锁约束**；阶段 10 已否决该
   方案，本次不再推荐。若继续优化，阶段 11 §6 提的"只按本块 id 补索引"是直接
   对应本测量发现的方向，本次未实现、未改代码。
4. **64 MiB 上限需要按文档编码区分。** bench 形状压缩文档 926–929 B/条，72,000 条
   = 66,876,895 B（63.78 MiB），**能**导入；同一批记录经 `ExportRecords`
   （`json.MarshalIndent`）导出为 81,204,896 B（77.44 MiB），`ReadImportFile`
   报 `import file too large`。实测应用导出格式下 bench 形状最大 59,503 条
   （67,108,280 B，15.7 s 导入，校验通过）；"最小合法记录"（1 participant、1
   winner、pre-v1.31 无 key）压缩格式最大 207,469 条（67,108,852 B，69.9 s 导入，
   校验通过）。阶段 11 的"约 72k 条 927 B 记录"只在压缩文档口径成立。
5. **并发同文档导入不是串行的两次导入，不能按串行语义推断。** 6/6 次双进程 72k
   实验都出现（实验 1 的失败由计数与 5,008 ms 末块推断）：一个进程已导入全部
   72,000，另一个进程的 `Imported` 只有 17,408–47,717、其余以 `exists` 拒绝
   （两个进程的 `Imported` 之和可以超过实际行数，
   例如 10k 双进程各报 10,000）；同一 id 由后写者覆盖（`INSERT OR REPLACE`），
   同 id 不同 `block_height/timestamp` 的实验中最终 3,584 行走 A 文档、68,416 行走
   B 文档、0 行字段撕裂，即逐块 last-writer-wins。SQLite 只串行化单个写事务，
   本任务不声称导入级别串行。
6. **并发下暴露一个真实缺陷（低危，D1）：失败回退留下陈旧 FTS 行。** 双进程
   72k 实验中 6/6 次出现 `SaveBatch` 等到 5,006–5,011 ms（实验 1 由计数与末块耗时
   推断，其余 5 次直接记录到 `database is locked (5) (SQLITE_BUSY)`）；
   `ImportRecords` 静默按单条回退重放。
   回退路径的 `INSERT OR REPLACE` 命中已存在 id 时，`recursive_triggers=0` 使隐式
   DELETE 不触发 FTS 删除触发器，基表行移到新 rowid、旧 rowid 的索引行残留；3/6 次
   最终库为 `base=72000, fts=72001`、1 条孤儿索引行（重开不自愈）。最小复现见 §4.3，
   10k 库上一次 `repo.Save(已存在记录)` 即可稳定产生。搜索仍正确（oracle 116/116、
   全量字段比较 0 差异），所以按"数据正确性"是低危，但"base==fts"的仓库不变量在
   并发导入成功返回后被破坏，且会随重复并发导入累积；未观察到漏索引/漏搜索结果，
   但该风险没有被证伪。
7. **`WithTx` 作用域仍是逐条路径（符合设计）。** 72k 在调用方一个事务里
   `SaveBatch` 19,599.7 ms，事务内 `PRAGMA schema_version` 13→13（未提交 DDL 探针
   对照 13→14，证明探针有效），提交后 base==fts==72,000、触发器 3 个、抽样字段
   一致；该事务全程持有写锁 ~19.6 s，远超 5 s busy timeout。调用方若想要批量路径，
   只能让仓储自己开事务（即 `ImportRecords` 的 512 条分块），或在调用方事务里接受
   逐条成本。
8. **崩溃恢复 GO。** SIGKILL 于 4/9/14/18 s：已提交行数 512 / 35,840 / 52,736 /
   67,584，全部是 512 的整数倍（当前块整块回滚）；重新打开后 base==fts、触发器 3 个、
   `integrity_check=ok`、索引文本无差异、无孤儿/缺失索引行、`foreign_key_check`
   干净；部分库的逐字段校验只允许"缺失"，不允许额外行/字段差异。重导入分别
   71,488 / 36,160 / 19,264 / 4,416 条（其余以 exists 拒绝），最终 72,000 行、
   全量校验通过。
9. **搜索 GO，但收益集中在选择性词。** 72k 上选择性 id/seed/participant/winner
   词 `ListMatching` 中位 0.45–2.03 ms，LIKE 回退 165.7–223.8 ms（82–451x）；72k
   的库 137,544 KiB，其中 FTS 索引约 68,280 KiB（49.6%）。稠密词（匹配全部 72k）
   LIKE 因 `ORDER BY ... LIMIT` 走 recency 索引提前结束，只要 0.34–0.36 ms；FTS
   走 broad 探测后再回退，反而 0.68–0.72 ms，没有收益。无命中词仍需全表 LIKE
   ~166–195 ms。
10. **内存：72k 导入进程 VmHWM 308–337 MiB（文档 60.7–63.8 MiB 的 ~5.1–5.2 倍），
    导入结束后 GC 保留堆 ~2.7 MiB，累计分配 616–618 MiB；207,469 条最小记录
    导入 VmHWM 310.5 MiB、累计分配 1,002 MiB。**

## 2. 方法

### 2.1 工具与边界

- 测量工具在 `/tmp/aurora-fts-extreme`，是独立 `main` 包模块
  `github.com/pplmx/aurora/ftsx`，通过 `replace` 使用工作区仓库的
  `lotteryapp`/`sqlite`/`lottery` 包（该模块路径在仓库模块前缀下，所以能导入
  `internal` 包）。仓库工作区自始至终没有本任务造成的改动；本文件之外没有写入。
- 计时对象是 `lotteryapp.ImportRecords(repo, document)` 的整个调用（含 JSON 解码、
  预检、exists 检查和写入），与 `bench/import_bench_test.go` 的
  `BenchmarkLotteryImportEndToEnd` 同口径；文档读取和仓储打开在计时之外。
- 每块写锁/事务耗时由包在真实仓储外的 `trackingRepo.SaveBatch` 记录：
  `sql.DB.Begin()`（DSN 为 `_txlock=immediate`，即 BEGIN IMMEDIATE 时取写锁）到
  `Commit` 返回的墙钟。单进程时等于本块持有写锁的时间；并发时也包含等锁时间，
  表中注明。逐条基线用同结构的包装器复现阶段 11 前的"每块一个事务、逐条触发器
  写入"（`perRecordRepo`），因此两臂在预检、块边界、提交次数上可比。
- 库容是干净关闭后的主库 + `-wal` + `-shm`；`dbsize` 另外记录
  `page_count/page_size/freelist_count`、`dbstat` 分表页数，以及"复制一份、
  删触发器与 FTS 表、VACUUM"后的库容，两者之差即 FTS 索引开销。
- 内存用 `/proc/self/status` 的 `VmHWM`（进程峰值 RSS）与
  `runtime.ReadMemStats`（导入前后、GC 后保留堆、累计分配）；CPU 用
  `getrusage` 的 user+sys。每轮开始/结束记录 `/proc/loadavg`。

### 2.2 语料

所有记录都满足生产的 `Validate` + `VerifyRecord`；`bench`/`unique` 由生产
`DrawWinners` 生成，`minimal` 是手工构造的 pre-v1.31 形状（仍过同一验证）。文档用
`json.Marshal`（压缩）作为导入输入：

| 形状      | 记录构成                                                                                                                  | 每条压缩字节 | 文档（72k 或上限）                    |
| --------- | ------------------------------------------------------------------------------------------------------------------------- | -----------: | ------------------------------------- |
| `bench`   | 与仓库基准完全一致：固定 10 个 participant、3 winners、真实 VRF key/proof（`DrawWinners`），seed `import-bench-seed-%06d` |      926–929 | 66,876,895 B（63.78 MiB）             |
| `unique`  | 每条记录 10 个独有 participant（`runner-%06d-%d`）+ 3 winners + 真实 VRF key/proof；可构造选择性姓名词                    |          884 | 63,636,895 B（60.69 MiB）             |
| `minimal` | 1 个 participant `"A"`、1 winner、无 key/proof 的 pre-v1.31 记录（输出为 sha256(seed) 32 B，ID 由 seed+output 推导）      |        323.5 | 207,469 条 = 67,108,852 B（压缩上限） |

`bench` 与 `unique` 的 `Verified=true` 只是导出值；导入时 `ImportRecords` 会按
proof 重新推导，本测量验证了落库值与推导值一致。

### 2.3 正确性判定

- 计数与索引不变量：`COUNT(*)` 基表 == FTS；distinct id == 基表；
  `missing index rows`（基表有行、索引无行）、`orphan index rows`（索引有行、
  基表无行）、索引文本与 `lower()` 投影的逐行差异，全部必须为 0；
  `sqlite_master` 的三条触发器名字必须与预期一致。
- `PRAGMA integrity_check` 必须为 `ok`，`pragma_foreign_key_check` 必须为 0 行。
- 全量字段校验：逐行比较基表全部列与源文档（seed、block_height、participants、
  winners、winner_addresses、proof、output、public_key、timestamp），并对每行重新
  跑 `VerifyRecord`，`Verified` 与 `ProofVerified` 必须一致。
- LIKE oracle：把生产 `list` 查询去掉 FTS 候选分支（相同的 JOIN、LIKE 谓词、
  `ESCAPE '\'`、`ORDER BY l.timestamp DESC, l.block_height DESC, l.id`、LIMIT/OFFSET），
  与 `ListMatching` 比较 id 序列。72k 用 29 个词（首/中/末记录的全 id、id 前缀 6、
  id 后缀 10、seed 全词/后缀、participant 全词/大写/2 字、winner，加稠密词、`%`、`_`、
  `\`；去重后 29 个）× 4 个窗口（20/0、200/0、20/20、5/0）= 116 组；10k 同法。
- 搜索延迟：每词预热 2 次、计 20 次，报告 p50/p95；同一进程内交错测
  `ListMatching` 与 LIKE oracle，结果集必须相同。

### 2.4 并发、崩溃与 `WithTx` 方法

- 并发：先用空文档打开一次仓储完成 bootstrap，再让两个 `ftsx import` 进程同时导入
  同一数据库（`-fresh=false`），命令行等待两者退出并分别记录结果 JSON。另做
  "同 id、不同 `block_height/timestamp`"（审计字段覆盖检查）与"偶/奇不相交 id"
  对照。
- 崩溃：父进程启动真实 `import` 子进程，在指定墙钟延迟发 `SIGKILL`；先用
  仅驱动层（不 bootstrap、不回填）的 `inspect` 看恢复后的原始状态，再用仓储
  `verify -allow-missing -full` 校验已提交前缀，最后重导入并全量校验。
- `WithTx`：在 `repo.WithTransaction` 内用 `repo.WithTx(tx)` 调用 `SaveBatch`；
  事务内读 `PRAGMA schema_version` 前后值，并用"同一事务里 DROP TRIGGER 后读
  schema_version 再回滚"的对照实验证明该探针能看见未提交 DDL。另跑
  `repo.SaveBatch(72k)`（仓储自开一个事务、bulk 单事务）作诊断对照。

### 2.5 负载与重复

共享机器、未绑核；load average 在 4–21 之间波动，每张表都记录该轮开始/结束的
1/5/15 分钟值。72k 主结果跑了 3 次同形（`unique`），另用 `bench` 形状复核 1 次；
逐条基线与 bulk 两臂在同一时段先后各 3 次；10k 两臂各有 1–2 次并与此前阶段 11 的
3x 结果对照；崩溃 4 次；并发同文档 6 次。绝对值会随负载漂移，所以结论依赖
同轮两臂、多次重复的**方向**与量级，不依赖单次精确值。

## 3. 72k 导入结果

### 3.1 主结果

`records=72000`，除说明外都是单进程一次导入；"块"= `SaveBatch` 调用次数（512 条
或 1 MiB 索引文本为上限，72,000 = 140×512 + 320，共 141 块）。load 列是 `/proc/loadavg`
的 1 分钟值（开始→结束）。

| 运行                      | 文档 MiB |    记录 |   块 |  墙钟 ms | 锁合计 ms | 锁 p50 / p95 / max ms |  库 KiB | VmHWM MiB | load start→end |
| ------------------------- | -------: | ------: | ---: | -------: | --------: | --------------------- | ------: | --------: | -------------- |
| `bench` 1k                |    0.884 |   1,000 |    2 |    115.5 |      56.5 | 27.2 / 27.2 / 29.3    |   2,092 |      24.1 | 4.07→3.98      |
| `bench` 10k               |    8.849 |  10,000 |   20 |  1,461.7 |     921.0 | 46.0 / 60.3 / 63.2    |  21,136 |      60.9 | 3.98→3.98      |
| `unique` 10k              |    8.420 |  10,000 |   20 |  1,395.7 |     851.8 | 40.3 / 55.2 / 62.6    |  19,856 |      59.2 | 14.91→14.91    |
| `unique` 72k #1           |   60.688 |  72,000 |  141 | 19,645.6 |  15,793.6 | 120.0 / 183.9 / 208.3 | 137,544 |     308.8 | 6.43→11.26     |
| `unique` 72k #2           |   60.688 |  72,000 |  141 | 19,614.8 |  15,649.8 | 117.2 / 181.1 / 201.0 | 137,544 |     309.8 | 7.53→7.41      |
| `unique` 72k #3           |   60.688 |  72,000 |  141 | 19,280.0 |  15,389.9 | 116.5 / 178.5 / 199.6 | 137,544 |     308.4 | 9.67→8.93      |
| `bench` 72k               |   63.779 |  72,000 |  141 | 20,690.5 |  16,758.6 | 127.7 / 191.2 / 221.6 | 146,796 |     329.5 | 10.18→11.30    |
| 逐条基线 `unique` 10k     |    8.420 |  10,000 |   20 |  2,573.3 |   2,022.3 | 97.3 / 146.3 / 150.0  |  19,160 |      56.9 | 14.59→14.22    |
| 逐条基线 `unique` 72k #1  |   60.688 |  72,000 |  141 | 22,246.2 |  18,274.1 | 116.7 / 154.8 / 487.1 | 136,576 |     310.9 | 15.84→14.59    |
| 逐条基线 `unique` 72k #2  |   60.688 |  72,000 |  141 | 21,979.6 |  18,101.9 | 114.8 / 151.5 / 493.1 | 136,576 |     310.5 | 7.41→9.67      |
| 逐条基线 `unique` 72k #3  |   60.688 |  72,000 |  141 | 22,057.9 |  18,082.7 | 115.0 / 149.1 / 482.7 | 136,576 |     310.3 | 8.93→7.84      |
| 逐条基线 `bench` 10k      |    8.849 |  10,000 |   20 |  2,679.0 |   2,132.6 | 101.0 / 158.3 / 159.7 |  20,464 |      56.9 | 14.22→14.22    |
| 59,503 条（导出格式上限） |   63.999 |  59,503 |  117 | 15,677.0 |  12,409.0 | 103.3 / 171.0 / 181.1 | 121,608 |     214.8 | 13.64→14.01    |
| 207,469 条（压缩上限）    |   64.000 | 207,469 |  406 | 69,921.4 |  62,666.7 | 152.6 / 275.0 / 323.3 |  91,232 |     310.5 | 12.91→10.89    |

- 72k 同形三次极差 1.9%，逐条三次极差 1.2%：这两个数字是结构决定的（总工作量与
  NOT IN 扫描行数稳定），不是单次噪声；10k 与阶段 11/10 的历史数字也对得上
  （本次 `bench` 10k 1,461.7 ms vs 阶段 11 1,432–1,501 ms；逐条 2,679.0 ms vs
  阶段 11 baseline 2,611–2,728 ms；1k 115.5 ms vs 111–114 ms；10k 库 21,136 KiB vs
  21,128–21,144 KiB）。
- `bench` 形状比 `unique` 慢约 5%（20.7 vs 19.6 s），与其每条记录更长的
  participants/winners 文本和更大的 FTS 索引（143.4 vs 134.3 MiB）方向一致。
- 逐条基线的锁 max 是 483–493 ms（并发/IO 抖动被计入单次采集的 max）；其 p50 与
  bulk 72k 几乎相同（114–117 vs 116–120 ms），说明在 72k 这个规模上 bulk 的块内
  写锁已经和逐条路径同量级，只有总锁时长还低约 12–16%。

### 3.2 与 10k、外推和逐条基线的对比

- 10k → 72k（同形）：记录数 ×7.2，bulk 墙钟 ×14.05（1,395.7→19,614.8 ms），
  逐条 ×8.57（2,573.3→22,057.9 ms）。线性外推 bulk 应为 10,049 ms，实际 19,615 ms
  （1.95 倍）；逐条外推 18,528 ms，实际 22,058 ms（1.19 倍，来自更多块的提交与少量 IO/锁抖动）。
- 倍率：10k 1.84x → 72k **1.12x**（中位 22,057.9 / 19,614.8）。bulk 相对逐条的
  收益已经被每块 NOT IN 的累计成本吃掉：bulk 72k 锁合计 15,390–15,794 ms，逐条
  18,083–18,274 ms；10k 时是 bulk 852 vs 逐条 2,022 ms。
- 诊断臂：`repo.SaveBatch(72k)` 在仓储自开的**一个**事务里走 bulk 路径，只花
  6,486.7 ms（插入 72k 行 + 一次全表补索引 + 一次提交），写锁 ~6.49 s。把它加上
  非锁部分（~3.85 s 预检/读取）得到 ~10.3 s，正好接近 10k 线性外推的 10.05 s。
  这证明 72k 的额外 9–10 s 来自 141 次"每块扫全索引"的补索引，而不是 precheck、
  JSON 解码或提交次数。

### 3.3 每块写锁随规模的增长

`SaveBatch` 块耗时的首 10 块均值 → 末 10 块均值：

| 运行            | 首 10 块 ms | 末 10 块 ms |  增长 | 块数 |
| --------------- | ----------: | ----------: | ----: | ---: |
| `unique` 10k    |        36.8 |        48.3 | 1.31x |   20 |
| `unique` 72k #1 |        35.9 |       187.1 | 5.21x |  141 |
| `unique` 72k #2 |        35.4 |       182.1 | 5.14x |  141 |
| `unique` 72k #3 |        35.6 |       180.8 | 5.08x |  141 |
| `bench` 72k     |        38.0 |       198.2 | 5.21x |  141 |
| 59,503 条       |        38.9 |       158.1 | 4.07x |  117 |
| 207,469 条      |        21.2 |       294.9 | 13.9x |  406 |
| 逐条基线 72k    |       101.6 |       125.3 | 1.23x |  141 |

- 前三块 27–30 ms 是 512 条记录的固定写入 + 补索引成本；之后每块的
  `rowid NOT IN (SELECT rowid FROM fts)` 都要扫一遍已经变大的索引，因此在 72k
  末尾涨到 ~190 ms；207k 最小记录（FTS 文本短，单行扫描更便宜）末尾 ~295 ms。
- 逐条基线的块耗时几乎不随库大小变化（~100→125 ms），因为它是 512×触发器成本，
  没有全索引扫描。10k→72k 的逐条总量增长基本是记录数线性（2.57→22.06 s，×8.6）。
- 单块最大 208–222 ms（72k，单进程）离 5 s busy timeout 仍有 ~22–24 倍余量；
  但**并发**时观察到单块 3.1–5.2 s（见 §4），余量会被吃掉。

### 3.4 内存

| 运行            | 文档 MiB | VmHWM MiB | GC 后保留堆 MiB | 累计分配 MiB |    CPU user/sys ms | CPU/墙钟 |
| --------------- | -------: | --------: | --------------: | -----------: | -----------------: | -------: |
| `unique` 72k #1 |   60.688 |     308.8 |            2.64 |        615.7 | 33,236.8 / 4,274.0 |     1.91 |
| `unique` 72k #2 |   60.688 |     309.8 |            2.63 |        615.7 |                  — |        — |
| `bench` 72k     |   63.779 |     329.5 |            2.63 |        617.7 | 33,839.9 / 4,690.6 |     1.86 |
| 207,469 条      |   64.000 |     310.5 |            2.66 |      1,001.9 | 64,632.7 / 7,305.2 |     1.03 |
| 10k `unique`    |    8.420 |      59.2 |            2.61 |         85.8 |  3,788.5 /   122.1 |     2.80 |

- 72k 峰值 ~5× 文档大小，主要是 JSON 解码后的记录、预检结果和 `p` 指针切片；
  导入结束后保留堆只有 ~2.7 MiB，说明内存可回收。
- CPU/墙钟 >1 来自预检的 16 worker 并行 `Validate+VerifyRecord`；207k 最小记录
  的验证很便宜，CPU/墙钟降到 1.03。
- 全部记录（72k）都要先解码进内存，这是 `ImportRecords([]byte)` 的既有契约；
  64 MiB 文档的峰值 ~310–330 MiB 在现有机器上没有问题，但如果产品要在低内存机器
  上跑，这是上限而非余量。

### 3.5 64 MiB 上限的实际边界

| 口径                                     | 形状      | 最大记录数 |   文档字节 | 导入结果                        |
| ---------------------------------------- | --------- | ---------: | ---------: | ------------------------------- |
| 应用导出（`ExportRecords`，缩进 JSON）   | `bench`   |     59,503 | 67,108,280 | 15,677 ms，59,503 行全对        |
| 压缩 JSON（`json.Marshal`）              | `bench`   |     72,000 | 66,876,895 | 20,690 ms，全对（§3.1）         |
| 压缩 JSON                                | `unique`  |     72,000 | 63,636,895 | 19,615 ms，全对（§3.1）         |
| 压缩 JSON，最小合法记录（1 participant） | `minimal` |    207,469 | 67,108,852 | 69,921 ms，全对、`Oracle 68/68` |

- 真实 `ExportRecords` 对 72k `unique` 库产出 77,964,896 B（74.35 MiB）；
  `ReadImportFile` 返回 `import file too large: max 67108864 bytes`
  （`errors.Is(err, ErrImportFileTooLarge)` 为 true）。也就是说，**应用自己导出的
  72k 账本无法再经应用的 64 MiB 导入入口读回**；bench 形状 72k 的缩进导出是
  81,204,896 B，更不可能。压缩文档口径的 72k 能导入，是外部工具/手工压缩生成的
  文档，不是 `aurora lottery export` 的产物。
- 用最小合法记录可以把压缩文档推到 207,469 条；它不是现实导出形状（1 个
  participant、无 proof/key），只用于探测上限与分块行为，不应作为产品容量承诺。

## 4. 并发同文档导入

### 4.1 六次 72k 双进程实验

两进程同时导入同一压缩文档（72k `unique`），先 bootstrap 空库，避免把建库 DDL
竞态混进导入；每个进程都走真实 `ImportRecords`，`repo` 的 `SaveBatch` 被外部包装器
计时并记录失败/回退次数。

| 实验 | A 结果（Imported / Rejected）                   | B 结果                                          |                `SaveBatch` 失败 |                            逐条回退成功写入 | 孤儿索引行 | 最终 base/fts       | 校验                         |
| ---: | ----------------------------------------------- | ----------------------------------------------- | ------------------------------: | ------------------------------------------: | ---------: | ------------------- | ---------------------------- |
|    1 | 72,000 / 0（141 块，max 5,155.6 ms）            | 32,778 / 39,222 exists（65 块，max 5,008.3 ms） | 1（由计数与 5,008 ms 末块推断） |                                  10（推断） |      **1** | 72,000 / **72,001** | 仅计数失败；字段/oracle 全过 |
|    2 | 17,408 / 54,592 exists（35 块，max 5,007.2 ms） | 72,000 / 0（141 块，max 3,141.8 ms）            |           1（A，`SQLITE_BUSY`） |                                           0 |          0 | 72,000 / 72,000     | 全过                         |
|    3 | 72,000 / 0（141 块，max 2,157.3 ms）            | 34,304 / 37,696（68 块，max 5,007.1 ms）        |           1（B，`SQLITE_BUSY`） | 1（该次 Save 也遇 BUSY，记为 `write` 拒绝） |          0 | 72,000 / 72,000     | 全过                         |
|    4 | 72,000 / 0（141 块，max 3,450.7 ms）            | 17,408 / 54,592 exists（35 块，max 5,006.4 ms） |           1（B，`SQLITE_BUSY`） |                                           0 |          0 | 72,000 / 72,000     | 全过                         |
|    5 | 20,484 / 51,516 exists（41 块，max 5,006.3 ms） | 72,000 / 0（141 块，max 2,334.4 ms）            |           1（A，`SQLITE_BUSY`） |                                           4 |      **1** | 72,000 / **72,001** | 仅计数失败；字段/oracle 全过 |
|    6 | 72,000 / 0（141 块，max 3,509.7 ms）            | 47,717 / 24,283（94 块，max 5,011.4 ms）        |           1（B，`SQLITE_BUSY`） |               102（其中 1 条 `write` 拒绝） |      **1** | 72,000 / **72,001** | 仅计数失败；字段/oracle 全过 |

- 所有 12 个进程都退出 0（harness 按 `ImportRecords` 的 error 计；真实 CLI 在
  `Rejected` 非空时会以部分导入错误退出，见
  [lottery_portability.go](../../cmd/aurora/cmd/lottery_portability.go)）。
- 两进程的 `Imported` 之和可以超过实际行数：例如 10k 双进程各报 10,000，最终库
  只有 10,000 行；72k 实验 1 是 72,000 + 32,778 而实际 72,000 行。原因是
  exists 检查（`GetByID`）和写入不在同一事务里，两个进程都可能在对方提交前把
  同一批 id 判为"不存在"。
- 同一 id 的最终内容是**逐块 last-writer-wins**：后提交的 `INSERT OR REPLACE`
  覆盖先提交的行。`bench`/`unique` 两进程文档内容相同，所以覆盖不可见；用
  "同 id、不同 `block_height/timestamp`"的变体文档（两份文档派生的 id/证明/winners
  完全相同，只是审计字段偏移 1,000,000）实验：A 报 4,608 imported，B 报 72,000，
  最终 72,000 行中 3,584 行是 A 的审计值、68,416 行是 B 的，0 行出现
  `block_height` 与 `timestamp` 来自不同文档的撕裂。两个进程都退出 0。
  这说明并发导入会**覆盖审计字段**（同一 id 的 `block_height/timestamp` 不属于
  证明验证范围），串行导入的 exists 保护在并发下不成立。
- 不相交 id 对照（偶/奇记录各 36,000 条，同时导入）：两个进程各 36,000 imported，
  最终 72,000 行、base==fts、无孤儿、oracle 116/116 全过。**并发本身不是问题，
  同 id 的替换 + 失败回退才是。**

### 4.2 5 s busy timeout 与静默回退

- 6/6 次实验中，恰有一个进程的某一块 `SaveBatch` 等到 5,006–5,011 ms（实验 1 由
  计数与 5,008 ms 末块推断，其余 5 次直接记录到
  `database is locked (5) (SQLITE_BUSY)`；DSN `_busy_timeout=5000`）。另一个进程
  同一轮的块 max 是 2,157–5,155 ms，单进程基准只有 200–222 ms。也就是说，双进程
  写入会把个别块事务/等锁时间放大到 3–5 s，踩到 busy timeout 上沿。
- `ImportRecords` 对 `SaveBatch` 失败的处理是既有设计：失败块及其后的未提交后缀
  改走逐条 `repo.Save` 重放（已提交前缀不重写）。实验 2/4 中回退记录全部被判为
  exists（0 次写入）；实验 3 的回退 `Save` 也遇到 BUSY，结果是 `Rejected` 里出现
  1 条 `write`（部分导入）；实验 5 成功回退写入 4 条；实验 6 尝试 102 条，其中
  1 条也遇 BUSY 记为 `write` 拒绝。
- 回到 `ImportRecords` 的返回值：这些 BUSY 失败**不会**作为 error 返回，最多变成
  `Rejected` 条目；如果回退把全部记录补齐且没有 exists/write 拒绝，调用方会看到
  完全成功的导入。真实 CLI 只在 `Rejected` 非空时以部分导入错误退出。

### 4.3 缺陷 D1：失败回退留下陈旧 FTS 行

**现象。** 实验 1、5、6 的最终库 `base=72000`、`fts=72001`、`missing=0`、
`orphan=1`，其余检查（字段、`VerifyRecord`、oracle 116/116、integrity、触发器）
全部通过；重开仓储（会跑 `ensureSearchIndex` 回填缺行）后孤儿行仍在，因为回填
只补"基表有、索引无"的行，不删除"索引有、基表无"的行。孤儿详情：

| 实验 | 孤儿 FTS rowid | FTS 中的 id          | 该 id 当前基表 rowid |
| ---: | -------------: | -------------------- | -------------------: |
|    1 |         65,555 | `fab1fc37403ef588`   |               79,370 |
|    5 |         40,967 | `8cb8f45def5ab1f3`   |               41,988 |
|    6 |         95,434 | `e6b68945596abb05`   |              101,989 |

**机制。** 回退路径调用 `repo.Save`（`INSERT OR REPLACE` + FTS 触发器，见
[saveLotteryRecord](../../internal/infra/sqlite/lottery.go)）。SQLite 默认
`recursive_triggers=0`，`INSERT OR REPLACE` 的隐式 DELETE **不触发** `_au`/`_ad`
触发器；行按唯一 id 冲突被删除后重新插入，rowid 通常变成 `max(rowid)+1`：

1. 回退前 `GetByID` 判定该 id 不存在（它是在另一个进程提交之前读的）；
2. `Save` 执行时该 id 已被另一进程以 rowid `R_old` 提交，REPLACE 删除旧行、插入
   rowid `R_new`（上表中 `R_new > R_old`，例如 65,555→79,370）；
3. `_ai` 触发器只给 `R_new` 写索引行，`R_old` 的索引行没有删除 → 孤儿。

**最小复现（确定性，10k 库）：**

```bash
./ftsx import -db db/resave10000.db -doc gen/unique10000/records.json -label resave
./ftsx resave  -db db/resave10000.db -records gen/unique10000/records.json -index 0
./ftsx orphans -db db/resave10000.db
```

结果：`base=10000→10000`、`fts=10000→10001`、孤儿 rowid=1（原第 0 条的旧 rowid）、
该 id 的基表行已移到 rowid=10001；重开仓储后仍 `10000/10001`、孤儿 1；
`verify` 只在 `base==fts`/孤儿检查上失败，LIKE oracle 116/116 全过。这说明
"一条逐条 REPLACE 已存在行"就足以产生该状态，并发只是让导入的失败回退**自动**
走到这条路径。阶段 11 §6.3 已把逐条路径的陈旧索引行记为既有行为（"索引行数可能
大于基表行数"），本测量的新信息是：**并发导入时 `ImportRecords` 的失败回退会让
普通用户在一次"成功"导入后拿到这种库**，且 6 次实验出现 3 次。

**影响与未证明项。** 已观察到的影响是索引行泄漏（+1 行/次）与 `base==fts` 不变量
被破坏；搜索结果未被影响（116/116 oracle、全量字段比较 0 差异）。如果将来某次
写入复用了孤儿行的 rowid，补索引会因"该 rowid 已有索引行"而跳过新行，可能导致
选择性搜索漏结果——本次没有观察到 `missing index rows`，该风险未被证伪也未被
证实。

## 5. `WithTx` 作用域 `SaveBatch`

| 模式                    |   记录 |  写入 ms | 事务总 ms | 事务内 schema_version | 检测到 DDL           | 提交后 base/fts | 说明                       |
| ----------------------- | -----: | -------: | --------: | --------------------- | -------------------- | --------------- | -------------------------- |
| `WithTx`（调用方事务）  | 72,000 | 19,599.7 |  20,063.3 | 13 → 13               | 否                   | 72,000 / 72,000 | 逐条路径；全程持锁 ~19.6 s |
| `WithTx`（调用方事务）  | 10,000 |  2,119.1 |   2,178.2 | 13 → 13               | 否                   | 10,000 / 10,000 | 同上                       |
| `repo.SaveBatch` 单事务 | 72,000 |  6,486.7 |   6,486.7 | —（仓储自开事务）     | —（代码路径为 bulk） | 72,000 / 72,000 | 诊断臂：写锁 ~6.49 s       |

- 对照实验：同一事务内 `DROP TRIGGER` 后读 `PRAGMA schema_version` 从 13 变 14，
  回滚后恢复；未提交 DDL 可见。因此 `13→13` 证明 `WithTx` 作用域的 `SaveBatch`
  **没有**执行批量路径的 DROP/CREATE TRIGGER，走的是逐条 `saveLotteryRecord`
  （与 `usesBulkFTSBatch` 的 `r.exec == nil && r.ftsAvailable` 条件一致：
  `WithTx` 返回的仓储 `exec != nil` 且 `ftsAvailable` 为零值）。
- 事务提交后数据与索引一致（5 个抽样行字段全等、触发器 3 个、base==fts）。
  72k 在调用方事务里 19.6 s，且写锁覆盖整段：任何并发写者都会在 5 s
  busy_timeout 上失败，因此大块 `WithTx` 写入只适合小批量或必须独占写的场景。
- 调用方的现实选择：要么让 `ImportRecords` 使用 512 条分块（bulk 路径，写锁有界，
  72k 总耗时 19.3–19.6 s），要么在调用方事务里接受逐条成本（72k 19.6 s、全程持锁）；
  当前没有"在调用方事务里使用批量路径"的 API，阶段 11 是刻意不做的。

## 6. SIGKILL 崩溃恢复

真实 `import` 子进程在指定延迟被 `SIGKILL`（wait status 都是 137），随后用只开
驱动、不跑仓储 bootstrap 的 `inspect` 查看恢复状态，再重导入并全量校验。

| 强杀延迟 | 子进程墙钟 | 已提交行数 | 行数 %512 | base==fts | 触发器 | integrity | 索引差异/缺行/孤儿 | 重导入（imported / exists） | 重导入 ms | 最终 base/fts   | 全量校验                  |
| -------: | ---------: | ---------: | --------: | --------- | ------ | --------- | ------------------ | --------------------------- | --------: | --------------- | ------------------------- |
|      4 s |   4,032 ms |        512 |         0 | 是        | 3 个   | ok        | 0 / 0 / 0          | 71,488 / 512                |  19,900.2 | 72,000 / 72,000 | 通过（含 oracle 116/116） |
|      9 s |   9,030 ms |     35,840 |         0 | 是        | 3 个   | ok        | 0 / 0 / 0          | 36,160 / 35,840             |  15,252.0 | 72,000 / 72,000 | 通过                      |
|     14 s |  14,032 ms |     52,736 |         0 | 是        | 3 个   | ok        | 0 / 0 / 0          | 19,264 / 52,736             |  11,443.3 | 72,000 / 72,000 | 通过                      |
|     18 s |  18,029 ms |     67,584 |         0 | 是        | 3 个   | ok        | 0 / 0 / 0          | 4,416 / 67,584              |   7,206.2 | 72,000 / 72,000 | 通过                      |

- 四个时点覆盖了"只提交 1 块"到"接近完成"；已提交行数始终是 512 的整数倍，说明
  被强杀时正在执行的块整块回滚（数据和 DDL 一起），前缀完整。`-wal` 在 inspect
  前分别有 1.1 / 7.9 / 7.9 / 8.8 MiB 待恢复内容，打开后恢复/检查点完成。
- 部分库的 `verify -allow-missing -full`：允许源 id 缺失（0 额外行、0 字段差异、
  0 行 `VerifyRecord` 失败、oracle 116/116）；重导入按 exists 语义只补剩余记录
  （`Rejected` 全部是 `exists`），最终库与一次性干净导入一致（137,544 KiB、
  base==fts==72,000）。
- 限制：只测了进程内 `SIGKILL`，没有测断电/文件系统错误、`-wal` 被截断/损坏的
  场景；没有测重导入过程中再次强杀。

## 7. 搜索延迟与库容

### 7.1 72k 搜索延迟（`unique` 库，limit=20 offset=0，20 次 p50/p95，单位 ms）

| 词类型/示例                    | 命中数 | 索引路径  | `ListMatching` p50 / p95 |    LIKE p50 / p95 | LIKE/索引 | 结果一致 |
| ------------------------------ | -----: | --------- | -----------------------: | ----------------: | --------: | -------- |
| id 全词 `02f57f…e7be`          |      1 | 是        |            1.091 / 1.138 | 199.047 / 205.274 |    182.4x | 是       |
| id 前缀 6 `02f57f`             |      1 | 是        |            0.451 / 0.480 | 203.397 / 210.068 |    451.0x | 是       |
| id 后缀 10 `d76d2fe7be`        |      1 | 是        |            0.748 / 0.769 | 167.891 / 172.008 |    224.5x | 是       |
| seed 全词 `lottery-run-036000` |      1 | 是        |            2.029 / 2.043 | 165.661 / 169.561 |     81.6x | 是       |
| seed 后缀 `run-036000`         |      1 | 是        |            0.935 / 0.979 | 203.604 / 209.669 |    217.8x | 是       |
| participant 全词               |      1 | 是        |            1.281 / 1.300 | 216.057 / 225.133 |    168.7x | 是       |
| participant 大写               |      1 | 是        |            1.297 / 1.316 | 214.627 / 223.695 |    165.5x | 是       |
| winner 全词                    |      1 | 是        |            1.312 / 1.327 | 223.785 / 226.039 |    170.6x | 是       |
| 2 字词 `ru`                    | 72,000 | 否（<3）  |            0.364 / 0.411 |     0.363 / 0.372 |      1.0x | 是       |
| 无命中 `%`                     |      0 | 否        |        167.701 / 170.334 | 165.711 / 168.892 |      1.0x | 是       |
| 稠密词 `runner`                | 72,000 | 否（>32） |            0.712 / 0.776 |     0.358 / 0.370 |      0.5x | 是       |
| 数字词 `0000`                  |    121 | 否（>32） |        195.400 / 200.144 | 189.917 / 195.441 |      1.0x | 是       |
| `GetByID`（全 id）             |      1 | —         |                0.047 / — |                 — |         — | —        |
| `Count()`                      | 72,000 | —         |                0.026 / — |                 — |         — | —        |

- 同样的测量在 10k 库上：选择性词 `ListMatching` 0.405–3.885 ms，LIKE 21.47–30.02 ms
  （19–55x）；72k 的 LIKE 近似线性增长到 166–224 ms，FTS 基本不变，所以倍率变大。
- 稠密词/无命中词的结论很重要：LIKE 走 recency 索引 + LIMIT 可以提前结束，稠密词
  反而比 FTS "broad 探测后回退"快约 0.35 ms；无命中词两者都要全表扫描 ~160–200 ms。
  索引收益只在"少量命中、命中位置不在最前面"的选择性搜索里。
- 重复一轮 72k 搜索：id_exact 1.126 ms / LIKE 199.878 ms，participant 1.270 /
  217.305 ms，`%` 158.951 / 158.281 ms，dense 0.716 / 0.340 ms，方向一致。
- 所有 12 个词的 `ListMatching` 结果与 LIKE oracle 相同（`same_result=true`）；
  这里只测暖缓存、单进程、无并发写。

### 7.2 库容与索引开销

| 库                      |  总 KiB | 主库 KiB（删 FTS 后） | FTS 开销 KiB |  占比 | 页数 / freelist |
| ----------------------- | ------: | --------------------: | -----------: | ----: | --------------: |
| `unique` 72k            | 137,544 |                69,264 |       68,280 | 49.6% |    34,386 / 216 |
| `bench` 72k             | 146,796 |                69,256 |       77,540 | 52.8% |    36,699 / 169 |
| 207,469 最小记录        |  91,232 |                49,012 |       42,220 | 46.3% |     22,808 / 83 |
| `unique` 10k            |  19,856 |                 9,604 |       10,252 | 51.6% |     4,964 / 202 |
| 59,503 条（未做 strip） | 121,608 |                     — |            — |     — |    30,402 / 230 |

`unique` 72k 的 `dbstat`：`lottery_records` 57,744 KiB、`lottery_records_fts_data`
42,960 KiB、`fts_content` 20,628 KiB、`fts_docsize` 976 KiB、`fts_idx` 68 KiB、
`lottery_vrf_keys` 4,880 KiB、`idx_lottery_recency` 4,688 KiB、两个 autoindex 共
3,832 KiB、`idx_lottery_block_height` 896 KiB。FTS 的 trigram 倒排与内容副本合计
64,632 KiB（约 63.1 MiB），接近总库容的一半；72k 相对 10k 的库容比约 6.9×（记录数 7.2×）。

## 8. 限制：测过什么、没测什么

**已测/已证：** 本机、本 Go/sqlite 版本、overlay 文件系统上，72k/59.5k/207k 三个
文档规模的导入墙钟与 CPU/内存；单进程每块写锁随规模的增长；10k 两臂对照与阶段 11
历史数字一致；72k 全量字段/索引/oracle 正确性；WithTx 路由与事务内 DDL 探针；
4 个崩溃时点的恢复与重导入；6 次双进程同文档并发、1 次同 id 异审计字段、1 次不相交
id；72k 选择/稠密/无命中词的暖缓存延迟；库容与 FTS 占比；压缩/缩进两种文档上限。

**没测/没证：**

- 只在一台共享机器（load 4–21）上测；没有绑核、没有清 page cache、没有重复
  到统计显著；绝对值会漂，结构结论（首/末块锁增长、倍率下降、库容占比）才是稳定的。
- 只测了单进程/双进程；没有 3 个以上并发导入、没有并发导入+查询混合、没有
  NFS/网络文件系统、没有 Windows/macOS。
- 并发实验只覆盖同一文档、同 id 不同审计字段、偶奇不相交三种；没有覆盖不同文档
  大量重叠 id、不同参与者但同 id 的 FTS 文本差异场景。
- 崩溃只测 `SIGKILL`，没有断电/`fsync` 失败/`-wal` 损坏；没有在重导入过程中再次强杀。
- 没有测 1 MiB 索引文本分块上限触发的形状（如 10,000 participants 的大记录）、
  磁盘满、WAL checkpoint 长时间饥饿；并发中 3–5 s 块事务的**根因**（checkpoint/
  IO/等锁各自贡献多少）没有被隔离证明。
- 没有跑 `-race`；没有改仓库代码，也没有重新跑仓库门槛（本任务不改代码）。
- 没有走完整 CLI/桌面/API 端到端（文件读取、配置、进程启动、退出码），只在库层面
  调用生产 `ImportRecords`/`ExportRecords`/`ReadImportFile`；CLI 的"部分导入非零
  退出"是读代码确认的，没有端到端执行。
- 搜索只测暖缓存、单进程、`limit=20`；没有测 offset 很大、无索引回退的冷启动、
  或排序/分页的最坏情况。
- D1 的"孤儿行将来被复用 rowid 后导致漏索引"只是机制上的风险，本次没有观察到
  `missing index rows`，没有构造出来。

## 9. GO / NO-GO

1. **"72k 导入功能正确、可安全完成"：GO。** 单进程导入、崩溃恢复、搜索结果都与
   LIKE oracle/源文档全等；库大小、内存与索引占比有明确数字。
2. **"72k 达到阶段 11 的 1.8–1.9x 批量收益，或 10k 线性外推"：NO-GO。** 实测
   19.3–19.6 s（同形 3 次）相对逐条分块基线只有 1.12x；10k 的 1.4 s 不能外推到
   72k。若需要把 72k 压到 10 s 量级，必须改变补索引方式（例如只按本块 id 补索引，
   阶段 11 §6 已提出），本次没有实现/验证。
3. **"64 MiB 上限支持约 72k 条"：有条件的 GO。** 只对压缩 JSON 成立；应用自己的
   缩进导出的实际上限是 bench 形状 59,503 条（本次实测导入 15.7 s、全对）。
   72k bench 形状的记录集用同一 `MarshalIndent` 导出为 81.2 MB > 上限，
   `ReadImportFile` 会拒绝。
4. **"并发导入同一文档等价于串行导入两次"：NO-GO（不是串行）。** 两个进程都能
   返回成功/部分成功，最终行数正确且无重复，但 exists 保护不原子、审计字段
   last-writer-wins；6/6 次出现 5 s busy 失败与静默逐条回退（5 次直接记录到
   `SQLITE_BUSY`，1 次由计数与末块耗时推断）；3/6 次留下陈旧
   FTS 行（D1，低危，搜索仍正确）。如果产品需要并发导入，应加应用层单写者/幂等
   协调，而不是依赖数据库层的 exists 预检。
5. **"`WithTx` 能获得批量路径"：NO-GO（设计如此）。** 逐条路径、写锁覆盖整个
   调用方事务；72k 要 19.6 s。单次 `repo.SaveBatch(72k)` 的 bulk 单事务只要 6.49 s，
   但写锁 6.49 s 超过 busy timeout，不能作为普通调用方方案。
6. **"SIGKILL 后库一致、可重导入"：GO。** 4 个时点全部只留下完整的 512 条块前缀，
   base==fts、触发器、integrity 正常，重导入按 exists 补齐。
7. **"72k 选择性搜索显著快于 LIKE"：GO。** 0.45–2.03 ms vs 166–224 ms；稠密词与
   无命中词没有收益（0.7 ms vs 0.36 ms，无命中两者 ~165–195 ms）。
8. **"72k 内存可接受"：有条件 GO。** 峰值 308–337 MiB（文档的 ~5 倍）；
   低内存/多实例部署需要按 64 MiB 文档先算 ~320 MiB 峰值。

## 10. 复跑命令

工具在 `/tmp`，不随仓库提交；以下命令都以 `/tmp/aurora-fts-extreme` 为工作目录。
模块的 `go.mod` 用 `replace github.com/pplmx/aurora => /workspace/aurora` 指向本仓库，
构建时 `GOPROXY=off go build -buildvcs=false -o ftsx .`（依赖已在 module cache）。

```bash
cd /tmp/aurora-fts-extreme

# 1) 语料（真实 DrawWinners；unique 形状带 -variant 供并发审计字段实验）
./ftsx gen -dir gen/unique72000 -shape unique -n 72000 -variant
./ftsx gen -dir gen/bench72000  -shape bench  -n 72000
./ftsx gen -dir gen/bench-export-fit -shape bench -n 72000 \
  -reuse gen/bench72000/records.json -fit indented
./ftsx gen -dir gen/minimal-max -shape minimal -n 230000 -fit compact

# 2) 72k 主测量、全量校验、搜索、库容/索引开销
./ftsx import  -db db/unique72000.db -doc gen/unique72000/records.json \
  -result results/unique72000-import.json -label unique72000
./ftsx verify  -db db/unique72000.db -records gen/unique72000/records.json \
  -full -dense runner -result results/unique72000-verify.json
./ftsx search  -db db/unique72000.db -records gen/unique72000/records.json \
  -dense runner -reps 20 -result results/unique72000-search.json
./ftsx dbsize  -db db/unique72000.db -strip db/strip72000.db \
  -result results/unique72000-dbsize.json

# 3) 逐条基线（复现阶段 11 前的每块一个事务 + 逐条触发器）
./ftsx import -db db/perrecord72000.db -doc gen/unique72000/records.json \
  -mode perrecord -result results/perrecord72000-import.json -label perrecord72000

# 4) WithTx 与 bulk 单事务诊断
./ftsx withtx -db db/withtx72000.db -records gen/unique72000/records.json \
  -mode withtx -result results/withtx72000.json
./ftsx withtx -db db/poolsingle72000.db -records gen/unique72000/records.json \
  -mode poolsingle -result results/poolsingle72000.json

# 5) 崩溃恢复（4 个强杀时点；脚本内部再做 inspect/verify/重导入）
./crash.sh

# 6) 并发：6 次同文档 72k、同 id 异审计字段、偶奇不相交
./concurrency.sh
./concurrency2.sh
./trials56.sh

# 7) D1 最小复现（逐条 REPLACE 已存在记录 → 孤儿索引行）
./ftsx import -db db/resave10000.db -doc gen/unique10000/records.json \
  -result results/resave10000-import.json -label resave
./ftsx resave  -db db/resave10000.db -records gen/unique10000/records.json -index 0
./ftsx orphans -db db/resave10000.db

# 8) 导出→导入回读上限（72k 的导出超过 64 MiB）
./ftsx exportcheck -db db/unique72000.db -out gen/export-72000.json

# 9) 只读仓库基线（本次未改代码，没有重跑全量门槛）
cd /workspace/aurora
git diff --stat e33c9f86..HEAD -- internal/infra/sqlite/lottery.go \
  internal/app/lotteryapp/portability.go internal/infra/sqlite/search.go \
  internal/domain/lottery/entity.go internal/infra/sqlite/dsn.go \
  migrations/000010_lottery_search_index.up.sql   # 必须为空
```

清理：本次的 `/tmp/aurora-fts-extreme/db`、`gen` 与导出的 72k 文档已在测量结束后
删除；`results/` 下的 JSON、日志与本节脚本保留，用于复核数字。仓库内只新增本文件。

## 11. 结果文件

`/tmp/aurora-fts-extreme/results/`（保留；按上节命令可重新生成）：

- 导入：`bench1000-import.json`、`bench10000-import.json`、`unique10000-import.json`、
  `unique72000-import*.json`（3 次同形）、`bench72000-import.json`、
  `perrecord72000-import*.json`（3 次）、`perrecord10000-import.json`、
  `perrecord-bench10000-import.json`、`exportfit-import.json`、
  `minimalmax-import.json`、`unique72000-reimport.json`。
- 正确性/库容：各 `*-verify.json`、`*-dbsize.json`、`*-orphans.json`、
  `resave10000-*.json`、`export-72000.json`。
- 并发：`concurrent-*.json`、`conc2-*.json`、`concurrent-trial{3,4,5,6}-*.json`、
  `concurrent-variant-split.json`、`disjoint-*.json`。
- 崩溃：`crash{4,9,14,18}-inspect.json`、`*-verify-partial.json`、
  `*-reimport.json`、`*-verify-final.json`。
- `withtx72000.json`、`withtx10000.json`、`poolsingle72000.json`。
