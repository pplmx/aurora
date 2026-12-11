# 阶段 14：I21 搜索等价与 I22 FTS 索引一致性的形式化建模

**日期：** 2026-12-11  
**基线：** `7047cbd1`（main；本轮只改 `formal/`、`justfile` 与本文档，未提交）  
**工具：** TLA+ / TLC 2.19（`tla2tools.jar` v1.7.4，Java 27.0.1.1）  
**模型目录：** [formal/](../../formal/README.md)  
**输入不变量：** [phase1-properties.md](phase1-properties.md) 的 I21、I22（阶段 7 口径见 [phase7-iteration.md](phase7-iteration.md) §6）  
**实现来源：** `internal/infra/sqlite/search.go`、`lottery.go`、`migrations/000010_lottery_search_index.up.sql`、`search_property_test.go`、`*_search_test.go`；阶段 12 缺陷 D1 见 [phase12-fts-extreme.md](phase12-fts-extreme.md) §4.3（修复 `8401278e`）  
**运行：** `TLA2TOOLS=/path/to/tla2tools.jar just formal`

## 1. 结论

1. **I21 与 I22 各有了一个专门的模型，`just formal` 从 12 个检查增加到 14 个。**
   新增 [formal/tla/Index.tla](../../formal/tla/Index.tla) /
   [Index.cfg](../../formal/tla/Index.cfg) 与
   [formal/tla/Search.tla](../../formal/tla/Search.tla) /
   [Search.cfg](../../formal/tla/Search.cfg)。TLC 有界穷举 Index 的
   **285 generated / 29 distinct states**（深度 5）、Search 的
   **161 generated / 32 distinct states**（深度 6），安全不变量无违例。
   2026-12-11 23:16:09 +08:00 起的一次完整运行中，14 个检查全部输出
   `Model checking completed. No error has been found.`，退出码 0，墙钟约 16.4s。
   原 12 个模型的 generated/distinct 与阶段 13 报告逐项一致。
2. **I22 被拆成六条可分别检查的陈述。** 每条 live 基表行在索引中恰有一个
   当前 rowid 条目；该条目的搜索文本 = `LOWER(base.text)`；没有孤儿条目
   （索引行存在但没有对应 live 基表行）；没有陈旧文本；基表 rowid 互异。
   模型把 SQLite 的 `_ai/_ad/_au` 触发器、`INSERT OR REPLACE` 的隐式 DELETE
   语义、`saveLotteryRecord` 的按 id 清理（D1 修复）和
   `bulkSaveLotteryRecords` 的块内重建都显式建成动作，并把
   “REPLACE 是否触发 delete trigger”和“是否按 id 清理”做成两个开关。
3. **D1 被原样复现为 Index 的最短反例。** 默认配置（`DeleteTriggerOnReplace
   = FALSE`、`ExplicitDeleteFix = TRUE`）与真实实现一致并通过；把 fix 关掉
   （`FALSE/FALSE`）后，TLC 以退出码 12 抓到 4 状态轨迹：两次 Insert 后
   Replace 非最大 rowid 的行，索引里留下旧 rowid 的条目，
   `idxId = <<"r1", "r2", "r1">>`、`baseRowid = [r1 |-> 3, r2 |-> 2]`，
   同一 id 有两个索引条目且旧 rowid 成为孤儿（36 generated / 15 distinct）。
   打开任一维护机制（只开 trigger，或只开 fix）该反例都消失，两个配置都是
   285/29 全绿；带强制文本变化的同形反例还显示旧条目保留旧文本
   （`idxText = <<"alpha", "alpha", "beta">>`）。
4. **I21 被拆成七条可分别检查的陈述。** 候选集 ⊇ LIKE 匹配（可索引 term）；
   每个 selective 候选都要经过 LIKE 重检；结果/顺序 = LIKE oracle；短词
   fallback 与稠密候选 fallback 都返回完整结果；索引给出空候选时可以不扫描。
   模型显式复现了 NUL 假阳性类别（`"ab\0cd"` 对 term `"abc"`），并证明
   去掉重检会返回 `<<2>>` 的假阳性、去掉短词 fallback 会返回空、去掉稠密
   fallback 会只返回探测页的 `<<1, 2>>`、候选集缺项会漏掉匹配；四个变体都被
   TLC 以退出码 12 抓到。
5. **动作不是空守卫。** Index 的 `Insert/Delete/Replace` 分别生成
   12/8/8 个新状态，`Update` 与 `BulkRebuild` 各执行 88/60 次（未生成新状态，
   原因是二者的结果状态已被 Insert 覆盖 / 在一致状态上幂等）；Search 的
   `Search` 在 31 个新状态上执行、求值 160 次，短词/稠密/selective/空候选
   四条分支各有见证运行（§5.3）。
6. **没有把模型结论冒充机械化证明。** Index 的 rowid 分配抽象成
   `max(live rowid)+1`，Search 的 LIKE/trigram 关系是有限 fixture 加
   `ASSUME`；真实 SQLite 触发器、tokenizer、LIKE 语义、分页与并发读写都在
   模型外，由原有属性/回归测试覆盖（§6、§7）。

## 2. 模型、结果与映射

### 2.1 十四个检查

`TLA2TOOLS=/tmp/tla2tools.jar just formal` 一次完整运行
（2026-12-11 23:16:09 起，退出码 0，14 条
`Model checking completed. No error has been found.`）。前 12 个模型的
generated/distinct 与阶段 13 报告一致：

