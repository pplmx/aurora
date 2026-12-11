# 阶段 15：迁移/自举 schema 等价（I23）的结构不变量

**日期：** 2026-12-12  
**基线：** `f7904bc5`（main；本轮只新增测试与本文档，未改生产代码、迁移、既有测试，未提交）  
**新增测试：**

- `internal/infra/migrate/schema_equivalence_test.go`
- `internal/infra/sqlite/schema_fts_parity_test.go`

**输入不变量：** [phase1-properties.md](phase1-properties.md) 的 I23；阶段 7/13/14
把 I23 记为“回归覆盖”（[phase7-iteration.md](phase7-iteration.md) §6、
[phase13-formal-ssrf.md](phase13-formal-ssrf.md) §7、
[phase14-formal-search.md](phase14-formal-search.md) §7）。

## 1. 结论

1. **I23 从“示例回归”升级为结构不变量测试。** 两个真实建库路径——真实迁移
   000001–000012，以及组合根 `internal/app/container.Open` 的自举顺序——各自
   建一个临时库，逐条比较 `sqlite_master` 中的**全部**对象。两条路径共同拥有的
   116 个对象（表/索引/触发器，含 7 张 FTS5 虚表、35 张 fts5 影子表、21 个维护
   触发器）名称、类型与归一化 DDL 全部相等，差异数为 0。
2. **单侧对象没有被静默忽略。** 迁移独有 10 个对象、自举独有 19 个对象，全部在
   测试内逐条列出并附理由；多出未列出的单侧对象、共同对象 DDL 漂移、allowlist
   条目过期都会让测试失败（第 3 节）。这是“共同对象逐一等价 + 单侧对象显式化”，
   不是“宽松比较”。
3. **FTS 两套独立 DDL 源被逐字锁定。** 000010–000012 的 7 张虚表 + 21 个触发器
   与 `ensureFTSTable`（`internal/infra/sqlite/search.go`）为同一批 `searchTable`
   生成的 DDL 归一化后逐条相等；反向还检查“迁移里有而生成器没有”的对象，防止只
   覆盖部分搜索面。
4. **up/down/up 幂等。** 从版本 12 分别回滚到 11、10、9（000012、000011、000010
   及其后），确认派生索引与触发器消失而基表保留，再 `Up(0)` 回到 12：每次
   `sqlite_master` 全量快照与回滚前**完全相等**，无重复、无残留对象；在 12 再跑
   一次 `Up(0)` 也不改变 schema。
5. **自举 → 迁移收敛。** 先按组合根自举、再应用全部迁移：迁移侧 126 个对象全部
   出现且 SQL 逐一相等（迁移独有的 10 个对象补齐），只剩 19 个已列明的自举独有
   对象，证明迁移不会改写或丢失自举路径已创建的对象。
6. **测试有判别力。** 在 `/tmp` 的临时 worktree 中做的两次变异都被抓到并给出精确
   对象与 SQL：迁移触发器把 `lower(new.seed)` 改成 `new.seed`；自举 DDL 把
   `data_sources.url` 的 `NOT NULL` 去掉（第 4.3 节）。
7. **I23 的覆盖分类：结构不变量测试，不是 TLA+ 模型。** 在 I1–I24 的分类中它仍是
   “非模型覆盖”条目，但证据从“000010–000012 up/down/up + 自举库接受”的示例回归
   升级为可复算的全量 schema 不变量；阶段 7/13/14 文档中的“回归覆盖”字样属于
   共享文档，本轮按范围未改。

## 2. 方法

### 2.1 两条真实建库路径

| 路径    | 构造方式                                                                                                                                                | 对应用户路径                             |
| ------- | ------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------- |
| A：迁移 | `migrate.New(dbPath, migrations/)` → `Up(0)`，落到版本 12                                                                                               | `aurora migrate up`、运维升级            |
| B：自举 | 按 `container.Open` 的存储面顺序打开：`store.Open` → lottery → voting → NFT → token → event store → replay protection → `blockchain.NewWithDB` → oracle | `cmd/api` / 桌面首次启动（默认不跑迁移） |

