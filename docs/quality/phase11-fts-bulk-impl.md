# 阶段 11：抽奖导入 FTS 批量索引的生产实现

**日期：** 2026-12-11
**基线提交：** `b3a0e1af`（main；本实现的改动在工作区，未提交）
**实现文件：** [internal/infra/sqlite/lottery.go](../../internal/infra/sqlite/lottery.go)；新增
[lottery_bulk_test.go](../../internal/infra/sqlite/lottery_bulk_test.go)、
[lottery_bulk_property_test.go](../../internal/infra/sqlite/lottery_bulk_property_test.go)、
[lottery_bulk_migration_test.go](../../internal/infra/sqlite/lottery_bulk_migration_test.go)
**原型依据：** [phase10-fts-bulk.md](phase10-fts-bulk.md)（10k 2,607 ms → 1,373 ms；本文是它的生产落地）
**环境：** AMD EPYC 7742（`nproc=128`），内存 2003 GiB，Linux 5.15 x86_64；Go 1.27.4，
`CGO_ENABLED=0`，`modernc.org/sqlite v1.62.0`；共享机器，本轮基准期间 load average 10.6–18.3（见 §4.2）
**结论先行：** **GO**。`SaveBatch` 在仓储自有事务、FTS 索引可用且块内至少 16 条记录时，
于同一事务内摘掉三个 FTS 触发器、清理被替换/复用的索引行、用 prepared 语句写入记录与 VRF key、
一条 `INSERT ... SELECT lower(...) ... WHERE rowid NOT IN (...)` 补索引、重建触发器再提交；
10,000 条导入 3x 从同期的 **2,611–2,728 ms 降到 1,432–1,501 ms（1.77–1.91x）**，
1,000 条从 228–234 ms 降到 111–114 ms（2.02–2.11x），库 10k 增加 656–696 KiB（+3.2–3.4%）。
搜索结果与 LIKE oracle 逐 id、逐顺序一致；触发器 DDL 与自举 schema 逐字相同；失败只留旧状态或
完整块；`go vet`、`golangci-lint`、`-race`（sqlite + lotteryapp + properties）通过；未改迁移、
`search.go`、`Save` 语义、app 层、`bench/`、`justfile` 或共享文档。

## 1. 结论

1. **生产实现了阶段 10 推荐的方案 b（按 `SaveBatch` 分块的触发器批量索引）**，落地在
   `SaveBatch` 内部，app↔repository 接口、512 条/1 MiB 分块、`ImportRecords` 的预检与
   失败回退全部不变。
2. **10,000 条端到端 1.43–1.50 s（3x，两轮交错）**，达到任务目标 1.4–1.6 s；同轮
   baseline 2.61–2.73 s，倍率 1.77–1.91x，与原型 1.90x 一致。1,000 条 111–114 ms，
   baseline 228–234 ms（2.02–2.11x）。1x 单次同样落在 1.43 s / 114 ms。
3. **库容代价与原型一致**：10k `db-KiB/op` 增加 656–696 KiB（+3.2–3.4%，原型 +668 KiB）；
   1k 反而小 40–48 KiB（原型 −48 KiB）。
4. **语义是精确的，不是"搜索结果看起来对"**：批量提交后的基表行、VRF key、FTS 索引文本
   与逐条路径逐字节相同；批量块内每个基表行恰有一条正确的索引行；索引仍只作为候选过滤器，
   最终结果由 LIKE 复检决定。替换（`INSERT OR REPLACE`）与 rowid 复用的两条索引清理
   是原型之后新增的，见 §2.2、§3.2。
5. **失败原子性**：DROP/CREATE 触发器与数据写入在同一个 `*sql.Tx` 内，任一步失败
   `Rollback` 同时撤销数据与 DDL；注入失败的测试证明失败后基表、索引、触发器都回到旧状态，
   重试则完整提交整块。app 现有的后缀重放契约没有被削弱。
6. **触发器恢复逐字校验**：批量提交后 `sqlite_master` 里的三条触发器 SQL 与
   `ensureSearchIndex` 自举出的文本完全相同（测试直接比较 map），后续 `Save`/`UPDATE`/
   `DELETE` 仍由触发器维护索引。
