# 阶段 16：FTS 打开时回填与 VACUUM 维护调查

**日期：** 2026-12-12（10:14–11:05 +08:00 测量）
**基线提交：** `33a83b52`（任务开始时 main，工作区干净。测量期间并行任务在改
`internal/infra/sqlite/lottery.go`、`cmd/`、`config/` 等，均不在本次写入范围；被测代码
锁定在 `git archive 33a83b52` 导出的 `/tmp/aurora-snap-33a83` 快照）
**测量工具：** `/tmp/aurora-fts-maint`（独立 Go 模块，
`replace github.com/pplmx/aurora => /tmp/aurora-snap-33a83`）。语料生成、导入、同 id 替换与
全量校验复用阶段 13/14 的 `/tmp/aurora-fts-extreme/ftsx`（同一 72k/207k 语料）；分块原型、
并发写者、崩溃恢复与 VACUUM 使用本次新增的 harness。harness 只调用生产包
（`sqlite.NewLotteryRepository` 等）或执行与生产代码逐字相同的 SQL，不改仓库代码。
**环境：** AMD EPYC 7742（128 vCPU，2 socket），内存 2003 GiB，Linux 5.15 x86_64；
Go 1.27.4，`CGO_ENABLED=0`，`modernc.org/sqlite v1.62.0`；overlay 文件系统，`/tmp` 余约
54–55 GiB；共享机器，并行任务使 load average（1 分钟）在 7–98 之间波动，各组实际 load 见
§2.4。old/chunk 两臂交替执行，比较取同一时段内的配对运行与 3 次中位数。
**结论先行：**

1. **回填分块 NO-GO，不实现。** 分块原型把单条语句的持锁从 2.5–4.6 s 降到 p95 约
   0.05–0.21 s、max 0.06–0.40 s，但总时长变为 old 的 **1.08–1.83 倍**（72k empty +16.5%、
   207k drop +45.8%、207k fraction +82.9%）；更关键的是**并发写者等待没有改善**：独立进程写者
   在 old 下最大等待 3236.5–3335.5 ms，在 chunk 下仍是 3034.9–3133.2 ms。根因是 SQLite busy
   handler 指数退避，等待者会睡过亚毫秒级的 chunk 间隙；把间隙放大到每块 20 ms 后最大等待
   仍有 730–931 ms，总时长再 +40%。分块还把“整条语句回滚”的崩溃语义改成“留下部分索引”
   （可幂等续做，实测续做 3.0 s，而完整回填 4.8 s），因此没有达到“明显更好”。
2. **读探针快路径（可选，本次未实现）。** 完全索引时用只读
   `SELECT 1 ... rowid NOT IN (SELECT rowid FROM fts) LIMIT 1` 代替空转的 `INSERT`：72k
   单表 125.2 → 93.7 ms，七表合计 199.4 → 163.9 ms（-17.8%）；207k 278.7 → 260.5 ms
   （-6.5%），且每次启动不再开写事务。收益只有几十毫秒，不属于本任务“分块回填”的判据，
   作为后续独立小改动记录在 §5。本次对 `search.go` 只有一处注释（记录 NO-GO 结论），
   没有行为变更。
3. **VACUUM 推荐做，但必须“先 FTS5 optimize 再 VACUUM”。** 同 id 替换造成的膨胀在 FTS5
   segment 墓碑里：只 VACUUM 时 72k 190,916 → 187,748 KiB（-1.7%）、207k 112,532 →
   96,276 KiB（-14.5%），`_fts_data` 逐字不变；只 optimize 把 `_fts_data` 从 94.4/34.1 MiB
   收回 41.7/21.2 MiB，但文件反而 +1.5%/+0%（墓碑变成 freelist 空闲页）；optimize + VACUUM
   则 72k 190,916 → 133,776 KiB（-29.9%）、207k 112,532 → 83,020 KiB（-26.2%），回到正常
   导入后的体积。耗时 72k 约 1.6 s + 0.9 s，207k 约 0.9 s + 0.8 s；WAL 峰值约等于最终库
   大小，需约 2 倍文件大小的空闲空间；任何其他连接持有读写事务都会让 VACUUM 等满 5 s 后
   `SQLITE_BUSY` 失败（实测），空闲连接不影响。**本次不实现 CLI**（`cmd/`、`i18n`、
   `docs/cli.md` 不在写入范围），给出 `aurora db vacuum -y` 的精确设计（§9.6）。
4. **备份不等于压缩。** `aurora backup create` 用 `VACUUM INTO`，快照只回收 freelist/页级
   空洞，不清理 FTS5 墓碑：bloat 72k 快照 183.3 MiB（源文件 186.4 MiB）、bloat 207k 94.0 MiB
   （源 109.9 MiB）。想让备份变小，必须先在源库做 optimize + VACUUM。

## 1. 结论

1. **打开时回填保持现状（单条原子 `INSERT ... NOT IN`）。** 这是本任务唯一被否掉的实现方向；
   数字与理由见 §4–§8。新增的只是 [search.go](../../internal/infra/sqlite/search.go)
   里 `ensureFTSTable` 的注释，指向本文件；没有 SQL、行为或测试改动。
2. **回填的并发成本没有被分块解决。** 之前“2.5–4.5 s 写锁会吃掉并发写者”的前提成立，但
   分块不是它的解：SQLite 的写锁等待不排队，busy handler 退避到 100 ms 后，亚毫秒间隙命中
   概率很低，等待者要等回填结束或接近结束。要真正限制写者等待，只能让回填离开启动路径
   （异步/维护窗口），或把间隙放大到 busy handler 的退避上限（代价是总时长大幅上升）。
   两者都超出“按 rowid 分块”的改动范围。