测试直接调用这些构造器，不复制 DDL，也不自己拼对象清单；B 路径因此包含
`ensureFTSTable`、事件店、重放保护和链账本的真实建表副作用。A、B、以及
“B 之后再跑 A”三种库都放在 `t.TempDir()`，无共享状态。

### 2.2 比较对象与归一化

`dumpSchema` 读取 `sqlite_master` 的 `type / name / coalesce(sql,'')`（含
`sqlite_autoindex_*` 这类 `sql` 为 NULL 的隐式对象），按 `type:name` 建键。
归一化规则刻意保持窄：

- 去尾分号、`IF NOT EXISTS`（两套 DDL 的写法不同，SQLite 重写 schema 时也会去掉）；
- 单引号字符串字面量之外的 ASCII 大小写折叠（FTS tokenizer 参数与 `DEFAULT` 值
  保持原样，避免把 `'GET'` / `'get'` 这类真实差异折叠掉）；
- 双引号裸标识符去引号：迁移 000009 用 `ALTER TABLE ... RENAME` 重建
  `session_vote_claims`，SQLite 存成 `CREATE TABLE "session_vote_claims"`，直接
  建表则无引号，两者语义相同；
- 连续空白折叠为一个空格（Go 生成器用 tab，迁移文件用换行 + 四空格）。

归一化只影响文本比较，不改变执行：A 路径能应用迁移本身即证明原 DDL 被 SQLite
接受。比较结果按对象聚合，失败时一次性输出全部问题与两边的完整 SQL。

### 2.3 allowlist

`assertSchemaEquivalent` 对每个单侧对象要求 allowlist 中存在同键条目且理由非空；
未列出即失败。反向检查 allowlist 是否过期：列出的对象若已不再单侧存在也失败，
防止清单退化成“忽略差异”的总开关。两组清单与理由见第 3 节。

### 2.4 FTS 源文本对照

`schema_fts_parity_test.go` 不经过 SQLite 的存储结果：它解析 `migrations/*.up.sql`
中的 `CREATE VIRTUAL TABLE ... USING fts5(...)` 与 `CREATE TRIGGER ... END;`，
再对 7 个 `ftsTable` 调用真实的 `ensureFTSTable`，从生成器的 `sqlite_master`
取回 DDL，两边归一化后逐对象比较。这样即使迁移文件与生成器“一起漂移”也会被
当作两条独立 DDL 源分别检查。反向比较两边的对象名集合：迁移里出现生成器没有的
FTS 表/触发器同样失败。

### 2.5 up/down/up

同一迁移库上依次执行 `Down(1)`（12→11）、`Down(2)`（12→10）、`Down(3)`（12→9），
每次确认对应迁移的 FTS 虚表与 `_ai` 触发器被删除、基表保留；随后 `Up(0)` 回到
12，要求全量快照与基线 `require.Equal` 相等，并再次检查 FTS 对象完整、无重复。
最后在 12 再执行一次 `Up(0)`，确认 schema 不变。

## 3. 对象清单与 allowlist

### 3.1 数量

| 数据库         | 对象总数 | 表（含 FTS 影子表） | 触发器 | 索引 |
| -------------- | -------: | ------------------: | -----: | ---: |
| A：迁移 1–12   |      126 |                  60 |     21 |   45 |
| B：纯自举      |      135 |                  61 |     21 |   53 |
| B：自举 + 迁移 |      145 |                  63 |     21 |   61 |

A 与 B 共同拥有 116 个对象；A 独有 10 个，B 独有 19 个。FTS 相关的 63 个对象
（7 虚表 + 35 影子表 + 21 触发器）属于共同对象，全部逐一相等。

### 3.2 迁移独有（10 个，`migrationOnlyObjects`）

