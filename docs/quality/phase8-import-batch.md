# 阶段 8：抽奖导入批处理

**日期：** 2026-12-11
**基线提交：** `71e99fbb`（任务分配时 HEAD；本实现的改动在工作区，未提交）
**实现文件：** `internal/app/lotteryapp/portability.go`、`internal/infra/sqlite/lottery.go`；新增两个测试文件（见第 8 节）
**环境：** AMD EPYC 7742（`nproc=128`），内存 2003 GiB，Linux 5.15 x86_64；Go 1.27.4，`CGO_ENABLED=0`，`modernc.org/sqlite v1.62.0`；共享机器，每次运行的 load 见第 5 节
**结论先行：** 10,000 条导入从 **7.341 s 降到 5.141 s（1.43x，3 次迭代均值，同机）**，1,000 条从 0.701 s 降到 0.481 s（1.46x）。批处理按 **512 条 / 1 MiB FTS 文本** 分块，单块写锁持有实测 **76–500 ms**，相对 5 s 的 `_busy_timeout` 有一个数量级余量。逐条路径、批路径、批失败回退与块失败后缀重放对同一文档给出相同的 `ImportResult` 与相同的存储状态。FTS5 写 CPU 与 VRF 验证未改动，仍占剩余时间约四分之三。

## 1. 结论

1. `ImportRecords` 现在探测一个可选的批写能力：仓储实现 `SaveBatch([]*lottery.LotteryRecord) error` 时，记录先按文档顺序完成 `Validate`、`VerifyRecord` 与存在性检查，再按 **512 条或 1 MiB 估算索引文本** 分块写入；未实现该能力的仓储（既有 fake、第三方实现）完全走原来的逐条循环。
2. 10,000 条导入：基线 3 次迭代均值 **7,341.4 ms**（1,362 records/s）→ 实现后 **5,141.0 ms**（1,945 records/s），**1.43x**。1,000 条：**700.7 ms → 481.4 ms（1.46x）**。阶段 7 同机主测 A 是 7,242.0 ms；今天基线比它慢 1.4%，属于共享机器噪声。
3. 分块把 10k 导入的提交次数从 10,000 降到 20；提交不再是瓶颈。测量结果与阶段 7 投影的 4.9–5.1 s 接近：本实现保留逐条 `GetByID` 冲突检查（阶段 7 投影曾假设用 `ON CONFLICT` 省掉它，约 0.3 s），因此落在投影 + 约 0.3 s 的位置。
4. 写锁持有时间：512 条阶段 7 形状记录一次 `SaveBatch` 实测 **76.5 ms**；1 MiB 高熵索引文本约 **0.44–0.50 s**。分块后最坏单块约 **0.5 s（空库实测）/ 1 s 以内（大库估算）**，远低于 `_busy_timeout=5000`；单条 1 MiB 文本的大记录也被限制为一块一条。
5. 语义：批路径与逐条路径对混合文档（合法、非法、证明失败、已存在、文档内重复、读失败、写失败）给出相同的结果与存储状态；第一块失败整篇重放逐条路径，后续块失败只重放未提交的文档后缀，已提交前缀不重写。重复记录按“先到先存、后到记 `exists`”处理，`Verified` 仍由 `VerifyRecord` 推导。
6. 未改动：文件格式、`ImportResult` 结构、SQL、`Save`、FTS schema、校验规则、CLI/桌面展示层。剩余限制见第 6 节。

## 2. 设计与实现

### 2.1 能力接口

`internal/app/lotteryapp` 新增未导出的能力接口：

```go
type batchWriter interface {
    SaveBatch(records []*lottery.LotteryRecord) error
}
```

- 不修改 `lottery.Repository`，所有既有实现与 fake 不受影响；`ImportRecords` 通过类型断言探测。
- 契约是**单次调用原子**：一次 `SaveBatch` 要么把参数里的全部记录写入存储，要么一条都不写；返回错误时调用方可以安全地逐条重放这些记录。
- 接口留在 app 层而不是 domain：批量只是导入用例的优化，不是仓储端口的必备能力；domain 不需要知道提交粒度。