| 模型               | 常量（cfg）                                                          | TLC 结果（generated / distinct states） | 对应实现                                                                                                 |
| ------------------ | -------------------------------------------------------------------- | --------------------------------------: | -------------------------------------------------------------------------------------------------------- |
| `Token.tla`        | 3 账户、初始 3、上限 6、单次 <= 2                                    |                               1366 / 84 | `domain/token/service_{mint,transfer,burn}.go`、`sqlite/token_balances.go`                               |
| `Create.tla`       | 2 个 token id、2 个 owner、上限 3、单次 <= 2                         |                           69441 / 15376 | `domain/token/service_queries.go CreateToken`、`infra/sqlite/token.go SaveToken`                         |
| `Nonce.tla`        | 2 身份、每身份 3 次 claim                                            |                                 25 / 16 | `infra/events/replay.go ClaimNextNonce`                                                                  |
| `Voting.tla`       | 2 voter、2 candidate、2 session                                      |                               837 / 361 | `app/votingapp`、`sqlite/voting*`、`session_vote_claims`                                                 |
| `Ledger.tla`       | 2 种 payload、最多 3 块                                              |                                 15 / 15 | `infra/blockchain/{block,load}.go`                                                                       |
| `NFT.tla`          | 2 NFT、3 actor、操作上限 4                                           |                               953 / 289 | `domain/nft/service.go`、`sqlite/nft.go`                                                                 |
| `Allowance.tla`    | 3 actor、额度上限 2、金额上限 2                                      |                         1240030 / 19683 | `domain/token/service_approve.go`、`service_transfer.go`、`sqlite/token_approvals.go`                    |
| `Integrity.tla`    | 2 种 payload、最多 3 行（含 height 0）                               |                               389 / 124 | `infra/blockchain/load.go`、`chain_verify.go VerifyIntegrity`                                            |
| `Outbox.tla`       | 3 个事件/操作、2 种捕获模式（2 个初始状态）                          |                              3065 / 820 | `infra/events/{transaction_bus,event_store,handlers,outbox}.go`；`domain/token/service_*.go`             |
| `Backup.tla`       | 2 个配置数据库（其中 1 个初始不存在）、归档内外各 1 个名字           |                               227 / 163 | `infra/backup/{restore,verify,service,files}.go`                                                         |
| `Oracle.tla`       | 3 条 reading、2 个 timestamp                                         |                             2553 / 1009 | `infra/sqlite/oracle.go`                                                                                 |
| `SSRF.tla`         | 6 个抽象 URL、4 个地址 + `noAddr`、1 个 trusted proxy、`MaxHops = 3` |                            38293 / 5484 | `internal/netguard`、`domain/oracle`、`app/oracleapp`、`infra/http` 的 redirect/dial 路径                |
| `Index.tla`（新）  | 2 条基表行、3 个 rowid、2 种 LOWER 文本、trigger/fix 两个开关        |                            **285 / 29** | `search.go ensureFTSTable`、`lottery.go saveLotteryRecord`/`bulkSaveLotteryRecords`、`migrations/000010` |
| `Search.tla`（新） | 5 个抽象 term（普通/短词/稠密/NUL 假阳性/无命中）、`MaxProbe = 2`    |                            **161 / 32** | `search.go searchTable.where`/`ftsCandidates`/`ftsQueryTerm`、`lottery.go ListMatching`                  |

`Outbox.cfg` 仍同时检查 `INVARIANT Inv` 与 `PROPERTY Live`（只在一个模式非空）；
其余 13 个 cfg 只检查 `INVARIANT Inv`。`Index.cfg` 的
`DeleteTriggerOnReplace = FALSE` 对应 SQLite 默认 `recursive_triggers=0`，
`ExplicitDeleteFix = TRUE` 对应 `saveLotteryRecord` 里的
`deleteLotteryFTSRowByIDSQL`（`lottery.go:299`、`:593`）。复跑命令见 §9。

### 2.2 Index 的抽象对象

| 抽象                          | 含义 / 代表值                                                                      |
| ----------------------------- | ---------------------------------------------------------------------------------- |
| `Rows = {"r1","r2"}`          | 基表行 id 的有限宇宙（text 主键）                                                  |
| `Rowids = {1,2,3}`            | 隐式 rowid 的有限宇宙；SQLite 给新行分配 `max(live rowid)+1`，空表从 1 开始        |
| `RawTexts = {"Alpha","Beta"}` | 基表列文本；`Lower("Alpha") = "alpha"`，`Lower("Beta") = "beta"` 是抽象 LOWER      |
| `FoldedTexts`                 | 索引里保存的搜索文本（SQL `LOWER` 投影）                                           |
| `baseRowid` / `baseText`      | 每条基表行的当前 rowid / 文本；`NoRowid = 0`、`NoText = ""` 表示行不存在           |
| `idxId` / `idxText`           | 每个 rowid 上的索引条目归属的 id / 文本；`NoId=""`、`NoText=""` 表示无条目         |
| `DeleteTriggerOnReplace`      | REPLACE 的隐式 DELETE 是否触发 `_ad`（默认 FALSE：SQLite `recursive_triggers=0`）  |
| `ExplicitDeleteFix`           | 写入前是否按 id 执行 `deleteLotteryFTSRowByIDSQL`（默认 TRUE：D1 修复 `8401278e`） |

### 2.3 Index 的动作与实现映射

