# 阶段 15：I19 记录 ID 与 I24 批量导入等价的形式化建模

**日期：** 2026-12-12  
**基线：** `f7904bc5`（main；本轮只改 `formal/`、`justfile` 与本文档，未提交）  
**工具：** TLA+ / TLC 2.19（`tla2tools.jar` v1.7.4，Java 27.0.1.1）  
**模型目录：** [formal/](../../formal/README.md)  
**输入不变量：** [phase1-properties.md](phase1-properties.md) 的 I19；I24 见
[phase8-iteration.md](phase8-iteration.md) §2 与
[phase7-import.md](phase7-import.md)、[phase8-import-batch.md](phase8-import-batch.md)、
[phase9-import-parallel.md](phase9-import-parallel.md)  
**实现来源：** `internal/domain/lottery/entity.go` 的 `LotteryRecordID`、
`internal/app/lotteryapp/verify.go` 的 `VerifyRecord`、
`internal/app/lotteryapp/portability.go` 的 `ImportRecords` /
`importRecordsBatchWithWorkers` / `importBatchCommittedPrefix` /
`importBatchChunkEnd`、`internal/infra/sqlite/lottery.go` 的 `SaveBatch`；
`properties/lottery_property_test.go`、`properties/import_property_test.go`、
`internal/app/lotteryapp/portability_batch_test.go`、
`portability_parallel_test.go`、`internal/infra/sqlite/lottery_batch_test.go`  
**运行：** `TLA2TOOLS=/path/to/tla2tools.jar just formal`

## 1. 结论

1. **I19 与 I24 各有了一个专门的模型，`just formal` 从 14 个检查增加到 16 个。**
   新增 [formal/tla/RecordID.tla](../../formal/tla/RecordID.tla) /
   [RecordID.cfg](../../formal/tla/RecordID.cfg) 与
   [formal/tla/Import.tla](../../formal/tla/Import.tla) /
   [Import.cfg](../../formal/tla/Import.cfg)。TLC 有界穷举 RecordID 的
   **17,185 generated / 1,768 distinct states**（深度 8）、Import 的
   **1,944 generated / 1,020 distinct states**（深度 31），安全不变量无违例。
   2026-12-12 00:24:47 +08:00 起的一次完整运行中，16 个检查全部输出
   `Model checking completed. No error has been found.`，退出码 0，墙钟约
   18.35s。原 14 个模型的 generated/distinct 与阶段 14 报告逐项一致。
2. **I19 被拆成四条可分别检查的陈述。** 存储记录的 id = f(seed, output)；
   verify 重算 f 并**当且仅当**匹配时接受（拒绝也要求不匹配）；被改写的 id
   永不被接受/写入；同 id 的存储记录必是同一条记录。模型把
   `CreateLotteryRecord`（派生）、导入（外部提供 id）、复验（复制存储记录）、
   `TamperId`（改写序列化 id）、`VerifyRecord` 与写库拆成显式动作，并用
   `TrustInput` 开关复现“信任输入 id”的缺陷。
3. **I24 用两台独立状态机建模。** 一台是逐条导入的参考实现（Validate →
   verify → GetByID → Save），另一台是批处理路径（只读预检 → 按接受序分块 →
   `SaveBatch` 原子提交 → 首块失败全量重放 / 后续块失败后缀重放）。
   约定块大小 `ChunkSize = 2`，文档 14 条记录、6 条被预检接受，一次运行覆盖
   `clean` 与 `failing` 两种场景（后者让 id "w" 的每次 Save 都失败）。TLC
   因此自动探索**成功、首块失败、第二块失败、第三块失败**四类终点，不需要
   逐个人工写 cfg。
4. **I24 的关键情形都被状态图覆盖。** 首块失败从文档位置 0 全量重放（fixture
   特意让位置 0 就是一条 invalid，丢掉它就会发散）；后续块失败只重放
   `records[replayFrom:]`，其中失败写之后再次出现的重复 id 会被重试而不是按
   预检的 `exists` 结案。模型还证明了已提交块中的记录不会被后缀重放二次写入，
   且导入前已存在的行保持原内容。
5. **所有削弱变体都被 TLC 以退出码 12 抓到，并定位到单一子不变量。**
   `TrustInput = TRUE` 接受 `Import(s2,o1,id11)`（`F(s2,o1) = id21`），3 状态
   （160/142，深度 3）；把它继续写到库得到 4 状态反例（1,404/509）；
   `TamperId` 后再信任输入得到 4 状态反例（1,322/500）。Import 的
   `SkipLookupCheck = TRUE` 在 3 状态内覆盖已有行 x（9/9，深度 3）；
   `ReplayMode = "whole"` 在后续块失败后重复报告已提交前缀（2,977/1,555，
   深度 32，存储仍相等）；`ReplayMode = "none"` 在后续块失败后停止
   （752/412，深度 17，Imported 2 ≠ 6）；另用一个模型副本把首块重放起点改成
   第一条接受记录，丢掉位置 0 的拒绝（1,883/989，深度 30）。
6. **路径不是空守卫。** 见证运行分别证明：批处理全成功路径可达（54/40，
   深度 5）、首块全量重放可达（4/4，深度 2）、后续块后缀重放可达（10/10，
   深度 3）、后缀重放确实会重试失败写之后的重复 id（77/54，深度 5）、
   `TamperId → Verify(reject)` 可达（1,322/500，深度 4）。`-coverage 1` 显示
   RecordID 七个动作、Import 七个动作全部执行过（§5.4）。
7. **没有把模型结论冒充机械化证明。** RecordID 把 SHA-256 前缀抽象成有限域
   单射，Import 把真实 JSON/正则/VRF、块字节预算、并发预检与 SQLite 事务细节
   都放在模型外；模型是“转移系统 + 有界穷举 + 人工归纳论证”，不替代真实
   SQLite、JSON 与密码学测试（§6）。

## 2. 模型、结果与映射

### 2.1 十六个检查

`TLA2TOOLS=/tmp/tla2tools.jar just formal` 一次完整运行
（2026-12-12 00:24:47 起，退出码 0，16 条
`Model checking completed. No error has been found.`）。前 14 个模型的
generated/distinct 与阶段 14 报告一致：