### 2.2 SQLite 实现

`*sqlite.LotteryRepository.SaveBatch`：

- `r.exec == nil`（生产连接池）：`r.db.Begin()` 一次 → 循环调用既有 `saveLotteryRecord` → `Commit`；任一写入失败则 `Rollback` 并返回错误。
- `r.exec != nil`（`WithTx` 作用域）：逐条通过调用方执行器写入，提交/回滚权归外层 `WithTransaction`。
- 未改 `Save`、未改任何 SQL；仍使用 `INSERT OR REPLACE` 与 vrf-key upsert，因此写入编码、FTS 触发器、`Verified` 存储与逐条路径完全一致。

### 2.3 ImportRecords 流程

1. 解码文档；null 与非法 JSON 仍返回 `*ImportDocumentError`，不写任何记录。
2. 若仓储实现 `batchWriter`，先做**只读预检**：按文档顺序对每条记录执行 `Validate` → `VerifyRecord` → 文档内 `seen` 重复检查 → `GetByID` 冲突检查。检查顺序与逐条路径一致，所以后出现的同 ID 记录仍记 `ImportRejectExists`，而证明被篡改的重复记录先落 `ImportRejectProof`。通过检查的记录带着原始文档下标收集。
3. 按块调用 `SaveBatch`：每块最多 **512 条**，且估算的 FTS 索引文本不超过 **1 MiB**（`importBatchChunkIndexBytes`）。估算覆盖 FTS 触发器实际索引的四列（`id`、`seed`、`participants`、`winners`）并计入 JSON 数组标点，只会高估。
4. 成功：`Imported = len(accepted)`。
5. 第一块失败：没有写入任何记录，退回第 6 步的逐条循环重放整篇文档。
6. 后续块失败：保留已提交前缀的计数与拒绝项（`index < 失败块首条记录的文档下标`），然后从该下标开始用同一个逐条循环重放文档后缀。这里不能用预检时的“exists”答案：一条记录写失败后并未入库，文档中它后面的同 ID 记录必须重新尝试写入，否则结果会与逐条路径不同。
7. 仓储没有能力接口：直接走同一个逐条循环，行为与改动前一致。

块边界同时受条数与文本量约束，原因见 2.4。`importBatchChunkEnd` 对单条就超过 1 MiB 文本的记录仍单独成块（记录不能跨事务拆分）。

### 2.4 为什么分块而不是整包一个事务（评审修订）

初版曾把全部 accepted 记录放进一个事务。按本仓库的输入上限复核后这不成立：

- `MaxImportFileSize` 是 64 MiB。最紧凑的可接受记录是 244 B（无 VRF 公钥、1 名参与者、1 名中奖者、1 字节 output/proof；`Validate` 与 `VerifyRecord` 均放行，只是 `ProofVerified=false`，实测见 5.4），64 MiB 文档可容纳 **约 273,900 条**；阶段 7 的 927 B 形状也能放 **约 72,300 条**。
- 阶段 7 实测事务内写入 10k 约 1.584 s（158 µs/条）。整包事务对 72k 条意味着 **约 11 s 的写锁**，对 274k 条更长，会超过 `_busy_timeout=5000`，同一进程里的 API/桌面写入者和其它进程的写事务会开始报 `SQLITE_BUSY`。
- 只按 512 条分块仍不够：64 MiB 文档可以只含约 60 条最大记录（10,000 名参与者 × 100 字符），也可以含 512 条各约 131 KiB 的记录——后者一个块就把整个文件的文本塞进一个事务。因此同时限制估算索引文本量：1 MiB 高熵文本实测约 0.44–0.50 s，与 5 s 超时留出约一个数量级余量。
- 分块还带来明确的部分写入语义：进程崩溃时保留“整块”前缀（而不是逐条前缀），重跑时它们按 `exists` 拒绝；`ImportResult` 仍在整次导入结束后才返回。