| 模型动作             | 实现位置                                                                                                                                | 语义与原子性假设                                                                                                                    |
| -------------------- | --------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------- |
| `Init`               | 空基表、空 FTS 表                                                                                                                       | 从“无行、无索引条目”开始                                                                                                            |
| `Insert(id, t)`      | `saveLotteryRecord` 的新行分支：`INSERT OR REPLACE` + `_ai`                                                                             | 新 rowid 取 `max(live)+1`；`_ai` 写 `LOWER(t)`；若新 rowid 已有孤儿条目，`_ai` 的 INSERT 冲突使整条写回滚（模型禁用该分支）         |
| `Update(id, t)`      | 基表 UPDATE + `_au`                                                                                                                     | `_au` 先删 `old.rowid` 再插新 `LOWER`，模型把该 rowid 的条目直接覆盖为 `(id, Lower(t))`                                             |
| `Delete(id)`         | 基表 DELETE + `_ad`                                                                                                                     | `_ad` 删 `old.rowid` 的索引条目；基表行与条目在同一事务里消失                                                                       |
| `Replace(id, t)`     | `saveLotteryRecord` 的已存在行分支：`INSERT OR REPLACE`；`ExplicitDeleteFix` 是 fix                                                     | 旧基表行删除、新行 rowid = `max(live except id)+1`；旧索引条目只在 trigger 触发或 fix 先按 id 删除时移除；新 rowid 冲突则整条写回滚 |
| `BulkRebuild(chunk)` | `bulkSaveLotteryRecords`：摘触发器 → 按 id 清旧索引行 → 写块 → 清复用 rowid → 按当前 rowid 回填 → 重建触发器（`lottery.go:340`–`:430`） | 一个块事务原子生效；模型保持块内基表内容/rowid 不变，只重建该块自己的索引条目；块外条目不动                                         |

`BulkRebuild` 的抽象说明：真实批量路径在 `INSERT OR REPLACE` 后重新解析
“本块 id → 当前 rowid”再回填索引；模型直接按当前基表 rowid 重建，等价于该
投影。真实路径第 4 步还会清掉“本块新 rowid 上的陈旧索引行”（legacy 孤儿或
REPLACE 遗留），模型对块内 rowid 的条目直接覆盖，效果相同；块外的历史孤儿不在
本动作作用范围内。

### 2.4 Search 的抽象对象

| term       | LIKE 匹配（`LikeMatches`） | 索引候选（`Candidates`） | 分支                                                          |
| ---------- | -------------------------- | ------------------------ | ------------------------------------------------------------- |
| `"needle"` | `{1}`                      | `{1}`                    | selective：候选 + LIKE 重检                                   |
| `"abc"`    | `{}`                       | `{2}`                    | selective：NUL 假阳性必须在重检时被丢弃（行 2 存 `"ab\0cd"`） |
| `"ab"`     | `{1,2}`                    | `NoIndex`                | 短词：三角索引不可用，走 LIKE 扫描 fallback                   |
| `"shared"` | `{1,2,3}`                  | `{1,2,3}`                | 稠密：候选数 3 > `MaxProbe = 2`，走 LIKE 扫描 fallback        |
| `"zzz"`    | `{}`                       | `{}`                     | 索引答“无候选”，直接返回空（不扫描；依赖候选集 ⊇ LIKE 匹配）  |

`NoIndex = {0}` 是“索引无法回答该 term”的哨兵集合（0 不在 `Rows` 中）；
`ASSUME Fixture` 固定 `Candidates(t)` 在可索引时 ⊇ `LikeMatches(t)`、稠密
term 的匹配数 > `MaxProbe`、NUL term 的候选非空。

| 模型动作    | 实现位置                                                                                                                       | 语义与原子性假设                                                                                                                  |
| ----------- | ------------------------------------------------------------------------------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------- |
| `Search(t)` | `lottery.go ListMatching`（`:665`）→ `searchTable.where`（`search.go:60`）→ `ftsCandidates`（`:166`）/`ftsQueryTerm`（`:196`） | 一次查询是静态基表的原子快照；selective 分支用候选集 + LIKE 重检，短词/稠密分支用 LIKE 全扫描，空候选直接答空；结果按查询全序排序 |

### 2.5 真实实现中的对应语句

- **索引维护触发器**：`ensureFTSTable`（`search.go:118`）与迁移 000010 都安装
  `_ai`（`AFTER INSERT`，写 `lower(new.*)`）、`_ad`（`AFTER DELETE`，删
  `old.rowid`）、`_au`（`AFTER UPDATE`，先删 `old.rowid` 再写 `lower(new.*)`）。
  `INSERT OR REPLACE` 的隐式 DELETE 只有在 `recursive_triggers=1` 时才触发
  `_ad`；仓库默认是 0，所以逐条 `saveLotteryRecord`（`lottery.go:586`）在
  `INSERT OR REPLACE` 前显式执行 `DELETE FROM lottery_records_fts WHERE rowid
  IN (SELECT rowid FROM lottery_records WHERE id = ?)`（`lottery.go:299`）。
- **批量块**：`bulkSaveLotteryRecords` 摘除三个触发器后自己完成“按 id 清旧行、
  插入、清复用 rowid、按块内 id→rowid 回填、重建触发器”，整个块在一个事务里，
  任一步失败回滚数据与 DDL。
- **搜索**：`ListMatching` 先 `likeContains` 折叠/转义 term；`where` 在
  selective 时先 `ftsCandidates` 拿 rowid，再拼
  `rowid IN (...) AND (<LIKE filter>)`，否则退回纯 LIKE 扫描；`ftsQueryTerm`
  对空、非法 UTF-8、含 NUL、少于 3 rune 的 term 返回不可索引，触发短词
  fallback；`ftsCandidates` 读到 `maxFTSPageMatches+1 = 33` 个候选就返回
  broad，触发稠密 fallback。模型把 `maxFTSPageMatches` 抽象成 `MaxProbe = 2`。

## 3. I21 与 I22 的精确状态

### 3.1 升级前后