3. **完全索引的每次启动成本有小幅可优化空间（§5）。** 旧实现每次打开都执行一条插入 0 行的
   `INSERT`，72k 持写锁约 117–132 ms；只读探针 93.7–97.9 ms。七张表合计 199.4 → 163.9 ms。
   因收益小且不是本任务判据，本次未改代码。
4. **VACUUM 的推荐顺序是 optimize → VACUUM → checkpoint。** 只 VACUUM 对 FTS 墓碑无效；
   只 optimize 会让文件先变大（新 segment 已写入、旧页进 freelist）。组合后 72k/207k 的
   膨胀分别回收 29.9%/26.2%，回到正常导入体积。
5. **维护入口建议做成 `aurora db vacuum`，但本次只在文档给设计。** 这是破坏性命令，需要
   `-y`、大小前后对比、i18n（en/zh/zh-hant）、`docs/cli.md`、`internal/repocheck` 命令一致性
   测试与 cmd 测试；这些文件都不在本次写入范围，且需要产品侧决定“停服维护”的话术。

## 2. 方法与边界

### 2.1 harness 与测量对象

- `/tmp/aurora-fts-maint` 命令：`sql-backfill`（old/chunk 两臂、四种形状、per-statement 计时、
  可选并发写者探针）、`open-all`（真实 `NewLotteryRepository`/`NewTokenRepository`/
  `NewNFTRepository`/`NewOracleRepository`/`NewVotingRepository` 构造，记录构造墙钟）、
  `prepare`/`prepare-multi`（把库变成 legacy 形状）、`replace`（用生产 `SaveBatch` 做同 id
  替换以复现膨胀）、`churn`（并发写者：插入新记录 + 更新已有记录）、`vacuum`（FTS optimize /
  VACUUM / 组合，含 WAL、freelist、dbstat、并发事务与空闲空间采样）、`backup-create`（直接调用
  生产 `backup.BackupService`）、`verify-all`（七张表的 base==fts、缺失/孤儿/索引文本、触发器、
  `integrity_check`）。
- old 臂：与 [search.go](../../internal/infra/sqlite/search.go) 的 `ensureFTSTable` 第 5 条
  语句逐字相同的 SQL；drop 形状用真实仓储构造（因为索引表和触发器需要由生产 DDL 创建）。
- chunk 臂：与 §4.1 相同的 3 条 SQL，逐 chunk autocommit，chunk 大小 2048 行（另有 512–
  8192 的单次对照）；drop 形状用迁移文件 000010–000012 里的 FTS DDL 创建空索引（不跑迁移
  自带的全量回填），再执行分块 SQL。
- 计时口径：**语句持锁时长** = 该语句 `db.Exec`/`db.QueryRow` 的墙钟（chunk 臂即每个 chunk
  的写语句）；**总时长** = 一张表的探针 + 全部 chunk 语句（不含形状准备）；**并发写者等待** =
  另一个进程/连接执行 autocommit 写语句的墙钟（含 SQLite busy wait）。旧实现的“单条语句时长”
  即它的全程持锁时长。

### 2.2 数据库形状

| 名称    | 来源                                             | 行数                                                                                                                                         | 正常文件                   | `_fts_data` | 说明                                                                               |
| ------- | ------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------- | ----------- | ---------------------------------------------------------------------------------- |
| 72k     | `gen/unique72000`，63,636,895 B 文档，经生产导入 | 72,000 条抽奖记录                                                                                                                            | 137,168 KiB                | 42.0 MiB    | 阶段 13/14 的基准语料                                                              |
| 207k    | `gen/minimal-max`，67,108,852 B 压缩最小记录     | 207,469 条                                                                                                                                   | 91,060 KiB                 | 21.5 MiB    | 阶段 14 的容量上限语料                                                             |
| multi72 | 72k + 六张其余检索表的合成行                     | 72,000 + 20,000 tokens + 20,000 nfts + 5,000 data_sources + 10,000 voters + 2,000 candidates + 1,000 voting_sessions = 129,000 行 / 7 个索引 | 137,200 KiB（legacy 形态） | —           | 其余表是**合成规模**，不是产品容量承诺；文本长度按各自 schema 造（约 60–300 B/行） |

四种索引形状：

| 形状       | 含义                                     | 对应现实                          |
| ---------- | ---------------------------------------- | --------------------------------- |
| `none`     | 索引完整                                 | 每次正常启动                      |
| `empty`    | 索引表存在、所有索引行被删除（留下墓碑） | 迁移/旧库首次建索引后又中断的形态 |
| `fraction` | 每隔一个 rowid 删除索引行（stride 2）    | 回填中途被杀后留下的“半数缺失”    |
| `drop`     | 索引表与触发器都不存在                   | 迁移 000010 / 阶段 14 的旧库形态  |

### 2.3 指标

- 单语句持锁 p50/p95/max：chunk 臂取一张表所有 chunk 写语句的分位；old 臂只有一条语句。
- 总时长：同一形状、同一表集内 old/chunk 的直接比较。
- 并发写者等待：独立进程（`write-probe`）在回填开始 0.7 s 后启动，每 1 ms 尝试一次
  `INSERT INTO write_probe`，记录每次墙钟；另用 `churn` 在回填期间写真实业务表。
- 文件：main/WAL/SHM、`page_count`、`freelist_count`、`dbstat` 的 `*_fts_data` 字节。
- 所有测量后跑 `verify-all`（七表 base==fts、missing/orphan/text mismatch=0、触发器 3 个、
  `integrity_check=ok`）；72k/207k 的最终 chunk 回填库再跑阶段 13/14 的
  `ftsx verify -full`（逐字段 + 搜索 oracle）。

### 2.4 测量条件

