# 阶段 9：抽奖导入并行验证

**日期：** 2026-12-11
**基线提交：** `db6b64b5`（任务分配时 HEAD；本实现的改动在工作区，未提交）
**实现文件：** `internal/app/lotteryapp/portability.go`；新增 `internal/app/lotteryapp/portability_parallel_test.go`
**环境：** AMD EPYC 7742（`nproc=128`），内存 2003 GiB，Linux 5.15 x86_64；Go 1.27.4，`CGO_ENABLED=0`，`modernc.org/sqlite v1.62.0`；共享机器，基准运行期间 load average 31–120（见第 5 节）
**结论先行：** 10,000 条导入 3x 均值从 **5.101 s 降到 2.712 s（1.88x）**，1,000 条从 0.473 s 降到 0.235 s（2.01x）；1x 三轮中位数 5.324 s → 2.761 s（1.93x）。省下的 2.39 s 与阶段 7 测得的 `VerifyRecord` 2.44 s 吻合：纯 CPU 预检在 16 个 worker 上把 1,000 条真实证明记录从 246.8 ms 降到 16.0 ms（15.4x），10k 端到端已落到"去掉验证"的串行下界附近。拒绝下标、存在性检查顺序、存储顺序与分块不变；`-race` 通过。

## 1. 结论

1. `importRecordsBatch` 的 `Validate` + `VerifyRecord` 预检拆到 `importPrechecks`，在 `min(GOMAXPROCS, 16, N)` 个 goroutine 上执行；每个 worker 只持有自己那条记录的值拷贝，只写自己的结果槽。其后消费结果的 `seen` / `GetByID` / accepted 收集 / `SaveBatch` 分块仍是单 goroutine、严格按文档顺序。
2. 纯函数性已核对：`Validate` 与 `VerifyRecord` 只读记录和自身入参；`VerifyRecord` 每次新建 `VerifyReport`，内部的 `SelectWinners`、`NameToAddress`、`DecodePublicKey`、`VerifyDraw`/`VRFVerify` 只做局部计算，没有包级可变全局，也没有写回记录。`validNameRegex` 是 `*regexp.Regexp`，Go 保证其并发安全。因此并行不需要加锁，也不修改这两个函数。
3. 10k 端到端（两次 3x 运行的均值）：**5,101 ms → 2,712 ms（1.88x）**；1k：**473.3 ms → 235.1 ms（2.01x）**。1x 三轮中位数：10k **5,324 → 2,761 ms（1.93x）**，1k **493.3 → 251.2 ms（1.96x）**。records/s：10k 约 1,948 → 3,758（3x 第 1 轮）与 1,973 → 3,619（3x 第 2 轮）。
4. 加速比高于任务预期的 1.3–1.6x，原因不是测错：预期按验证块并行 2–4x 估计，而 16 worker 实测把 1,000 条证明记录验证从 246.8 ms 压到 16.0 ms（15.4x），10k 的验证块（阶段 7：2.44 s）几乎整体移出关键路径。5.101 − 2.441 ≈ 2.66 s 的串行下界与实测 2.66–2.76 s 一致；继续加 worker 的剩余收益不足 0.1 s。
5. 语义：同一混合文档（合法、非法、证明失败、已存在、文档内重复、读失败、NUL 名字、Unicode）在逐条路径、强制单 worker 批预检、生产多 worker 批预检三种跑法下得到相同 `ImportResult` 与相同存储行；大文档的块划分 `[75]` 与 worker 数无关。
6. 未改动：逐条路径（无 `SaveBatch` 能力的仓储与批失败后的整篇/后缀重放）、`ImportRecords` 的逐条循环、`GetByID`/`Save`/`SaveBatch`、SQL、FTS schema、分块常量、文件格式、`ImportResult`。剩余限制见第 6 节。

## 2. 设计与实现

### 2.1 预检结果与纯检查

```go
// portability.go
type importPrecheck struct {
    valid         bool
    integrityOK   bool
    proofVerified bool
}

func importPrecheckRecord(record *lottery.LotteryRecord) importPrecheck {
    if err := record.Validate(); err != nil {
        return importPrecheck{} // 非法记录不跑 VerifyRecord，拒绝原因保持 invalid
    }
    report := VerifyRecord(record)
    return importPrecheck{
        valid:         true,
        integrityOK:   report.IntegrityOK,
        proofVerified: report.ProofVerified,
    }
}
```