| 模型                 | 常量（cfg）                                                              | TLC 结果（generated / distinct states） | 对应实现                                                                                                 |
| -------------------- | ------------------------------------------------------------------------ | --------------------------------------: | -------------------------------------------------------------------------------------------------------- |
| `Token.tla`          | 3 账户、初始 3、上限 6、单次 <= 2                                        |                               1366 / 84 | `domain/token/service_{mint,transfer,burn}.go`、`sqlite/token_balances.go`                               |
| `Nonce.tla`          | 2 身份、每身份 3 次 claim                                                |                                 25 / 16 | `infra/events/replay.go ClaimNextNonce`                                                                  |
| `Voting.tla`         | 2 voter、2 candidate、2 session                                          |                               837 / 361 | `app/votingapp`、`sqlite/voting*`、`session_vote_claims`                                                 |
| `Ledger.tla`         | 2 种 payload、最多 3 块                                                  |                                 15 / 15 | `infra/blockchain/{block,load}.go`                                                                       |
| `NFT.tla`            | 2 NFT、3 actor、操作上限 4                                               |                               953 / 289 | `domain/nft/service.go`、`sqlite/nft.go`                                                                 |
| `Allowance.tla`      | 3 actor、额度上限 2、金额上限 2                                          |                         1240030 / 19683 | `domain/token/service_approve.go`、`service_transfer.go`、`sqlite/token_approvals.go`                    |
| `Integrity.tla`      | 2 种 payload、最多 3 行（含 height 0）                                   |                               389 / 124 | `infra/blockchain/load.go`、`chain_verify.go VerifyIntegrity`                                            |
| `Outbox.tla`         | 3 个事件/操作、2 种捕获模式（2 个初始状态）                              |                              3065 / 820 | `infra/events/{transaction_bus,event_store,handlers,outbox}.go`；`domain/token/service_*.go`             |
| `Backup.tla`         | 2 个配置数据库（其中 1 个初始不存在）、归档内外各 1 个名字               |                               227 / 163 | `infra/backup/{restore,verify,service,files}.go`                                                         |
| `Create.tla`         | 2 个 token id、2 个 owner、上限 3、单次 <= 2                             |                           69441 / 15376 | `domain/token/service_queries.go CreateToken`、`infra/sqlite/token.go SaveToken`                         |
| `Oracle.tla`         | 3 条 reading、2 个 timestamp                                             |                             2553 / 1009 | `infra/sqlite/oracle.go`                                                                                 |
| `SSRF.tla`           | 6 个抽象 URL、4 个地址 + `noAddr`、1 个 trusted proxy、`MaxHops = 3`     |                            38293 / 5484 | `internal/netguard`、`domain/oracle`、`app/oracleapp`、`infra/http` 的 redirect/dial 路径                |
| `Index.tla`          | 2 条基表行、3 个 rowid、2 种 LOWER 文本、trigger/fix 两个开关            |                                285 / 29 | `search.go ensureFTSTable`、`lottery.go saveLotteryRecord`/`bulkSaveLotteryRecords`、`migrations/000010` |
| `Search.tla`         | 5 个抽象 term（普通/短词/稠密/NUL 假阳性/无命中）、`MaxProbe = 2`        |                                161 / 32 | `search.go searchTable.where`/`ftsCandidates`/`ftsQueryTerm`、`lottery.go ListMatching`                  |
| `RecordID.tla`（新） | 2 个 seed、2 个 output、4 个派生 id + 2 个伪造 id、`TrustInput` 开关     |                        **17185 / 1768** | `lottery/entity.go LotteryRecordID`、`lotteryapp/verify.go VerifyRecord`、`portability.go` 的导入校验    |
| `Import.tla`（新）   | 14 条记录、6 条接受、`ChunkSize = 2`、`clean`/`failing` 两场景、两个开关 |                         **1944 / 1020** | `lotteryapp/portability.go ImportRecords`/`importRecordsBatchWithWorkers`/`importBatchCommittedPrefix`   |

`Outbox.cfg` 仍同时检查 `INVARIANT Inv` 与 `PROPERTY Live`（只在一个模式非空）；
其余 15 个 cfg 只检查 `INVARIANT Inv`。复跑命令见 §9。

### 2.2 RecordID 的抽象对象

| 抽象                                            | 含义 / 代表值                                                                           |
| ----------------------------------------------- | --------------------------------------------------------------------------------------- |
| `Seeds = {"s1","s2"}` / `Outputs = {"o1","o2"}` | seed 与 VRF output 的有限宇宙；代表真实字符串与 32 字节输出                             |
| `DerivedIds = {"id11","id12","id21","id22"}`    | 派生 id 的有限宇宙，`F("s1","o1") = "id11"` … `F("s2","o2") = "id22"`                   |
| `ForgedIds = {"bad1","bad2"}` / `Ids`           | 派生 id 之外的伪造 id；`Ids = DerivedIds ∪ ForgedIds`                                   |
| `F(s, o)`                                       | 抽象的 `LotteryRecordID`：seed+output 的纯函数；`ASSUME` 固定它在有限域上单射（无碰撞） |
| `stored`                                        | 已通过验证并写库的记录集合（seed/out/id 三元组）                                        |
| `cand` / `hasCand`                              | 当前待验证记录（擦除式候选槽）及其是否存在；导入的序列化记录或存储记录的副本            |
| `verdict`                                       | verify 对 `cand` 的结论：`none` / `accept` / `reject`                                   |
| `mutated`                                       | `cand` 的 id 在加载后被 `TamperId` 改写过                                               |
| `TrustInput`                                    | 缺陷开关：`TRUE` 时 verify 信任 `cand.id`，对应“verify 不重算、信任 JSON”的实现形态     |

`CandSpace` 是 `Seeds × Outputs × Ids` 的 24 个记录形状；`Create` 只能写入
派生的 4 条、`StoreAccepted` 只能写入 verify 接受的候选，因此正常配置下
`stored` 的可达子集最多 16 个。

### 2.3 RecordID 的动作与实现映射

| 模型动作           | 实现位置                                                                                                            | 语义与原子性假设                                                                  |
| ------------------ | ------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------- |
| `Init`             | 空存储、无候选                                                                                                      | 从“没有记录、没有待验证输入”开始                                                  |
| `Create(s, o)`     | `lottery.CreateLotteryRecord` → `LotteryRecordID(seed, output)`                                                     | 记录 id 由 draw 自身派生；同一 (seed, output) 不重复写                            |
| `Import(s, o, id)` | `ImportRecords` 的 `json.Unmarshal` 记录：id 来自不受信任的文档                                                     | 序列化 id 原样进入候选；`hasCand = FALSE` 时才能装入下一条                        |
| `CopyStored(r)`    | `lotteryapp.VerifyInput` → `resolveRecord` → `GetByID`：把已存储记录取出复验                                        | 候选是存储记录的值副本；存储行本身不被此模型改动                                  |
| `TamperId(bad)`    | “篡改导入文件/复验输入里的 id”，I19 所防的输入侧改写                                                                | `bad ≠ cand.id` 且 `bad ≠ F(cand.seed, cand.out)`：改后的 id 一定不是派生 id      |
| `Verify`           | `lotteryapp.VerifyRecord` 的 `record.ID != lottery.LotteryRecordID(record.Seed, vrfOutputBytes)`（`verify.go:150`） | 重算 `F`；`TrustInput = FALSE` 时 `accept ⇔ id = F(seed, out)`；`TRUE` 时总接受   |
| `StoreAccepted`    | `ImportRecords` 的 `repo.Save` / 批量事务里的 `SaveBatch`；只有 `IntegrityOK` 的记录才走到这里                      | `verdict = accept` 且该记录尚未在存储中；写入即持久                               |
| `Dismiss`          | 处理完一条记录后继续下一条（拒绝的记录不入库；已入库的导入/复验记录释放候选）                                       | `verdict = reject` 或 `cand ∈ stored`；保证“接受但未入库”不会静默消失成下一条记录 |

