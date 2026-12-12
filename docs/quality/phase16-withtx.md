# 阶段 16：调用方事务内的批量 FTS 写入（`WithTx` × `SaveBatch`）

**日期：** 2026-12-12（10:18–10:34 +08:00 测量）
**基线：** `33a83b52`（main）。`before` 二进制由 `git archive 33a83b52` 的干净快照构建；
`after` 由工作区构建。测量期间工作区其他 agent 的未提交改动只在 `internal/config`、
`internal/domain/token`、`cmd` 等包，不参与被测的 lottery 调用链，也未触碰
`internal/infra/sqlite`。
**本轮改动：**

- 修改 `internal/infra/sqlite/lottery.go`：`WithTx` 复制体继承“可批量写”能力；
  `SaveBatch` 在调用方事务内用 savepoint 包住整块批量写入；失败时回滚 savepoint，
  连行带触发器 DDL 一起还原。
- 新增 `internal/infra/sqlite/lottery_withtx_bulk_test.go`（7 个测试）。
- 更新 `internal/infra/sqlite/lottery_bulk_test.go` 中两个**断言旧路由规则**的用例：
  `TestLotterySaveBatchRouting` 与 `TestLotterySaveBatchWithTxLargeChunk`。旧断言
  “`WithTx` 复制体不得走批量路径”正是本次要替换的规则；新断言没有放宽（见 §7.3）。
- 新增本文档。未改 `search.go`、`cmd`、`config`、formal 与共享文档；未提交、未推送。

**测量工具：** 阶段 12–14 的外部 harness `/tmp/aurora-fts-extreme`，本轮复制到
`/tmp/scratch/ftsx` 后扩充 `withtx` 子命令（并发读负载、分块、`PRAGMA schema_version`
探针、裸驱动 inspect），`replace` 到被测 checkout，只经真实 `sqlite.LotteryRepository`、
`lotteryapp`、`domain/lottery` 调用生产代码。
**环境：** AMD EPYC 7742（128 vCPU，2 socket），内存 2003 GiB，Linux 5.15 x86_64；
Go 1.27.4，`CGO_ENABLED=0`，`modernc.org/sqlite v1.62.0`（SQLite **3.54.1**）；
overlay 文件系统，测量时 `/` 余 57 GiB；共享机器，每轮 load average 记在表内。

**结论先行：** **GO**。把批量写入放进调用方事务后，72,000 条记录的一次
`WithTx` + `SaveBatch` 从逐条的中位 **29,277.5 ms** 降到 **11,640.5 ms**
（**2.52x / -60.2%**，4 个并发读 goroutine 下；无额外负载时 20,930.6 → 7,714.6 ms，
2.71x）。池路径（`ImportRecords` 的 512 条分块）在同样负载下 13,894.6 → 14,163.9 ms
（+1.9%，噪声内），语义与代码未变。正确性：带负载的 16 次运行全部 `base == fts == 72,000`、
触发器 3 个、`integrity_check=ok`、抽样 5/5 一致；其中 12 次 withtx 运行里并发读
146k–442k 次采样 **0 错误、0 次 base/fts 不一致**；失败注入、回滚、复写/复用 rowid、并发调用方事务
与 SIGKILL 崩溃恢复均通过（§5、§6）。

## 1. 结论

1. **调用方事务内的批量 FTS 写入 GO。** 关键指标是一次调用方事务里
   `SaveBatch(72,000)` 的墙钟时间。带 4 个并发读者时中位 29,277.5 → **11,640.5 ms**
   （2.52x）；把 72k 拆成 141 个 512 条块时 28,554.0 → **12,606.6 ms**（2.27x）；
   不额外加载时 20,930.6 → **7,714.6 ms**（2.71x）。三次重复的方向一致，无负载组极差 2.4–2.7%、带负载组 3.9–4.8%，
   不依赖单次数字。
2. **池路径没有回归。** 同样 141×512 条、每个块仓储自己开事务的生产导入形态：
   13,520.6 / 14,268.6 ms → 13,511.8 / 14,815.9 ms（中位 +1.9%，落在测量噪声内），
   块 p50 90.6–94.1 → 93.2–102.2 ms。`usesBulkFTSBatch` 对池句柄的判定、`saveLotteryBatchBulk`
   的代码与 SQL 均未改。
3. **失败不再泄漏触发器。** 批量路径用 `SAVEPOINT` 包住整块：成功时行、索引行与还原
   后的触发器一起进入调用方事务；任何一步失败都 `ROLLBACK TO` + `RELEASE`，把
   调用方事务还原到调用前（行和 DDL 一起）。因此即使调用方**忽略错误后照常提交**，
   也不会提交出缺少维护触发器的 schema——这是逐条路径之外新增的一类风险，savepoint
   把它消掉了（§3.3、§6.4）。