- 一个函数同时服务顺序与并行两种预检，两个实现不会各自演化。
- `Validate` 失败时不再调用 `VerifyRecord`，与旧循环的调用顺序一致；否则会多做无用的密码学运算，还可能改变拒绝原因（旧代码优先报 invalid）。
- `VerifyReport` 只在 worker 内部使用，读取 `IntegrityOK`、`ProofVerified` 后就丢弃；`report.Record` 指向 worker 的私有副本，不会逃逸到后续流程。

### 2.2 有界工作池

```go
func importPrechecks(records []lottery.LotteryRecord, workers int) []importPrecheck {
    prechecks := make([]importPrecheck, len(records))
    if workers <= 1 {
        for i := range records { ... } // 顺序预检
        return prechecks
    }
    var next atomic.Int64
    var wg sync.WaitGroup
    wg.Add(workers)
    for range workers {
        go func() {
            defer wg.Done()
            for {
                i := int(next.Add(1)) - 1
                if i >= len(records) { return }
                record := records[i] // 每条一个私有值拷贝
                prechecks[i] = importPrecheckRecord(&record)
            }
        }()
    }
    wg.Wait()
    return prechecks
}
```

- **任务分配**：`atomic.Int64` 取下一个文档下标，天然无锁、无重复；完成顺序不影响结果。
- **私有副本**：`VerifyRecord` 接收 `*LotteryRecord`，旧循环的 `for i, record := range records` 也是值拷贝；这里显式复制，避免多个 worker 共享同一变量地址。
- **只写自己的槽**：`prechecks[i]` 只由取到下标 `i` 的那一个 goroutine 写。不同 slice 元素是不同内存位置，`wg.Wait()` 建立 happens-before，后续单 goroutine 按 `i` 读取。
- **结果确定性**：每个元素是纯函数 `importPrecheckRecord(records[i])` 的值，与并发度、完成顺序无关。

### 2.3 worker 数量

```go
const (
    importPrecheckMinRecords  = 64
    importPrecheckWorkerCap   = 16
)

func importPrecheckWorkers(n int) int {
    if n < importPrecheckMinRecords { return 1 }
    workers := min(runtime.GOMAXPROCS(0), importPrecheckWorkerCap, n)
    return max(workers, 1)
}
```

- **小文档回退**：`N < 64` 时不启动 goroutine，直接走顺序预检。CLI 常见的几条到几十条导出保持原来的调用与分配形状；`GOMAXPROCS=1` 的机器同样回退。
- **上限 16**：验证是纯 CPU 且单条成本高（约 0.24 ms/条）。128 核上开 128 个 goroutine 只会增加调度与缓存抖动；16 路已把 10k 的 2.44 s 验证块压到约 0.16 s，剩余时间由串行的 FTS 写与 `GetByID` 决定，继续加 worker 的收益不足 0.1 s（第 5.4 节）。
- **不依赖 `len(records)` 上限以外的参数**：worker 数只影响 `prechecks` 的计算方式，不进入 `seen`、`GetByID`、accepted 或分块逻辑。

### 2.4 消费顺序

`importRecordsBatchWithWorkers` 先算完整 `prechecks`，再按 `i` 从 0 到 `len(records)-1` 执行原来的存在性检查与收集：

```go
prechecks := importPrechecks(records, precheckWorkers)
for i := range records {
    if !prechecks[i].valid { reject(i, ImportRejectInvalid); continue }
    if !prechecks[i].integrityOK { reject(i, ImportRejectProof); continue }
    record := records[i]
    record.Verified = prechecks[i].proofVerified
    // 以下逐字保留：seen 重复、GetByID、read 拒绝、accepted 追加
}
```

拒绝项因此仍按下标升序追加，`seen` 仍按文档顺序记录“先到先得”，`GetByID` 的调用顺序、accepted 的顺序与块边界（`importBatchChunkEnd` 只看 accepted 内容）都不变。`importRecordsBatch` 现在只是一行：用 `importPrecheckWorkers(len(records))` 调用带显式 worker 数的版本；测试因此可以传入 1 强制顺序预检做对照。