### 2.4 Import 的抽象对象与 fixture

模型状态由两台机器组成，互不共享：

| 机器         | 变量                                                             | 含义                                                                                                     |
| ------------ | ---------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------- |
| 逐条参考路径 | `seqPos` / `seqStore` / `seqImported` / `seqRejected`            | `ImportRecords` 的 per-record 循环；每个动作处理一个文档位置，结果即 ImportResult 的 Imported 与拒绝序列 |
| 批处理路径   | `mode` / `acceptedNext` / `replayFrom` / `replayPos`             | 预检后的分块提交与失败回退：`batch`（提交循环）→ `replay`（重放）→ `done`                                |
| 批处理存储   | `batchStore` / `batchCounts` / `batchImported` / `batchRejected` | id 的三态（absent/initial/imported）、Save 次数、Imported 与拒绝序列                                     |
| 场景         | `scenario ∈ {"clean","failing"}`                                 | `failing` 时 `WriteFails(scenario) = {"w"}`，id "w" 的每次 Save 都失败；`clean` 时无固有写失败           |

文档 fixture（14 条记录，`DocLen = 14`，位置 0 起）：

| 位置 | class     | id           | 预检决定（shipped） | clean 的逐条结果 | failing 的逐条结果         |
| ---: | --------- | ------------ | ------------------- | ---------------- | -------------------------- |
|    0 | `invalid` | `"badshape"` | `invalid`           | 拒绝 invalid     | 拒绝 invalid               |
|    1 | `valid`   | `"a"`        | accepted            | 写入 a           | 写入 a                     |
|    2 | `invalid` | `"badshape"` | `invalid`           | 拒绝 invalid     | 拒绝 invalid               |
|    3 | `valid`   | `"b"`        | accepted            | 写入 b           | 写入 b                     |
|    4 | `valid`   | `"a"`        | `exists`（重复 1）  | 拒绝 exists      | 拒绝 exists                |
|    5 | `valid`   | `"x"`        | `exists`（已存在）  | 拒绝 exists      | 拒绝 exists                |
|    6 | `proof`   | `"badproof"` | `proof`             | 拒绝 proof       | 拒绝 proof                 |
|    7 | `valid`   | `"c"`        | accepted            | 写入 c           | 写入 c                     |
|    8 | `valid`   | `"d"`        | accepted            | 写入 d           | 写入 d                     |
|    9 | `valid`   | `"c"`        | `exists`（重复 7）  | 拒绝 exists      | 拒绝 exists                |
|   10 | `read`    | `"r"`        | `read`              | 拒绝 read        | 拒绝 read                  |
|   11 | `valid`   | `"w"`        | accepted            | 写入 w           | 拒绝 write（Save 失败）    |
|   12 | `valid`   | `"w"`        | `exists`（重复 11） | 拒绝 exists      | 拒绝 write（失败写后重试） |
|   13 | `valid`   | `"e"`        | accepted            | 写入 e           | 写入 e                     |

预检接受序 = `<<1, 3, 7, 8, 11, 13>>`，按 `ChunkSize = 2` 分成三块：
`[1,3]`、`[7,8]`、`[11,13]`。位置 0 是拒绝，所以首块失败必须从文档位置 0
重放，否则会丢掉首条接受记录之前的拒绝（§5.2 的 `first-chunk-suffix` 变体）。
第三块含 id "w"，`failing` 场景下 `SaveBatch` 必然失败；`clean` 场景下它可以
提交，也可以因为事务性原因（锁/I/O）失败。前两块在两种场景下都可能成功提交或
无故失败，所以 TLC 覆盖的失败点包括块 1、块 2、块 3 以及“无失败”。

逐条参考路径的最终结果（shipped 文档）：

- `clean`：Imported 6（a,b,c,d,w,e）；拒绝 `<<0 invalid, 2 invalid, 4 exists,
  5 exists, 6 proof, 9 exists, 10 read, 12 exists>>`。
- `failing`：Imported 5（a,b,c,d,e）；拒绝 `<<0 invalid, 2 invalid, 4 exists,
  5 exists, 6 proof, 9 exists, 10 read, 11 write, 12 write>>`，其中位置 12 是
  失败写之后被重试的重复 id。

### 2.5 Import 的动作与实现映射

| 模型动作                       | 实现位置                                                                                   | 语义与原子性假设                                                                                                          |
| ------------------------------ | ------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------- |
| `Init`                         | `ImportRecords` 开始：解码后的文档、预检结果、初始库                                       | 预检是只读的常量函数 `Pre`；两台机器从同一初始库出发                                                                      |
| `BatchCommit`                  | `importRecordsBatchWithWorkers` 的提交循环 + `SaveBatch`（`sqlite/lottery.go:194`）        | 一个块是一个事务；块内没有写失败 id 时才能提交；提交把块的 id 记为 imported、计 Save 次数、Imported += 块内接受数         |
| `BatchFailFirst`               | 首块失败分支：`return ImportResult{Total: len(records)}, 0, false`（`portability.go:557`） | 未提交任何块；丢弃全部预检拒绝，`replayFrom = 0`，从头重放整份文档                                                        |
| `BatchFailLater`               | 后续块失败：`importBatchCommittedPrefix` + `records[replayFrom:]`（`portability.go:583`）  | 保留已提交块的 Imported 与 `pos < replayFrom` 的拒绝；`replayFrom = accepted[acceptedNext]`（失败块第一条接受记录的位置） |
| `ReplayStep(pos)`              | `ImportRecords` 的 per-record 循环作用于 `records[replayFrom:]`                            | 与逐条参考路径相同的 Validate/verify/GetByID/Save 决策；失败写之后的重复 id 在此被重试                                    |
| `BatchFinish` / `ReplayFinish` | 提交循环结束 / 后缀重放结束，返回结果                                                      | 进入 `done`；此后不变量比较批处理与逐条路径的最终结果                                                                     |
| `SeqStep(pos)`                 | 逐条参考循环本体（`ImportRecords` 的 `for offset, record := range records[start:]`）       | 每个动作一个文档位置；`invalid`/`proof`/`read`/`exists`/`write`/accepted 六种结果                                         |