4. **SQLite/驱动保证逐条验证。** `BEGIN IMMEDIATE`（DSN `_txlock=immediate`）、
   WAL、事务性 DDL、savepoint、schema 失效重编译、WAL 崩溃原子性均在
   SQLite 3.54.1 + `modernc.org/sqlite v1.62.0` 上实测（§4、§6.1）。没有依赖
   `search.go` 的改动，因此与并行的 `search.go` 任务互不影响。
5. **当前没有生产调用方直接受益。** `lotteryapp.ImportRecords` 走池式 `SaveBatch`
   （不会 `WithTx`）；链上创建走 `WithTx(tx).Save`（单条，不走 `SaveBatch`）。本次
   收益是能力本身的修正与未来调用方：把一段写入与一批抽奖记录放进同一个提交的
   调用方，不再被迫接受 2.5x 的逐条退化（§7.1）。生产路径行为不变，这一点是本报告
   的明确限制，不是宣传口径。
6. **限制必须一起读。** 调用方事务从 `BEGIN IMMEDIATE` 起持有写锁到提交，单块 72k
   持有约 11.6 s，远超 5 s busy timeout，其他写者会等锁失败；生产导入式的 512 条块
   在调用方事务里 p50 88–91 ms，与池路径 90–102 ms 同量级。事务内读仍是 LIKE 路径；
   崩溃原子性单位变成整个调用方事务（§7.2）。
7. **测试有判别力。** 两次变异实验都被新测试抓住：去掉 savepoint 失败恢复后
   `TestLotteryBulkSaveBatchInCallerTxFailureLeavesTxClean` 失败；恢复旧的
   `r.exec == nil` 路由后路由测试与 2 个调用方事务测试失败（§6.5）。没有删除、跳过
   或降低任何断言；唯一修改的旧断言见 §7.3。

## 2. 背景与调用方追踪

### 2.1 修改前的行为

`SaveBatch` 只在 `usesBulkFTSBatch` 为真时走触发器提升路径，旧条件是：

```go
r.exec == nil && r.ftsAvailable && len(records) >= ftsBulkMinRecords
```

`WithTx(tx)` 返回 `&LotteryRepository{db, dbPath, exec: tx}`，`ftsAvailable` 为零值，
且 `exec != nil`，所以调用方事务里的 `SaveBatch` 必然逐条写。阶段 14 实测同一事务
72k 两次：`SaveBatch` 20,734.7 / 19,859.4 ms、整事务 21,130.1 / 20,248.1 ms，
事务内 `schema_version` 13→13（无 DDL），见
[phase14-fts-207k.md](phase14-fts-207k.md) §6。修改后这两条路径的分布见 §3.1。

### 2.2 `SaveBatch` / `WithTx` 的全部调用方

| 调用方                            | 路径                                                                                                   | 是否本轮变化 |
| --------------------------------- | ------------------------------------------------------------------------------------------------------ | ------------ |
| `lotteryapp.ImportRecords`        | 对 `batchWriter.SaveBatch` 的池式仓储按 512 条/1 MiB 分块，无 `WithTx`                                 | 否           |
| `lotteryapp.Create.saveWithBlock` | `ledger.AppendRecordWithHeight` → `WithRecordTransaction` → `txRepo.WithTx(tx).Save(record)`，单条     | 否           |
| API / CLI / desktop               | 只调用上面的 use case，不直接持有 `*sql.Tx`                                                            | 否           |
| `internal/ledger`、`blockchain`   | 用 `WithTransaction` 在同一事务里写 `blocks` 与业务行；lottery 侧只有单条 `Save`                       | 否           |
| 测试 / bench                      | `sqlite` 包测试、`lotteryapp` 原子性测试、`bench/repo_bench_test.go`（其中 `WithTx` 播种用于其他仓储） | 仅测试观察   |

结论：**生产代码里没有任何调用方同时使用 `WithTx` 和 `SaveBatch`**。`ImportRecords`
的 exists 预检与写入不在同一事务，是阶段 14 §7 记录过的并发同文档竞争来源；一个
希望把“预检 + 一批写入”放进同一提交的调用方才会用到本能力。

### 2.3 要回答的安全问题

1. 调用方事务里 `DROP/CREATE TRIGGER` 是否合法、是否随提交/回滚原子生效？
2. 另一个连接在 DDL 未提交期间看到什么？会不会看到丢触发器的 schema 或半块数据？
3. 失败路径会不会把“没有维护触发器”的 schema 泄漏给调用方的提交？
4. 崩溃（SIGKILL）时未提交的 DDL 与行是否一起丢弃？
5. 同一连接上调用方已 prepare 的语句、已打开的游标是否会被 DDL 破坏？