7. **未改**：迁移文件、[search.go](../../internal/infra/sqlite/search.go)、`Save`、其它仓储、
   `bench/`、`properties/`、`formal/`、`justfile`、app 层与共享文档。新增测试全部在
   `internal/infra/sqlite` 下。
8. **只报告测过的数**：没有重测搜索延迟、写锁时长、64 MiB 上限（约 72k 条）与并发多进程
   迁移；这些限制见 §6。

## 2. 实现

### 2.1 路径选择

```go
const (
    ftsBulkMinRecords            = 16
    ftsBulkDeleteIDsPerStatement = 400
)

func (r *LotteryRepository) usesBulkFTSBatch(records []*lottery.LotteryRecord) bool {
    return r.exec == nil && r.ftsAvailable && len(records) >= ftsBulkMinRecords
}

func (r *LotteryRepository) SaveBatch(records []*lottery.LotteryRecord) error {
    if r.usesBulkFTSBatch(records) {
        return r.saveLotteryBatchBulk(records)
    }
    return r.saveLotteryBatchPerRecord(records) // 原有逻辑，原样保留
}
```

- `r.exec == nil`：只有仓储自己开事务时才做 DDL。`WithTx` 作用域的仓储 `ftsAvailable`
  本来就是零值 `false`，两个条件都保证它继续走逐条路径，不会把 DDL 塞进调用方事务。
- `len(records) >= 16`：低于阈值走逐条触发器路径。阶段 10 的小批次测量显示 1–2 条时
  批量路径因固定 DDL 开销更慢（1.78x/1.30x），4 条打平，8 条起批量更快，16 条方向稳定。
  导入的正常块是 512 条，只有最后一块可能受影响，且语义不变。
- 逐条路径保持"一个事务、任一失败回滚"的既有契约；批量路径只在仓储自有事务上多做索引工作。

### 2.2 一个块的事务步骤（SQL/DDL）

`saveLotteryBatchBulk` 开事务后调用 `bulkSaveLotteryRecords`，全部语句都在同一个
`*sql.Tx` 上执行：

1. **DROP 三个触发器**（`DROP TRIGGER IF EXISTS lottery_records_fts_ai/_ad/_au`）。
2. **清理本块可能替换掉的旧索引行**：
   `DELETE FROM lottery_records_fts WHERE rowid IN (SELECT rowid FROM lottery_records WHERE id IN (...))`，
   占位符按每 400 个 id 一条语句分批，避免碰到 SQLite 的 host 参数上限。
   这一步是必须项：触发器摘下后，`INSERT OR REPLACE` 的隐式 DELETE 不再触发 `_ad`，
   不清理就会每次替换泄漏一条索引行。
3. **prepared 写入记录与 VRF key**，语句与 `saveLotteryRecord` 完全共用常量：
    - `INSERT OR REPLACE INTO lottery_records (id, block_height, seed, participants, winners, winner_addresses, vrf_proof, vrf_output, timestamp, verified) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`；
    - `DELETE FROM lottery_vrf_keys WHERE record_id = ?`（无公钥分支）；
    - `INSERT INTO lottery_vrf_keys (record_id, public_key) VALUES (?, ?) ON CONFLICT(record_id) DO UPDATE SET public_key = excluded.public_key`。
   三种语句按记录切片顺序执行，和逐条路径的顺序、编码（JSON 数组、Verified 位）相同。
4. **清理与新行 rowid 撞上的旧索引行**：同样的按 id `DELETE`，但这次是在插入之后执行。
   基表 rowid 会被复用（删除最大 rowid 后下一次插入重新拿到它），而逐条路径的替换可能
   在这个 rowid 上留下旧索引行；触发器的 `INSERT` 会覆盖同 rowid 的索引行，批量补索引的
   `NOT IN` 却会跳过它，所以先在块内清掉。