| 项目     | 阶段 1 / 7 / 13 时点                             | 本轮之后                                                                                                     |
| -------- | ------------------------------------------------ | ------------------------------------------------------------------------------------------------------------ |
| I21 陈述 | 五个搜索面的结果/顺序 = LIKE oracle              | 同左，另明确候选集超集、逐候选重检、短词/稠密 fallback、空候选短路与 NUL 假阳性类别                          |
| I21 覆盖 | 属性（阶段 6：6 个 LIKE oracle 属性 + NUL 回归） | **模型（抽象）+ 属性/回归**：`Search.tla`（161/32）+ 原有属性/回归继续保留                                   |
| I22 陈述 | FTS 索引与基表一致（增删改/替换/回填）           | 同左，另明确“活行 ⇔ 恰一个当前 rowid 条目”、无孤儿、无陈旧文本、`LOWER` 投影、REPLACE 两个维护开关与块内重建 |
| I22 覆盖 | 属性 + 回归（阶段 6：每表面维护/回填/误报测试）  | **模型（抽象）+ 属性/回归**：`Index.tla`（285/29）+ D1 反例；原有测试继续保留                                |
| 结论强度 | 具体实现路径的生成输入测试                       | 有界穷举 + 人工归纳；**不**代替真实 SQLite 触发器/rowid/tokenizer 与并发写的测试                             |

### 3.2 I22 的子项

| 子项（模型不变量）    | 精确陈述                                                                                                                           | 模型检查              |
| --------------------- | ---------------------------------------------------------------------------------------------------------------------------------- | --------------------- |
| `IndexExact`          | 每条 live 基表行在索引中恰有一个条目，且位于该行当前 rowid（`EntryCount(id) = 1` 且 `idxId[baseRowid[id]] = id`）                  | `IndexExact`          |
| `IndexNoOrphan`       | 每个索引条目都必须对应一个 live 基表行、且该行当前 rowid 正是这个条目所在 rowid；没有“索引有、基表无”的条目                        | `IndexNoOrphan`       |
| `SearchTextIsFolded`  | 每条 live 行自己 rowid 上的索引文本 = `LOWER(base.text)`，即搜索用文本等于 LIKE 过滤折叠的同一投影                                 | `SearchTextIsFolded`  |
| `IndexTextCurrent`    | 任意声称属于某个 live id 的索引条目，其文本 = `LOWER` 该 id 的当前基表文本；因此 REPLACE 后留在旧 rowid 的条目若文本已过期也会违例 | `IndexTextCurrent`    |
| `NoEntryForAbsentRow` | 没有 live 基表行的 id 不允许有任何索引条目                                                                                         | `NoEntryForAbsentRow` |
| `BaseRowidUnique`     | live 基表行的 rowid 两两不同（基表 `TEXT PRIMARY KEY` + 隐式 rowid 的约束）                                                        | `BaseRowidUnique`     |
| `TypeOK`              | 基表行存在 ⇔ 有文本；索引条目存在 ⇔ 有文本；rowid/文本都在有限宇宙内                                                               | `TypeOK`              |

### 3.3 I21 的子项

| 子项（模型不变量）        | 精确陈述                                                                                                                           | 模型检查                  |
| ------------------------- | ---------------------------------------------------------------------------------------------------------------------------------- | ------------------------- |
| `CandidatesSuperset`      | 对每个可索引 term，LIKE 匹配集 ⊆ 索引候选集；NUL 造成的假阳性允许存在，漏匹配不允许                                                | `CandidatesSuperset`      |
| `EveryCandidateRechecked` | selective 分支返回的每个 rowid 都通过了 LIKE 重检（答案 ⊆ “候选 ∩ LIKE 匹配”）                                                     | `EveryCandidateRechecked` |
| `AnswersEqualLike`        | 每个已搜索 term 的答案是 LIKE oracle 的精确序列（集合 + 顺序），也就是 `ORDER BY timestamp DESC, block_height DESC, id` 的抽象全序 | `AnswersEqualLike`        |
| `AnswerSound`             | 结果里没有 LIKE 不匹配的行（无假阳性，包括 NUL 类）                                                                                | `AnswerSound`             |
| `AnswerComplete`          | LIKE 匹配的行都在结果里（无漏匹配；短词/稠密/selective/空候选四条路径都适用）                                                      | `AnswerComplete`          |
| `AnswerOrdered`           | 结果按 LIKE 查询的严格全序排列（模型用整数 1..3 的自然序代表该全序）                                                               | `AnswerOrdered`           |
| `ModeAnswersConsistent`   | “是否已搜索”与分支记录一致，不会出现有答案但无分支的陈旧状态                                                                       | `ModeAnswersConsistent`   |

空候选（`"zzz"`）的直接答空是**可靠**的：在 `CandidatesSuperset` 下
`LikeMatches(t) ⊆ {}` 推出 `LikeMatches(t) = {}`，无需扫描；这一点与
实现 `where` 在 `len(rowids)==0` 时返回 `matched=false`、调用方直接返回空
一致。

### 3.4 口径说明：D1 不是“文本等式”单独能抓的

模型特意把“每条 live 行自己的文本投影正确”（`SearchTextIsFolded`）和
“索引条目不得是孤儿/重复”（`IndexExact`、`IndexNoOrphan`）分开。单独跑
`SearchTextIsFolded` 在 `FALSE/FALSE` 的 D1 配置上是**通过**的
（1365 generated / 233 distinct，因为被替换行自己的新索引条目文本正确）；
D1 的违例来自旧 rowid 上多出来的条目。只在 Replace 同时改变文本时，
`IndexTextCurrent` 才会额外抓到旧条目的过期文本（§5.1 的 `textchange` 运行）。
所以 I22 的完整陈述需要“活行 ⇔ 恰一个当前条目 + 无孤儿 + 文本 = LOWER”三者
合取，不能只留文本等式；这不是放宽，而是按真实缺陷形态收紧。

## 4. 归纳论证（模型层证明）

以下论证对任意行数/rowid 数成立；TLC 只在 cfg 的 2 行/3 rowid/2 文本上穷举
同一组转移，两者独立。

### 4.1 Index：每次写入都保持 I22

变量含义：`baseRowid[id]` 是行 id 的当前 rowid（0 表示不存在），`baseText[id]`
是其文本（空串表示不存在）；`idxId[r]` 是 rowid r 上的索引条目归属
（`NoId` 表示无条目），`idxText[r]` 是该条目保存的 LOWER 文本。