| 运行组          | 内容                         | 1 分钟 load 范围 | 重复                |
| --------------- | ---------------------------- | ---------------- | ------------------- |
| multi72 矩阵    | 4 形状 × old/chunk × 7 表    | 7.1–50.2         | 3 次交替            |
| 207k 矩阵       | 4 形状 × old/chunk × lottery | 42.9–98.1        | 3 次交替            |
| 真实仓储打开    | 72k/207k × none/drop         | 24.0–42.3        | 3 次                |
| 分块大小对照    | 512/1024/2048/4096/8192      | 15–30            | 各 1 次（仅看趋势） |
| VACUUM/optimize | normal/bloat × 4 模式        | 11.5–54.2        | 2 次                |
| 崩溃/并发       | SIGKILL、两个回填进程、churn | 17.4–21.8        | 各 1–2 次           |

共享机器上并行任务会把绝对时间整体抬高（例如 72k empty old 的 lottery 单语句在矩阵中为
4,488 ms，而阶段 14 同形状为 3,097–3,126 ms）。因此文中结论优先看**同一时段内交替运行的
old/chunk 配对**；绝对数字只用于量级。原始 JSON 在 `/tmp/aurora-fts-maint/results/`。

## 3. 现状基线（old 实现）

### 3.1 真实仓储打开（单进程，3 次中位数）

| 库   | 形状 | 构造耗时      | 其中回填语句持锁         | 说明                              |
| ---- | ---- | ------------- | ------------------------ | --------------------------------- |
| 72k  | none | 125.2 ms      | 117.5–131.7 ms           | 插入 0 行，仍然开写事务           |
| 72k  | drop | **3216.7 ms** | 3216.7 ms                | 单条 `INSERT ... NOT IN` 全程持锁 |
| 207k | none | 264.7 ms      | 278.6 ms（raw SQL 口径） | 同上                              |
| 207k | drop | **2529.8 ms** | 2529.8 ms                | 同上                              |

与阶段 14 同口径（72k drop 3,097.5–3,126.4 ms、207k drop 2,481.5–2,484.0 ms）一致；本次
207k 为 2,529.8 ms，差异来自 load。**结论不变：旧库首次打开会持写锁 2.5–3.2 s。**

### 3.2 七张检索表（multi72，raw SQL，3 次中位数）

| 表                     | none      | empty      | fraction   | drop       |
| ---------------------- | --------- | ---------- | ---------- | ---------- |
| lottery_records（72k） | 117.5     | **4488.3** | 2830.2     | **3240.1** |
| tokens（20k）          | 21.4      | 268.5      | 136.9      | 179.5      |
| nfts（20k）            | 21.8      | 204.6      | 139.2      | 155.4      |
| data_sources（5k）     | 5.7       | 122.8      | 78.6       | 62.6       |
| voting_sessions（1k）  | 1.1       | 8.2        | 5.3        | 8.1        |
| candidates（2k）       | 2.8       | 80.4       | 41.4       | 54.3       |
| voters（10k）          | 10.7      | 99.4       | 90.2       | 106.6      |
| **合计**               | **181.4** | **5270.8** | **3321.8** | **3820.7** |

表中数字是“该表一条语句的持锁时长”，因此合计也是“顺序打开七张表时的写锁总和”。lottery
占绝对多数；其余六张表在 empty/drop 下只有 0.06–0.27 s，回填本身并不构成问题。

### 3.3 207k（raw SQL，3 次中位数）

| 形状     | 总时长    | 单语句持锁 p50/p95/max      |
| -------- | --------- | --------------------------- |
| none     | 278.7 ms  | 278.6 / 278.6 / 283.9 ms    |
| empty    | 4009.8 ms | 4009.7 / 4009.7 / 4158.8 ms |
| fraction | 1841.5 ms | 1841.4 / 1841.4 / 1887.2 ms |
| drop     | 2580.2 ms | 2580.2 / 2580.2 / 2672.4 ms |

## 4. 分块原型

### 4.1 SQL 设计

三条语句，逐 chunk autocommit（`fts_backfill_chunk = 2048` 行）：

```sql
-- 1) 只读探针：完全索引时直接返回，不产生写事务。
SELECT 1 FROM <base> AS b
WHERE b.rowid NOT IN (SELECT rowid FROM <fts>) LIMIT 1;

-- 2) 用主键 keyset 取本 chunk 的闭区间上界（稀疏 rowid 也只读本 chunk 的行）。
SELECT MAX(rowid) FROM (
  SELECT rowid FROM <base> WHERE rowid > ? ORDER BY rowid LIMIT ?);

-- 3) 只补本区间缺少的 rowid。NOT EXISTS 让语句幂等，也不会覆盖并发触发器
--    已经写入的索引行（同 id 替换、删除、rowid 复用都安全）。
INSERT INTO <fts> (rowid, <columns>)
SELECT b.rowid, lower(b.<columns>) FROM <base> AS b
WHERE b.rowid > ? AND b.rowid <= ?
  AND NOT EXISTS (SELECT 1 FROM <fts> AS f WHERE f.rowid = b.rowid);
```

设计要点与实测依据：

- **探针用 `NOT IN` 而不是 `LEFT JOIN`/`NOT EXISTS`**：在 72k 完整索引上分别为 93.7 /
  152.3 / 137.2 ms；`EXPLAIN QUERY PLAN` 显示 `NOT IN` 走
  `LIST SUBQUERY + CREATE BLOOM FILTER`，另外两种是逐行相关子查询。fts5 的 rowid 不会为
  NULL，所以三者语义等价。
- **边界读在写事务之外**：实测 boundary 读 p50 0.5–2.0 ms、p95 ≤ 2.2 ms，不持有写锁。
- **写语句只覆盖本区间**：显式 `rowid > ? AND rowid <= ?` 让主键走
  `SEARCH ... USING INTEGER PRIMARY KEY (rowid>? AND rowid<?)`，不会像全表版本那样每块重扫
  整张表。