| 对象                                                                                                 | 理由                                                                                          |
| ---------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------- |
| `table:schema_migrations`、`index:version_unique`                                                    | 迁移 runner 自己的版本簿记（`ensureVersionTable`），只有跑过迁移才存在                        |
| `table:token_transfers`、`idx_token_transfers_{token,from,to}`、`sqlite_autoindex_token_transfers_1` | 000002 的 v1.2 转账历史表；仓库代码没有读写方（全仓 grep 只命中迁移测试），属迁移独有的历史表 |
| `idx_blocks_{height,hash,created_at}`                                                                | 000001 的链账本索引；`blockchain.NewWithDB` 只建 `blocks` 表、不建索引                        |

### 3.3 自举独有（19 个，`selfBootstrapOnlyObjects`）

| 对象                                                                                                                                           | 理由                                                                                                                                                         |
| ---------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `table:events` + 6 个索引 + `sqlite_autoindex_events_1`                                                                                        | 事件店 `infra/events.NewSQLiteEventStore` 自有；`event_store.go` 注释明确“no migration creates it”                                                           |
| `table:pending_events`、`idx_pending_next`、`sqlite_autoindex_pending_events_1`                                                                | 同上，审计事件持久 outbox                                                                                                                                    |
| `table:nonces`、`sqlite_autoindex_nonces_1`                                                                                                    | `infra/events.NewSQLiteReplayProtection` 的重放保护表，运行时自有                                                                                            |
| `idx_candidates_page`、`idx_sessions_created`、`idx_sessions_page`、`idx_voters_page`、`idx_oracle_sources_created`、`idx_oracle_sources_page` | 仓储读路径分页索引；在迁移头 000012 之后加入，每次仓储打开都以 `IF NOT EXISTS` 重建。**已知不对称**：只迁移、从未被仓储打开过的库在下次打开前没有这 6 个索引 |

### 3.4 口径边界

因此 I23 的精确表述是：**两条路径共同拥有的对象逐一等价；单侧对象被显式枚举，
且集合固定**。严格意义上的“A、B 两个文件 schema 完全相同”并不成立，差距就是
第 3.2/3.3 节的 29 个对象；其中只有 6 个读路径索引可能影响查询计划（迁移后从未被
仓储打开过的库），其余是簿记、历史表或运行时自有表。要消除该差距需要新增迁移
（例如 000013 补 6 个索引、链账本索引迁到自举），本轮按范围不改迁移。

## 4. 证据

### 4.1 测试与命令

```bash
CGO_ENABLED=0 go test ./internal/infra/migrate \
  -run 'TestMigratedAndSelfBootstrappedSchemasAreEquivalent|TestMigrationsOverSelfBootstrapConverge|TestMigrationsUpDownUpIsIdempotent' \
  -count=1 -v
CGO_ENABLED=0 go test ./internal/infra/sqlite \
  -run TestFTSMigrationDDLMatchesEnsureFTSTable -count=1 -v
```

- `TestMigratedAndSelfBootstrappedSchemasAreEquivalent`：A vs B，共同 116 对象
  DDL 全等；FTS 63 对象齐全；单侧对象与 allowlist 精确匹配。
- `TestMigrationsOverSelfBootstrapConverge`：B 再跑迁移后 A 的 126 个对象全在
  且 SQL 全等；只剩 19 个已列明对象。
- `TestMigrationsUpDownUpIsIdempotent`：3 个回滚深度各自恢复出与基线完全相等的
  126 对象快照；`Up(0)` 在头版本为 no-op。
- `TestFTSMigrationDDLMatchesEnsureFTSTable`：7 张虚表 + 21 个触发器两套源文本
  逐条相等，且两边的对象名集合相同。

本节数据来自 `f7904bc5` 工作区、modernc.org/sqlite v1.62.0、Go 1.27.4 的一次
运行；两条新测试在包内合计增加约 0.26s（migrate 0.23s、sqlite 0.03s）。

### 4.2 关键断言输出（通过时）

```text
--- PASS: TestMigratedAndSelfBootstrappedSchemasAreEquivalent (0.07s)
--- PASS: TestMigrationsOverSelfBootstrapConverge (0.08s)
--- PASS: TestMigrationsUpDownUpIsIdempotent (0.08s)
--- PASS: TestFTSMigrationDDLMatchesEnsureFTSTable (0.03s)
```

### 4.3 变异验证（`/tmp` 临时 worktree，跑完即删）