`SaveBatch` 的 all-or-nothing 契约由 `internal/infra/sqlite/lottery_batch_test.go`
的 `TestSaveBatchRollsBackOnWriteError` 与 `TestSaveBatchUsesCallerTransaction`
锁定；模型把它当成一个不可分割的原子步骤。块内的写失败 id 使提交被禁用，
模拟“包含固有 Save 错误的块不可能提交”。

### 2.6 真实实现中的对应语句

- **记录 ID**：`lottery/entity.go:191` 的 `LotteryRecordID` 取
  SHA-256(seed || output) 的十六进制前 16 位；`CreateLotteryRecord` 用它填
  `ID`。`lotteryapp/verify.go:150` 的
  `record.ID != lottery.LotteryRecordID(record.Seed, vrfOutputBytes)` 是
  VerifyRecord 的 ID 检查，导入路径对每条记录都会走到它。
- **导入**：`ImportRecords`（`portability.go:426`）先解码文档（畸形 JSON 是
  硬错误），再探测 `batchWriter` 能力；有 `SaveBatch` 时走
  `importRecordsBatchWithWorkers`（`:512`），否则（以及批处理失败后）走逐条
  循环。批处理预检只做 `Validate` 与 `VerifyRecord` 两个纯检查（可并行，
  `importPrecheckWorkers` 在 64 条以上启用最多 16 个 worker），
  `GetByID`/`Save` 仍在文档序上串行。
- **块边界**：`importBatchChunkEnd`（`:600`）同时受
  `importBatchChunkSize = 512` 与 `importBatchChunkIndexBytes = 1 MiB` 约束；
  模型只保留“接受序 + 块大小”。
- **失败回退**：首块失败时 `ImportResult{Total}` 重置并从 0 重放；后续块失败时
  `importBatchCommittedPrefix` 只保留 `Index < startIndex` 的拒绝与
  `Imported = committed`，`replayFrom` 是失败块第一条接受记录在文档中的位置。
  `portability_batch_test.go` 的
  `TestImportRecordsBatchFailureReplaysOnlyUncommittedSuffix` 用
  `importBatchChunkSize = 512` 构造了两块并在第二块注入失败，断言 Imported
  513、拒绝位置 `[0,513,514,515,516]`、已提交记录只写一次；模型是该测试的
  抽象版本。

## 3. I19 与 I24 的精确状态

### 3.1 升级前后

| 项目     | 阶段 1 / 8 / 14 时点                                   | 本轮之后                                                                                     |
| -------- | ------------------------------------------------------ | -------------------------------------------------------------------------------------------- |
| I19 陈述 | 记录 ID = f(seed, output)，verify 重算而非信任 JSON    | 同左，另明确“存储 id 必须派生”“accept ⇔ 匹配”“改写 id 不被接受/写入”“同 id 唯一”             |
| I19 覆盖 | 属性（`TestRecordIDsAreDeterministicAndDerived`）      | **模型（抽象）+ 属性**：`RecordID.tla`（17,185/1,768）+ 信任输入反例；属性测试继续保留       |
| I24 陈述 | 批处理导入与逐条导入的结果、拒绝原因与存储状态等价     | 同左，另明确“每条记录的六类结果”“首块失败全量重放 / 后续块失败后缀重放”“无重复写/覆盖已有行” |
| I24 覆盖 | 属性 + 回归（批处理/逐条对比、块失败后缀重放、SQLite） | **模型（抽象）+ 属性/回归**：`Import.tla`（1,944/1,020）+ 四个反例；原有测试继续保留         |
| 结论强度 | 具体实现路径的生成输入测试                             | 有界穷举 + 人工归纳；**不**代替真实 JSON/SQLite/并发与 VRF 的测试                            |

### 3.2 I19 的子项

| 子项（模型不变量）      | 精确陈述                                                                                                              | 模型检查                |
| ----------------------- | --------------------------------------------------------------------------------------------------------------------- | ----------------------- |
| `StoredIdDerived`       | 每条已存储记录的 id = `F(seed, output)`；外部提供或被改写的 id 从未进入存储                                           | `StoredIdDerived`       |
| `VerifyAcceptsIffMatch` | 有候选时：verdict = accept ⇒ id 匹配；verdict = reject ⇒ id 不匹配。两个方向都检查，不是“接受的一定匹配”这种单边弱化  | `VerifyAcceptsIffMatch` |
| `TamperedRejected`      | `mutated = TRUE` 的候选永不被接受，也不会出现在存储中                                                                 | `TamperedRejected`      |
| `StoredIdUnique`        | 存储中 id 相同的两条记录必是同一条记录（`F` 在有限域上单射，写路径不产生同 id 不同内容的行）                          | `StoredIdUnique`        |
| `TypeOK`                | 存储是记录形状的子集；候选在形状宇宙内；verdict/mutated 与 `hasCand` 一致（无候选时 verdict = none、mutated = FALSE） | `TypeOK`                |

“创建时派生”不单独列为不变量：`Create` 动作没有 id 参数，写入值只能由
`F(s,o)` 构造，所以它由转移系统结构保证；需要检查的是外部输入（`Import`）
与被改写的副本（`TamperId`）不会绕过同一等式。

### 3.3 I24 的子项

| 子项（模型不变量）        | 精确陈述                                                                                                                      | 模型检查                  |
| ------------------------- | ----------------------------------------------------------------------------------------------------------------------------- | ------------------------- |
| `ResultMatchesSequential` | 两台机器都完成后：Imported 相等，拒绝序列**完全相等**（位置与原因，按文档序）                                                 | `ResultMatchesSequential` |
| `StoredMatchesSequential` | 两台机器都完成后：`batchStore = seqStore`（含导入前已存在的行）                                                               | `StoredMatchesSequential` |
| `NoDoubleWrite`           | 批处理路径对任意 id 的 Save 次数 ≤ 1；已提交前缀与后缀重放是写不相交的两个集合                                                | `NoDoubleWrite`           |
| `ExistingRowsPreserved`   | 导入前已存在的 id 一直保持 `initial`，导入永不覆盖已有行（真实 `Save` 是 `INSERT OR REPLACE`，靠 GetByID 的 exists 检查拦住） | `ExistingRowsPreserved`   |
| `TypeOK`                  | 两台机器的位置/计数器在边界内；`batchStore`/`seqStore` 是 id 到三态的函数；拒绝序列由合法位置与五类原因组成                   | `TypeOK`                  |

`ImportResult.Total` 在实现里恒等于文档长度，模型把它当作常量而不作为状态；
`Rejections` 的“位置 + 原因”序列是实际被比较的对象。