## 3. 语义保持论证

### 3.1 纯函数性证据

| 函数                               | 读取                                                                               | 写入/共享状态                                                                      |
| ---------------------------------- | ---------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------- |
| `LotteryRecord.Validate`           | `Seed`、`Participants`、`Winners` 长度                                             | 无；只做字符串/切片读取与局部 map                                                  |
| `VerifyRecord`（app 层）           | 记录的 ID、Seed、Winners、WinnerAddresses、VRFOutput/Proof/PublicKey、Participants | 无；新建 `VerifyReport` 与 `VerifyCheck`，`NameToAddress`/`SelectWinners` 为纯计算 |
| `lottery.SelectWinners`            | 入参 output/participants/count                                                     | 无；结果切片为局部新建                                                             |
| `lottery.DecodePublicKey`          | 入参 base64                                                                        | 无；返回新 point                                                                   |
| `Service.VerifyDraw` / `VRFVerify` | 记录字段与公钥                                                                     | 无；`edwards25519` 运算全部在局部对象上；`lotteryService` 是无状态空结构体         |
| `validNameRegex`                   | 包级 `*regexp.Regexp`                                                              | 只读；Go 文档保证 `Regexp` 可被多个 goroutine 并发使用                             |

`VerifyRecord` 不修改 `record`：全函数只读字段，`report.Record` 保存指针但没有写操作；`importPrecheckRecord` 也不写记录（`Verified` 由调用方在顺序消费阶段赋值）。`crypto/rand` 只出现在 `VRFProve`（生成记录），不在验证路径。

### 3.2 顺序无关性

对固定的文档下标集合 `{0..N-1}`，预检结果是向量 `P[i] = pure(records[i])`。并行实现把集合任意划分给 worker，每个 `i` 恰好被计算一次并写入 `P[i]`；由于 `pure` 无副作用，任何划分与完成顺序都得到同一向量。之后的顺序消费阶段只依赖 `P` 与文档本身，因此：

- `Validate` 失败的位置相同、原因相同（`invalid`）；
- `VerifyRecord` 失败的位置相同、原因相同（`proof`）；
- 文档内重复 ID 的位置相同（后到者 `exists`）；
- `GetByID` 的调用顺序与返回值消费顺序相同（`exists` / `read`）；
- accepted 记录集合、顺序、`Verified` 位、块划分相同。

### 3.3 与旧实现的差异边界

唯一差异是**计算时机与并行度**：旧代码在存在性循环中逐条先验证再查重，新代码先算完整个预检向量再顺序查重。因为验证纯、且存在性循环不向验证提供任何输入（验证不读仓储），交换两者顺序不改变任何观察结果。记录值拷贝、`Verified` 推导来源（`report.ProofVerified`，不信任 JSON 的 `Verified`）、拒绝原因、返回结构全部保持。

### 3.4 未并行化的路径

- 仓储不实现 `SaveBatch`：`ImportRecords` 直接走原逐条循环，完全串行。
- 批写失败：整篇或未提交后缀仍用原逐条循环重放，完全串行。
- `GetByID`、`SaveBatch`：仍单 goroutine。前者有仓储状态依赖；后者是单个 SQLite 事务，并发写没有语义或锁上的好处。
- `importRecordsBatchWithWorkers` 的 `precheckWorkers=1` 分支与旧预检等价，测试用它作为强制顺序参照。

## 4. 测试证据

新增测试（`CGO_ENABLED=0 go test ./internal/app/lotteryapp/` 通过）：