以 `git worktree add --detach /tmp/aurora-i23-mut HEAD` 建临时副本，复制两个新
测试后制造变异：

**变异 1：迁移触发器漂移。** 000010 的 `lottery_records_fts_ai` 中
`lower(new.seed)` 改为 `new.seed`。

- FTS 对照测试失败并给出迁移与生成器两边文本：
  `FTS trigger lottery_records_fts_ai drifted between 000010_..._index.up.sql and ensureFTSTable`。
- 等价测试失败：`DDL drift for trigger:lottery_records_fts_ai`，并列出
  `migrations: ... new.seed ...` / `bootstrap: ... lower(new.seed) ...`。

**变异 2：自举列约束漂移。** `internal/infra/sqlite/oracle.go` 的
`data_sources.url TEXT NOT NULL` 改为 `TEXT`。

- 等价测试失败：`DDL drift for table:data_sources`，两边完整 DDL 中只有
  `url text not null` / `url text` 不同。
- FTS 对照测试仍通过（该测试只负责 FTS 两套 DDL 源），说明失败定位准确。

两次变异都只改临时副本，主工作区与迁移文件未动。

## 5. 限制

- **不是 SQL 解析器。** 比较的是归一化文本，不是语法树；等价但改写格式的 DDL
  （例如触发器体换行、列序调整但语义相同的 `CREATE INDEX`）会被判为漂移。对
  “两条独立维护的 DDL 源不得漂移”的目标这是有意的严格性。
- **FTS 影子表名绑定 SQLite 版本。** 测试固定 5 个 fts5 影子表后缀
  （`_data/_idx/_content/_docsize/_config`）；驱动或 SQLite 大版本升级若改变
  fts5 内部 schema，测试会失败，应先审查驱动升级再更新断言，不能直接放宽。
- **只比较 schema，不比较数据。** `blockchain.NewWithDB` 在自举库写入 genesis
  行、迁移库没有，这是数据差异；行为级回填、触发器维护仍由既有
  `*_migration_test.go` / `*_search_test.go` 覆盖。
- **不覆盖并发与崩溃。** 迁移事务、脏标记、并发 `BEGIN IMMEDIATE`、SIGKILL
  恢复等属于 runner/崩溃测试的范围，本测试只回答“建出来的 schema 是否相同”。
- **不覆盖已有数据的升级路径。** 测试用空库；000003/000004/000008/000009 的
  populated upgrade 与回填语义由既有迁移测试覆盖。
- **allowlist 需要维护。** 新增单侧对象必须显式登记理由；对象变成双侧共有后
  旧条目会让测试失败，这是有意的摩擦。
- **公共文档口径未同步。** 阶段 7/13/14 报告仍写 I23“回归覆盖”，本轮写范围不含
  共享文档；I23 的新证据以本文与两个测试文件为准。

## 6. I23 覆盖分类

| 维度     | 阶段 14 及以前                                  | 本轮之后                                                                                                |
| -------- | ----------------------------------------------- | ------------------------------------------------------------------------------------------------------- |
| 证据类型 | 示例回归：000010–000012 up/down/up + 自举库接受 | 结构不变量：两路径 `sqlite_master` 全量对比 + 单侧对象显式 allowlist + 源文本对照 + up/down/up 快照幂等 |
| 覆盖对象 | 抽样的表/触发器与行为                           | 共同拥有的 116 个对象（含全部 FTS 虚表/影子表/触发器）；单侧 29 个对象显式登记                          |
| 变异判别 | 触发器维护行为                                  | 迁移或自举任一列约束/触发器文本漂移即失败（已用两次变异验证）                                           |
| 模型地位 | 非模型                                          | 非模型（结构测试，不是 TLA+）；不计入 14 个 TLA+ 模型                                                   |

结论：I23 现在有**结构不变量测试**覆盖，仍**不是**形式化模型；它证明的是
“两条 DDL 维护路径在当前迁移头（000012）上共同对象逐一相等、单侧集合固定、
回滚重放不改变 schema”，不证明任意未来 schema 变更或真实 SQLite 语义。
