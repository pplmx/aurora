# 阶段 11：I4 创建唯一与 I15 oracle 排序的形式化建模

**日期：** 2026-12-11  
**基线：** `b3a0e1af`（main；本轮形式化改动全部在本地，未提交）  
**工具：** TLA+ / TLC 2.19（`tla2tools.jar` v1.7.4，Java 27.0.1.1）  
**模型目录：** [formal/](../../formal/README.md)  
**输入不变量：** [phase1-properties.md](phase1-properties.md) 的 I4、I15（I1–I23 其余条目仍以阶段 4/6/7 与 phase9、phase10 报告为准）  
**运行：** `TLA2TOOLS=/path/to/tla2tools.jar just formal`

## 1. 结论

1. **I4 与 I15 各有了专门的模型**：新增
   [formal/tla/Create.tla](../../formal/tla/Create.tla) /
   [Create.cfg](../../formal/tla/Create.cfg) 与
   [formal/tla/Oracle.tla](../../formal/tla/Oracle.tla) /
   [Oracle.cfg](../../formal/tla/Oracle.cfg)。TLC 有界穷举 Create 的
   **69,441 generated / 15,376 distinct states**（深度 17）、Oracle 的
   **2,553 generated / 1,009 distinct states**（深度 6），安全不变量无违例。
   连同原有 9 个模型，`just formal` 的 11 个检查全部输出
   `Model checking completed. No error has been found.`，退出码 0（完整运行约 14–18s）。
2. **I4 被拆成四条可分别检查的陈述**：每个 token id 至多一次成功 create；
   重复 create 不改变 owner、supply 与余额；成功 create 在一个原子步骤内同时
   写入 token 行和 owner 余额，且 supply = Σ 余额；token 行存在当且仅当那次
   成功 create 发生。模型显式覆盖了并发 create 都把预检读成“不存在”的 TOCTOU
   交错，DB 主键/`ON CONFLICT DO NOTHING` 决定唯一赢家。
3. **I15 被拆成四条可分别检查的陈述**：latest 是按
   `(timestamp DESC, insertion ASC)` 排序的首条；空历史返回“无数据”；历史列表
   不丢行；历史列表按同一全序严格排列。**口径修正：** 任务描述里的 “latest =
   max by (timestamp, insertion)” 若按字典序最大值理解，会与实现相反——实现是
   `ORDER BY timestamp DESC, rowid ASC`，同秒取**最早插入**（`rowid ASC`），
   与 phase1 的“同秒取最早插入”及属性测试一致。模型按实现建模：先取最大
   timestamp，再在同 timestamp 中取最小插入序；把 tie 方向反过来正是 §5 的
   `tie` 反例。这是把契约写准，不是放宽不变量。
4. **反例机制有效**：六个削弱方向都被 TLC 以退出码 12 抓到——重复 create 被
   接受（`dupaccept` 408/191，5 状态）、重复 create 静默覆盖（`clobber`
   408/191，5 状态）、latest 取末条写入（`lastwritten` 48/46，4 状态；另用
   `CONSTRAINT` 过滤出 timestamp 不同的轨迹 108/73）、latest 在同秒取最后插入
   （`tie` 48/46，4 状态）、历史按插入顺序返回（`insertion` 57/55，4 状态）、
   历史丢行（`drop` 15/13，3 状态）。另做了三个见证运行与两个
   `-coverage 1` 运行，确认查询/重复 create 路径不是空守卫（§5）。
5. **没有把模型结论冒充机械化证明**：模型是手工抽象，不建模真实 SQLite 事务、
   隐式 rowid 的稳定性、时钟、分页或并发查询。归纳论证对任意 id/reading 数
   成立；TLC 只在 cfg 的有限常量上做有界交叉验证（§4、§6）。

## 2. 模型、结果与映射

11 个检查的 TLC 结果（`TLA2TOOLS=/tmp/tla2tools.jar just formal` 一次完整运行，
2026-12-11 19:44:17 +08:00 起，退出码 0，约 14–18s）：