5. **批量补索引**（与 `ensureFTSTable` 的回填同一条 SQL，逐字生成）：

   ```sql
   INSERT INTO lottery_records_fts (rowid, id, seed, participants, winners)
   SELECT rowid, lower(id), lower(seed), lower(participants), lower(winners)
   FROM lottery_records
   WHERE rowid NOT IN (SELECT rowid FROM lottery_records_fts)
   ```

6. **重建三个触发器**，DDL 与 `ensureFTSTable`（[search.go](../../internal/infra/sqlite/search.go)）
   以及迁移 [000010_lottery_search_index.up.sql](../../migrations/000010_lottery_search_index.up.sql)
   相同：

   ```sql
   CREATE TRIGGER IF NOT EXISTS lottery_records_fts_ai AFTER INSERT ON lottery_records BEGIN
       INSERT INTO lottery_records_fts (rowid, id, seed, participants, winners)
       VALUES (new.rowid, lower(new.id), lower(new.seed), lower(new.participants), lower(new.winners));
   END;

   CREATE TRIGGER IF NOT EXISTS lottery_records_fts_ad AFTER DELETE ON lottery_records BEGIN
       DELETE FROM lottery_records_fts WHERE rowid = old.rowid;
   END;

   CREATE TRIGGER IF NOT EXISTS lottery_records_fts_au AFTER UPDATE ON lottery_records BEGIN
       DELETE FROM lottery_records_fts WHERE rowid = old.rowid;
       INSERT INTO lottery_records_fts (rowid, id, seed, participants, winners)
       VALUES (new.rowid, lower(new.id), lower(new.seed), lower(new.participants), lower(new.winners));
   END;
   ```

7. **COMMIT**；任一步返回错误则 `ROLLBACK`，数据与 DDL 一起撤销。

### 2.3 与既有代码共享的部分

- `ensureFTSTable` 的入参是 `*sql.DB`，无法在 `*sql.Tx` 上复用，因此触发器与回填 SQL 在
  `lottery.go` 内由 `lotterySearch` 的元数据（表名、列名）重新生成，不复制列清单；
  `search.go` 未改。测试用 `sqlite_master` 的快照比较批量重建与自举 DDL，文本漂移会直接失败。
- `saveLotteryRecord` 与批量写入共用 `insertLotteryRecordSQL`、
  `deleteLotteryVRFKeySQL`、`upsertLotteryVRFKeySQL` 三个常量与
  `lotteryRecordInsertArgs`，因此两条路径的 SQL 文本和参数编码不会各自演化。
- 未新增依赖、未引入配置项或测试钩子；批量路径的失败注入使用测试自己的
  `BEFORE INSERT ... RAISE(ABORT)` 触发器。

## 3. 语义论证

### 3.1 基表与 VRF key

批量路径执行的第 3 步与 `saveLotteryRecord` 使用同一组 SQL 常量、同一个参数编码函数、
同样的记录顺序；`INSERT OR REPLACE` 与 VRF key 的 upsert/delete 语义因此逐字节相同。
每一条记录的总字段（含 JSON 数组编码、`Verified`、有无公钥）在
`TestLotteryBulkSaveBatchMatchesPerRecordPath` 中与逐条路径逐字段比较。

### 3.2 FTS 索引内容

记一个块提交前的已完成状态：自举/迁移保证每个基表 rowid 都有一条索引行
（`ensureSearchIndex` 的回填）；逐条路径的 `INSERT OR REPLACE` 受
`PRAGMA recursive_triggers=0` 影响，可能给已删除的旧 rowid 留下一条陈旧索引行
（这是既有的、与本次改动无关的行为；它不影响搜索结果，因为候选 rowid 会回到基表做
LIKE 复检，基表不存在的行直接丢弃）。

块内：

- 第 2 步删除"本块 id 在当前基表中对应的 rowid"的索引行，覆盖 `INSERT OR REPLACE`
  将要删除的旧行的 rowid；
- 第 3 步写入后，块内每个 id 在基表恰有一行（块内重复 id 由 REPLACE 收敛到最后一条），
  其 rowid 可能是新分配的，也可能是复用的；
- 第 4 步删除这些 rowid 上的任何索引行——正常情况是空操作；rowid 复用时清掉旧的
  索引文本；