- **幂等**：SIGKILL 后重跑只插入缺失行（§6.1 实测写入行数恰等于缺失行数）。

### 4.2 chunk 大小与锁/总时长（单次对照，仅看趋势）

72k `empty`（大文本，约 880 B/行）：

| chunk 行数 | chunk 数 | 总时长    | p50   | p95   | max   |
| ---------- | -------- | --------- | ----- | ----- | ----- |
| 512        | 141      | 5211.8 ms | 35.8  | 78.1  | 123.9 |
| 1024       | 71       | 5101.0 ms | 75.2  | 139.4 | 188.6 |
| 2048       | 36       | 5027.8 ms | 108.0 | 274.7 | 306.7 |
| 4096       | 18       | 5380.6 ms | 202.0 | 537.9 | 610.2 |

207k `empty`（小文本，约 323 B/行）：

| chunk 行数 | chunk 数 | 总时长    | p50   | p95   | max   |
| ---------- | -------- | --------- | ----- | ----- | ----- |
| 1024       | 203      | 5352.8 ms | 11.0  | 75.8  | 101.5 |
| 2048       | 102      | 5245.8 ms | 52.1  | 120.6 | 140.0 |
| 4096       | 51       | 4759.8 ms | 89.9  | 195.7 | 249.3 |
| 8192       | 26       | 4874.1 ms | 132.9 | 303.9 | 480.7 |

块越小锁越短，但 chunk 数线性增加、总时长上升；大文本库里 4096 行的块 p95 已经到 538 ms。
chunk 开销主要不是 SQL 解析或小事务 fsync（同一文件系统上 100 次单行 autocommit 插入合计
26.4 ms，约 0.26 ms/次），而是每个 chunk 提交的 WAL 体量触发 autocheckpoint/回写：72k drop
比 old 多 538.5 ms / 36 块 ≈ 15 ms/块，207k drop 多 1182.7 ms / 102 块 ≈ 11.6 ms/块。
[INFERENCE] 在 fsync 更便宜的文件系统上这部分差距会缩小，但“块数 × 每块提交”的结构性成本
仍在。

### 4.3 七表对照（chunk=2048，每表 3 次中位数）

| 表                       | old total  | chunk total | 变化       | chunk 持锁 p50/p95/max |
| ------------------------ | ---------- | ----------- | ---------- | ---------------------- |
| lottery_records empty    | 4488.3     | 5238.7      | +16.7%     | 146.2 / 207.6 / 403.7  |
| lottery_records fraction | 2830.2     | 2903.3      | +2.6%      | 87.5 / 131.2 / 159.8   |
| lottery_records drop     | 3240.1     | 3579.5      | +10.5%     | 92.8 / 135.6 / 143.6   |
| tokens empty             | 268.5      | 305.5       | +13.8%     | 25.1 / 40.6 / 51.4     |
| nfts empty               | 204.6      | 227.1       | +11.0%     | 17.1 / 34.3 / 39.3     |
| data_sources empty       | 122.8      | 133.5       | +8.7%      | 29.2 / 29.2 / 90.4     |
| voting_sessions empty    | 8.2        | 9.2         | +12.2%     | 8.7 / 8.7 / 8.9        |
| candidates empty         | 80.4       | 80.6        | +0.2%      | 79.5 / 79.5 / 80.5     |
| voters empty             | 99.4       | 146.7       | +47.6%     | 22.7 / 31.7 / 45.7     |
| **七表合计 empty**       | **5270.8** | **6141.2**  | **+16.5%** | —                      |
| **七表合计 fraction**    | **3321.8** | **3574.2**  | **+7.6%**  | —                      |
| **七表合计 drop**        | **3820.7** | **4359.2**  | **+14.1%** | —                      |

六张小表在 chunk 下几乎全部变慢（voters +47.6%），因为它们本来只有 0.06–0.27 s 的锁，
分块只增加提交次数，换不到任何等待收益。lottery 是唯一“锁确实太长”的表，但它的总时长也
全面变慢。

### 4.4 207k 对照（chunk=2048，3 次中位数）

| 形状     | old total | chunk total | 变化       | chunk 持锁 p50/p95/max | chunk 数 |
| -------- | --------- | ----------- | ---------- | ---------------------- | -------- |
| none     | 278.7     | 260.5       | -6.5%      | 0（只有只读探针）      | 0        |
| empty    | 4009.8    | 5102.1      | **+27.2%** | 49.8 / 113.3 / 120.9   | 102      |
| fraction | 1841.5    | 3368.3      | **+82.9%** | 16.8 / 73.2 / 85.8     | 102      |
| drop     | 2580.2    | 3762.9      | **+45.8%** | 38.4 / 54.9 / 59.2     | 102      |

`fraction` 的 +82.9% 有独立原因：旧实现一条 `NOT IN` 会扫描基表并用 bloom filter 批量排除
已索引 rowid，补 10.4 万行只要 1.84 s；分块实现即使只补缺失行，也要对 207k 行逐行做
`NOT EXISTS` 探针（每行约 16 µs），于是 3.37 s。**“回填被打断后恢复”正是 fraction 形状，
分块在这条路径上反而最慢。**

最终 drop 形状（真实迁移路径）的 chunk 回填：72k 3,535.0 ms（36 块，p50 88.9 / p95 136.4 /
max 142.2），207k 3,671.0 ms（102 块，p50 37.9 / p95 51.7 / max 57.4）。

## 5. 完全索引的读探针（可选快路径）

每次启动都在完整索引上执行“插入 0 行”的 `INSERT`，会短暂开写事务。把它换成只读探针：

```sql
SELECT 1 FROM <base> AS b
WHERE b.rowid NOT IN (SELECT rowid FROM <fts>) LIMIT 1;
```

实测（3 次中位数，同一时段）：