| 模型            | 常量（cfg）                                                | TLC 结果（generated / distinct states） | 对应实现                                                                               |
| --------------- | ---------------------------------------------------------- | --------------------------------------: | -------------------------------------------------------------------------------------- |
| `Token.tla`     | 3 账户、初始 3、上限 6、单次 <= 2                          |                           1366 / **84** | `domain/token/service_{mint,transfer,burn}.go`、`sqlite/token_balances.go`             |
| `Create.tla`    | 2 个 token id、2 个 owner、上限 3、单次 <= 2（8 次尝试）   |                       69441 / **15376** | `domain/token/service_queries.go CreateToken`、`infra/sqlite/token.go SaveToken`       |
| `Nonce.tla`     | 2 身份、每身份 3 次 claim                                  |                             25 / **16** | `infra/events/replay.go ClaimNextNonce`（SQLite UPSERT）                               |
| `Voting.tla`    | 2 voter、2 candidate、2 session                            |                           837 / **361** | `app/votingapp/castvote.go`、`sqlite/voting.go` claims、`results.go`                   |
| `Ledger.tla`    | 2 种 payload、最多 3 块                                    |                             15 / **15** | `infra/blockchain/block.go appendBlock`、`load.go`、`VerifyIntegrity`                  |
| `NFT.tla`       | 2 NFT、3 actor、操作上限 4                                 |                           953 / **289** | `domain/nft/service.go`、`sqlite/nft.go`                                               |
| `Allowance.tla` | 3 actor、额度上限 2、金额上限 2                            |                     1240030 / **19683** | `domain/token/service_approve.go`、`service_transfer.go`、`sqlite/token_approvals.go`  |
| `Integrity.tla` | 2 种 payload、最多 3 行（含 height 0）                     |                           389 / **124** | `infra/blockchain/load.go`（reload + fail-closed）、`chain_verify.go VerifyIntegrity`  |
| `Outbox.tla`    | 3 事件/操作                                                |                          3004 / **782** | `infra/events/handlers.go`、`outbox.go`、`event_store.go`；`domain/token/service_*.go` |
| `Backup.tla`    | 2 个配置数据库（其中 1 个初始不存在）、归档内外各 1 个名字 |                           227 / **163** | `infra/backup/{restore,verify,service,files}.go`                                       |
| `Oracle.tla`    | 3 条 reading、2 个 timestamp                               |                         2553 / **1009** | `infra/sqlite/oracle.go SaveData / GetLatestData / GetDataBySource`                    |

原有 9 个模型的 generated/distinct 计数与阶段 10 报告逐项一致，`Token.tla` 未被
修改，因此“既有 Token 不变量继续通过”由同一次 `just formal` 的 Token 行和阶段 10
基线同时给出。`Outbox.cfg` 仍同时检查 `INVARIANT Inv` 与 `PROPERTY Live`；其余
十个 cfg 只检查 `INVARIANT Inv`。

复跑命令（11 个检查都输出 `Model checking completed. No error has been found.`）：

```bash
cd /workspace/aurora
TLA2TOOLS=/tmp/tla2tools.jar just formal
```

`tla2tools.jar` 不入库，下载方式见 [formal/README.md](../../formal/README.md)。
模型不是从 Go 代码自动抽取的；两个新模型的动作为：

| Create 模型动作       | 实现位置                                                                                | 语义来源 / 原子性假设                                                                                                              |
| --------------------- | --------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------- |
| `Init`                | 空 tokens 表、余额全 0                                                                  | 模型从“该 id 尚未创建”开始；已有 token 的读取不在 I4 范围内                                                                        |
| `Begin(a)`            | `CreateToken` 开头的 `repo.GetToken` 预检                                               | 预检是读后写 TOCTOU；多个并发请求可同时读到 `ErrTokenNotFound` 并进入事务                                                          |
| `Commit(a)`           | `WithTransaction` 内的 `SaveToken`（`ON CONFLICT(id) DO NOTHING`）+ `SetAccountBalance` | 一次 `BEGIN IMMEDIATE` 写事务原子提交；id 不存在时两行都写，`RowsAffected == 0` 时返回 `ErrTokenExists` 并整事务回滚，持久状态不变 |
| `wins` / `duplicates` | `rowsAffected` 的两个分支                                                               | 成功提交计数与拒绝计数；用于“每个 id 至多一次成功 create”和重复路径覆盖                                                            |

| Oracle 模型动作       | 实现位置                                                                                   | 语义来源 / 原子性假设                                                                                            |
| --------------------- | ------------------------------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------- |
| `Init`                | 空 `oracle_data` 表（某一 source）                                                         | 模型只覆盖一个 source；从无 reading 开始                                                                         |
| `AppendReading(r, t)` | `SaveData`：`INSERT OR REPLACE INTO oracle_data (...)`                                     | 一次插入原子发生；`log` 的位置就是隐式 `rowid`（插入序）；模型假设 reading id 互不相同，因此 REPLACE 等同 INSERT |
| `QueryLatest`         | `GetLatestData`：`ORDER BY timestamp DESC, rowid ASC LIMIT 1`                              | 一次查询是存储的原子快照；空 source 返回“无数据”（实现返回 `nil, nil`）                                          |
| `ListHistory`         | `GetDataBySource`：`ORDER BY timestamp DESC, rowid ASC`（模型取全量，不建模 LIMIT/OFFSET） | 一次查询是存储的原子快照；返回该 source 的全部 reading                                                           |