| 测试                                                         | 固定的行为                                                                                                                                                                                                                                                                                                |
| ------------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `TestImportPrechecksMatchesSequentialOnMixedRecords`         | 83 条混合文档：并行预检与顺序预检的 `[]importPrecheck` 完全相等；逐下标固定结果类别（可验证+证明、仅确定性验证、非法 seed、NUL 名字、非 hex proof、重复 ID、已存在、读失败、真实 VRF 证明、被篡改的真实证明）；并行重复 3 次结果不变；worker 数大于记录数时正确收敛                                       |
| `TestImportRecordsParallelPrepassMatchesSequentialSemantics` | 同一 83 条文档分别走：无 `SaveBatch` 的逐条参考路径、强制单 worker 的批预检、生产 `ImportRecords`（该规模自动用多 worker）。三者 `ImportResult` 相同（`Total=83`、`Imported=75`、拒绝下标 `[73,74,75,76,77,78,79,81]` 及原因逐项固定），存储记录顺序与内容相同，块划分均为 `[75]`；预存的同 ID 行未被覆盖 |
| `TestImportPrecheckWorkersSelection`                         | `N<64` 为 1；大文档 `1 <= workers <= min(16, N, GOMAXPROCS)`；多核机上阈值处即启用并行；`GOMAXPROCS=1` 时大文档仍回退 1 个 worker（测试内临时设置并恢复）                                                                                                                                                 |
| `BenchmarkImportPrecheckScale`（非测试，基准）               | 1,000 条真实 VRF 证明记录：顺序预检 246.8 ms、16 worker 16.0 ms（15.4x），用于把端到端收益归因到验证块                                                                                                                                                                                                    |

既有测试与门槛：

- 阶段 8 的批处理测试全部保持绿色：`TestImportRecordsUsesBatchOnce`、`TestImportRecordsBatchMatchesSequentialOnMixedDocument`、`TestImportRecordsBatchFailureFallsBackToSequential`、`TestImportRecordsBatchFailureReplaysOnlyUncommittedSuffix`、`TestImportRecordsChunksByIndexedTextSize`、`TestImportRecordsKeepsLegacyPathForRepoWithoutBatchWriter`、`TestImportRecordsSkipsBatchWhenNothingIsAccepted`、`TestImportRecordsBatchPathOverSQLite`。
- 性质测试 B062：`CGO_ENABLED=0 go test ./properties/ -run 'TestLotteryImportIsIdempotentAcrossReimports' -count=1 -v`，rapid 100 例通过（真实 SQLite 仓储，自动走批路径）。
- `CGO_ENABLED=0 go test ./... -count=1`：全部通过（含 `internal/repocheck` 的导入守卫结构测试）。
- `CGO_ENABLED=1 go test -race -count=1 ./internal/app/lotteryapp/ ./properties/`：通过（lotteryapp 7.56 s，properties 199.36 s）。
- `CGO_ENABLED=0 go vet ./...`：通过。
- `golangci-lint run`：0 issues。
- `gofmt -l -s internal/app/lotteryapp`、`goimports -l internal/app/lotteryapp`：输出为空。
- `rumdl check docs/quality/phase9-import-parallel.md`：通过。

## 5. 基准

### 5.1 方法

- 基线用 `db6b64b5` 的 detached worktree `/tmp/aurora-p9-baseline`，与实现同机、同临时目录、同 Go/SQLite 版本；交替运行（基线 → 实现 → 基线 → 实现），每次记录 `uptime` 的 load average。
- 严格使用既有 `bench/import_bench_test.go`，未修改它。每轮只跑 `ImportEndToEnd` 的 1k/10k；每次迭代导入全新数据库，数据集生成在计时之外。
- 1x 各跑 3 轮看方向与中位数；3x 跑 2 对（每对基线/实现各一次，每次 3 个迭代取均值）。基线数字与阶段 8 报告的 5.141 s 对照。
- 基线 worktree 与实现 worktree 都在 `-count=1` 下运行；`BenchmarkLotteryImportEndToEnd` 自带断言 `Imported=N` 且无拒绝记录，因此并行路径确实处理了全部 10k 条。

### 5.2 端到端结果

1x（`-benchtime=1x -count=1`，各 3 轮）：

| 规模   | 基线中位数 [范围]              | 实现后中位数 [范围]              | 中位数加速比 |
| ------ | ------------------------------ | -------------------------------- | ------------ |
| 1,000  | 493.3 ms [487.2–496.2]         | 251.2 ms [231.1–269.0]           | 1.96x        |
| 10,000 | 5,324 ms [5,266–5,335]         | 2,761 ms [2,741–2,866]           | 1.93x        |

3x（`-benchtime=3x -count=1`，两对运行取均值）：