- 第 5 步给所有"基表有行、索引无行"的 rowid 写入与 `_ai` 触发器逐字相同的
  `lower()` 投影。

因此本块写入的每个基表 rowid 在提交后恰有一条索引行，文本等于触发器会写的文本；
本块之外的既有行不被触碰。查询路径仍是"FTS 候选 rowid → 基表 LIKE 复检"，候选最多
32 条或词不可索引时退回全表 LIKE，所以索引只能缩小候选、不能扩大结果集。
`lottery_bulk_property_test.go` 用 100 组生成数据（含 NUL、LIKE 通配符、反斜杠、
Unicode、短词、空白词）比较 `ListMatching` 与 LIKE oracle，并包含通过批量路径的替换写入。

### 3.3 失败原子性

DDL（DROP/CREATE TRIGGER）与数据写入都在同一事务内。SQLite 的 DDL 是事务性的，
`Rollback` 会撤销三个 DROP；测试证明：

- 在 32 条块的第 8 条注入 `RAISE(ABORT)`：`SaveBatch` 返回错误，基表保持原有的 3 行、
  索引 3 行、触发器 3 个且 SQL 与失败前相同；
- 移除注入后重试同一块：完整提交，基表/索引 35/35；
- 在调用方事务里执行完整的 `bulkSaveLotteryRecords` 后 `Rollback`：数据和 DDL 一起撤销。

`SaveBatch` 的"一次调用全有或全无"契约不变，`ImportRecords` 的整篇/后缀重放逻辑无需修改。

### 3.4 触发器恢复与后续写

批量提交后 `sqlite_master` 中的触发器名称与 SQL 文本与自举时完全一致（测试比较整个 map）。
随后一次 `Save`（INSERT 触发器）、一次直接 `UPDATE`（删除旧文本、写入新文本）、一次直接
`DELETE`（删除索引行）都让索引继续与基表同步，搜索命中断言覆盖这三种路径。

### 3.5 小批次、WithTx、无索引与失败回退

- 15 条及以下：逐条路径，行为与改动前相同；路由条件由 `TestLotterySaveBatchRouting`
  直接断言（16 条/15 条、空块、`WithTx` 作用域、无索引仓储）。
- `WithTx`：写入调用方事务，`SaveBatch` 不提交也不回滚；20 条块在调用方提交后可见、
  调用方回滚后消失，DDL 未进入调用方事务。
- 无索引/自举失败的仓储：`ftsAvailable=false`，逐条路径。
- 批量路径失败：事务回滚，调用方仍可按既有契约重放；`ImportRecords` 与 fake 仓储的
  后缀重放测试未改、仍通过。

## 4. 基准

### 4.1 方法

- 仓库现有基准，只运行、不改文件：
  `CGO_ENABLED=0 go test ./bench -run '^$' -bench 'ImportEndToEnd' -benchtime=3x -count=1`
  与 `-benchtime=1x -count=1`。该基准用生产 `DrawWinners` 生成 1k/10k 记录，每个迭代
  写入全新数据库，测量完整 `lotteryapp.ImportRecords`，并报告 `db-KiB/op`。
- 为了让基线处在同一时段、同一负载下，baseline 用 `git worktree add /tmp/aurora-fts-base b3a0e1af`
  从 `b3a0e1af` 取出干净树，与实现树**交错**运行；每次运行前后记录 `uptime`。
- `db-KiB/op` 是干净关闭后主库 + `-wal` + `-shm` 的和，与阶段 7/9/10 同口径。
- 共享机器未绑核；绝对值会漂，故给出同轮 baseline 与实现两臂。

### 4.2 结果

3x（每臂 3 次迭代）与 1x 单次，单位 ms；同轮两臂交错。