## 3. I4 与 I15 的精确状态

阶段 1 把 I4 标为“属性（并发）”、I15 标为“属性”，阶段 4 两者都标为
“属性/回归”，阶段 7 仍是属性。**阶段 11 状态：模型证明（抽象）+ 属性/回归。**
本轮补模型后，两条不变量以本报告为准：

| 条目                            | 阶段 1/4/7 状态 | 阶段 11 状态                | 模型证据                                                                                                 |
| ------------------------------- | --------------- | --------------------------- | -------------------------------------------------------------------------------------------------------- |
| I4 token id 唯一、create 一次性 | 属性（并发）    | 模型证明（抽象）+ 属性/回归 | `Create.tla`（15,376 distinct）+ `TestTokenCreateIsWriteOnce`、`TestConcurrentTokenCreatesHaveOneWinner` |
| I15 latest/历史排序             | 属性            | 模型证明（抽象）+ 属性/回归 | `Oracle.tla`（1,009 distinct）+ `TestOracleReadingsKeepNewestFirstOrder`                                 |

### 3.1 I4 的四条陈述

| 子项                   | 精确陈述                                                                                                                       | 模型检查                  |
| ---------------------- | ------------------------------------------------------------------------------------------------------------------------------ | ------------------------- |
| CreatedAtMostOnce      | 对每个 token id，至多一次成功的 create 提交（`wins[i] <= 1`）；无论 Begin/Commit 怎样交错，赢家只有第一个通过主键插入的 Commit | `CreatedAtMostOnce`       |
| DuplicateCreateIsInert | 对已存在 id 的后续 create 即使预检通过、事务进入提交，也不改变 owner、supply、余额；返回 `ErrTokenExists`，整个事务回滚        | `NoClobberAfterReject`    |
| CreationIsAtomic       | 成功 create 的 token 行与 owner 余额同时出现；该 token 的 supply = Σ 余额，只有赢家持有全部 supply                             | `CreationBalanced`        |
| CreatedIffWon          | token 行存在 ⇔ 恰好发生一次成功 create；不存在时 supply 与余额均为 0                                                           | `CreatedIffWon`、`TypeOK` |

`Begin` 只把一次尝试放进 `pending`，不写持久状态；`Commit` 是唯一的写步骤。
预检通过后、事务提交前，其它请求可以再次 `Begin` 同一 id——这正是 ISS-067 的
TOCTOU 窗口；模型穷举这些交错，而不是假设预检已经排他。

### 3.2 I15 的四条陈述

| 子项           | 精确陈述                                                                                                                                    | 模型检查         |
| -------------- | ------------------------------------------------------------------------------------------------------------------------------------------- | ---------------- |
| LatestIsMax    | 非空历史下，latest 是 timestamp 最大的 reading；同 timestamp 取插入序最小者（最早插入），与 `ORDER BY timestamp DESC, rowid ASC` 的首行一致 | `LatestIsMax`    |
| LatestAnswered | 空历史 ⇔ 查询返回“无数据”；非空历史 ⇔ 返回一条 reading                                                                                      | `LatestAnswered` |
| HistoryNoLoss  | 历史列表的长度与元素集合都等于查询时观察到的全部 reading，不丢行                                                                            | `HistoryNoLoss`  |
| HistoryOrdered | 历史列表按 `(timestamp DESC, insertion ASC)` 的严格全序排列；同 timestamp 按插入序（早者在前），因此任何两行相对顺序唯一、稳定              | `HistoryOrdered` |

“历史严格有序”在这里指一个**严格全序**，不指 timestamp 严格递减：同一秒的多条
reading 允许 timestamp 相等，但它们之间由插入序唯一决定，不会出现 tie 顺序漂移。
属性测试 `TestOracleReadingsKeepNewestFirstOrder` 的选择式断言与此一致：每一步
取剩余行中 timestamp 最大、且同 timestamp 最早插入的那一行。

**口径修正（finding）。** 任务描述把 I15 写成 “latest = max by
(timestamp, insertion)”。按字面把 `(timestamp, insertion)` 当字典序取最大，会在
同秒时选**最后插入**的行；实现和属性测试都选**最早插入**的行
（`rowid ASC`）。两者只在 tie 时不同，但正是 `tie` 反例要检查的方向。模型按
实现建模，并在本节写明；没有为了迎合任务措辞把 tie 方向改反，也没有因此放宽
`HistoryOrdered` 的严格性。

## 4. 归纳论证（模型层证明）

以下论证对任意 token id 数 / reading 数成立；TLC 只在 cfg 的有限常量上穷举同一
组转移，两者独立。

### 4.1 Create：每个 id 至多被创建一次