## 3. 设计

### 3.1 路由规则

| 句柄                  | 搜索索引已知            | 记录数                | 路径                                      |
| --------------------- | ----------------------- | --------------------- | ----------------------------------------- |
| 池式（`exec == nil`） | `ftsAvailable`          | ≥ `ftsBulkMinRecords` | 自开事务 + 触发器提升（**未改**）         |
| 池式                  | `ftsAvailable`          | < 16                  | 自开事务 + 逐条                           |
| 池式                  | 否                      | 任意                  | 自开事务 + 逐条                           |
| `WithTx(tx)`          | `ftsBulkWritable`（新） | ≥ 16                  | **调用方事务内 + savepoint + 触发器提升** |
| `WithTx(tx)`          | 否                      | 任意                  | 逐条，沿用调用方事务                      |

`ftsBulkWritable` 由 `WithTx` 从父仓储的 `ftsAvailable` 复制，是**只读能力之外的
写能力**。没有把 `ftsAvailable` 直接置真，是因为 `search.go` 的
`searchTable.where` / `ftsCandidates` 读的是 `r.db`（连接池），看不到事务内未提交的
索引行；若让事务句柄走 FTS 读路径，就会出现“池连接上的旧候选 + 事务里的新基表行”
的拼接错误。因此事务内 `ListMatching` 继续走 LIKE（`ftsAvailable` 仍为零值），
只把“可以提升触发器”的写权限传下去。这样也不必改 `search.go`（并行任务的文件）。

### 3.2 调用方事务内的批量写入

```text
SAVEPOINT aurora_lottery_bulk_fts
  DROP TRIGGER ..._ai/_ad/_au
  DELETE 旧索引行（本块可能替换的 id）
  INSERT OR REPLACE 记录 + VRF key（prepared）
  DELETE 复用 rowid 上的陈旧索引行
  INSERT 本块 rowid 的 lower() 索引
  CREATE TRIGGER ...（与 ensureFTSTable 同文本）
RELEASE aurora_lottery_bulk_fts
```

数据与 DDL 都在同一个 savepoint 里；块内任何一步失败执行 `ROLLBACK TO` + `RELEASE`，
调用方事务回到调用前状态（既有行、触发器、schema 全部不变），然后返回原错误。
`bulkSaveLotteryRecords` 本身与池路径共用，只是事务由调用方传入。池路径仍然是
“自开事务、失败整事务回滚”，没有改成 savepoint。

### 3.3 为什么必须是 savepoint，而不是“调用方自己会回滚”

逐条路径失败时最多留下一段已写行，schema 完好；批量路径如果不回滚，调用方拿到错误
后即使提交（错误被吞掉、或只记日志），提交出去的 schema 就少了三个维护触发器。
此后每一次逐条写都会先删索引行再插基表行，而触发器不存在，搜索索引会永久缺行，
并且这种损坏在常规读取里只能通过 `base != fts` 或搜索漏结果发现。

savepoint 让“一次 `SaveBatch` 调用”自身具备 all-or-nothing 语义，且**不需要**回滚
调用方之前的工作：这正是逐条路径不具备、而批量路径必须补上的保护。失败恢复语句
本身失败时用 `errors.Join` 保留原始错误（例如事务已被 SQLite 判定必须回滚时，
后续提交也会失败，调用方仍能拿到两个原因）。

### 3.4 对调用方可见的语义变化

- 成功：与逐条路径提交后的行逐字节一致（既有 bulk 等价测试继续覆盖），触发器 DDL
  与自举路径逐字一致（`lotterySearchTriggerSchema` 比较）。
- 失败：调用方事务内**本次调用没有留下任何行或 schema 变化**（旧行为可能留下前缀行）。
  这与 `lotteryapp` 对 `batchWriter` 的文档契约（“一次调用要么全部写入要么全不写”）
  一致，只是现在在调用方事务内也成立。
- 调用方自己的其他写入、以及 `SaveBatch` 前后经同一事务的 `Save`，都照常参与
  提交/回滚；块后写入由已还原的触发器维护（测试覆盖）。

## 4. 依赖的 SQLite / 驱动保证