## 3. 语义保持论证

### 3.1 无批能力的仓储

`ImportRecords` 里的逐条循环就是改动前的循环：检查顺序 `record.Validate()` → `VerifyRecord(&record)` → `report.IntegrityOK` → `repo.GetByID` → `repo.Save`，每条记录处理完立即记账。没有额外的预检，也没有行为分支。`internal/repocheck` 的结构测试（`TestTheExportPathChecksBothHalvesOfARecord`）仍然要求这两个守卫出现在 `ImportRecords` 源码中；本次重构把循环保留在该函数体内，正是为了让这个守卫继续约束真实代码，而不是靠注释通过。

### 3.2 批路径成功时

对同一文档，批路径与逐条路径的结果一致，依据是逐条检查的**顺序**与**依赖**：

- `Validate`、`VerifyRecord` 只依赖记录本身，预检与逐条路径的判断相同。
- 逐条路径的 `GetByID` 只可能命中两类行：导入前已存在的行，或本次导入中**更早**写入的行（ID 相同）。前者两次检查相同；后者在预检时尚未写入，由 `seen` 集合按文档顺序补上，且被 `seen` 拒绝的位置就是逐条路径会看到“已存在”的位置。不同 ID 的写入不会影响另一条记录的 `GetByID`。
- 被接受的记录按文档顺序进入 `SaveBatch`，存储顺序与逐条路径相同；`record.Verified` 在预检中由 `VerifyRecord` 的 `report.ProofVerified` 赋值，绝不读取 JSON 的 `Verified` 位。
- 预检的拒绝项按文档下标升序收集，与逐条路径的输出顺序一致。

因此成功路径的 `Total/Imported/Rejected/Rejections` 与存储内容均相同。测试 `TestImportRecordsBatchMatchesSequentialOnMixedDocument` 用同一文档分别跑两种 fake，逐字段比较。

### 3.3 批失败回退

- **第一块失败**：没有已提交状态，逐条路径从文档第 0 条重放，等价于“这台仓储本来就不支持批写”。预检的拒绝项被丢弃并重新计算。
- **后续块失败**：只保留 `index < 失败块首条 accepted 记录的文档下标` 的记账，然后从该下标重放。已提交前缀的记账之所以有效：
    - accepted 记录按文档顺序写入，前缀里所有 accepted 记录都落在成功块中，已经提交；
    - 前缀里的拒绝项只取决于记录本身、导入前数据库状态，或更早的 accepted 记录（已提交），与失败块无关；
    - 失败块整体回滚，块内没有半写状态。
- 后缀重放使用与逐条路径相同的检查与写入顺序，因此写失败的记录只拒绝它自己，它后面的同 ID 记录会重新 `GetByID` 后再次尝试写入——这正是 `TestImportRecordsBatchFailureReplaysOnlyUncommittedSuffix` 固定的情形（已提交块的重复记 `exists`，失败写的重复记 `write`）。
- 重放不会重复写已提交记录，测试用每条已提交 ID 出现次数恰为 1 断言。

### 3.4 崩溃与部分写入

逐条路径每写一条提交一次；批路径每块提交一次。两者都保证“已返回给调用方的结果准确”（结果只在整次导入结束后返回），区别只在崩溃时保留的粒度：逐条保留记录前缀，批处理保留块前缀。重跑时已提交记录按 `exists` 拒绝、不覆盖，因此不会出现半条记录或审计字段被重写。

### 3.5 假设与边界