| 场景             | old：空转 INSERT   | 只读探针 | 变化          |
| ---------------- | ------------------ | -------- | ------------- |
| 72k lottery 单表 | 125.2 ms（写事务） | 93.7 ms  | -25%，无写锁  |
| multi72 七表合计 | 199.4 ms           | 163.9 ms | -17.8%        |
| 207k lottery     | 278.7 ms           | 260.5 ms | -6.5%，无写锁 |

探针在“完全索引”时扫全表 + 反连接，和旧语句的扫描量同阶；但它是只读的，不拿写锁、不写 WAL。
对七张小表，探针与 no-op INSERT 基本持平（例如 tokens 22.7 vs 23.2 ms）。

**本次未实现**：收益只有 20–40 ms/进程启动，不是本任务“分块回填是否更好”的判据，而且属于
另一处行为变更（需要自己的测试来钉住“完整索引时没有写事务”）。如果后续要做，建议单独提交，
用 `PRAGMA query_only` 或 `data_version` 之类的方式在测试里证明快路径未写库；SQL 和数字已在
此记录，可直接复用。

## 6. 并发写者

### 6.1 独立进程写者

回填开始 0.7 s 后启动一个独立 `write-probe` 进程，每 1 ms 写一次 `write_probe` 表，记录每次
墙钟；`old`/`chunk` 各一次，同一 72k/207k empty 形状：

| 库   | old 回填总时长 | old 写者最大等待 | chunk 回填总时长 | chunk 写者最大等待 |
| ---- | -------------- | ---------------- | ---------------- | ------------------ |
| 72k  | 4060 ms        | 3335.5 ms        | 4569 ms          | 3133.2 ms          |
| 207k | 3961 ms        | 3236.5 ms        | 5086 ms          | 3034.9 ms          |

写者的 p50/p95 都接近 0.1–1.2 ms（回填开始前与结束后写的那些），长等待只有 1–3 次；关键是
**最大等待几乎不变**：chunk 下写者要等回填接近结束才抢到锁，与 old 的“等剩余全程”差别很小。

### 6.2 为什么短锁没有降低等待

SQLite 的 busy timeout 不排队：等待者在每次重试之间指数退避（1、2、4…最多 100 ms），而 chunk
之间的间隙只有约 0.5–2 ms（boundary 读 + Go 循环），因此一旦退避到几十毫秒，等待者就会睡过
后续很多 chunk。给每个 chunk 后加固定 yield 的实测（207k empty，chunk=2048）：

| yield/chunk | 回填总时长 | 写者最大等待 |
| ----------- | ---------- | ------------ |
| 0           | 5106 ms    | 4049 ms      |
| 2 ms        | 5373 ms    | 2480 ms      |
| 5 ms        | 5644 ms    | 1534 ms      |
| 20 ms       | 7162 ms    | 730 ms       |

即使 20 ms 的间隙也会被 100 ms 的退避跨过；总时长却 +40%。要可靠地把写者等待压到 100 ms
以内，间隙必须持续不低于 busy handler 的退避上限，代价与“回填本身几秒”同量级，不成立。
[INFERENCE] 若把回填移出启动路径（仓储先以 LIKE 兜底、后台补索引），写者等待的形态会不同，
但那是架构改动，且要处理“后台回填失败/进程退出”的状态机，超出本任务。

### 6.3 并发写正确性

- chunk 回填期间用 `churn` 写真实业务表：20 条插入 + 20 条更新全部成功（0 错误），写者等待
  p50 0.4 / p95 530.3 / max 1932.1 ms；结束后 base 72,020 == fts 72,020、missing/orphan/
  text mismatch 全 0、`integrity_check=ok`。说明 `NOT EXISTS` 分块不会重写或漏掉触发器写入的行。
- 两个 chunk 回填进程同时跑同一空索引：两个都退出 0（4.86 s / 4.66 s），最终 base==fts==72,000、
  missing/orphan 0。分块 SQL 的幂等性成立。
- 两个 old 单语句进程同时打开同一空索引：一个 578.3 ms 先完成，另一个等 4436.8 ms 后插入 0 行，
  两者都成功、最终校验通过。**这个 4.44 s 的等待离 5 s busy timeout 只有 0.56 s**，是旧实现
  的真实风险；但 chunk 的对应实验并没有更好（两个进程各自都要扫全程，总墙钟 4.7–4.9 s）。

## 7. 中断与崩溃

### 7.1 chunk：SIGKILL 留下部分索引，可幂等续做

72k empty 形状，chunk 回填开始 2 s 后 `kill -9`，**不打开仓储**直接查：

| 检查               | 结果                  |
| ------------------ | --------------------- |
| base / fts         | 72,000 / 34,816       |
| missing / orphan   | 37,184 / 0            |
| 索引文本 mismatch  | 0                     |
| 触发器 / integrity | 3 个 / ok             |
| 文件               | 166,020 KiB（含 WAL） |

随后用同一 chunk SQL（不做形状准备）续做：36 个 chunk、总 2,999.8 ms，写入行数 **37,184**，
恰好等于缺失行数；最终 base==fts==72,000、missing/orphan/mismatch 0、`integrity_check=ok`。
**部分索引是安全、可恢复的，且续做只补缺失行。**

### 7.2 old：单条语句整体回滚

72k empty 形状，old 单语句回填开始 2 s 后 `kill -9`，不打开仓储直接查：

| 检查               | 结果           |
| ------------------ | -------------- |
| base / fts         | 72,000 / **0** |
| missing            | 72,000         |
| 触发器 / integrity | 3 个 / ok      |

整条 `INSERT` 回滚，索引停在“全空”而不是“部分”；重新打开执行 4,777.8 ms 完成回填并通过校验。
另外用旧语句在“部分索引”（45,376 缺失）上实测 3,891.3 ms，折合约 85.7 µs/缺失行；chunk 续做
37,184 行折合 80.7 µs/行，两者同量级。**旧实现的原子性更强，分块只省“已提交部分不重做”的
时间，并没有把恢复成本整体降下来。**