| 规模   | 基线均值 [两轮]                | 实现后均值 [两轮]                | 加速比 |
| ------ | ------------------------------ | -------------------------------- | ------ |
| 1,000  | 473.3 ms [479.1 / 467.5]       | 235.1 ms [226.3 / 243.8]         | 2.01x  |
| 10,000 | 5,101 ms [5,134 / 5,067]       | 2,712 ms [2,661 / 2,763]         | 1.88x  |

- 负载：1x 基线三轮 load 91.4→98.1、102.7→106.4、111.5→114.0，实现后 104.5→96.7、106.4→111.5、114.0→118.7；3x 第 1 对基线 120.3→102.4、实现 102.4→82.4，第 2 对基线 44.8→37.6、实现 37.6→31.6。共享机器期间 load 高且波动大，绝对值只在此条件下成立。
- 方向在 5 组对比中一致（1x 三轮 + 3x 两对）。1x 实现侧 1k 的 231–269 ms 波动约 14%，10k 的 2,741–2,866 ms 波动约 4.6%；小规模更容易被外部抢占影响，因此主结论用 3x 均值与 1x 中位数。
- 阶段 8 在同一机器、load 32–38 下报告 10k 3x 均值 5,141 ms；本次基线 3x 第 2 对（load 32–45）为 5,067 ms，差 1.4%，说明基线条件可比。阶段 7 的 7.341 s 是未批处理版本，不用于本次对比。

### 5.3 预检并行度

`BenchmarkImportPrecheckScale`（1,000 条真实 VRF 证明记录，load 48.2，`-benchtime=1x`）：

| 臂               | 耗时      | ns/record |
| ---------------- | --------- | --------- |
| sequential       | 246.8 ms  | 246,823   |
| parallel (16)    | 16.0 ms   | 16,034    |

- 加速 **15.4x**。`Validate` 在阶段 7 只占 10k 的 1.1%（0.079 s），因此这个臂基本等价于 `VerifyRecord` 的并行度。
- 按 1k → 10k 线性外推，10k 的验证块约 2.47 s 串行、0.16 s 并行，与阶段 7 的 2.441 s 独立测量一致。

### 5.4 收益归因与剩余串行成本

- 端到端节省：5,101 − 2,712 = **2,389 ms**；阶段 7 的 `VerifyRecord` 10k 成本 **2,441 ms**。两者相差 2%，与本次并行化移除的正是该块相符。
- 串行下界：5,101 − 2,441 + 0.16 ≈ 2,820 ms；实测 3x 均值 2,712 ms，落在下界附近（低 4%，在共享机器波动内）。1k 同理：473 − (1k 验证约 247 ms) + 16 ms ≈ 242 ms，实测 235 ms。
- 剩余 2.7 s 的构成（沿用阶段 7/8 的分项，量级不变）：FTS5 三角索引写 CPU 约 **1.38 s**、逐条 `GetByID` 约 0.32 s、JSON 解码约 0.07 s、分块事务/基础 INSERT/分配残差约 0.9 s。验证已不再是瓶颈。
- 验证块的并行收益已接近饱和：10k 中该块只剩约 0.16 s，即使 worker 无限多也只再省 0.16 s；再增加 worker 不会明显改变端到端。

## 6. 剩余限制