变量含义：`todo` 是尚未预检的尝试；`pending` 是预检通过、事务在飞的尝试；
`ownerOf[i]` 是 `{}`（未创建）或赢家 owner 的单元素集；`supplyOf[i]` 是该 token
的供应量；`balances[i]` 是该 token 的余额；`wins[i]` / `duplicates[i]` 是成功/
拒绝提交计数；`seen*[i]` 是最近一次拒绝提交观察到的持久状态。

- **CreatedAtMostOnce。** 初始 `wins[i] = 0`。`Commit` 的接受分支要求
  `ownerOf[i] = {}`，并把 `ownerOf[i]` 设为 `{a[2]}`、`wins[i]` 加一；拒绝分支
  不改 `ownerOf`、`wins`。`ownerOf[i]` 一旦非空，没有任何转移能把它改回 `{}`，
  因此每个 id 的接受分支至多执行一次，`wins[i] <= 1` 归纳成立。
- **DuplicateCreateIsInert。** 拒绝分支只更新 `duplicates` 与 `seen*`，并把
  `seen*[i]` 设为该 Commit 的**前状态**；持久状态在 UNCHANGED 中。由于已创建的
  id 永远不满足接受分支的前置，之后针对该 id 的提交仍然只能走拒绝分支，
  针对其它 id 的转移也不触碰 `i`；所以 `seen*[i]` 一直等于当前状态，
  `NoClobberAfterReject` 成立。
- **CreationIsAtomic。** 初始时 `ownerOf` 全空、`supplyOf` 与余额全 0，满足
  `CreationBalanced`。接受分支把 `ownerOf[i]` 设为单元素集、`supplyOf[i]` 设为
  本次金额、并把赢家余额设为同一金额、其它 actor 置 0，故该 token 的
  `supply = SumBalances(i, Actors)` 且只有赢家持有；拒绝分支与其它 id 的转移
  保持该式。归纳成立。
- **CreatedIffWon。** 初始 `ownerOf` 全空且 `wins` 全 0。接受分支同时令
  `ownerOf[i] /= {}` 与 `wins[i] = 1`，拒绝分支两者都不变，故等价关系保持。
- **并发交错。** `Begin`/`Commit` 的所有顺序都可行；唯一决定赢家的是哪个
  `Commit` 先通过 `ownerOf[i] = {}` 守卫。模型有 8 次尝试（2 个 id × 2 个
  owner × 2 个金额），深度 17 的状态图覆盖了“多个请求同时进入事务、再以不同
  顺序提交”的全部组合。

### 4.2 Oracle：latest 与历史顺序

变量含义：`log` 是已插入 reading 的插入序（位置即 rowid）；`ts[r]` 是 reading
的 timestamp；`latest/latestSnap` 是最近一次 `QueryLatest` 的答案与其观察快照；
`history/historySnap` 是最近一次 `ListHistory` 的答案与其观察快照。

- **NoDuplicateReadings。** `AppendReading` 的守卫要求 `r` 不在
  `ElemSet(log)` 中；只有它修改 `log`，故 `log` 中 reading 两两不同，插入位置
  唯一，`Pos(log, r)` 对已插入的 r 有定义。
- **LatestAnswered。** `QueryLatest` 令
  `latestSnap' = log`、`hasLatest' = (Len(log) > 0)`；其它动作不改这两个变量，
  所以 `hasLatest` 与 `Len(latestSnap) > 0` 始终等价。
- **LatestIsMax。** `MaxReading(s)` 在 `ElemSet(s)` 上按 `ComesFirst` 取唯一最小
  元素；`ComesFirst` 先比 timestamp 降序，再比插入位置升序，`log` 中元素互异，
  因此是全序且最小元唯一。`QueryLatest` 把 `latest` 设为该值、把 `latestSnap`
  固定为当时的 `log`；之后 `AppendReading` 不碰 `latest/latestSnap`，其它查询
  不会发生在同一个 `latestSnap` 上，故 `LatestIsMax` 归纳成立。
- **HistoryNoLoss。** `ListHistory` 把 `history` 设为一个与 `log` 长度、元素集合
  都相同的序列，并把 `historySnap` 设为 `log`；`SortedReadings` 的选取条件直接
  包含这两个等式，其它动作不改 `history/historySnap`，故 `HistoryNoLoss` 成立。
- **HistoryOrdered。** `SortedReadings` 另外要求相邻元素都满足 `ComesFirst`，
  即按同一全序排列；由于 `history` 是 `historySnap` 的一个排列且元素互异，
  满足严格全序的排列唯一，所以 `history` 就是 `ORDER BY timestamp DESC,
  rowid ASC` 的结果。`ComesFirst` 在同 timestamp 时用 `Pos`（插入序）比较，
  因此同秒行不会因查询或重新读取而交换。