### 7.3 语义结论

部分索引不会被任何已打开的仓储观察到：`ensureFTSTable` 在 `ftsAvailable = true` 之前同步完成，
而进入“索引缺失/部分”状态的库只可能是迁移旧库或回填中断，此时不可能存在一个已经以
`ftsAvailable = true` 服务搜索的进程。下一步打开会先补齐再对外服务。因此分块的“部分索引”
在正确性上可接受；它的问题在性能与总时长，不在安全。

## 8. 决定：回填分块 NO-GO

| 判据                          | old（现状）    | chunk=2048                   | 结论         |
| ----------------------------- | -------------- | ---------------------------- | ------------ |
| 72k drop 总时长               | 3,820.7 ms     | 4,359.2 ms（+14.1%）         | 变差         |
| 207k drop 总时长              | 2,580.2 ms     | 3,762.9 ms（+45.8%）         | 明显变差     |
| 207k fraction（中断恢复形态） | 1,841.5 ms     | 3,368.3 ms（+82.9%）         | 明显变差     |
| 单语句持锁                    | 2.5–4.6 s      | p95 55–208 ms、max 59–404 ms | 变好         |
| 并发写者最大等待              | 3.24–3.34 s    | 3.03–3.13 s                  | 无实质改善   |
| 崩溃语义                      | 整条回滚       | 部分索引、幂等续做           | 可接受但更弱 |
| 七张小表                      | 0.06–0.27 s/表 | 普遍 +9%–48%                 | 纯变差       |

按任务判据（“clearly better and exact”），分块不满足：它没有解决并发写者等待这个原始问题，
总时长在多数形状上明显变差，还引入部分索引状态。**不实现**，保留现有单条原子
`INSERT ... NOT IN`。只有下列情况之一出现时才值得重新评估：

1. 回填离开启动路径（异步/维护窗口），此时单语句持锁不再影响服务，分块也没有意义；
2. SQLite 的写锁等待变公平（有排队/公平唤醒），短 chunk 才能真正限制写者等待；
3. 存储的提交成本远低于本机 overlay 文件系统，使分块的总时长代价可忽略（即便如此，并发
   写者等待仍不受益）；
4. 出现必须“边回填边服务”的需求——那是异步方案，不是这里的同步分块。

## 9. VACUUM 与 FTS5 optimize

### 9.1 膨胀复现

用生产批量路径（`LotteryRepository.SaveBatch`，512 条/事务）把每条记录替换一次，模拟同 id
替换（阶段 14 的双进程同文档导入）：

| 库   | 正常        | 替换一轮后  | 变化   | `_fts_data`     | 对照：阶段 14 并发观察     |
| ---- | ----------- | ----------- | ------ | --------------- | -------------------------- |
| 72k  | 137,168 KiB | 190,916 KiB | +39.2% | 42.0 → 94.4 MiB | 181,848 KiB（本次 +4.98%） |
| 207k | 91,060 KiB  | 112,532 KiB | +23.6% | 21.5 → 34.1 MiB | 112,308 KiB（本次 +0.2%）  |

207k 与阶段 14 的并发观察几乎完全一致；72k 略高，来自单进程顺序替换与阶段 14 双进程交错留下的
segment 布局差异。两者都远大于 `freelist`（352 / 2,907 页）：**膨胀在 FTS5 的 live segment
墓碑里，不是普通空闲页。**

### 9.2 optimize 与 VACUUM 的差别（2 次，取同一值/中位数）

| 库/模式                       | main 文件                           | freelist    | `_fts_data`       | 耗时           | 峰值 WAL    |
| ----------------------------- | ----------------------------------- | ----------- | ----------------- | -------------- | ----------- |
| 72k normal · vacuum           | 137,168 → 133,908 KiB（-2.4%）      | 118→0       | 42.0→42.0 MiB     | 969 ms         | 134,692 KiB |
| 72k normal · optimize         | 137,168 → **142,060 KiB（+3.6%）**  | 118→1,420   | 42.0→41.7 MiB     | 784 ms         | 43,344 KiB  |
| 72k normal · optimize+vacuum  | 137,168 → 133,596 KiB（-2.6%）      | 118→0       | 42.0→41.7 MiB     | 804 + 853 ms   | 134,378 KiB |
| 72k bloat · vacuum            | 190,916 → **187,748 KiB（-1.7%）**  | 352→0       | **94.4→94.3 MiB** | 1,264 ms       | 188,848 KiB |
| 72k bloat · optimize          | 190,916 → **193,724 KiB（+1.5%）**  | 352→14,554  | 94.4→41.7 MiB     | 1,647 ms       | 44,410 KiB  |
| 72k bloat · optimize+vacuum   | 190,916 → **133,776 KiB（-29.9%）** | 352→0       | 94.4→41.7 MiB     | 1,615 + 936 ms | 134,559 KiB |
| 207k normal · vacuum          | 91,060 → 83,148 KiB（-8.7%）        | 50→0        | 21.5→21.5 MiB     | 712 ms         | 83,635 KiB  |
| 207k normal · optimize+vacuum | 91,060 → 82,880 KiB（-9.0%）        | 50→0        | 21.5→21.2 MiB     | 610 + 694 ms   | 83,365 KiB  |
| 207k bloat · vacuum           | 112,532 → **96,276 KiB（-14.5%）**  | 2,907→0     | **34.1→34.1 MiB** | 962 ms         | 96,840 KiB  |
| 207k bloat · optimize         | 112,532 → 112,532 KiB（0%）         | 2,907→6,220 | 34.1→21.2 MiB     | 938 ms         | 22,414 KiB  |
| 207k bloat · optimize+vacuum  | 112,532 → **83,020 KiB（-26.2%）**  | 2,907→0     | 34.1→21.2 MiB     | 926 + 775 ms   | 83,506 KiB  |