| 保证                           | 来源与验证                                                                                                                                                                                                                                                                                                                                     |
| ------------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 调用方事务是 `BEGIN IMMEDIATE` | `internal/infra/sqlite/dsn.go` 的 `_txlock=immediate`（ISS-076）。事务在 BEGIN 即持有写锁，事务内的 DDL 不是“从读快照升级写锁”，不会触发无法等待的 `SQLITE_BUSY_SNAPSHOT`。                                                                                                                                                                    |
| WAL                            | `lottery.createTables` 执行 `PRAGMA journal_mode=WAL`。提交前其他连接只看到上一个已提交快照，看不到被 DROP 的触发器或半块行；12 次 withtx 带负载运行中并发读者 146k–442k 次采样、0 错误、0 次 `base != fts`；池路径回归的 4 次运行同样 0 错误、0 不一致（§5.3、§5.4）。                                                                        |
| 事务性 DDL                     | SQLite 的 DDL 参与事务与 savepoint：`DROP/CREATE TRIGGER` 随 commit 发布、随 rollback / `ROLLBACK TO` 撤销。原型在 savepoint 内 drop 后回滚，触发器和行一起还原（§6.1 T1/T2）；仓库测试比较 `sqlite_master` 快照逐字相等。                                                                                                                     |
| savepoint 不是嵌套事务         | `SAVEPOINT` / `ROLLBACK TO` / `RELEASE` 都在同一连接、同一事务内执行，不新开连接、不嵌套 `BEGIN`，因此没有“仓储再开事务”的锁冲突；调用方既有 savepoint 不受影响（savepoint 名只在本应用内使用）。                                                                                                                                              |
| schema 版本与语句重编译        | DDL 递增 `PRAGMA schema_version`：事务内探针 13→19（单块）或 13→859（141 块，与池路径提交后完全相同），对照探针（事务内 drop 后回滚）13→14 证明探针确实能看见未提交 DDL。同一事务中 DDL 前 prepare 的语句、以及 DDL 期间未关闭的读游标，在 DDL 后仍可继续使用（原型 T4/T6）。其他连接在提交后读到新 schema cookie，按 SQLite 规则重载/重编译。 |
| 崩溃原子性                     | WAL 的一次提交是原子的，未提交事务（含其中的 DDL）在崩溃恢复时整体丢弃。原型在第 1000 行、触发器已 drop 的事务中途 SIGKILL：重开后 `integrity_check=ok`、触发器仍是提交前的 2 个、未提交行 0（§6.1 T5）。                                                                                                                                      |
| 写者互斥与 busy timeout        | `_busy_timeout=5000`：竞争写者最多等 5 s。调用方事务持锁期间其他写者等待；超过 5 s 会 `SQLITE_BUSY`。这一点与修改前逐条 20 s+ 的持锁窗口同属既有行为，只是窗口缩短（§7.2）。                                                                                                                                                                   |

没有依赖、也没有验证：多进程导入的串行化；`synchronous` 之外的持久性级别调整；
非 `modernc.org/sqlite v1.62.0` 的驱动行为。

## 5. 测量

### 5.1 方法与基线

- **指标：** 一次调用方事务内 `SaveBatch(72,000)` 的墙钟毫秒（主指标）；整事务毫秒、
  每块毫秒、并发读延迟为辅助指标。
- **基线：** 提交 `33a83b52`。`before` 二进制由 `git archive 33a83b52` 快照构建，
  `after` 由工作区构建；两个二进制来自同一份 harness 源码，唯一差异是
  被测 checkout（`replace` 指向）。
- **对照方式：** 每个重复内先跑 `before` 再跑 `after`，3 次重复，抵消共享机器的
  缓慢漂移；每轮记录 `/proc/loadavg`（表内为开始时第一项）。无负载对照另跑一组。
- **固定条件：** 同一 72,000 条 `unique` 语料（`gen/unique72000/records.json`，
  63,636,895 B，测量窗口外生成/解码）；每轮删除并重建数据库；同一台机器、同一
  harness 参数、同一 `CGO_ENABLED=0` 构建。
- **负载：** 带负载组固定 4 个读 goroutine，经池连接循环执行
  `repo.ListMatching(term, 10, 0)`（`terms` 覆盖命中与不命中）并在每次循环后用一条
  SQL 采样 `base`/`fts` 行数；读者与写者、`WithTx` 事务都在同一进程但不同连接上。
  这不是生产平均负载，而是一个刻意偏重的并发读场景；逐次延迟与错误数见 §5.3。
- **环境：** 共享机器，测量时 load average 19–43（逐轮记录），`/` 余 57 GiB。
  绝对时间受同机其他租户影响，结论看同一重复内 before/after 的比值与多次重复方向。

### 5.2 无额外负载（chunks = 1，3 次重复）