### 3.4 口径说明：为什么结果等式与存储等式都要保留

`ReplayMode = "whole"` 的实测显示：后续块失败后从头重放整份文档，**最终
存储仍然正确**（已提交记录在重放时被 GetByID 判为 exists，不会二次写），但
拒绝序列会把已提交前缀再报告一遍——`StoredMatchesSequential` 单独运行通过
（2,988/1,560），`ResultMatchesSequential` 违例（2,977/1,555）。同样，
首块重放起点从 0 改成第一条接受记录时，存储完全不变（1,886/990 通过），
只有“位置 0 的 invalid 消失”被结果等式抓到（1,883/989）。

反过来，`ReplayMode = "none"` 两者都违例（752/412）：既少 Imported，也少
存储行。`SkipLookupCheck` 还额外违反 `ExistingRowsPreserved`（9/9）。因此
I24 需要“结果等式 + 存储等式 + 无重复写/覆盖”三者合取：结果等式抓账目
漂移，存储等式抓漏写/多写，`ExistingRowsPreserved` 抓覆盖已有行。只留一条
就会漏掉真实缺陷形态。`NoDoubleWrite` 在 `whole`/`none` 变体上仍通过：
整份重放不会真的再 Save 已提交记录，缺后缀也不是重复写——这条不变量防的
是“提交前缀被后缀重放再次写入”的另一类实现错误，不能用结果等式代替。

## 4. 归纳论证（模型层证明）

以下论证对任意文档长度/块大小成立；TLC 只在 cfg 的 14 条记录、块 2、两种
场景上穷举同一组转移，两者独立。

### 4.1 RecordID：每次写入都保持 I19

变量含义：`stored` 是已入库记录；`cand` 是当前候选；`verdict` 是 verify
结论；`mutated` 记录候选 id 是否被改写过。

- **`StoredIdDerived`。** 初始为空。`Create(s,o)` 写入
  `[seed=s, out=o, id=F(s,o)]`，等式成立。`StoreAccepted` 要求
  `verdict = accept`；正常配置下 `Verify` 的 accept 分支当且仅当
  `cand.id = F(cand.seed, cand.out)` 才可达，因此新写入的记录也满足等式。
  `TamperId` 只改候选不改存储；`Dismiss` 不改存储。所以存储中的每条记录
  始终保持等式。
- **`VerifyAcceptsIffMatch`。** `Verify` 在 `TrustInput = FALSE` 时把
  verdict 定义为 `IF cand.id = F(cand.seed, cand.out) THEN "accept" ELSE
  "reject"`，两个方向同时成立。`TamperId` 的守卫强制 `bad ≠
  F(cand.seed, cand.out)`，所以被改写的候选一旦 Verify 必然 reject；在
  Verify 之前 `verdict = "none"`，两式仍成立（前件为假）。
- **`TamperedRejected`。** `TamperId` 之后候选 id 一定不匹配；正常 verify
  只能给 reject，`StoreAccepted` 要求 accept 而不可达。`Dismiss` 可以释放
  被拒绝的候选，但不会把它写进存储。
- **`StoredIdUnique`。** 存储只由 `Create` 与 `StoreAccepted` 扩展；前者
  不会重复写同一 (seed,output)，后者要求 `cand ∉ stored`。正常配置下所有
  存储记录的 id 都等于 `F(seed,out)`，而 `ASSUME` 固定 F 在有限域上单射，
  所以同 id 必同记录。
- **`TrustInput = TRUE` 打破的正是 Verify 前提。** `Verify` 无条件 accept，
  于是 `Import(s2,o1,id11)`（`F(s2,o1)=id21`）在 3 个状态内让
  `VerifyAcceptsIffMatch` 失败；再 `StoreAccepted` 就让 `StoredIdDerived`
  失败（4 状态）。模型没有额外假设去阻止这条分支，而是让 TLC 找到它。

### 4.2 Import：块失败回退后的最终状态等于逐条路径

记文档位置 `i` 的逐条决策为 `S(i, store)`（invalid/proof/read/exists/write/
accepted 六种），批处理预检结果为 `P(i)`（invalid/proof/read/exists/accepted）。
初始库为 `S0 = InitialStore`（id "x" 为 initial，其余 absent）。

- **预检与逐条在“写之前”一致。** 对任意位置 i，若 `P(i) ≠ accepted`，则
  `P(i)` 的决定与 `S(i, ·)` 相同：invalid/proof/read 只看记录本身；exists
  检查的顺序（seen 重复先于 GetByID）与逐条路径“先保存前一条、后一条再
  GetByID”一致——第一次出现的已存在 id 被 GetByID 判 exists；文档内第一次
  出现的重复 id 在批处理由 seen 判 exists，在逐条路径由前一条已入库判
  exists。
- **已提交前缀 = 逐条路径在 replayFrom 之前的存储。** 批处理块提交要求块内
  没有写失败 id；`SaveBatch` 的 all-or-nothing 契约保证一个块要么全部写入、
  要么全部不写。提交按接受序进行，因此块 `1..k-1` 的接受位置恰好是
  `accepted` 列表中位于 `replayFrom` 之前的那些位置；逐条路径按文档序处理，
  这些位置的 accepted 记录全部 Save 成功（没有写失败 id、没有 exists、没有
  read/invalid/proof 拦截），存入的 id 集合相同。又因为预检拒绝和逐条拒绝
  在 `pos < replayFrom` 上一致，`importBatchCommittedPrefix` 保留的
  `Imported` 与拒绝列表正是逐条路径在该点的账目。
- **后缀重放 = 逐条路径的剩余部分。** 失败块及其后的文档位置从
  `replayFrom` 开始被逐条决策覆盖；批处理的 `batchStore` 在重放起点与
  逐条路径在 `replayFrom` 的存储相等（上一条），之后每一步两个转移的决策
  函数相同（都调用 `S(i, store)`），由对位置数的归纳，最终 Imported、拒绝
  序列与存储都相等。失败写没有入库，所以失败写之后再次出现的重复 id 在
  重放里按“id 不在 store”重新尝试 Save——这正是
  `TestImportRecordsBatchFailureReplaysOnlyUncommittedSuffix` 锁定的行为。
- **首块失败。** 已提交数为 0，`ImportResult{Total}` 重置，`replayFrom = 0`；
  对整份文档应用上一条，结果等于从 `S0` 出发的逐条路径。fixture 的位置 0
  是 invalid，因此“从 0 重放”与“从第一条接受记录（位置 1）重放”在这一步
  可区分（§5.2）。