| 轮次 | 臂       |  1k ms | 1k KiB | 10k ms | 10k KiB | 开始 load | 结束 load |
| ---- | -------- | -----: | -----: | -----: | ------: | --------- | --------- |
| 3x 1 | baseline | 227.85 |  2,132 |  2,728 |  20,448 | 10.62     | 12.26     |
| 3x 1 | 实现     | 112.05 |  2,092 |  1,432 |  21,144 | 10.74     | 10.62     |
| 3x 2 | baseline | 233.91 |  2,136 |  2,655 |  20,456 | 11.16     | 18.25     |
| 3x 2 | 实现     | 110.93 |  2,092 |  1,501 |  21,128 | 11.16     | 18.25     |
| 1x   | baseline | 231.03 |  2,140 |  2,611 |  20,480 | 12.48     | 11.70     |
| 1x   | 实现     | 114.39 |  2,092 |  1,434 |  21,136 | 12.26     | 12.48     |

倍率与库容差：

| 轮次 | 10k 倍率 | 1k 倍率 | 10k 库容差        | 1k 库容差         |
| ---- | -------: | ------: | ----------------- | ----------------- |
| 3x 1 |    1.91x |   2.03x | +696 KiB（+3.4%） | −40 KiB           |
| 3x 2 |    1.77x |   2.11x | +672 KiB（+3.3%） | −44 KiB           |
| 1x   |    1.82x |   2.02x | +656 KiB（+3.2%） | −48 KiB           |

补充：实现前在同一主工作区、load 165–210 时测得 10k baseline 2,629.8 ms（3x）/
2,698.7 ms（1x），与上表同期 baseline 一致；实现后首轮（load 约 103）1x 为 1,465.8 ms，
与上表 1,434 ms 同方向。负载相差一个数量级而两端数字稳定，说明 1.8–1.9x 主要来自代码路径，
不是机器负载变化。

### 4.3 与原型、目标对比

- 原型 `b-bulk-chunk-safe`：10k 1,372.9 ms、1k 107.5 ms、10k 库 +668 KiB。
  本次：10k 1,432–1,501 ms、1k 111–114 ms、库 +656–696 KiB，差异在共享机器噪声内；
  每次块多了一条按 id 的 `DELETE`（§2.2 第 4 步），是比原型略慢的原因。
- 任务目标"10k 约 1.4–1.6 s"：实际 1.43–1.50 s（3x），达到。
- 未改逐条 `Exec` 的诊断目标 1.72 s 不再需要复测：本实现同时做了 prepared 插入与批量索引。

## 5. 测试与门槛

### 5.1 新增测试

`internal/infra/sqlite/lottery_bulk_test.go`（同包）：

| 测试                                                      | 覆盖                                                                               |
| --------------------------------------------------------- | ---------------------------------------------------------------------------------- |
| `TestLotteryBulkSaveBatchMatchesPerRecordPath`            | 同一组 40 条记录分别走逐条与批量路径，逐字段比较；搜索与 LIKE oracle 全等          |
| `TestLotteryBulkSaveBatchReplacementDoesNotLeakIndexRows` | 24 条 id 被批量替换（含改公钥/去公钥），索引行数不增长；再次替换仍 1:1             |
| `TestLotteryBulkSaveBatchReindexesReusedRowIDs`           | 逐条替换留下陈旧索引行 + 删除释放 rowid 后，批量插入复用该 rowid；新文本必须可搜索 |
| `TestLotteryBulkSaveBatchRestoresTriggersForLaterWrites`  | 触发器 DDL 与自举快照逐字相同；后续 INSERT/UPDATE/DELETE 仍维护索引                |
| `TestLotteryBulkSaveBatchRollsBackRecordsAndTriggers`     | 32 条块第 8 条注入失败：旧数据/索引/触发器完整；移除注入后整块提交                 |
| `TestLotteryBulkSaveBatchCommitsRowsAndDDLTogether`       | 调用方事务内可见完整块与触发器，Rollback 同时撤销数据与 DDL                        |
| `TestLotterySaveBatchRouting`                             | 16 条/15 条/空块/`WithTx`/无索引的路径选择；两个分支契约一致                       |
| `TestLotterySaveBatchWithTxLargeChunk`                    | 20 条块经 `WithTx` 加入调用方事务；调用方提交可见、回滚撤销                        |
| `TestLotteryBulkSaveBatchConcurrentReadersAndWriters`     | 两个并发写者 + 循环读者，读者每次采样基表行数 == 索引行数                          |