- **IndexExact / IndexNoOrphan。** 初始全空。`Insert` 要求 id 不存在、新 rowid
  上没有条目，同时写入基表行和一个正确条目，故两式保持。`Update` 只改文本，
  并把该 rowid 的条目直接覆盖为 `(id, Lower(t))`（`_au` 先删后插），计数与
  孤儿性质不变。`Delete` 同时清除基表行与该 rowid 的条目，也不留下孤儿。
- **Replace 的两种安全分支。** 若 `DeleteTriggerOnReplace ∨ ExplicitDeleteFix`
  （`cleared`），旧 rowid 的条目先被删除；新 rowid `r = max(live except id)+1`
  还要求 `idxIdCleared[r] = NoId`（否则 `_ai` 的 INSERT 会冲突，整条写回滚），
  所以写入后旧条目不存在、新条目唯一且位于新 rowid。若 `cleared = FALSE`
  且 `r ≠ old` 且新 rowid 上无条目，则旧条目留在旧 rowid、新条目出现在新
  rowid：`EntryCount(id) = 2` 且旧 rowid 没有 live 基表行，`IndexExact` 与
  `IndexNoOrphan` 同时失败——这正是 §5.1 的 D1 反例；模型没有额外假设
  阻止这条分支，而是让 TLC 找到它。
- **文本等式。** 四个写动作都把条目的 `idxText` 设为 `Lower` 当前基表文本；
  `IndexTextCurrent` 对所有“声称属于 live id”的条目成立。D1 的旧条目仍声称
  属于 r1，所以当 Replace 改变文本时，旧条目的 `alpha` 与 r1 当前的 `beta`
  不一致，`IndexTextCurrent` 也会失败。
- **BulkRebuild。** 对块内 id，结果是把条目重置为“当前 rowid + 当前基表文本”，
  并先删除块内 id 的所有旧条目、覆盖块内 rowid 上的任何条目；对块外 id/rowid
  不改变条目与基表。若进入时块内条目已正确，它是 no-op；若进入时是 D1 状态，
  它修复本块条目，块外孤儿仍留给后续修复——与真实批量路径的块内语义一致。
- **有界 rowid。** `NextRowidExcept` 取 `max(live)+1`，超出 `Rowids` 的写被
  禁用，这是有界模型检查的边界，不是实现的限制；D1 反例因此在 2 行/3 rowid
  内可构造。

### 4.2 Search：四条分支合起来等于 LIKE

设静态世界满足 `CandidatesSuperset`。对任意 term：

- **可索引且候选 ≤ MaxProbe（selective）。** 答案 =
  `SortAsc({r ∈ Candidates(t): r ∈ LikeMatches(t)})`。由超集，候选与 LIKE 的
  交集 = `LikeMatches(t)`，所以答案 = `SortAsc(LikeMatches(t))` = `LikeOrder(t)`。
  重检是必需的：没有它，`"abc"` 的候选 `{2}` 会原样返回。
- **短词（NoIndex）。** 候选不可用，fallback 用 LIKE 全扫描，答案 =
  `LikeOrder(t)`；去掉 fallback 会返回空，`AnswerComplete` 失败。
- **稠密（候选 > MaxProbe）。** 有界探测页只覆盖前 `MaxProbe` 个候选，
  必须改走 LIKE 全扫描；去掉 fallback 会返回 `<<1,2>>` 而漏掉 3，
  `AnswerComplete` 失败。
- **空候选。** `CandidatesSuperset` 直接推出无 LIKE 匹配，答空 =
  `LikeOrder(t)`（空序列）。
- **顺序。** 四条分支的答案都经 `SortAsc`；`AnswerOrdered` 与
  `AnswersEqualLike` 同时检查集合和顺序，后者足以覆盖前者，保留前者的目的
  是让反例报告能精确指向“顺序”还是“集合”。
- **静态性与单调性。** `Search(t)` 是逐 term 独立更新，只改自己的答案槽；
  其余 term 的答案保持，所以“每个 term 一次正确搜索”可独立归纳。有限的世界
  让 TLC 穷举全部搜索顺序（搜索次数/顺序不影响结果）。

## 5. 反例与见证（检查器有效性验证）

所有削弱变体都在 `/tmp/formal-i21-i22/<variant>/` 下复制模型，只改一处；
仓库中的 `.tla`/`.cfg` 不变。组合 `Inv` 的违例退出码是 12；为定位具体子项，
另用只含单条不变量的 cfg 复跑。

### 5.1 Index 变体

| 变体                    | 破坏方式                                                                                | TLC 结果（组合 `Inv`）                                                                                                                                                                                                        |
| ----------------------- | --------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `index-d1`              | `DeleteTriggerOnReplace = FALSE`、`ExplicitDeleteFix = FALSE`（关闭两种旧条目清理）     | `36 / 15`，4 状态：`Insert r1 Alpha → Insert r2 Alpha → Replace r1 Alpha`；终态 `idxId = <<"r1","r2","r1">>`、`baseRowid = [r1↦3, r2↦2]`、`idxText = <<"alpha","alpha","alpha">>`，`Inv` 违例（`IndexExact`/`IndexNoOrphan`） |
| `index-d1-textchange`   | 同上，另在 `Replace` 里强制 `t /= baseText[id]` 以显示旧文本                            | `36 / 15`，4 状态；终态 `baseText = [r1↦"Beta", r2↦"Alpha"]`、`idxText = <<"alpha","alpha","beta">>`，旧 rowid 的 `alpha` 是陈旧文本                                                                                          |
| `index-trigger`         | `DeleteTriggerOnReplace = TRUE`、`ExplicitDeleteFix = FALSE`（只靠 trigger）            | **通过**，`285 / 29`，深度 5                                                                                                                                                                                                  |
| `index-fixed`           | `DeleteTriggerOnReplace = FALSE`、`ExplicitDeleteFix = TRUE`（默认/真实实现）           | **通过**，`285 / 29`，深度 5                                                                                                                                                                                                  |
| `index-replace-witness` | 在仓库模型副本上加 `RowsStayBelowThree == ∀ live id: baseRowid[id] <= 2` 作为 INVARIANT | `44 / 15`，4 状态 `Insert r1 → Insert r2 → Replace r1`；终态 `baseRowid = [r1↦3, r2↦2]`、`idxId = <<"", "r2", "r1">>`，证明 Replace 路径可达且修复后旧条目被清掉                                                              |