- **查询快照。** `latestSnap` / `historySnap` 保证“查询答案对应查询时的存储”，
  之后的 `AppendReading` 不会让旧答案被误判为已经覆盖新行；不变量检查的是
  查询时刻的正确性，这也是真实单条 SQL 的行为。

## 5. 反例与见证（检查器有效性验证）

在 `/tmp/formal-i4-i15/<variant>/` 下复制新模型，每次只削弱一处，用同一份
cfg 运行 TLC；仓库中的模型文件没有被改动。组合 `Inv` 的违例退出码为 12
（`Invariant Inv is violated`）；为定位具体子项，另用只含单条不变量的 cfg 复跑。

| 变体                   | 破坏方式                                                                                                        | TLC 结果（组合 `Inv`）                                                                                                                        | 单独打开的子不变量                                                                                                      |
| ---------------------- | --------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------- |
| `dupaccept`            | `Commit` 的拒绝分支改成接受分支的写入，并给 `wins` 加一（重复 create 被接受/覆盖）                              | `408 / 191`，5 状态：`Begin(t1,o1,1) → Begin(t1,o1,2) → Commit(1) → Commit(2)`；终态 `wins[t1] = 2`、`supplyOf[t1] = 2`、`duplicates[t1] = 1` | `CreatedAtMostOnce`、`NoClobberAfterReject` 违例；`CreationBalanced` 仍通过（覆盖后的两行自洽，94849/24336 全量无违例） |
| `clobber`              | 拒绝分支覆盖 owner/supply/余额，但不增加 `wins`（静默 clobber，不计为成功 create）                              | `408 / 191`，5 状态；终态 `wins[t1] = 1`、`supplyOf[t1] = 2`、`seenSupply[t1] = 1`、`duplicates[t1] = 1`                                      | 只有 `NoClobberAfterReject` 违例；`CreatedAtMostOnce`、`CreationBalanced` 全量通过（94849/24336）                       |
| `lastwritten`          | `QueryLatest` 改成返回 `log[Len(log)]`（最后写入的那条）                                                        | `48 / 46`，4 状态：两次 Append 后 Query；TLC 最短轨迹落在同秒 tie（`ts = r1 :> 1, r2 :> 1`），`latest = r2`，而按实现同秒应取较早插入的 `r1`  | `LatestIsMax` 违例；`LatestAnswered`、历史两条通过                                                                      |
| `lastwritten-distinct` | 同上，另加 `CONSTRAINT DistinctFirstTwo`（前两条 reading 的 timestamp 必须不同），把最短轨迹逼到 timestamp 乱序 | `108 / 73`，4 状态：`Append r1(ts=2) → Append r2(ts=1) → QueryLatest`；`latest = r2`，但最大 timestamp 是 `r1`                                | `LatestIsMax` 违例，证明不只是 tie 方向问题                                                                             |
| `tie`                  | `QueryLatest` 在同 timestamp 时改取**最后插入**（`Pos` 降序，相当于 `rowid DESC`）                              | `48 / 46`，4 状态：`Append r1(ts=1) → Append r2(ts=1) → QueryLatest`；`latest = r2`，正确值是较早插入的 `r1`                                  | `LatestIsMax` 违例；`LatestAnswered` 与历史两条通过                                                                     |
| `insertion`            | `ListHistory` 改成直接返回插入序 `log`，不排序                                                                  | `57 / 55`，4 状态：`Append r1(ts=1) → Append r2(ts=2) → ListHistory`；`history = <<r1, r2>>`，而正确顺序是 `<<r2, r1>>`                       | `HistoryOrdered` 违例；`HistoryNoLoss`、latest 两条通过                                                                 |
| `drop`                 | `ListHistory` 丢掉第一条（`SubSeq(log, 2, Len(log))`）                                                          | `15 / 13`，3 状态：Append 一条后 ListHistory，`history = <<>>`、`historySnap = <<r1>>`                                                        | `HistoryNoLoss` 违例（15/13）；`HistoryOrdered` 也违例（217/197），说明丢行必然破坏顺序属性                             |

三个“必须”的方向都在上表：重复 create 被接受（`dupaccept`）、重复 create 静默
覆盖（`clobber`）、latest 取末条/同秒取最后（`lastwritten`、
`lastwritten-distinct`、`tie`）、历史乱序/丢行（`insertion`、`drop`）。每个变体只
改一处，仓库模型不变。

三个见证运行：