读法：

- **只 VACUUM 对 FTS 膨胀基本无效**：`_fts_data` 逐字不变，72k 只回收 1.7%。VACUUM 能回收的是
  普通空闲页与页内空洞（207k normal 因此仍有 -8.7%）。
- **只 optimize 会让文件先变大**：墓碑被合并，但新 segment 先写、旧页只进 freelist；
  freelist 从 118/352 涨到 1,420/14,554 页（约 5.5/56.9 MiB）。必须在 optimize 之后 VACUUM
  才能把空闲页还给文件系统。
- **optimize + VACUUM 回到正常体积**：72k 133,776 KiB（与 normal 的 133,596 相差 180 KiB）、
  207k 83,020 KiB（与 normal 的 82,880 相差 140 KiB）。
- `dbstat` 显示 `lottery_records_fts_data` 在 optimize 后从 94.4→41.7 MiB（72k）、34.1→21.2 MiB
  （207k），与正常库一致；所有模式结束后的 base==fts、missing/orphan/text mismatch、触发器、
  `integrity_check` 全部通过。

### 9.3 时间、WAL 与磁盘空间

- 72k bloat：optimize ≈ 1.6 s + VACUUM ≈ 0.9 s ≈ 2.5 s；207k bloat：0.9 + 0.8 ≈ 1.7 s；
  normal 库 optimize 0.6–0.8 s + VACUUM 0.7–0.9 s。
- **WAL 峰值 ≈ 最终库大小**：72k 131–184 MiB、207k 82–95 MiB；结束后的
  `PRAGMA wal_checkpoint(TRUNCATE)` 用 15–42 ms 把 WAL 归零。VACUUM 在 WAL 模式下会把新库
  内容先写进 WAL，因此“库多大、WAL 就多大”。
- **空闲空间需求 ≈ 2 倍当前文件**：采样到的最低可用空间相对基线下降 262–374 MiB
  （134–190 MiB 的库）、163–192 MiB（83–97 MiB 的库）。磁盘不足时 VACUUM 会在中途失败，但原库保持
  完整（VACUUM 是写临时文件后替换，崩溃不破坏原文件）。

### 9.4 并发事务与空闲连接

在 bloat 72k 上，VACUUM 运行期间保持另一个连接：

| 对方状态                         | 结果                                         |
| -------------------------------- | -------------------------------------------- |
| 空闲连接（已打开、无事务）       | VACUUM 成功：190,916 → 187,752 KiB，1,341 ms |
| 持有读事务（`BEGIN` + `SELECT`） | 等 5,006 ms 后 `SQLITE_BUSY` 失败            |
| 持有写事务（`BEGIN` + `INSERT`） | 等 5,007 ms 后 `SQLITE_BUSY` 失败            |

即：**VACUUM 需要“没有其他事务”**，连接本身开着没关系；产品 DSN 的 5 s `busy_timeout` 只把
失败推迟 5 s。`aurora db vacuum` 必须明确“停掉 API/桌面再做”，或者先做一次探测并在失败时给出
可操作的错误信息。

### 9.5 备份与 WAL 影响

- `aurora backup create` 用 `VACUUM INTO`；它写出的快照只做“VACUUM 级”压缩（回收
  freelist/页空洞），**不清理 FTS5 墓碑**：

| 源库        | 快照大小      | 耗时   | 对照：源文件 |
| ----------- | ------------- | ------ | ------------ |
| 72k normal  | 130.8 MiB     | 526 ms | 134.0 MiB    |
| 72k bloat   | **183.3 MiB** | 748 ms | 186.4 MiB    |
| 207k normal | 81.2 MiB      | 506 ms | 88.9 MiB     |
| 207k bloat  | **94.0 MiB**  | 544 ms | 109.9 MiB    |

  也就是说：备份本身会小一点（对应“vacuum alone”的体积），但**膨胀会原样进备份**。如果备份
  大小/恢复后的库大小重要，应先 optimize + VACUUM 再备份。

- 不要同时跑 `aurora db vacuum` 和 `aurora backup create`：VACUUM 连“另一个连接的读事务”都不
  接受（§9.4 实测），备份的 `VACUUM INTO` 正是读事务；反过来 VACUUM 持有排它锁时备份也会
  等待/失败。[INFERENCE] 具体失败点取决于两边的顺序与 busy timeout，但并发执行没有收益，
  应在维护脚本里串行。
- 崩溃安全：VACUUM 失败/被杀不会破坏原库；FTS optimize 是普通事务写入，提交到哪算哪，索引
  始终一致（可选 optimize 前先备份）。

### 9.6 推荐入口与精确设计

**推荐：新增 `aurora db vacuum`（破坏性命令，`-y/--confirm` 才能执行），内部顺序为 optimize →
VACUUM → checkpoint。** 本次不实现的原因：`cmd/aurora/cmd/`、i18n、`docs/cli.md` 与
`internal/repocheck` 不在本任务写入范围，且该命令需要产品侧确认“停服维护”的文案与默认行为。

建议实现（供后续任务直接采用）：

```text
# 建议新增的 aurora 子命令（尚未实现）：
db vacuum [-y|--confirm] [--json]
```

- 位置：`cmd/aurora/cmd/db.go`（新 `db` 父命令 + `vacuum` 子命令），复用 `newCLIBackup()` 的
  `store.Path()`；与 migrate/backup 一样支持全局 `--json`。