`internal/infra/sqlite/lottery_bulk_property_test.go`（同包）：

- `TestLotteryBulkSaveBatchMatchesLikeOracle`：`pgregory.net/rapid` 100 组生成数据；
  每组合成 16–24 条含 NUL、LIKE 通配符、反斜杠、Unicode 的记录整块写入，随机通过第二个
  批量块改写 16–n 个既有 id；断言基表/索引行数相等、触发器 3 个、3 个搜索词 × 随机
  `limit/offset` 与 `referenceLotterySearch`（既有 LIKE oracle）逐 id、逐顺序相等。

`internal/infra/sqlite/lottery_bulk_migration_test.go`（`package sqlite_test`，避免
`migrate → sqlite` 的测试导入环）：

- `TestBulkSaveBatchOnMigratedDatabase`：真实迁移到 12 → 仓储打开 → 批量导入 32 条；
  `Down(3)` 回滚 000010–12 → 仓储自举回填 → `Up(0)` 重放 → 每步 32/32、触发器 3 个、
  索引搜索命中（含 `中` 与 `Alice_`）。
- `TestBulkSaveBatchOnBootstrappedDatabaseThenMigrations`：`Up(9)` 停在 000010 前 →
  仓储自举 + 批量导入 → `Up(0)` 应用 000010–12，不重复、不回填错行。

### 5.2 反向验证（mutation）

为确认测试能抓住真实破坏，临时做了 4 组变异（跑完即恢复，未入库）：

| 变异                            | 预期失败                                            |
| ------------------------------- | --------------------------------------------------- |
| 跳过"清理被替换的旧索引行"      | `ReplacementDoesNotLeakIndexRows`（24 → 72 行）     |
| 跳过触发器重建                  | `RestoresTriggersForLaterWrites`（触发器 map 为空） |
| 补索引时去掉 `lower()`          | `MatchesPerRecordPath`（`alice_` 命中为空）         |
| 跳过"清理复用 rowid 的旧索引行" | `ReindexesReusedRowIDs`（最新记录在搜索中缺失）     |

### 5.3 门槛结果

| 检查                                                                                                  | 结果                                                                              |
| ----------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------- |
| `CGO_ENABLED=0 go test ./internal/infra/sqlite -count=1`                                              | PASS（本轮 15.6 s）                                                               |
| `go test ./... -count=1`                                                                              | PASS（全部包；`internal/infra/sqlite` 18.3 s，`properties` 14.5 s）               |
| `CGO_ENABLED=0 go vet ./...`                                                                          | PASS                                                                              |
| `golangci-lint run`（[.golangci.yml](../../.golangci.yml)）                                           | 0 issues                                                                          |
| `CGO_ENABLED=1 go test -race -count=1 ./internal/infra/sqlite ./internal/app/lotteryapp ./properties` | PASS（sqlite 约 127 s；lotteryapp 约 9 s；properties 约 142 s，均含本轮新增测试） |
| `gofmt -l -s` / `goimports -l`（本次改动的 4 个 Go 文件）                                             | 无输出（未对全仓执行 `just check` 的 `-w`，避免改写他人并发改动）                 |

## 6. 限制

1. **规模只测到 10k。** 补索引 SQL 的 `rowid NOT IN (SELECT rowid FROM fts)` 每块扫描基表
   与索引，导入 N 条、每块 512 条时是 O(块数 × 已索引行数) 的累计成本；10k（20 块）实测
   1.43–1.50 s，64 MiB 上限（约 72k 条 927 B 记录，约 141 块）未测，收益是否保持未验证。
   若要在大规模继续优化，可改成只索引本块 id（`WHERE id IN (...)`），但需要重新证明替换、
   复用 rowid 与缺失行回填的组合，本次没有做。
2. **`WithTx` 作用域仍是逐条路径**（有意为之）：批量路径不在调用方事务里做 DDL，因此
   大块 `WithTx` 写入仍付逐条触发器成本。单块整导入的"一个事务"方案在阶段 10 已因写锁
   覆盖整个导入而否决，本次不复现。