| 见证                     | 做法                                                                                  | TLC 结果                                                                                                                                                                                             |
| ------------------------ | ------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `create-witness`         | 在仓库模型副本加 `NoRejects == \A i \in TokenIDs: duplicates[i] = 0` 作为 `INVARIANT` | `Invariant NoRejects is violated`；`408 / 191`；5 状态 `Begin(t1,o1,1) → Begin(t1,o1,2) → Commit(1) 成功（wins=1）→ Commit(2) 拒绝（duplicates=1，owner/supply 不变）`，证明拒绝路径可达、不是空守卫 |
| `oracle-latest-witness`  | 加 `NeverAnswered == ~hasLatest` 作为 `INVARIANT`                                     | `Invariant NeverAnswered is violated`；`14 / 12`；3 状态 `Append r1 → QueryLatest`，`hasLatest = TRUE`、`latest = r1`                                                                                |
| `oracle-history-witness` | 加 `NeverListed == Len(historySnap) = 0` 作为 `INVARIANT`                             | `Invariant NeverListed is violated`；`15 / 13`；3 状态 `Append r1 → ListHistory`，`history = <<r1>>`、`historySnap = <<r1>>`                                                                         |

`-coverage 1` 在 `/tmp` 副本上运行（避免在仓库里留下统计文件），全部动作都被
执行过：

```text
Create:  <Init>: 1:1   <Begin>: 255:34720   <Commit>: 15120:34720
Oracle:  <Init>: 1:1   <AppendReading>: 534:534   <QueryLatest>: 198:1009   <ListHistory>: 276:1009
```

`Begin` 覆盖 255 个状态、`Commit` 覆盖 15,120 个状态；`QueryLatest`/`ListHistory`
分别出现在 198/276 个状态里，说明查询与重复 create 路径都参与了状态图搜索。

复现方式（变体文件在 `/tmp`，不提交）：

```bash
mkdir -p /tmp/formal-i4-i15/dupaccept
cp formal/tla/Create.tla formal/tla/Create.cfg /tmp/formal-i4-i15/dupaccept/
# 在 dupaccept/Create.tla 的 Commit 拒绝分支把
#   /\ UNCHANGED <<ownerOf, supplyOf, balances, wins>>
# 换成与接受分支相同的三个写入，并把 wins 改成 wins + 1；然后：
cd /tmp/formal-i4-i15/dupaccept
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -config Create.cfg Create.tla

# 其余变体同理：clobber 只删 wins 增量；lastwritten 把 QueryLatest 的
# MaxReading(log) 换成 log[Len(log)]；tie 换成 MaxReadingLastTie（同秒取
# Pos 最大）；insertion 把 history' = SortedReadings(log) 换成 history' = log；
# drop 换成 IF Len(log) <= 1 THEN <<>> ELSE SubSeq(log, 2, Len(log))。
```

`lastwritten-distinct` 需要额外在模块内定义
`DistinctFirstTwo == Len(log) < 2 \/ ts[log[1]] # ts[log[2]]`，并在 cfg 里加
`CONSTRAINT DistinctFirstTwo`；`create-witness` / `oracle-*-witness` 只需在副本
末尾追加一行不变量定义并改 cfg 的 `INVARIANT`。

## 6. 范围、假设与未覆盖

- **不是对 Go 代码的机械化证明。** TLA+ 模型是手工抽象，Go 实现没有被抽取或
  翻译验证；§2 给出每个动作对应的实现位置与原子性假设。TLC 在有限常量上有界
  穷举，归纳论证负责任意 id/reading 数，但论证本身是人工的。
- **有界常量。** Create：`TokenIDs = {t1,t2}`、`Actors = {o1,o2}`、
  `MaxSupply = 3`、`MaxAmount = 2`，共 8 次尝试（2×2×2），深度 17；Oracle：
  `Readings = {r1,r2,r3}`、`Timestamps = {1,2}`，3 条 reading 放进 2 个
  timestamp 必然出现 tie，且 TLC 还覆盖空/单条/两条/三条历史与乱序 timestamp。
  更大的 id 数/reading 数不会引入新的转移类型，但没有逐个枚举。
- **Create 的事务假设。** 模型把 `SaveToken` + `SetAccountBalance` 视为一个
  原子事务，依赖真实实现的 `BEGIN IMMEDIATE` 把写者串行化；不建模事务提交前
  崩溃、busy timeout、磁盘满、`ON CONFLICT` 之外的约束错误，也不建模多进程
  锁竞争。真实实现中这些失败会回滚，但模型没有证明回滚本身。
- **Create 的尝试参数。** 一次尝试在模型里是 `<<token id, owner, amount>>`
  三元组，有界宇宙中同一三元组只出现一次。归纳论证不依赖这个限制：参数完全
  相同的两个并发请求与参数不同的请求一样，只会有一个 `Commit` 通过
  `ownerOf[i] = {}` 守卫；有界枚举只是把有限个不同参数组合穷举出来。