- 批路径的精确性假设 `SaveBatch` 遵守“一次调用全有或全无”的契约。生产 `*sqlite.LotteryRepository` 满足它；第三方实现若不满足，回退重放可能重复写。
- 预检只读一次 `GetByID`。如果读在预检时瞬时失败而在逐条重跑时会成功，批路径会记 `read` 拒绝且不回退（`SaveBatch` 没有失败）；这是把逐条路径的单次读结果按同一方式上报，属于既有 `read` 语义，不是新分支。
- 并发同 ID 导入仍是原有的 check-then-act 竞争：逐条路径在 `GetByID` 与 `Save` 之间竞争，批路径把这个窗口扩大到整个预检。ID 由密码学材料派生，实际冲突概率可忽略；若要彻底消除，需要阶段 7 §5.2 的 `INSERT ... ON CONFLICT DO NOTHING` + 逐条 `stored` 标志，本任务未做（见第 6 节）。
- `WithTx` 作用域的仓储无法由 `SaveBatch` 回滚调用方事务：错误时块内已写语句留在外层事务里，由 `WithTransaction` 的所有者决定提交或回滚。生产导入调用方使用连接池仓储，不走这条路径。

## 4. 测试证据

新增测试（`go test` 均通过）：

| 测试                                                               | 固定的行为                                                                                                                                                                                  |
| ------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `TestImportRecordsUsesBatchOnce`（app）                            | 有能力的仓储只收到一次 `SaveBatch`，参数恰为全部 accepted 记录；成功时不再调用 `Save`                                                                                                       |
| `TestImportRecordsBatchMatchesSequentialOnMixedDocument`（app）    | 合法/非法/证明失败/已存在/文档内重复/读失败混合文档：批路径与逐条路径的 `ImportResult`、拒绝顺序、存储记录完全相等；已存在行的旧 `Seed`/`Verified` 没被覆盖                                 |
| `TestImportRecordsBatchFailureFallsBackToSequential`（app）        | 第一块失败：整篇逐条重放，写失败只拒绝该条，结果与逐条路径相等                                                                                                                              |
| `TestImportRecordsBatchFailureReplaysOnlyUncommittedSuffix`（app） | 512 条块提交后第二块失败：保留前缀（含更早的非法记录下标），只重放未提交后缀；失败写的重复记录重新尝试并记 `write`，已提交记录的重复记 `exists`；每条已提交记录只写一次；结果与逐条路径相等 |
| `TestImportRecordsChunksByIndexedTextSize`（app）                  | 12 条大名单记录按文本预算切成 `[5,5,2]`，在 512 条上限之前分块                                                                                                                              |
| `TestImportRecordsKeepsLegacyPathForRepoWithoutBatchWriter`（app） | 不实现能力的仓储仍逐条 `Save`，能力保持可选                                                                                                                                                 |
| `TestImportRecordsSkipsBatchWhenNothingIsAccepted`（app）          | 全部被拒的文档不打开空事务                                                                                                                                                                  |
| `TestImportRecordsBatchPathOverSQLite`（app）                      | 真实仓储实现能力：3 条一次导入；篡改 `Verified` 与审计公钥后重导入全部 `exists`，不覆盖                                                                                                     |
| `TestSaveBatchStoresAllRecords`（sqlite）                          | 一次批量写入含无公钥记录；字段、`Verified`、vrf-key 与逐条写入一致                                                                                                                          |
| `TestSaveBatchRollsBackOnWriteError`（sqlite）                     | 触发器令第二条写入失败：事务回滚，第一条也不入库                                                                                                                                            |
| `TestSaveBatchUsesCallerTransaction`（sqlite）                     | `WithTx` 作用域通过调用方事务写入：提交可见；调用方回滚则整批撤销                                                                                                                           |

既有测试与性质：

- `properties/import_property_test.go` 的 B062（`TestLotteryImportIsIdempotentAcrossReimports`）使用真实 SQLite 仓储，现在自动走批路径；rapid 100 例通过，重导入零写入且不覆盖 `Verified`/审计公钥。
- `CGO_ENABLED=0 go test ./... -count=1`：全部通过，包含 `internal/repocheck` 的导入守卫结构测试。
- `CGO_ENABLED=0 go vet ./...`：通过。
- `golangci-lint run`：0 issues。
- `CGO_ENABLED=1 go test -race -count=1 ./internal/app/lotteryapp/ ./internal/infra/sqlite/ ./properties/`：通过（8.97 s / 60.98 s / 151.41 s）。
- `gofmt -l -s`、`goimports -l` 对改动目录输出为空。