3. **小批次仍走逐条路径**，逐条 `INSERT OR REPLACE` 因 `recursive_triggers=0` 留下的
   陈旧索引行属于既有行为，本次未改；批量路径只清理自己块内的替换与复用。该陈旧行不会
   改变搜索结果（候选回基表复检、不存在的行被丢弃），但索引行数可能大于基表行数；
   批量路径的块内不变量不受影响。
4. **写锁时长没有在本轮用仓库基准直接测。** 阶段 10 原型测得 512 条块最大 58.8 ms；
   本实现每块比原型多一条按 id 的 `DELETE`，它增加多少锁内时间未单独测量，不应把原型的
   58.8 ms 直接当成当前实现的数字。
5. **搜索延迟、CPU 与 WAL 体积未重测。** 本次只测导入墙钟与库大小；索引内容不变，
   但索引行布局/空闲页分布可能变化。
6. **共享机器噪声。** load 10.6–18.3；绝对值会漂，结论依赖同轮交错的两臂对比与两轮 3x。
7. **没有新增 app 层真实仓储回退测试**（写入范围限定 `internal/infra/sqlite`）：
   `ImportRecords` 的整篇/后缀重放由既有 fake 仓储测试覆盖，仓储层由本次的全有或全无
   测试覆盖，两者之间的契约是 `SaveBatch` 的错误语义，未改。
8. **库大小口径**是干净关闭后的主库 + `-wal` + `-shm`；自动 checkpoint 时点不同会让
   绝对 KiB 漂移，少量差异不应当作索引结构结论。

## 7. 复跑命令

```bash
cd /workspace/aurora

# 仓储层测试（含本任务新增的批量/属性/迁移测试）
CGO_ENABLED=0 go test ./internal/infra/sqlite -count=1
CGO_ENABLED=0 go test ./internal/infra/sqlite \
  -run 'TestLotteryBulk|TestLotterySaveBatch|TestBulkSaveBatchOn' -count=1 -v

# race（sqlite + lotteryapp + properties）
CGO_ENABLED=1 go test -race -count=1 \
  ./internal/infra/sqlite ./internal/app/lotteryapp ./properties

# 全量测试、vet、lint
CGO_ENABLED=0 go test ./... -count=1
CGO_ENABLED=0 go vet ./...
golangci-lint run

# 基准（3x 与 1x）
CGO_ENABLED=0 go test ./bench -run '^$' \
  -bench 'ImportEndToEnd' -benchtime=3x -count=1
CGO_ENABLED=0 go test ./bench -run '^$' \
  -bench 'ImportEndToEnd' -benchtime=1x -count=1

# 同轮 baseline：从 b3a0e1af 取干净 worktree，再跑同样的两条基准
git worktree add /tmp/aurora-fts-base b3a0e1af
cd /tmp/aurora-fts-base
CGO_ENABLED=0 go test ./bench -run '^$' \
  -bench 'ImportEndToEnd' -benchtime=3x -count=1
cd /workspace/aurora
git worktree remove /tmp/aurora-fts-base
```

## 8. 范围与验证记录

- 仓库写入：`internal/infra/sqlite/lottery.go` 与 3 个新增测试文件、本文档。
  未改 `migrations/`、`search.go`、`Save`、其它仓储、`bench/`、`properties/`、`formal/`、
  `justfile` 或共享文档；未执行 git commit/push。
- 已运行：`CGO_ENABLED=0 go test ./internal/infra/sqlite -count=1`、
  `go test ./... -count=1`（全绿）、
  `go vet ./...`、`golangci-lint run`、
  `CGO_ENABLED=1 go test -race -count=1 ./internal/infra/sqlite ./internal/app/lotteryapp ./properties`、
  3x/1x `ImportEndToEnd` 各两轮（实现与 `b3a0e1af` baseline 同轮交错）。
- 临时产物已清理：baseline worktree 已 `git worktree remove`；属性测试失败时 rapid 生成的
  `internal/infra/sqlite/testdata/` 已删除；`/tmp` 探针文件已删除。