- 步骤：
  1. 无 `-y` 时打印将执行的步骤与库大小并退出非零（仓库现有破坏性命令约定）。
  2. `PRAGMA wal_checkpoint(TRUNCATE)`，记录 main/WAL/SHM、`page_count`、`freelist_count`、
     `dbstat` 的 `*_fts_data` 字节。
  3. 检查同一目录可用空间 ≥ 2 × main 文件大小 + 64 MiB，不足则拒绝并提示。
  4. 对七张 `<base>_fts` 依次执行 `INSERT INTO <fts>(<fts>) VALUES('optimize')`；表不存在则
     跳过（老库可能还没自举到某些仓库）。
  5. `VACUUM`。
  6. `PRAGMA wal_checkpoint(TRUNCATE)`。
  7. 再记录大小/页数/`dbstat`，跑 `PRAGMA integrity_check`，输出前/后与释放字节数；`--json`
     输出结构体（字段建议：`db`、`size_before_bytes`、`size_after_bytes`、`wal_before/after`、
     `freelist_before/after`、`fts_data_before/after`、`optimize_ms`（按表）、`vacuum_ms`、
     `checkpoint_ms`、`integrity`、`schema_version`）。
- 失败模式：任何其它事务持有读写锁时 5 s 后失败——错误信息要提示“停止 aurora 服务后重试”；
  磁盘不足时在 VACUUM 前就拒绝；中途被杀时原库不变，重新执行即可。
- 文案与配套（必须同步）：`internal/i18n` 的 en/zh/zh-hant 三份 key（例如 `db.vacuum.short/
  long/long_confirm/done/busy/space`）、`docs/cli.md` 命令段、README 命令清单、
  `internal/repocheck` 与 `internal/api/docs_test.go` 的一致性测试、cmd 包的行为测试
  （无 `-y` 拒绝、`--json` 字段、空库/缺表跳过、busy 报错）。
- 建议在帮助文案里写清：**该命令会重写整个数据库文件，需要停机；如只需要控制备份体积，先做
  `INSERT INTO ..._fts(...) VALUES('optimize')` 再备份是无效的——备份不会回收墓碑，必须
  optimize + VACUUM。**
- 备选方案（不新增命令）：
    - 文档化的 sqlite3 手工命令（停服后执行 optimize + VACUUM）。缺点：用户要自己拼七张表名，
      容易漏表；
    - 只做 backup/restore 不行：`restore` 替换的是 `VACUUM INTO` 快照，墓碑仍在（§9.5），
      只能回收 freelist；
    - 在 `internal/infra/backup` 里加一个 `Compact` 库函数也可以，但没有 CLI 入口时用户无法
      发现；从“运维可用性”看，`aurora db vacuum` 仍是更合适的落点。

## 10. 限制与未覆盖

1. 除 lottery 外，六张检索表是**合成规模**（tokens/nfts 各 2 万等），文本长度按 schema 造；
   它们用于证明“分块对小表纯亏”，不是产品容量承诺。真实部署里这些表如果更大，分块的锁收益
   会随表变大而增加，但总时长与并发等待的结论不变（等待由 SQLite busy 退避决定，与块大小
   无关）。
2. 共享机器 load 7–98 波动，绝对时间与阶段 13/14 不可逐位比较；old/chunk 是同时段交替运行，
   结论以配对差值为准。分块大小对照每组只跑 1 次，只用于趋势。
3. overlay 文件系统的 fsync/checkpoint 成本可能显著高于 ext4/SSD，分块的“每块提交”开销在
   更好的存储上会变小；本报告不能外推具体倍数。VACUUM 的耗时同理。
4. 只测了 Linux + `CGO_ENABLED=0`（modernc.org/sqlite）；未测 macOS/Windows、未测 CGO 版
   驱动。
5. 并发写者实验是“一个写者、固定 1 ms 间隔”的受控形态；真实 API 的到达分布不同，但 busy
   handler 退避机制相同。没有测多个并发写者、长事务、HTTP 端到端超时。
6. VACUUM 的“另一连接读事务导致失败”是用 harness 的读事务测的；`aurora backup create` 的
   `VACUUM INTO` 与 `aurora db vacuum` 并发执行未直接压测（§9.5 标了 INFERENCE）。
7. 未测 optimize/VACUUM 在 129k 多表库上的总时长（只测了单表 lottery 的 72k/207k）；按
   `dbstat` 数据量估算多表库的 main 变化与单表同阶，但没有实测。
8. 未实现任何生产代码行为变更；`search.go` 只加了一处说明性注释。

## 11. 参考与复现

- 基线实现：[search.go `ensureFTSTable`](../../internal/infra/sqlite/search.go)
- 阶段 13 的分块导入：[phase13-fts-scale.md](phase13-fts-scale.md)
- 阶段 14 的 207k 与并发/回填基线：[phase14-fts-207k.md](phase14-fts-207k.md)
- 迁移 DDL：[000010_lottery_search_index.up.sql](../../migrations/000010_lottery_search_index.up.sql)、
  [000011_token_nft_search_index.up.sql](../../migrations/000011_token_nft_search_index.up.sql)、
  [000012_oracle_voting_search_index.up.sql](../../migrations/000012_oracle_voting_search_index.up.sql)
- harness：`/tmp/aurora-fts-maint`（本次临时目录，命令见 §2.1；原始 JSON 在 `results/`）。
  关键命令形状：
    - `ftsmaint old|chunk`：`sql-backfill -db <db> -arm <old|chunk> -shape <none|empty|fraction|drop> -chunk 2048`
    - `prepare -db <db> -shape <...>`、`create-indexes`（迁移 DDL）
    - `open-all -db <db> -shape <...> -repos lottery,token,nft,oracle,voting`
    - `replace -db <db> -doc <records.json> -chunk 512`（复现膨胀）
    - `vacuum -db <db> -mode <none|optimize|vacuum|optimize+vacuum> [-peer idle|read|write] [-dbstat]`
    - `backup-create -db <db> -out <dir>`、`churn -db <db> -writes 40`