`index-trigger` 与 `index-fixed` 都通过，说明“触发 delete trigger”和
“按 id 显式清理”是两条独立充分条件；`index-d1` 只在两者都缺失时失败，
与阶段 12 的 D1 机制一致（SQLite 默认不开 recursive triggers，修复前没有显式
清理）。

`index-d1` 的单不变量归属运行（`FALSE/FALSE`）：

| 单独检查的不变量      | 结果                                                                                |
| --------------------- | ----------------------------------------------------------------------------------- |
| `IndexExact`          | 违例，`36 / 15`                                                                     |
| `IndexNoOrphan`       | 违例，`36 / 15`                                                                     |
| `IndexTextCurrent`    | 违例，`37 / 16`（BFS 找到另一条带文本变化的轨迹；同文本 D1 状态本身文本等式仍成立） |
| `NoEntryForAbsentRow` | 违例，`130 / 38`                                                                    |
| `SearchTextIsFolded`  | **通过**，`1365 / 233`（证明只看 live 行自己的条目抓不到 D1；见 §3.4）              |
| `BaseRowidUnique`     | **通过**，`1365 / 233`                                                              |

### 5.2 Search 变体

| 变体                  | 破坏方式                                                                                                           | TLC 结果（组合 `Inv`）                                                                                                                                           |
| --------------------- | ------------------------------------------------------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `search-skip-recheck` | `RecheckCandidates = FALSE`                                                                                        | `3 / 3`，2 状态：`Search("abc")` 后 `answers[abc] = <<2>>`、`modes[abc] = "selective"`；`AnswerSound` 也单独违例（3/3）                                          |
| `search-skip-short`   | `ShortFallback = FALSE`                                                                                            | `4 / 4`，2 状态：`Search("ab")` 后 `answers[ab] = <<>>`、`modes[ab] = "short"`；`AnswerComplete` 也单独违例（4/4）                                               |
| `search-skip-dense`   | `DenseFallback = FALSE`                                                                                            | `5 / 5`，2 状态：`Search("shared")` 后 `answers[shared] = <<1,2>>`（探测页截断）、`modes[shared] = "dense"`；`AnswerComplete` 单独违例（5/5）                    |
| `search-subset`       | 把 `Candidates("shared")` 从 `{1,2,3}` 改成 `{1,2}`，并去掉 fixture 的超集 ASSUME（`AnswerComplete.cfg` 单独运行） | 组合 `Inv`：初始状态即违例（`CandidatesSuperset`，0 状态生成）；单独 `AnswerComplete`：`5 / 5`，2 状态 `Search("shared")` 后 `answers[shared] = <<1,2>>`，少了 3 |

### 5.3 Search 见证（路径不是空守卫）

| 见证                                       | 做法（模型副本追加 `Witness`）                                         | TLC 结果                                                                                                    |
| ------------------------------------------ | ---------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------- |
| `search-witness-candidates-false-positive` | `Witness == answered["abc"] => Candidates("abc") ⊆ LikeMatches("abc")` | `3 / 3`，2 状态 `Search("abc")` 后违例；证明 NUL fixture 的候选集确实含 LIKE 不匹配的 2，重检并非无对象可删 |
| `search-witness-selective-path`            | `Witness == modes["needle"] = "pending"`                               | `2 / 2`，2 状态；`answers[needle] = <<1>>`、模式 `selective`                                                |
| `search-witness-short-path`                | `Witness == modes["ab"] = "pending"`                                   | `4 / 4`，2 状态；`answers[ab] = <<1,2>>`、模式 `short`                                                      |
| `search-witness-dense-path`                | `Witness == modes["shared"] = "pending"`                               | `5 / 5`，2 状态；`answers[shared] = <<1,2,3>>`、模式 `dense`                                                |
| `search-witness-empty-path`                | `Witness == modes["zzz"] = "pending"`                                  | `6 / 6`，2 状态；`answers[zzz] = <<>>`、模式 `empty`                                                        |

### 5.4 动作覆盖（`-coverage 1`，在 `/tmp` 副本上跑）

```text
Index:  <Init>: 1:1   <Insert>: 12:20   <Update>: 0:88   <Delete>: 8:44
        <Replace>: 8:72   <BulkRebuild>: 0:60
Search: <Init>: 1:1   <Search>: 31:160
```

覆盖格式是 `该动作首次生成的不同状态数 : 动作执行次数`；Index 的
12+0+8+8+0 = 28 正好等于 29 distinct − 1 个初始状态，读数自洽。`Update` 执行
88 次但没有首次生成新状态，因为它能到达的每个状态都已被同文本的 `Insert`
到达（Update 不改 rowid）；`BulkRebuild` 在一致状态上幂等，执行 60 次也不
产生新状态。`Insert`、`Delete`、`Replace` 分别首次生成 12/8/8 个状态，说明
三条写路径都参与了状态图。

### 5.5 复现方式（变体文件在 `/tmp`，不提交）