| 运行     |   记录 |         `SaveBatch` ms |              整事务 ms | 事务内 schema | 提交后 base/fts | 触发器 | 抽样 | load |
| -------- | -----: | ---------------------: | ---------------------: | ------------- | --------------- | -----: | ---- | ---: |
| before#1 | 72,000 |               20,930.6 |               21,362.8 | 13→13         | 72,000/72,000   |      3 | 5/5  | 36.4 |
| before#2 | 72,000 |               20,427.5 |               20,827.7 | 13→13         | 72,000/72,000   |      3 | 5/5  | 24.7 |
| before#3 | 72,000 |               20,982.7 |               21,420.6 | 13→13         | 72,000/72,000   |      3 | 5/5  | 30.0 |
| after#1  | 72,000 |                7,714.6 |                8,147.4 | 13→19         | 72,000/72,000   |      3 | 5/5  | 27.6 |
| after#2  | 72,000 |                7,783.8 |                8,192.6 | 13→19         | 72,000/72,000   |      3 | 5/5  | 21.7 |
| after#3  | 72,000 |                7,597.0 |                8,015.9 | 13→19         | 72,000/72,000   |      3 | 5/5  | 30.0 |
| **中位** |        | **20,930.6 → 7,714.6** | **21,362.8 → 8,147.4** |               |                 |        |      |      |

阶段 14 同一语料、同一 harness 的 `before` 是 20,734.7 / 19,859.4 ms（load 7–11），
本次无负载 20,930.6 ms，同量级，说明基线可比。

### 5.3 4 个并发读者（3 次重复）

| 运行                | `SaveBatch` ms | 整事务 ms | 块 p50/max ms | 读者查询数 | 读 p50/p95/max ms | 读错误 | base/fts 不一致 |
| ------------------- | -------------: | --------: | ------------- | ---------: | ----------------- | -----: | --------------: |
| withtx1 before #1   |       28,435.4 |  28,891.5 | — / —         |    401,570 | 0.035/0.160/382.1 |      0 |               0 |
| withtx1 before #2   |       29,277.5 |  29,791.0 | — / —         |    397,412 | 0.036/0.175/464.2 |      0 |               0 |
| withtx1 before #3   |       29,825.8 |  30,368.4 | — / —         |    442,119 | 0.034/0.137/378.7 |      0 |               0 |
| withtx1 after #1    |       11,227.7 |  11,692.3 | — / —         |    146,116 | 0.037/0.222/464.6 |      0 |               0 |
| withtx1 after #2    |       11,681.7 |  12,136.8 | — / —         |    156,146 | 0.035/0.168/414.1 |      0 |               0 |
| withtx1 after #3    |       11,640.5 |  12,100.1 | — / —         |    160,681 | 0.033/0.151/412.5 |      0 |               0 |
| withtx141 before #1 |       28,554.0 |  29,007.6 | 186.4/508.8   |    403,781 | 0.036/0.166/576.2 |      0 |               0 |
| withtx141 before #2 |       28,617.9 |  29,106.9 | 185.6/551.6   |    403,909 | 0.036/0.158/461.1 |      0 |               0 |
| withtx141 before #3 |       27,354.2 |  27,858.3 | 177.4/529.0   |    413,957 | 0.035/0.135/436.3 |      0 |               0 |
| withtx141 after #1  |       12,966.6 |  13,434.7 | 91.3/141.5    |    167,544 | 0.036/0.222/428.7 |      0 |               0 |
| withtx141 after #2  |       12,387.8 |  12,860.2 | 88.7/133.8    |    171,930 | 0.035/0.182/462.2 |      0 |               0 |
| withtx141 after #3  |       12,606.6 |  13,055.0 | 88.4/167.2    |    178,320 | 0.033/0.147/518.4 |      0 |               0 |

- **主结果：** 单块 29,277.5 → **11,640.5 ms（2.52x，-60.2%）**；整事务
  29,791.0 → **12,100.1 ms（2.46x）**。141 块 28,554.0 → **12,606.6 ms
  （2.27x，-55.9%）**；整事务 29,007.6 → **13,055.0 ms（2.22x）**。
- **每块成本：** 512 条的调用方事务块 p50 177–186 ms（逐条）→ **88–91 ms（批量）**，
  块最大 508.8–551.6 → 133.8–167.2 ms；与池路径同块 p50 90.6–94.1 → 93.2–102.2 ms
  相当。也就是说 141 块比单块多出的约 1 s 来自每块一次 savepoint+DDL 往返，而不是
  索引维护本身。
- **读者不受写事务阻塞：** 4 个读者在 11–30 s 的写窗口内持续查询，p95 0.14–0.22 ms，
  0 错误；`max` 0.38–0.58 s 的尖峰出现在写事务**提交后**读者开始看到 72k 行、稠密词
  回退到 LIKE 全表扫描的瞬间，两个 arm 都有，与 DDL 无关。
- **带负载下批量更快的原因：** 单块调用方事务只付一次提交/fsync 与一组触发器 DDL；
  池路径每 512 条付一次提交/fsync。因此带负载时单块调用方事务 11.6 s 甚至略快于
  生产形态的池导入 13.9 s；代价是前者持写锁 11.6 s，后者每块约 0.1 s（§7.2）。

### 5.4 池路径回归（141×512 条，每块自开事务，4 个并发读者）