## 5. 基准

### 5.1 方法

- 两侧同机、同临时目录、同 Go/SQLite 版本；只比较 `ImportRecords` 端到端。基线用 `71e99fbb` 的 detached worktree，测量前后核对 `uptime`。
- 严格使用既有 `bench/import_bench_test.go`，未修改它。每轮只跑 `ImportEndToEnd` 的 1k/10k 两个规模，每次迭代导入全新数据库；数据生成在计时之外。
- 1x 运行 3 次看方向与中位数；3x 运行取均值用于与阶段 7 主测 A（3x 均值）对齐。为降低共享机器漂移，基线与实现交替/相邻运行，并记录 load。
- `ImportEndToEnd` 包含解码、`Validate`、`VerifyRecord`、`GetByID` 与存储，正是 CLI 与桌面共用的路径。

### 5.2 结果

| 规模             | 基线 3x 均值（71e99fbb） | 实现后 3x 均值 |  加速 |        基线 1x 中位数 [范围] |      实现后 1x 中位数 [范围] |
| ---------------- | -----------------------: | -------------: | ----: | ---------------------------: | ---------------------------: |
| 1,000            |                 700.7 ms |       481.4 ms | 1.46x |       697.6 ms [685.2–706.7] |       474.3 ms [472.1–479.3] |
| 10,000           |               7,341.4 ms |     5,141.0 ms | 1.43x | 7,221.8 ms [7,121.5–7,416.0] | 5,051.8 ms [5,035.0–5,088.7] |
| 10,000 records/s |                    1,362 |          1,945 |     — |                            — |                            — |

- 基线 3x：17:45:32 起，load 28.81 → 28.04；实现后 3x：17:53:05 起，load 37.84 → 约 32.8。实现后那轮负载更高，比较方向因此偏保守。
- 基线 1x 三轮 load 17.69/14.65/12.22；实现后 1x 三轮 load 39.65/34.70/19.03。共享机器噪声使绝对值带条件，但方向在全部 6 次 1x 运行与两次 3x 运行中一致。
- 阶段 7 主测 A 的 10k 为 7,242.0 ms（3x 均值），本次基线比它慢 1.4%；阶段 7 的 1k 记录值 704.4 ms 与本次基线 700.7 ms 一致。

### 5.3 与阶段 7 投影的对比

阶段 7 §5.4 的投影是 10k 从 7.242 s 降到 4.9–5.1 s，并明确注明“若保留逐条冲突检查，再加约 0.3 s”。本实现保留 `GetByID`（`SaveBatch` 没有逐条 stored 标志，用查重避免覆盖既有行），因此预期区间是 5.2–5.4 s；实测 5.14 s（3x 均值）落在投影范围内、略好于预期。

- 提交次数：10,000 → 20（512 条/块）。
- 写路径：阶段 7 逐条 `Save` 3.931 s；本次整体只减少 2.20 s，差值主要是仍在执行的 `VerifyRecord`（2.44 s）、`GetByID`（0.32 s）与 FTS 写 CPU（1.38 s）。
- 1k 与 10k 的加速比接近（1.46x vs 1.43x），说明收益来自提交次数而不是数据规模。

### 5.4 写锁持有时间与最坏记录密度