- **Create 的服务层边界。** `ValidateTokenName`/`ValidateTokenSymbol`/
  `ValidateAmount`/`ValidateOwner`/decimals 校验、symbol 归一化、token id 的
  大小写规则都没有建模；模型把 id 当作不可变原子。`CreateToken` 在预检已经
  看到 token 时直接返回 `ErrTokenExists` 而不进入事务，这条路径不在模型里；
  它与模型中的拒绝分支产生相同的“零写入”结果，并发窗口由 Begin/Commit 建模。
- **Create 的其它操作。** mint/transfer/burn 的供应量守恒由 `Token.tla` 覆盖；
  本模型只关心创建，不重复建模创建后的余额变动，也不声称 token 删除（未实现）。
- **Oracle 只覆盖单 source。** 所有 reading 属于同一个 `source_id`；跨 source
  的 latest/历史互不影响（真实查询按 `source_id` 过滤），模型没有显式建模该
  过滤条件。`value`、`raw_response`、`block_height` 也不参与排序。
- **Oracle 的 reading id 与 rowid。** 模型假设每条 reading 的 id 互不相同，
  且隐式 `rowid` 在一次插入后稳定；服务层用带随机后缀的 `generateID()` 生成 id，
  正常写入路径满足这个假设。但 `SaveData` 使用 `INSERT OR REPLACE`：直接复用
  同一个 id 会删除旧行并插入新行，隐式 rowid 随之改变（在 modernc.org/sqlite
  上复现：同一 id 覆盖后 rowid 由 1 变为 3），同秒 tie 顺序因此可能变化；这条
  直接调用 repo 的写入路径不在 I15 模型内。SQLite 的隐式 rowid 也不是稳定的
  SQL 列：`VACUUM` 可能重编号没有 `INTEGER PRIMARY KEY` 的表，而本仓库备份
  使用 `VACUUM INTO`，所以跨备份/恢复的同秒 tie 顺序不在本模型保证范围内。
- **时钟与 timestamp。** 实现用 `time.Now().Unix()` 的秒级 timestamp，时钟精度
  粗、同秒很常见；模型显式覆盖 tie 和乱序 timestamp，但不建模时钟回拨、跨进程
  clock skew 或“未来时间”的写入。latest 始终定义为已存 timestamp 的最大值，
  不是 wall clock 的当前值。
- **SQL 语义与执行计划。** 模型假设 SQLite 返回 `ORDER BY timestamp DESC,
  rowid ASC` 的全序结果；`(source_id, timestamp DESC)` 索引不包含 rowid，但
  显式 ORDER BY 仍由 SQLite 保证顺序。查询计划、索引损坏、SQLite 版本差异不在
  模型内。
- **分页与并发。** `GetDataBySource` 的 `LIMIT/OFFSET` 分页、两次查询之间的
  新插入、并发读者/写者都没有建模；模型的一次 Query/List 是原子快照，也不
  声称跨多次分页的稳定分页。当前属性测试只覆盖单进程顺序写入后的全量读取。
- **不做 liveness 声明。** 两个模型都是安全状态机，没有公平性、没有“create
  最终成功”或“查询最终返回”的时序性质；任务不要求，也不声称。
- **不做认证性声明。** Create 模型不验证 owner 私钥（`Ed25519` 签名在服务层由
  调用者身份假设覆盖）；Oracle 模型不验证数据来源的可信度。

## 7. 剩余仅属性/回归覆盖的不变量

本轮只升级 I4、I15。I1–I3、I5–I14、I16、I18 此前已由阶段 4/6/7/10 的模型覆盖，
计数见 §2 表；仍未建模的条目保持阶段 7 的口径：

| 条目 | 不变量                                                | 状态                 | 证据                                           |
| ---- | ----------------------------------------------------- | -------------------- | ---------------------------------------------- |
| I17  | 私网/保留/翻译地址在保存、重定向、拨号时都被拒绝      | 属性（地址类）+ 回归 | `netguard` 属性测试 + fetcher 回归（阶段 6/7） |
| I19  | 记录 ID = f(seed, output)，verify 重算而不是信任 JSON | 属性                 | `TestRecordIDsAreDeterministicAndDerived`      |
| I20  | VRF 证明绑定 (pk, message, output)；换任一者失败      | 属性 + 旧版本反例    | VRF 属性测试 + 阶段 1 的旧版本复现             |
| I21  | 五个搜索面的结果/顺序 = LIKE oracle                   | 属性                 | 6 个 LIKE oracle 属性 + NUL 回归（阶段 6）     |
| I22  | FTS 索引与基表一致（增删改/替换/回填）                | 属性 + 回归          | 每表面维护/回填/误报测试（阶段 6）             |
| I23  | 迁移与自举创建的索引 schema 等价、可重复执行          | 回归                 | 000010–000012 up/down/up + 自举库接受测试      |