| 运行              | `SaveBatch` ms | 块 p50/max ms | base/fts      | 触发器 | 抽样 |
| ----------------- | -------------: | ------------- | ------------- | -----: | ---- |
| pool141 before #1 |       13,520.6 | 90.6/194.3    | 72,000/72,000 |      3 | 5/5  |
| pool141 before #2 |       14,268.6 | 94.1/203.3    | 72,000/72,000 |      3 | 5/5  |
| pool141 after #1  |       13,511.8 | 93.2/185.8    | 72,000/72,000 |      3 | 5/5  |
| pool141 after #2  |       14,815.9 | 102.2/185.9   | 72,000/72,000 |      3 | 5/5  |

中位 13,894.6 → 14,163.9 ms（+1.9%，两次重复方向相反，判为噪声）；`before`
与阶段 14 的 11,214.5 ms 差异来自本机 load 19–43（阶段 14 为 7–11），同一轮的
`before`/`after` 对照才是回归判据。

### 5.5 正确性指标（16 次测量汇总）

| 指标                                                  | 结果                                                                          |
| ----------------------------------------------------- | ----------------------------------------------------------------------------- |
| 提交后 `lottery_records` / `lottery_records_fts` 行数 | 16/16 次均为 72,000 / 72,000                                                  |
| 提交后触发器                                          | 16/16 次均为 3 个，DDL 与自举快照逐字相等（测试另有断言）                     |
| `PRAGMA integrity_check`                              | 16/16 次 `ok`                                                                 |
| 抽样读取（首尾/中位 5 条逐字段）                      | 16/16 次 5/5 一致                                                             |
| 事务内 `PRAGMA schema_version`                        | before 13→13（无 DDL）；after 单块 13→19，141 块 13→859（与池路径提交后相同） |
| 探针对照（事务内 drop 后回滚）                        | 每次 13→14，证明探针能看见未提交 DDL                                          |
| 并发读错误 / base≠fts                                 | 16/16 次 0 / 0                                                                |
| 主库文件（含 WAL/SHM）                                | 134–135 MiB，与阶段 14 的 72k 137,168 KiB 同量级                              |

### 5.6 复现

```bash
# before：干净基线快照
mkdir -p /tmp/scratch/aurora-before
git -C /workspace/aurora archive 33a83b52 | tar -x -C /tmp/scratch/aurora-before
# after：当前工作区
cd /tmp/scratch/ftsx      && sed -i 's#^replace .*#replace github.com/pplmx/aurora => /tmp/scratch/aurora-before#' go.mod
cd /tmp/scratch/ftsx-after && sed -i 's#^replace .*#replace github.com/pplmx/aurora => /workspace/aurora#' go.mod
(cd /tmp/scratch/ftsx && GOFLAGS=-mod=mod GOPROXY=off go build -buildvcs=false -o ftsx-before .)
(cd /tmp/scratch/ftsx-after && GOFLAGS=-mod=mod GOPROXY=off go build -buildvcs=false -o ftsx-after .)
# 单轮（-load-readers 0 为无负载对照；-chunks 141 为分块形态）
/tmp/scratch/ftsx/ftsx-before withtx -db /tmp/scratch/db/b.db \
  -records /tmp/aurora-fts-extreme/gen/unique72000/records.json \
  -n 72000 -mode withtx -chunks 1 -load-readers 4 -result /tmp/scratch/before.json
/tmp/scratch/ftsx-after/ftsx-after withtx -db /tmp/scratch/db/a.db \
  -records /tmp/aurora-fts-extreme/gen/unique72000/records.json \
  -n 72000 -mode withtx -chunks 1 -load-readers 4 -result /tmp/scratch/after.json
```

harness 源码在 `/tmp/scratch/ftsx{,-after}`，结果 JSON 在
`/tmp/scratch/results/phase16{,-noload}/`（`run.log` 记录每轮 START/END、load 与
stdout 摘要）。`ftsx withtx` 的 `inspect` 字段来自裸驱动打开数据库，不经过仓储自举。

## 6. 测试与验证

### 6.1 原型（`/tmp/scratch/proto`，SQLite 3.54.1 + 同一 DSN，6 个测试全过）