```bash
BASE=/tmp/formal-i21-i22
mkdir -p "$BASE/index-d1" "$BASE/search-skip-recheck"
cp formal/tla/Index.tla formal/tla/Index.cfg "$BASE/index-d1/"
cp formal/tla/Search.tla formal/tla/Search.cfg "$BASE/search-skip-recheck/"

# Index D1：把 index-d1/Index.cfg 的 ExplicitDeleteFix 改成 FALSE（trigger 保持 FALSE）
cd "$BASE/index-d1"
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -config Index.cfg Index.tla

# Search 跳过重检：把 search-skip-recheck/Search.cfg 的 RecheckCandidates 改成 FALSE
cd "$BASE/search-skip-recheck"
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -config Search.cfg Search.tla
```

其余变体同理：`ShortFallback`/`DenseFallback` 改 cfg；`search-subset` 在模型
副本里把 `Candidates(DenseTerm)` 改成 `{1,2}` 并删除 fixture 的超集 ASSUME；
见证运行在模型副本末尾追加一行 `Witness == ...` 并把 cfg 的 `INVARIANT` 指向
它。`index-d1-textchange` 在 `Replace` 守卫里加 `t /= baseText[id]`。
`index-replace-witness` 的 `RowsStayBelowThree` 见 §5.1。

## 6. 范围、假设与未覆盖

- **不是对 Go 代码的机械化证明。** 两个模型都是手工抽象，Go 实现没有被抽取
  或翻译验证；§2 的映射表给出每个动作对应的实现位置与原子性假设。TLC 在
  有限常量上有界穷举，归纳论证（§4）负责任意行数/term 数，但论证本身是人工的。
- **Index 的 rowid 抽象。** 真实 SQLite 给 `TEXT PRIMARY KEY` 表的新行分配
  `max(rowid)+1`（空表从 1 开始）；模型照此建模，并因此自然得到 D1 的形态：
  Replace 非最大 rowid 的行会移到新 rowid，旧 rowid 的条目成为孤儿。**未建模**：
  显式 `rowid` 写入、`VACUUM` 对隐式 rowid 的重编号、`INTEGER PRIMARY KEY`
  的选择、SQLite rowid 溢出/wraparound、备份恢复后的 rowid 稳定性。
- **触发器语义。** 模型只区分“REPLACE 的隐式 DELETE 是否触发 `_ad`”一个开关，
  默认 FALSE 对应 SQLite `recursive_triggers=0`；普通 INSERT/UPDATE/DELETE 的
  `_ai/_au/_ad` 总被建模为触发。未建模：`PRAGMA recursive_triggers` 在运行时
  切换、触发器被外部 DROP/CREATE 的中间态、触发器体内的其它语句、真实 FTS5
  虚拟表的列/词法细节。`_ai` 在新 rowid 已有孤儿条目时会使语句失败并回滚：
  模型用禁用该分支表达；本次另用 `modernc.org/sqlite` 的最小脚本（与仓库
  驱动相同，未入库）复核了这一形态：2 行基表 REPLACE 非最大 rowid 后
  `base=2 / fts=3`（孤儿在旧 rowid），清空基表后新插入复用 rowid 1 时
  `INSERT` 因孤儿行报 `constraint failed (1555)`，整条语句回滚。
- **批量路径的抽象。** `BulkRebuild` 假设块内基表内容与 rowid 固定、事务原子；
  真实 `bulkSaveLotteryRecords` 会在 `INSERT OR REPLACE` 后重新解析 rowid，
  并显式清除“块内新 rowid 上的陈旧行”。块外历史孤儿、`ensureSearchIndex`
  打开时的全量回填（`INSERT ... WHERE rowid NOT IN (...)`，只补缺行、不删
  孤儿）、跨块/跨进程的并发批量写都不在模型内。块内重建能修复本块条目的
  性质由归纳论证给出；块外孤儿需要另行重建/清理。
- **Search 的静态世界。** 模型假设查询期间基表不变、一次查询是原子快照；
  `LIMIT/OFFSET` 分页、两次分页之间的写入、并发读者/写者、缓存与 SQL 计划
  都没有建模。真实实现的分页结果还会受 rowid/排序稳定性影响，这是 I21 模型
  之外的既有边界。