- **失败点覆盖。** 每个块的 `BatchFailFirst`/`BatchFailLater` 在提交前后都
  可触发（事务可能因记录外的原因失败），块内含写失败 id 时提交被禁用；
  因此对块 1/2/3 的每一种失败位置，TLC 都从同一初始状态走到“批处理完成后
  与逐条相同”或找到反例。`clean` 场景额外覆盖全成功路径；`failing` 场景
  覆盖“最后一块必然失败”的确定性后缀重放。
- **无重复写/覆盖。** 提交前缀写入的 id 互不相同（预检 seen 去重 + 块内
  接受序唯一）；后缀重放只在 `batchStore[id] = "absent"` 时 Save，所以不会
  重写前缀或已有行。`ExistingRowsPreserved` 在正常配置下由预检的
  GetByID/exists 检查保证；`SkipLookupCheck = TRUE` 删掉该检查后，块提交
  会把已存在的 x 写成 imported，模型立即违例。

## 5. 反例与见证（检查器有效性验证）

所有削弱变体都在 `/tmp/formal-i19-i24/<variant>/` 下复制模型，只改一处；
仓库中的 `.tla`/`.cfg` 不变。组合 `Inv` 的违例退出码是 12；为定位具体子项，
另用只含单条不变量的 cfg 复跑。

### 5.1 RecordID 变体

| 变体                 | 破坏方式                          | TLC 结果                                                                                                                          |
| -------------------- | --------------------------------- | --------------------------------------------------------------------------------------------------------------------------------- |
| `trust-input`        | cfg `TrustInput = TRUE`           | `160 / 142`，深度 3：`Import(s2,o1,id11)` → `Verify` 得 `accept`；`F(s2,o1)=id21`，`VerifyAcceptsIffMatch` 违例                   |
| `trust-input-stored` | 同上，cfg 只查 `StoredIdDerived`  | `1404 / 509`，深度 4：再加 `StoreAccepted`，`stored = {[id=id11, seed=s2, out=o1]}`，`StoredIdDerived` 违例                       |
| `trust-input-tamper` | 同上，cfg 只查 `TamperedRejected` | `1322 / 500`，深度 4：`Import(s1,o1,id11)` → `TamperId(id12)` → `Verify` 得 `accept`（`mutated = TRUE`），`TamperedRejected` 违例 |
| `trust-input-unique` | 同上，cfg 只查 `StoredIdUnique`   | `2293 / 754`：信任输入让同 id 的两条不同记录进入存储，`StoredIdUnique` 违例                                                       |
| 正常配置的单不变量   | `TrustInput = FALSE`              | `StoredIdDerived` / `VerifyAcceptsIffMatch` / `TamperedRejected` / `StoredIdUnique` 各自 `17185 / 1768` 通过                      |

### 5.2 Import 变体

| 变体                        | 破坏方式                                                                                        | TLC 结果                                                                                                                                                                                                                                                             |
| --------------------------- | ----------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `import-skip-lookup`        | cfg `SkipLookupCheck = TRUE`（批处理预检不调 GetByID）                                          | `9 / 9`，深度 3：`clean` 下先提交 `[1,3]` 再提交 `[5,7]`，位置 5 的 id "x" 被写成 imported（`batchStore[x]="imported"`、`seqStore[x]="initial"`）；`ExistingRowsPreserved` 违例（9/9），`ResultMatchesSequential` / `StoredMatchesSequential` 也违例（各 2001/1060） |
| `import-replay-whole`       | cfg `ReplayMode = "whole"`（后续块失败后从 0 重放整份文档）                                     | `2977 / 1555`，深度 32：`clean` 下块 1 提交、块 2 触发事务性失败（`acceptedNext=2`），`replayFrom=0`；完成后 `Imported 6 = 6`、存储相等，但拒绝序列 15 条（前缀 `0,2,4,5,6` 被重复）≠ 逐条 8 条。`StoredMatchesSequential` 单独运行通过（2988/1560）                 |
| `import-replay-none`        | cfg `ReplayMode = "none"`（后续块失败后不重放后缀）                                             | `752 / 412`，深度 17：`clean` 下提交块 1、在 `acceptedNext=2` 失败后直接 done；`batchImported=2` ≠ 逐条 6，存储缺 c,d,w,e，拒绝 5 条 ≠ 8 条；结果与存储等式都违例（752/412），`NoDoubleWrite` 通过（1248/660）                                                       |
| `import-first-chunk-suffix` | 模型副本把 `BatchFailFirst` 的 `replayFrom` 从 0 改成 `Pre.accepted[1]`（只重放首条接受记录起） | `1883 / 989`，深度 30：首块失败从位置 1 重放；`Imported 6 = 6`、存储相等，但位置 0 的 `invalid` 拒绝消失（7 条 ≠ 8 条）；`ResultMatchesSequential` 违例，`StoredMatchesSequential` 通过（1886/990）                                                                  |

`import-skip-lookup` 组合 `Inv` 的 9 个状态轨迹：`Init(clean)` →
`BatchCommit([1,3])` → `BatchCommit([5,7])`，第三态即覆盖 x，TLC 在该状态
报 `ExistingRowsPreserved` 违例；不需要走到完成态。`import-replay-whole` 的
15 条拒绝序列为
`<<0,2,4,5,6, 0,1,2,3,4,5,6,9,10,12>>`（原因依次 invalid/invalid/exists/
exists/proof，然后整份文档重放产生 extra 0 invalid、1 exists、2 invalid、
3 exists、4 exists、5 exists、6 proof、9 exists、10 read、12 exists）。

### 5.3 见证（路径不是空守卫）

| 见证                             | 做法（模型副本追加 `Witness`）                                                    | TLC 结果                                                                                                              |
| -------------------------------- | --------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------- |
| `recordid-witness-tamper-reject` | `Witness == (mutated /\ verdict = "reject") => FALSE`                             | `1322 / 500`，深度 4：`Import(s1,o1,id11)` → `TamperId(id12)` → `Verify` 得 `reject`，证明正常模型确实拒绝改写 id     |
| `import-witness-success`         | `Witness == (mode = "done" /\ acceptedNext = AcceptedLen) => FALSE`               | `54 / 40`，深度 5：`clean` 下三个块全部提交，证明批处理成功路径可达                                                   |
| `import-witness-first`           | `Witness == (mode = "replay" /\ replayFrom = 0) => FALSE`                         | `4 / 4`，深度 2：`clean` 下首块失败 → 从文档位置 0 全量重放                                                           |
| `import-witness-suffix`          | `Witness == (mode = "replay" /\ replayFrom > 0) => FALSE`                         | `10 / 10`，深度 3：后续块失败 → 从失败块第一条接受记录重放后缀                                                        |
| `import-witness-retry`           | `Witness == (mode = "replay" /\ scenario = "failing" /\ replayPos = 12) => FALSE` | `77 / 54`，深度 5：`failing` 下重放已处理完位置 11 的失败写，正停在位置 12 的重复 id 上，证明“失败写之后重试”路径可达 |