合计保持：**17 条模型证明（抽象）**（I1–I16 的 16 条 + I18，
其中 I4/I15 为本轮新增）、**5 条属性覆盖**（I17、I19–I22）、**1 条回归覆盖**
（I23），没有未说明的条目。I21–I23 仍是阶段 6 识别的搜索/索引/schema 性质，
本轮没有新增模型。

## 8. 门禁 11 验收

| 验收项                | 证据                                                                                                                                   | 结论 |
| --------------------- | -------------------------------------------------------------------------------------------------------------------------------------- | ---- |
| I4 有模型与归纳论证   | `Create.tla`：TLC 69,441 generated / 15,376 distinct；§4.1 四条陈述的归纳论证                                                          | 通过 |
| I4 并发交错           | 8 次尝试、Begin/Commit 全交错，深度 17；`TestTokenCreateIsWriteOnce`、`TestConcurrentTokenCreatesHaveOneWinner` 保持属性覆盖           | 通过 |
| I4 重复 create 零写入 | `NoClobberAfterReject`；`clobber` 变体 408/191 证明去掉拒绝分支的 UNCHANGED 会失效                                                     | 通过 |
| I15 有模型与归纳论证  | `Oracle.tla`：TLC 2,553 generated / 1,009 distinct；§4.2 四条陈述与查询快照论证                                                        | 通过 |
| I15 latest            | `LatestIsMax` + `LatestAnswered`；`lastwritten`（48/46）、`lastwritten-distinct`（108/73）、`tie`（48/46）分别抓末条写入与同秒反向顺序 | 通过 |
| I15 历史无丢失/重排   | `HistoryNoLoss` + `HistoryOrdered`；`insertion`（57/55）、`drop`（15/13）证明判别力                                                    | 通过 |
| 反例机制有效          | 六个变体全部以退出码 12 报违例；另有 3 个见证运行与 2 个 coverage 运行，计数见 §5                                                      | 通过 |
| 既有模型不回归        | `just formal` 11 个检查全绿、退出码 0、约 14–18s；原 9 个模型的 generated/distinct 与阶段 10 一致，`Token.tla` 未改                    | 通过 |
| 范围与未覆盖明确      | §6 逐条列出事务失败/崩溃、校验与 symbol 规则、单 source、reading id 复用与 rowid/VACUUM、时钟、SQL 计划、分页与并发                    | 通过 |
| 不改动他人范围        | 只改 `formal/`、`justfile`、本报告；没有改 Go 代码、其它质量文档或仓库历史；无 commit/push                                             | 通过 |

**门禁 11 判定：通过。** I4 从“属性”提升为“模型证明（抽象）+ 属性/回归”，
I15 同样升级，并明确保留 SQLite 事务/rowid、时钟、分页与并发查询四类残余风险。
模型文件、cfg 与运行配方已写入工作区；`tla2tools.jar` 仍不入库，下载方式见
[formal/README.md](../../formal/README.md)。

## 9. 精确复跑命令

```bash
cd /workspace/aurora

# 11 个模型（Create/Oracle 为第 10、11 个；Outbox 另含 PROPERTY Live）
TLA2TOOLS=/tmp/tla2tools.jar just formal

# 只跑两个新模型
java -cp /tmp/tla2tools.jar tlc2.TLC \
  -deadlock -config formal/tla/Create.cfg formal/tla/Create.tla
java -cp /tmp/tla2tools.jar tlc2.TLC \
  -deadlock -config formal/tla/Oracle.cfg formal/tla/Oracle.tla

# 动作覆盖（在副本上跑，避免在仓库里留下统计文件）
mkdir -p /tmp/formal-i4-i15/coverage-create /tmp/formal-i4-i15/coverage-oracle
cp formal/tla/Create.tla formal/tla/Create.cfg /tmp/formal-i4-i15/coverage-create/
cp formal/tla/Oracle.tla formal/tla/Oracle.cfg /tmp/formal-i4-i15/coverage-oracle/
cd /tmp/formal-i4-i15/coverage-create
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -coverage 1 -config Create.cfg Create.tla
cd /tmp/formal-i4-i15/coverage-oracle
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -coverage 1 -config Oracle.cfg Oracle.tla

# 反例/见证变体（各复制一份模型后改一处，见 §5）
for v in dupaccept clobber lastwritten tie insertion drop; do
  mkdir -p "/tmp/formal-i4-i15/$v"
  cp formal/tla/Create.tla formal/tla/Create.cfg \
     formal/tla/Oracle.tla formal/tla/Oracle.cfg "/tmp/formal-i4-i15/$v/"
done
cd /tmp/formal-i4-i15/dupaccept
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -config Create.cfg Create.tla
```