- **Trigram/LIKE 的抽象。** 模型用有限 fixture 固定“可索引 term 的候选集
  ⊇ LIKE 匹配”，只显式建模 NUL 一类假阳性；转义（`%`/`_`/`\`）、非 ASCII、
  SQL `lower()` 的 ASCII-only 行为、FTS5 trigram 的 diacritics/大小写
  (`case_sensitive 1`)、term 含 NUL/非法 UTF-8、Unicode 规范化都没有建模。
  这些由 `TestLotterySearchMatchesLikeOracle`、
  `TestLotterySearchDropsIndexFalsePositives`、
  `TestLotterySearchDenseTermFallsBackToScan`、
  `TestLotterySearchIndexIsUsedAndMaintained`、
  `TestLotterySearchIndexBackfillsLegacyRows` 以及 token/NFT/oracle/voting
  各搜索面的 LIKE oracle/误报测试覆盖。`MaxProbe = 2` 只是让稠密路径可达的
  抽象；真实值是 `maxFTSPageMatches = 32`。
- **不做 liveness/并发安全声明。** 两个模型都是安全状态机，没有公平性、
  “搜索最终返回”或“索引最终修复”的时序性质；并发写者、崩溃、磁盘错误、
  SQLite 锁/busy timeout 与多进程交错均不建模。

## 7. 剩余仅属性/回归覆盖的不变量

本轮只升级 I21、I22。I1–I18 仍由阶段 4/6/7/10/11/12/13 的模型覆盖（计数见
§2.1）；I19、I20、I23、I24 保持原有口径：

| 条目 | 不变量                                                | 状态              | 证据                                                                       |
| ---- | ----------------------------------------------------- | ----------------- | -------------------------------------------------------------------------- |
| I19  | 记录 ID = f(seed, output)，verify 重算而不是信任 JSON | 属性              | `TestRecordIDsAreDeterministicAndDerived`                                  |
| I20  | VRF 证明绑定 (pk, message, output)；换任一者失败      | 属性 + 旧版本反例 | VRF 属性测试 + 阶段 1 的旧版本复现                                         |
| I23  | 迁移与自举创建的索引 schema 等价、可重复执行          | 回归              | 000010–000012 up/down/up + 自举库接受测试                                  |
| I24  | 批处理导入与逐条导入的结果、拒绝原因与存储状态等价    | 属性 + 回归       | `TestImportRecordsBatchMatchesSequentialOnMixedDocument`、块失败后缀重放等 |

I21 与 I22 升级后仍**保留**属性/回归测试作为实现层证据：模型抽象掉真实
tokenizer/LIKE、rowid 分配与 SQLite 触发器；测试覆盖这些细节。更新后的
I1–I24 分类为：

- **20 条模型证明（抽象）**：I1–I18、I21、I22（I18 仍是 captured 模式证明
  committed ⇒ visible、fallback 条件 exactly-once；I21/I22 为本轮新增）。
- **3 条属性覆盖**：I19、I20、I24。
- **1 条回归覆盖**：I23。

合计 24 条，没有未说明的条目。

## 8. 门禁 14 验收

| 验收项                              | 证据                                                                                                                                          | 结论 |
| ----------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------- | ---- |
| I22 有模型与反例                    | `Index.tla`：285 generated / 29 distinct；D1 变体 36/15、4 状态，旧 rowid 孤儿 + 同 id 双条目                                                 | 通过 |
| I22 修复/触发器两开关有效           | trigger-only（TRUE/FALSE）与 fix-only（FALSE/TRUE）都 285/29 通过；两者都关时失败                                                             | 通过 |
| I22 无孤儿/无陈旧文本/文本投影      | `IndexExact`、`IndexNoOrphan`、`IndexTextCurrent`、`SearchTextIsFolded`、`NoEntryForAbsentRow`、`BaseRowidUnique` 独立可检查；归属运行见 §5.1 | 通过 |
| I21 有模型与四条分支                | `Search.tla`：161 generated / 32 distinct；selective/short/dense/empty 四路径见证运行见 §5.3                                                  | 通过 |
| I21 重检/短词/稠密/候选缺失均被抓到 | skip-recheck 3/3、skip-short 4/4、skip-dense 5/5、subset 5/5（`AnswerComplete`；组合 `Inv` 初始违例）                                         | 通过 |
| 反例机制有效                        | 全部变体退出码 12；`AnswerSound`/`AnswerComplete`/`IndexExact`/`IndexNoOrphan` 可单独归属                                                     | 通过 |
| 既有模型不回归                      | `just formal` 14 个检查全绿、退出码 0、约 16.4s；前 12 个 generated/distinct 与阶段 13 一致                                                   | 通过 |
| 范围与未覆盖明确                    | §6 逐条列出 rowid 复用/分配、trigger 语义、批量块抽象、真实 tokenizer/LIKE、分页与并发                                                        | 通过 |
| 不改动他人范围                      | 只改 `formal/`、`justfile`、本报告；没有改 Go 代码、其它质量文档或仓库历史；无 commit/push                                                    | 通过 |

**门禁 14 判定：通过。** I21 从“属性”升级为“模型证明（抽象）+ 属性/回归”，
I22 从“属性 + 回归”升级为“模型证明（抽象）+ 属性/回归”；D1 被模型作为
Index 的最短反例复现，闭合了阶段 12 报告遗留的“孤儿行再利用”机制风险的可
形式化部分，同时明确保留真实 SQLite/rowid/并发与 tokenizer 的残余边界。

## 9. 精确复跑命令

```bash
cd /workspace/aurora

# 12 个原有模型 + 新增 Index/Search（14 个检查；Outbox 另含 PROPERTY Live）
TLA2TOOLS=/tmp/tla2tools.jar just formal

# 只跑两个新模型
java -cp /tmp/tla2tools.jar tlc2.TLC \
  -deadlock -config formal/tla/Index.cfg formal/tla/Index.tla
java -cp /tmp/tla2tools.jar tlc2.TLC \
  -deadlock -config formal/tla/Search.cfg formal/tla/Search.tla

# 动作覆盖（在副本上跑，避免在仓库里留下统计文件）
mkdir -p /tmp/formal-i21-i22/coverage-index /tmp/formal-i21-i22/coverage-search
cp formal/tla/Index.tla formal/tla/Index.cfg /tmp/formal-i21-i22/coverage-index/
cp formal/tla/Search.tla formal/tla/Search.cfg /tmp/formal-i21-i22/coverage-search/
cd /tmp/formal-i21-i22/coverage-index
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -coverage 1 -config Index.cfg Index.tla
cd /tmp/formal-i21-i22/coverage-search
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -coverage 1 -config Search.cfg Search.tla

# 反例/见证变体（各复制一份模型后改一处，见 §5.5）
BASE=/tmp/formal-i21-i22
for v in index-d1 index-d1-textchange index-trigger index-fixed \
         index-replace-witness search-skip-recheck search-skip-short \
         search-skip-dense search-subset \
         search-witness-candidates-false-positive search-witness-selective-path \
         search-witness-short-path search-witness-dense-path \
         search-witness-empty-path; do
  mkdir -p "$BASE/$v"
  cp formal/tla/Index.tla formal/tla/Index.cfg \
     formal/tla/Search.tla formal/tla/Search.cfg "$BASE/$v/"
done
cd "$BASE/index-d1"
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -config Index.cfg Index.tla
```

`tla2tools.jar` 不入库，下载方式见
[formal/README.md](../../formal/README.md)（TLA+ v1.7.4）。