### 5.4 动作覆盖（`-coverage 1`，在 `/tmp` 副本上跑）

```text
RecordID: <Init>: 1:1   <Create>: 15:3524   <Import>: 384:8640   <TamperId>: 320:2880
           <Verify>: 704:704   <StoreAccepted>: 0:32   <Dismiss>: 344:672
Import:   <Init>: 2:2   <BatchCommit>: 5:75   <BatchFailFirst>: 2:30   <BatchFailLater>: 4:60
           <ReplayStep>: 48:720   <BatchFinish>: 1:15   <ReplayFinish>: 6:90   <SeqStep>: 952:952
```

覆盖格式是 `该动作首次生成的不同状态数 : 动作执行次数`。RecordID 的
`15+384+320+704+0+344 = 1767` 加上初始状态 1 正好等于 1,768 distinct；
Import 的 `5+2+4+48+1+6+952 = 1018` 加上 2 个初始状态正好等于 1,020。
`StoreAccepted` 执行 32 次但没有首次生成新状态，因为它写入的派生记录都能由
`Create` 到达（且正常配置下写入值与 Create 相同）；这说明它不是空动作，而是
被 Create 覆盖了状态。`SeqStep` 的 952 个新状态来自两台机器的交错自由
（任何文档位置都能与批处理任意阶段组合）。

### 5.5 复现方式（变体文件在 `/tmp`，不提交）

```bash
BASE=/tmp/formal-i19-i24
mkdir -p "$BASE"
cp formal/tla/RecordID.tla formal/tla/RecordID.cfg "$BASE/"

# 信任输入：TrustInput = TRUE
mkdir -p "$BASE/trust-input"
cp /workspace/aurora/formal/tla/RecordID.tla "$BASE/trust-input/"
sed 's/TrustInput = FALSE/TrustInput = TRUE/' formal/tla/RecordID.cfg > "$BASE/trust-input/RecordID.cfg"
cd "$BASE/trust-input"
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -config RecordID.cfg RecordID.tla
cd /workspace/aurora

# Import 三个 cfg 开关
for v in skip-lookup replay-whole replay-none; do mkdir -p "$BASE/$v"; cp formal/tla/Import.tla "$BASE/$v/"; done
sed 's/SkipLookupCheck = FALSE/SkipLookupCheck = TRUE/' formal/tla/Import.cfg > "$BASE/skip-lookup/Import.cfg"
sed 's/ReplayMode = "suffix"/ReplayMode = "whole"/' formal/tla/Import.cfg > "$BASE/replay-whole/Import.cfg"
sed 's/ReplayMode = "suffix"/ReplayMode = "none"/' formal/tla/Import.cfg > "$BASE/replay-none/Import.cfg"
for v in skip-lookup replay-whole replay-none; do
  ( cd "$BASE/$v" && java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -config Import.cfg Import.tla )
done

# 首块重放起点：改模型副本里 BatchFailFirst 的 replayFrom/replayPos
mkdir -p "$BASE/first-chunk-suffix"
cp formal/tla/Import.tla formal/tla/Import.cfg "$BASE/first-chunk-suffix/"
sed -i "s/replayFrom' = 0/replayFrom' = Pre.accepted[1]/; s/replayPos' = 0/replayPos' = Pre.accepted[1]/" \
  "$BASE/first-chunk-suffix/Import.tla"
cd "$BASE/first-chunk-suffix"
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -config Import.cfg Import.tla
```

单不变量归属运行：把副本 cfg 的 `INVARIANT Inv` 改成
`INVARIANT ExistingRowsPreserved`（或 `ResultMatchesSequential` /
`StoredMatchesSequential` / `NoDoubleWrite` / `TrustInput` 变体的对应子项）。
见证运行：在模型副本末尾、`====` 之前追加一行 `Witness == ...`，把 cfg 的
`INVARIANT` 指向 `Witness`。

## 6. 范围、假设与未覆盖

- **不是对 Go 代码的机械化证明。** 两个模型都是手工抽象，Go 实现没有被抽取
  或翻译验证；§2 的映射表给出每个动作对应的实现位置与原子性假设。TLC 在
  有限常量上有界穷举，归纳论证（§4）负责任意文档长度/块大小，但论证本身是
  人工的。
- **RecordID 的哈希抽象。** `F` 是有限域上的单射，模型**不**建模 SHA-256 的
  16 位 hex 前缀、输出截断、抗碰撞性、seed/output 的字节编码、十六进制解码与
  错误处理。真实实现里 `LotteryRecordID` 是 SHA-256(seed||output) 的前 16
  个 hex 字符；碰撞概率与长度/hex 校验由密码学假设与
  `TestRecordIDsAreDeterministicAndDerived` 覆盖，不由本模型证明。
- **RecordID 的“篡改”边界。** `TamperId` 改的是**待验证副本**（导入文档或
  复验输入），不是已存储行；磁盘层篡改、SQLite 行完整性、`Save` 的
  `INSERT OR REPLACE` 语义都不在 I19 内。真实 import 对每条记录都运行
  `VerifyRecord`，其中 ID 检查与 winners/address/VRF 检查在同一个函数里；
  模型只抽出 ID 检查，VRF 证明绑定（I20）由属性测试与阶段 1 的旧版本反例
  覆盖。
- **Import 的记录类别是固定的 fixture。** 14 条记录的位置、class 与 id 是
  常量；`invalid`/`proof`/`read` 是内部结果类别，不建模真实 JSON 解码、正则
  姓名校验、seed 长度、VRF 验证或 `GetByID` 的 SQL 行为。真实实现先在
  `decodeImportDocument` 里拒绝畸形 JSON/null，再对每条记录跑
  `Validate`/`VerifyRecord`；这些由 `portability_test.go`、
  `portability_batch_test.go` 与 `properties/import_property_test.go` 覆盖。
- **块抽象。** `ChunkSize = 2` 只保留“接受序 + 块边界”；真实
  `importBatchChunkSize = 512`、`importBatchChunkIndexBytes = 1 MiB` 的字节
  预算与 FTS 文本估算没有建模。`SaveBatch` 的 all-or-nothing 被当作原子
  步骤；块内写失败 id 使提交被禁用，这一条是模型对“同一事务里任一记录失败
  则整块回滚”的抽象。事务因记录外原因（锁、I/O、磁盘）失败由
  `BatchFailFirst`/`BatchFailLater` 的非确定性表达，不与具体记录绑定。