1. **FTS5 写 CPU 仍是最大单项，且无法靠本次改动消除。** 约 1.38 s 是单事务内 trigram 触发器的 tokenize 成本；批路径已经是每块一个事务，触发器在写事务里串行执行。它占原始 5.14 s 的约 28.8%，占本次新耗时 2.71 s 的约 52%。要再降需要改变索引策略（如延迟/批量重建 FTS）或换 tokenizer，超出本任务范围。
2. **逐条 `GetByID` 约 0.32 s 串行保留。** 与阶段 8 相同：省掉它需要 `INSERT ... ON CONFLICT DO NOTHING` + 逐条 stored 标志，把"不覆盖既有行"从应用层查重移到数据库约束。
3. **worker 上限固定 16，未按记录形状扫描。** 这是上限而非最优值；10k 形状下验证块只剩约 0.16 s，实测把 cap 从 8 提到 16 的边际收益已很小，进一步调参的收益小于基准噪声。不同记录大小（大名单、无公钥）的最优 worker 数未单独测量。
4. **超大文档未端到端测量。** 64 MiB / 约 274k 条最小记录只做过阶段 8 的密度算术；本次预检结果切片是 `N×3` 字节加 slot 开销（10k 约 30 KiB，可忽略），但 274k 条的并行预检耗时、峰值内存与 worker 抢占未实测。
5. **并行只覆盖批路径。** 无 `SaveBatch` 能力的仓储、批写失败的整篇/后缀重放路径仍是纯串行；这是保持语义的刻意选择，不是遗漏。
6. **单核回退。** `GOMAXPROCS=1` 时预检自动退回单 goroutine，无加速；`TestImportPrecheckWorkersSelection` 固定该行为。
7. **基准条件。** 空库导入、927 B/条、全部带 VRF 公钥；共享机器 load 31–120，绝对值带条件。库容与 FTS 字节写放大不变（阶段 8：10k 库 20,448–20,480 KiB 区间）。
8. **race 覆盖范围。** `-race` 跑测试包（含 83 条混合文档与并发预检），没有在 race 下跑 10k 端到端基准（race 会显著改变 CPU 成本，基准通常不叠加）。

## 7. 复跑命令

```bash
cd /workspace/aurora

# 端到端 1k + 10k，1x 三轮看方向
CGO_ENABLED=0 go test ./bench -run '^$' -bench 'ImportEndToEnd' -benchtime=1x -count=1

# 与阶段 8 对齐：每个规模 3 个迭代取均值
CGO_ENABLED=0 go test ./bench -run '^$' -bench 'ImportEndToEnd' -benchtime=3x -count=1

# 预检并行度（顺序 vs 生产 worker 数）
CGO_ENABLED=0 go test ./internal/app/lotteryapp -run '^$' -bench 'BenchmarkImportPrecheckScale' -benchtime=1x -count=1

# 基线（db6b64b5 的 detached worktree，跑完删除）
git worktree add --detach /tmp/aurora-p9-baseline db6b64b5
(cd /tmp/aurora-p9-baseline && CGO_ENABLED=0 go test ./bench -run '^$' -bench 'ImportEndToEnd' -benchtime=3x -count=1)
git worktree remove /tmp/aurora-p9-baseline

# 测试与静态门槛
CGO_ENABLED=0 go test ./... -count=1
CGO_ENABLED=0 go test ./internal/app/lotteryapp/ -run 'TestImportPrecheck|TestImportRecordsParallel' -count=1 -v
CGO_ENABLED=0 go test ./properties/ -run 'TestLotteryImportIsIdempotentAcrossReimports' -count=1 -v
CGO_ENABLED=0 go vet ./...
golangci-lint run
CGO_ENABLED=1 go test -race -count=1 ./internal/app/lotteryapp/ ./properties/
gofmt -l -s internal/app/lotteryapp && goimports -l internal/app/lotteryapp
rumdl check docs/quality/phase9-import-parallel.md
```

## 8. 范围与验证记录

- 修改：`internal/app/lotteryapp/portability.go`（新增预检结构、工作池、worker 选择，`importRecordsBatch` 拆为带显式 worker 数的内部函数）。
- 新增：`internal/app/lotteryapp/portability_parallel_test.go`（3 个测试 + 1 个基准）、`docs/quality/phase9-import-parallel.md`。
- 未改：`bench/`、`internal/infra/sqlite/`、`properties/`、`formal/`、其它文档、`lottery.Repository`、SQL、`Save`/`SaveBatch`、`ImportResult`、`ImportRecords` 的逐条循环。未执行 git commit/push。
- 已运行并通过：`CGO_ENABLED=0 go test ./... -count=1`；B062 单测（rapid 100 例）；`CGO_ENABLED=0 go vet ./...`；`golangci-lint run`（0 issues）；`CGO_ENABLED=1 go test -race -count=1 ./internal/app/lotteryapp/ ./properties/`（7.56 s / 199.36 s）；`gofmt -l -s`、`goimports -l` 对改动目录输出为空；`rumdl check`；第 5 节的 1x/3x 基准与预检基准。