| 原型测试                                           | 验证的保证                                                                                         |
| -------------------------------------------------- | -------------------------------------------------------------------------------------------------- |
| `TestSavepointDDLRollsBackTriggers`                | savepoint 内 DROP/CREATE TRIGGER 后 `ROLLBACK TO`：触发器与行一起还原；外层事务已有写入保留        |
| `TestSavepointFailureKeepsCallerTransactionUsable` | savepoint 内语句失败后外层事务仍可继续写；回滚 savepoint 后提交只含外层写入，schema 含全部触发器   |
| `TestSchemaVersionAndOtherConnections`             | 事务内探针看得见未提交 DDL（13→14）；另一连接只见已提交的触发器/行；其写操作阻塞到写事务提交后成功 |
| `TestPreparedStatementSurvivesBulkDDL`             | 同一事务中 DDL 前 prepare 的语句在 DDL 后仍可执行（schema 变更自动重编译）                         |
| `TestCrashDuringBulkTransaction`                   | 未提交的批量事务被 SIGKILL：重开 `integrity_check=ok`、触发器为提交前集合、未提交行 0              |
| `TestOpenCursorDuringBulkDDL`                      | 同连接上未关闭的读游标跨过 DDL/写入仍可继续 drain（行为已记录，不作生产契约推荐）                  |

### 6.2 新增仓库测试（`lottery_withtx_bulk_test.go`）

| 测试                                                          | 钉住的行为                                                                                                                        |
| ------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------- |
| `TestLotteryCallerTxScopeKeepsReadsOnLike`                    | 复制体继承写能力（`ftsBulkWritable`）但读仍走 LIKE（`ftsAvailable` 为零值），防止把池上的 FTS 探针与事务内行拼接                  |
| `TestLotteryBulkSaveBatchInCallerTxCommitsWithOtherWrites`    | 事务内已有其他表写入 + 块后逐条 `Save`：行、索引、触发器与调用方自己的写入一起提交；事务内 LIKE 读与 oracle 一致                  |
| `TestLotteryBulkSaveBatchInCallerTxRollbackUndoesChunkAndDDL` | 调用方回滚：整块行、索引行、DDL 全部撤销，既有行保留                                                                              |
| `TestLotteryBulkSaveBatchInCallerTxFailureLeavesTxClean`      | 注入失败在块中途：`SaveBatch` 报错；调用方**吞掉错误并提交**后仍无前缀行、触发器 3 个、后续写入被索引、同一块在移除故障后成功提交 |
| `TestLotteryBulkSaveBatchInCallerTxReplacesRows`              | 事务内 `INSERT OR REPLACE`（含 keyless 分支）不增索引行、旧文本离开索引；复用 rowid 上的陈旧索引行被清掉                          |
| `TestLotteryBulkSaveBatchInCallerTxConcurrent`                | 5 个并发调用方事务各写一块：全部提交、读者采样 base==fts、最终触发器回到自举集合；随后回滚事务不留痕                              |
| `TestLotterySaveBatchRouting`（更新）                         | 池/调用方事务/无索引/小块的路径选择；调用方句柄无索引时仍逐条                                                                     |
| `TestLotterySaveBatchWithTxLargeChunk`（更新）                | 调用方事务大块走批量路径并保持提交/回滚语义                                                                                       |

既有 `lottery_bulk_test.go`、`lottery_bulk_chunk_index_test.go`、
`lottery_bulk_migration_test.go`、`lottery_bulk_property_test.go`、
`schema_fts_parity_test.go` 与迁移等价测试未改，全部继续通过。

### 6.3 质量门

```text
just check-verify                                    exit 0（gofmt/goimports/vet）
CGO_ENABLED=0 go test ./...                          exit 0（全部包）
CGO_ENABLED=0 go test -count=1 -shuffle=on ./internal/infra/sqlite/   ok
golangci-lint run                                    0 issues
CGO_ENABLED=1 go test -race -count=1 ./internal/infra/sqlite/ ./internal/app/lotteryapp/ ./properties/
                                                     全部 ok（123.6s / 9.7s / 170.9s）
```

### 6.4 失败注入的判别力

`TestLotteryBulkSaveBatchInCallerTxFailureLeavesTxClean` 用一条 `BEFORE INSERT` +
`RAISE(ABORT)` 在第 7 条记录处打断块。测试显式**不把错误返回给 `WithTransaction`**，
而是继续在事务里写入并 `Commit`，然后断言：无前缀行、触发器 3 个、后续 `Save` 可被
搜索到、同块移除故障后能整体提交。没有 savepoint 的实现会在这里失败（见 §6.5）。

### 6.5 变异实验（在 `/tmp` 的仓库副本上，未提交）

| 变异                                                                        | 结果                                                                                                            |
| --------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------- |
| 去掉失败恢复（`return abandonLotteryBulkSavepoint(...)` 直接 `return err`） | `TestLotteryBulkSaveBatchInCallerTxFailureLeavesTxClean` 失败：吞错提交后后续写入未被索引、计数少 1、触发器缺失 |
| 恢复旧路由 `r.exec == nil && r.ftsAvailable && len >= min`                  | `TestLotterySaveBatchRouting`、`TestLotterySaveBatchWithTxLargeChunk` 与 2 个调用方事务测试失败                 |