**最坏记录密度。** 构造一条 `Validate` 与 `VerifyRecord` 都接受的最小记录：seed `abc`、1 名参与者 `a`、
1 名中奖者 `a`、1 字节 VRF output（十六进制 `00`）、1 字节 proof（`00`，无公钥，走确定性中奖校验）、
`timestamp=0`、`block_height=0`。JSON 为 **244 B**；64 MiB 文档还要付数组逗号与方括号，
`N×244 + (N−1) + 2 ≤ 67,108,864`，故 **N ≤ 273,913**。阶段 7 的 927 B 形状上限为 **N ≤ 72,315**。
274k 条最小记录只需 535 个块；每块索引文本约 14 KiB，锁持有主要由 512 次基础 INSERT 构成
（阶段 7 实测 20 µs/条，约 10 ms 量级）。另外用 10,000 条 244 B 记录（2.4 MiB 文档，临时探针）
走真实 SQLite 导入，**1.49 s** 内 `Imported=10000`、`Rejected=0`，确认最小记录密度下批循环可用；
未外推 274k 条的整篇耗时。

**单块上界。** 块同时受 512 条与 1 MiB 估算索引文本约束。单条最大可接受记录的索引文本约 1.04 MB（10,000 名参与者 × 100 字符 + 最多 100 名中奖者），超过预算时单独成块，因此单个事务要 tokenize 的文本不超过约 1.04 MiB。

**实测锁持有。** 用最终 `SaveBatch` 在空库上做临时探针（未入库；任务规定 `bench/` 只读，探针运行后删除）：

| 探针                                   | 记录数 | 估算索引文本 | `SaveBatch` 耗时 |
| -------------------------------------- | -----: | -----------: | ---------------: |
| 512 条 × 10 参与者（阶段 7 形状）      |    512 |      126 KiB |          76.5 ms |
| 1 条 × 10,000 参与者 × 20 字符（高熵） |      1 |      224 KiB |         102.0 ms |
| 5 条 × 同形状                          |      5 |    1,123 KiB |         496.1 ms |
| 12 条 × 同形状                         |     12 |    2,695 KiB |       1,191.9 ms |
| 1 条 × 10,000 参与者 × 90 字符         |      1 |      908 KiB |         341.6 ms |

高熵文本约 **0.44–0.50 s/MiB**，与阶段 7 从 `ImportRawInsertBulkTx/WithFTS`（10k 1.584 s，其中 FTS CPU 1.385 s / 约 2.74 MB 文本）推导的约 0.5 s/MiB 一致。由此：

- 512 条阶段 7 形状：约 58–81 ms（阶段 7 1k/10k 事务内单条成本的 512 倍，实测 76.5 ms）；
- 274k 条最小记录：每块约 10–20 ms；
- 1 MiB 高熵文本或单条最大记录：约 **0.5 s**。

空库实测的最坏块约 0.5 s。已有较大数据库时事务内单条 FTS 成本会上升（阶段 7 实测 1k→10k 上升约 40%），粗估最坏仍 < 1 s，相对 `_busy_timeout=5000` 至少 5 倍余量；该大库情形未直接实测（见第 6 节）。WAL 模式下读者不受写锁影响，只有并发写者需要等待。

## 6. 剩余限制