- **并发与持久化。** 批处理预检的 worker 池（64 条以上、最多 16 个）只影响
  纯检查的并行度，模型假设预检结果是文档的确定性函数（实现用每个位置一个
  槽位，`portability_parallel_test.go` 锁定结果与 worker 数无关）；SQLite
  写锁/busy timeout、事务中途崩溃、进程重启、WAL/断电、跨进程并发导入都
  不在模型内。模型假设 `SaveBatch` 失败时没有记录落库、成功时全部落库。
  模型按 id 给存储建键，SQLite 的隐式 rowid、`INSERT OR REPLACE` 重新分配
  rowid、FTS5 索引行与触发器（I22/`Index.tla`）都不在 I24 内。
- **ImportResult 的表示。** `Total` 恒等于文档长度，未建模；`Rejected` /
  `Rejections` 被抽象成按文档序的 `[pos, reason]` 序列，五个原因字符串与
  实现一致（`invalid`/`proof`/`exists`/`read`/`write`），但 CLI/JSON 表示层
  的序列化不在模型内。
- **时间。** 模型没有墙钟、重试/退避、锁定等待或导入耗时；真实实现的分块
  大小部分由锁持有时间决定（见 `importBatchChunkSize` 注释的 76ms 基准），
  这类性能结论不由模型给出。
- **不做 liveness/并发安全声明。** 两个模型都是安全状态机，没有公平性、
  “导入最终完成”或“失败最终回退”的时序性质；`CHECK_DEADLOCK FALSE` 只表示
  不把没有后继状态当作错误。

## 7. 剩余仅属性/回归覆盖的不变量

本轮只升级 I19、I24。I20 与 I23 保持原有口径，I1–I18、I21、I22 的模型
不变：

| 条目 | 不变量                                           | 状态              | 证据                                                                                       |
| ---- | ------------------------------------------------ | ----------------- | ------------------------------------------------------------------------------------------ |
| I20  | VRF 证明绑定 (pk, message, output)；换任一者失败 | 属性 + 旧版本反例 | VRF 属性测试（`TestVRFProofsRoundTripAndRejectTampering`）+ 阶段 1 的旧版本复现（ISS-096） |
| I23  | 迁移与自举创建的索引 schema 等价、可重复执行     | 回归              | 000010–000012 up/down/up + 自举库接受测试                                                  |

更新后的 I1–I24 分类：

- **22 条模型证明（抽象）**：I1–I19、I21、I22、I24。I18 仍是 captured 模式
  证明 committed ⇒ visible、fallback 条件 exactly-once；I19/I24 为本轮新增。
- **1 条属性覆盖**：I20（密码学绑定；模型抽象掉真实 Ed25519/VRF）。
- **1 条回归覆盖**：I23（schema 等价性；由 up/down/up 结构测试覆盖）。

合计 24 条，没有未说明的条目。

## 8. 门禁 15 验收

| 验收项                        | 证据                                                                                                                                           | 结论 |
| ----------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------- | ---- |
| I19 有模型与反例              | `RecordID.tla`：17,185 generated / 1,768 distinct，深度 8；`TrustInput=TRUE` 的接受/写库/改写三个反例分别 160/142、1404/509、1322/500          | 通过 |
| I19 精确陈述                  | `StoredIdDerived`、`VerifyAcceptsIffMatch`（双向）、`TamperedRejected`、`StoredIdUnique` 独立可检查；正常配置各自 17,185/1,768 通过            | 通过 |
| I24 有模型与四个失败/成功终点 | `Import.tla`：1,944 generated / 1,020 distinct，深度 31；成功、块 1/2/3 失败、两场景都在一次运行内                                             | 通过 |
| I24 等价与无重复写/覆盖       | `ResultMatchesSequential`、`StoredMatchesSequential`、`NoDoubleWrite`、`ExistingRowsPreserved` 独立可检查；正常配置全部 1,944/1,020 通过       | 通过 |
| I24 四个削弱变体被抓到        | skip-lookup 9/9（覆盖已有行）、replay-whole 2,977/1,555（账目重复）、replay-none 752/412（缺后缀）、first-chunk-suffix 1,883/989（丢首条前缀） | 通过 |
| 反例机制有效                  | 全部变体退出码 12；单不变量归属运行见 §5.1/§5.2                                                                                                | 通过 |
| 路径非空                      | 五个见证运行见 §5.3；`-coverage 1` 显示所有动作执行过（§5.4）                                                                                  | 通过 |
| 既有模型不回归                | `just formal` 16 个检查全绿、退出码 0、约 18.35s；前 14 个 generated/distinct 与阶段 14 一致                                                   | 通过 |
| 范围与未覆盖明确              | §6 逐条列出哈希抽象、SQLite/锁/崩溃、JSON/正则/VRF、块字节预算、worker 池、时间与 ImportResult 表示                                            | 通过 |
| 不改动他人范围                | 只改 `formal/`、`justfile` 与本文档；没有改 Go 代码、其它质量文档或仓库历史；无 commit/push                                                    | 通过 |

**门禁 15 判定：通过。** I19 从“属性”升级为“模型证明（抽象）+ 属性”，I24
从“属性 + 回归”升级为“模型证明（抽象）+ 属性/回归”；批处理导入的
首块/后续块失败回退与“失败写之后重复 id 重试”被模型显式覆盖，同时明确保留
真实 SHA-256、JSON/正则/VRF、SQLite 事务与并发、块字节预算与时间的残余边界。

## 9. 精确复跑命令

```bash
cd /workspace/aurora

# 16 个模型（Outbox 另含 PROPERTY Live）
TLA2TOOLS=/tmp/tla2tools.jar just formal

# 只跑两个新模型
java -cp /tmp/tla2tools.jar tlc2.TLC \
  -deadlock -config formal/tla/RecordID.cfg formal/tla/RecordID.tla
java -cp /tmp/tla2tools.jar tlc2.TLC \
  -deadlock -config formal/tla/Import.cfg formal/tla/Import.tla

# 动作覆盖（在副本上跑，避免在仓库里留下统计文件）
mkdir -p /tmp/formal-i19-i24/coverage-recordid /tmp/formal-i19-i24/coverage-import
cp formal/tla/RecordID.tla formal/tla/RecordID.cfg /tmp/formal-i19-i24/coverage-recordid/
cp formal/tla/Import.tla formal/tla/Import.cfg /tmp/formal-i19-i24/coverage-import/
cd /tmp/formal-i19-i24/coverage-recordid
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -coverage 1 -config RecordID.cfg RecordID.tla
cd /tmp/formal-i19-i24/coverage-import
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -coverage 1 -config Import.cfg Import.tla

# 反例/见证变体（复制到 /tmp 后只改一处，见 §5.5）
BASE=/tmp/formal-i19-i24
mkdir -p "$BASE"
# ...（§5.5 的完整脚本）
```

`tla2tools.jar` 不入库，下载方式见
[formal/README.md](../../formal/README.md)（TLA+ v1.7.4）。