## 7. 影响面、受益者与限制

### 7.1 谁受益

**当前生产路径都不变，也都没有受益：**

- `aurora lottery import`：仍走池式 `SaveBatch`（512 条/块），仍是每块自开事务；
  阶段 14 的吞吐/崩溃/并发结论继续有效。
- 链上创建抽奖：仍是一次调用方事务里单条 `Save`，触发器逐条维护；不经过批量路径。
- API/CLI/desktop：不直接持有 `*sql.Tx` 调 `SaveBatch`。

受益的是**将来的调用方**和**测试/bench**：

1. 需要把 “一次预检 + 一批写入” 或 “一批抽奖记录 + 本模块的其他行” 放进同一个提交的
   调用方（例如要消除阶段 14 §7 的并发同文档竞争，只能把 exists 检查和写入放进同一
   事务；这时批量路径是唯一可接受的成本）。
2. 测试与基准里构造调用方事务批量写入时，不再被 2.5x 的逐条路径拖慢。
3. 可选能力 `SaveBatch` 与 `WithTx` 组合后不再悄悄退化；文档与实现一致。

如果这类调用方永远不出现，本改动在生产中就是惰性的：不改变任何现有路径的行为、
SQL 或提交边界。

### 7.2 限制

1. **写锁窗口由调用方事务决定。** `BEGIN IMMEDIATE` 从 BEGIN 持锁到提交。单块 72k
   在带负载下 11.6 s，其他写者最多等 5 s 后收到 `SQLITE_BUSY`；生产形态的 512 条块
   在调用方事务里 p50 88–91 ms，与其他写者的 5 s 预算同量级。要把“整份 72k 导入”
   包进一个事务，调用方必须接受写者饿死风险；分块（每块一个调用方事务）是推荐形态。
2. **事务内读仍走 LIKE。** 由于 `search.go` 的索引探针读连接池，事务句柄内
   `ListMatching` 不加速；这是既有行为，本次没有改动，也没有把 `ftsAvailable` 传入
   事务句柄。
3. **`WithTx` 必须来自同一数据库。** 调用方事务需由 `WithTransaction` / `TxManager`
   （或等价 DSN）在同一数据库上开启；用另一个未加 `_busy_timeout` 的 DSN 开启的事务
   传进来，写/DDL 仍可能立刻 `SQLITE_BUSY`——这不是新问题（任何写都要锁），但批量
   路径的 DDL 让它更显眼。
4. **崩溃原子性的单位变大。** 池导入路径崩溃时留下 512 条整数倍前缀（阶段 14 §8）；
   调用方事务批量路径的原子单位是**整个调用方事务**：SIGKILL 会丢掉该事务里的一切，
   包括调用方自己的其他写入。用调用方事务包整份 72k 导入时，崩溃粒度也是 72k。
   原型只对 1,000 行的事务验证过 SIGKILL；72k 调用方事务的崩溃恢复没有单独实测，
   但 WAL 的提交原子性与事务大小无关，且 16 次测量的 `integrity_check=ok` 覆盖了
   正常提交路径。
5. **每次块提升触发器都会推进 `schema_version`（3 drop + 3 create = +6）。** 单块
   13→19；141 块 13→859，与池路径提交后的 859 相同。其他连接在提交后发现 schema
   cookie 变化会重载 schema；对正确性无影响，但说明“事务内 DDL 不是免费操作”。
6. **只有 ≥ `ftsBulkMinRecords`（16）条才走批量。** 小块仍逐条；阈值未变。
7. **驱动/版本边界。** 只在 `modernc.org/sqlite v1.62.0`（SQLite 3.54.1）上验证；
   事务性 DDL 与 savepoint 是 SQLite 的既有语义，但 schema cookie、语句重编译等
   行为细节没有跨版本验证。
8. **只覆盖 lottery。** 其他仓储没有等价的批量 FTS 写入器；本模式可以复用，但未实测。

### 7.3 对既有测试的修改

`lottery_bulk_test.go` 的两处旧断言固定了本次要替换的行为：

- `TestLotterySaveBatchRouting` 原断言 `repo.WithTx(nil)` 的复制体不得走批量路径。
  改为：用真实事务打开的复制体必须走批量路径；小于阈值的块仍逐条；用
  `&LotteryRepository{db, exec: tx}`（未继承索引）构造的句柄仍逐条。
- `TestLotterySaveBatchWithTxLargeChunk` 原断言 `require.False(scoped.usesBulkFTSBatch(records))`
  （该测试原意是“WithTx 回退路径”）。改为 `require.True`，测试从覆盖回退路径变成
  覆盖新路径；其余提交/回滚断言原样保留。

两处都不是放宽断言：修改后的实现若退回旧路由，两者都会失败（§6.5 变异实验）。