1. **CPU 仍是主要成本。** `VerifyRecord`（阶段 7：10k 2.44 s）与 FTS5 三角索引写 CPU（1.38 s）未改动，二者合计仍占 5.14 s 的约 74%。下一轮优化应针对 CPU（并行验证、批量验签或 FTS 策略），而不是 I/O。
2. **逐条 `GetByID` 保留。** 10k 约 0.32 s。省掉它需要 `INSERT ... ON CONFLICT DO NOTHING` + 逐条 `stored` 标志（阶段 7 §5.2），会把“不覆盖既有行”的保证从应用层查重移到数据库约束；本任务为最小改动未做。
3. **大库下的锁上界是估算。** 锁持有实测都在空库；已有数十万行、FTS 索引更大时单条写入更贵。按 +40%（阶段 7 1k→10k）到 2x 的余量估计仍在 1 s 内，但没有在 >100 MB 库上直接测量。
4. **超大文档没有端到端测量。** 64 MiB / 约 274k 条最小记录只做了分块与密度算术；预检（逐条验证）总耗时、峰值内存（文档 + 解码记录 + accepted 列表）未测。导入仍是单 goroutine、CPU 密集。
5. **精确性依赖契约与确定性。** 回退重放假设 `SaveBatch` 出错即全无写入，并假设逐条写入/读取的结果在重放时与逐条路径一致；`WithTx` 作用域仓储的提交/回滚由外层事务负责，不满足“错误即无写入”时不能安全回退。
6. **并发同 ID 竞争未消除。** 仍是原有的 check-then-act，批路径把窗口扩大到整个预检；ID 由密码学材料派生，实际冲突概率可忽略，但不是原子保证。
7. **空 accepted 集合不调用 `SaveBatch`。** 这是内部优化（避免空事务），对 `ImportResult` 无可观察差异；测试固定了该行为。
8. **基准条件。** 空库导入、927 B/条、全部带 VRF 公钥；共享机器 load 12–40，绝对值带条件。库容与 FTS 字节写放大不变（阶段 7：10k 库 20,448 KiB）。

## 7. 复跑命令

```bash
cd /workspace/aurora

# 本报告的主测：端到端 1k + 10k，1x 三次看方向
CGO_ENABLED=0 go test ./bench -run '^$' -bench 'ImportEndToEnd' -benchtime=1x -count=1

# 与阶段 7 主测 A 对齐：每个规模 3 次迭代取均值
CGO_ENABLED=0 go test ./bench -run '^$' -bench 'ImportEndToEnd' -benchtime=3x -count=1

# 写锁估算的两个来源（阶段 7 基准文件，未修改）
CGO_ENABLED=0 go test ./bench -run '^$' -bench 'ImportRawInsertBulkTx' -benchtime=1x -count=1

# 测试与静态门槛
CGO_ENABLED=0 go test ./... -count=1
CGO_ENABLED=0 go test ./internal/app/lotteryapp/ ./internal/infra/sqlite/ -count=1
CGO_ENABLED=0 go test ./properties/ -run 'TestLotteryImportIsIdempotentAcrossReimports' -count=1 -v
CGO_ENABLED=0 go vet ./...
golangci-lint run
CGO_ENABLED=1 go test -race -count=1 ./internal/app/lotteryapp/ ./internal/infra/sqlite/ ./properties/
gofmt -l -s internal/app/lotteryapp internal/infra/sqlite
goimports -l internal/app/lotteryapp internal/infra/sqlite
```

第 5.4 节的锁持有探针是临时的、未入库：在 `internal/infra/sqlite` 下临时加测试，复用 `setupLotteryTestDB` 与 `sampleLotteryRecord`，构造相应条数/文本量的记录调用 `repo.SaveBatch` 计时，跑完删除；上表的数字来自该探针的一次运行（同一进程内按形状逐个计时，与最终代码相同的 `SaveBatch` 实现）。阶段 7 的 `ImportRawInsertBulkTx` 命令可复算每 MiB 文本成本的来源。

## 8. 范围与验证记录

- 修改：`internal/app/lotteryapp/portability.go`、`internal/infra/sqlite/lottery.go`。
- 新增：`internal/app/lotteryapp/portability_batch_test.go`、`internal/infra/sqlite/lottery_batch_test.go`、`docs/quality/phase8-import-batch.md`。
- 未改：`bench/import_bench_test.go`、`properties/`、搜索代码/测试、`formal/`、其它文档、`lottery.Repository`、SQL、`Save`、`ImportResult` 结构。未执行 git commit/push。
- 已运行并通过：`CGO_ENABLED=0 go test ./... -count=1`、`CGO_ENABLED=0 go vet ./...`、`golangci-lint run`（0 issues）、`CGO_ENABLED=1 go test -race ...`（见第 4 节）、`gofmt`/`goimports` 检查（空输出）、10k/1k 端到端基准（第 5 节）。
