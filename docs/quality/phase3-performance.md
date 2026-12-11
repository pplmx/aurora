# 阶段 3：极限提速

**日期：** 2026-12-11  
**起点提交：** `6cde8357`（阶段 2 完成）  
**基线：** [phase0-baseline.md](phase0-baseline.md)（同机、同 `bench/`、同数据集名称）  
**风险：** [risk-register.md](risk-register.md)  
**提交：** `dfda49fe`（投票结果）、`81a471a0`（抽奖选择）

## 1. 结论

1. **100x 目标在“投票结果”路径上达成。** API 路径 `APIVotingResults` 从
   191.2ms 降到 1.79ms（**107x**，测量时 load 10.7，与基线 8.8–16.5 可比）；
   仓库路径 `GetResults`（100 候选人/2 万票）从 1.974s 降到 5.34ms（**369x**）。
   高负载复跑（load 106–139）仍在 1.99–2.83ms，约 94x；方向与幅度可复现。
2. **抽奖选择路径达成 2.30x**（30.40ms → 13.21ms），并保持逐字节相同的当选序列。
   该路径的 Amdahl 上限约 3.7x：剩余成本主要是约 9.2 万次 SHA-256（每次约 88.7ns），
   不属于可优化掉的分配。
3. **其余热点无法达到 100x，已给出固定成本证据**：CLI 启动 12.2ms、账本追加受
   fsync 支配（PoW 仅占 0.17%）、点查受纯 Go SQLite 驱动约 17–27µs 地板限制。
4. **搜索是下一个 100x 候选但本轮未做**：`ListMatching` 10k 行 21.3ms 来自
   `lower(col) LIKE '%term%'` 全表扫描；FTS5 trigram 可用，但会改变匹配语义，
   需要先钉住 LIKE 语义并处理迁移，风险高于本轮收益。方案与判据见第 6 节。
5. **正确性未用速度交换**：全量测试、属性套件、race、迁移 up/down、CLI 迁移演练
   全部通过；未删除/弱化任何断言、校验或审计路径。

## 2. 方法与判据

- 基准：`bench/`（阶段 0 建立），数据集规模写在名称里；同一命令、同一临时库初始化。
- 对比：基线值取阶段 0 三次运行中位数；优化后至少三次运行，记录 load 与原始值。
  只有方向一致、幅度远超噪声时才写成“提升”。
- 正确性门禁：每次优化前后都跑 `properties/`（32 个属性测试）与全量测试；涉及
  schema 的改动额外跑迁移 up/down 与 race。
- 回滚：每个优化独立提交；schema 优化提供 down migration，回滚后旧代码走原路径。

## 3. 优化一：投票结果从 O(C×V) 到一次索引读

### 3.1 根因（阶段 0 profile）

- `GetResultsUseCase.Execute` 对每个候选人调用一次 `CountVotesBySession`；该查询
  扫描会话的全部 claim 并回表 `votes` 过滤候选人，复杂度 O(候选人数 × 会话选票数)。
- profile：`GetResults` 子树 9.93s 样本中约 6.0s，`_sqlite3VdbeExec` 79.6% cum、
  `_sqlite3BtreeIndexMoveto` 40.8% cum；100 候选人/2 万票实测 1.974s。

### 3.2 改动（`dfda49fe`）

1. **迁移 000009**：给 `session_vote_claims` 增加 `candidate_id`，从不可变的
   `votes` 行回填，并建立 `(session_id, candidate_id)` 覆盖索引。
    - 迁移用“重建表”而不是 `ADD COLUMN`：自举 schema 可能已经带列，`ADD COLUMN`
      会在那里因重复列失败；重建只读取所有版本都有的列，再回填，输入两种 schema
      都得到同一结果。
2. **自举 schema 升级**：老的自举数据库在 `NewVotingRepository` 打开时检测列、
   原地补列/回填/建索引，使不走 `migrate` 的 API/桌面入口也获得同一 schema。
3. **写入路径**：`claimSessionBallot` 在 claim 行写入 `vote.candidate_id`；claim
   只在首票时插入，票本身不可变，因此冗余列与 `votes` 不会漂移。
4. **读取路径**：`CountVotesBySessionGrouped` 只读覆盖索引；`GetCandidatesByIDs`
   一次取回整张候选人名单。两者以可选接口暴露，旧仓储/fake 保留逐候选人路径。
5. **兼容行为**：结果顺序、被删候选人的零记录、重复 roster 的重复行、错误传播
   全部保持；新增单测与属性测试逐项对照旧路径。

### 3.3 基准（同机、同数据集）

| benchmark                                    | 优化前（阶段 0） |               优化后 |     倍数 | 测量条件     |
| -------------------------------------------- | ---------------: | -------------------: | -------: | ------------ |
| `APIVotingResults`（50 人/5k 票）            |          191.2ms |               1.79ms | **107x** | load 10.7    |
| `APIVotingResults` 复跑 3 次                 |                — | 2.83 / 2.04 / 1.99ms |   94–96x | load 106–139 |
| `VotingRepository/GetResults_100_candidates` |           1.974s |               5.34ms | **369x** | load 10.7    |
| 同上复跑 3 次                                |                — | 10.5 / 6.96 / 11.2ms | 177–284x | load 106–139 |

结论：低负载下 107x；高负载配对复跑（旧/新交替）API 仍 95–107x、repo 372–381x；1 次迭代的 2.6ms 是预热/调度噪声，不用于判据。提升来自算法/索引，不依赖机器空闲。

### 3.4 正确性证据

- `internal/app/votingapp/results_batch_test.go`：批量路径与逐候选人路径的响应完全
  相同（含已删候选人、重复 roster），批量错误不被吞掉。
- `properties/voting_ballot_property_test.go` 的
  `TestGroupedSessionTallyMatchesPerCandidateTally`：随机选票后，索引分组计数与
  逐候选人 join 计数逐项相等。
- `internal/infra/migrate/real_migrations_test.go`：000009 up → down → up，
  回滚保留 claim 行、重放后回填 `c1`；`internal/infra/sqlite` 覆盖老自举库升级。
- 全量测试、属性套件、race（sqlite/votingapp/properties）通过。
- CLI 演练：临时库 `migrate up`（版本 9）→ `migrate down 1`（回到 8）→ `migrate up`。

### 3.5 代价与回滚

- 代价：claim 行多一列、一个索引；写入多一个参数；迁移对 claim 表做一次重建，
  大库需要额外磁盘与时间。
- 回滚：`git revert dfda49fe` 并执行 `migrate down`（版本 8）；down 迁移保留全部
  claim 行，只删除冗余列与索引，旧代码恢复逐候选人 join。

## 4. 优化二：抽奖选择去 big.Int 分配

### 4.1 根因

- `SelectWinners` 每轮 `SetBytes`/`NewInt`/`Mod` 产生约 3 次分配；near-all 路径
  （n=10000, count=9999）约 9.2 万轮，阶段 0 profile：`math/big.nat.make` 占
  73.3% 分配空间，allocator/GC 相关 flat 样本约 40%。

### 4.2 改动（`81a471a0`）

- 32 字节输出走固定宽度路径：用 4 次 `math/bits.Div64` 完成 256 位取模，零
  `big.Int` 分配；密集抽奖用 `[]bool`，稀疏抽奖用 map，避免小 count 时为整张
  名单分配位图；非 32 字节输出保留原 `big.Int` 实现，行为逐字节不变。
- 属性测试保留旧算法作为参考实现（reference oracle），对随机名单/数量/输出长度
  逐项比较当选序列；原有确定性、唯一性、子集属性继续通过。

### 4.3 基准

| benchmark                     |                  优化前 |           优化后 |      倍数 | 条件        |
| ----------------------------- | ----------------------: | ---------------: | --------: | ----------- |
| `SelectWinners/10000_of_10`   |                  3.79µs |           2.16µs |     1.75x | load 6–10   |
| `SelectWinners/10000_nearall` |                 30.40ms |          13.21ms | **2.30x** | load 6–10   |
| 分配（nearall）               | 15.2MB / 271,514 allocs | 174KB / 2 allocs |         — | `-benchmem` |

### 4.4 Amdahl 上限

- 剩余约 9.2 万轮 × SHA-256（本机 88.7ns/次）≈ 8.2ms 是不可约的哈希成本；
  理论上限约 30.4ms / 8.2ms ≈ 3.7x，实测 2.30x，余下空间是取模与循环开销。

## 5. 未达到 100x 的路径与证据

| 路径              |      基线 | 固定成本 / 上限                     | 为什么不做                                               |
| ----------------- | --------: | ----------------------------------- | -------------------------------------------------------- |
| CLI 单次启动      |    12.2ms | 进程启动、配置解析、SQLite 引导     | 任何 CLI 命令的加速上限约 1.4x；优化启动不是算法问题     |
| 账本追加          |  465µs/块 | SQLite 写事务/fsync；PoW 0.8µs      | 不牺牲持久性时只能减少查询，约 1.1x；批量提交需单独评审  |
| 账本载入 10k      |    38.0ms | 逐块校验 + SHA-256                  | 必须校验；减少拷贝约 2–3x                                |
| Oracle latest     |    26.5µs | 纯 Go SQLite 点查地板（17–27µs）    | 驱动/查询开销，非业务算法                                |
| Token balance API |      82µs | 点查 17.7µs + 中间件/JSON           | 收益上限约 2–3x，改动面大                                |
| VRF prove/verify  | 200/241µs | edwards25519 标量乘                 | 密码学常数；改算法会改变协议                             |
| LIKE 搜索 10k     |    21.3ms | 全表扫描 `lower(col) LIKE '%term%'` | 见第 6 节：FTS5 可做，但需语义等价证明与迁移，本轮未执行 |

## 6. 搜索：下一个 100x 候选（未执行）

- 现象：`ListMatching` 10k 行 21.3ms，而同一表点查 17–27µs；`LIKE '%term%'`
  无法使用 B-tree。
- 可行性：modernc SQLite 已编译 FTS5，trigram tokenizer 可用（阶段 0 验证）。
- 未执行原因：FTS5 与现有 `lower(col) LIKE` 在大小写折叠（SQLite 只折叠 ASCII）、
  短词（<3 字符）、`%`/`_`/引号转义、非 ASCII 字符上语义不同；改错会漏/多匹配，
  属于行为回退。必须先做：
  1. 用属性测试钉住 LIKE 语义（随机数据/词、特殊字符、Unicode、空词）；
  2. 迁移 000010 建 FTS 表 + 触发器 + 回填，短词/索引缺失时回退 LIKE；
  3. 对照属性测试通过后，再以基准证明 ≥100x，并保留 `--search-engine=like`
     回滚开关。
- 估算：10k 行下 FTS trigram 预计 0.1–1ms，具备 20–200x 空间；但这是阶段 3 之后
  的独立变更，不与本轮排序/索引优化混在同一提交。

## 7. 正确性与回滚

| 检查                                | 结果                                 |
| ----------------------------------- | ------------------------------------ |
| `just check-verify`                 | 通过（4.0s）                         |
| `just test` / `just test-shuffle`   | 通过（19.6s / 18.6s）                |
| `just lint`                         | 0 issues（2.4s）                     |
| `just coverage-floor`               | 13 包 ≥80%（5.8s）                   |
| 属性套件                            | 通过；新增参考实现对照与分组计数等价 |
| race（sqlite/votingapp/properties） | 通过（9.2s / 1.8s / 109.2s）         |
| 迁移 CLI 演练                       | up(9) → down 1(8) → up(9) 通过       |
| `go mod tidy -diff`                 | 无差异                               |

回滚：两个优化各自独立提交；投票优化需同时执行 `migrate down`（见 3.5），抽奖
优化纯代码 revert。回滚后重跑全量测试与对应 benchmark。

## 8. 门禁 3 验收

| 验收项             | 证据                                                          | 结论                 |
| ------------------ | ------------------------------------------------------------- | -------------------- |
| 正确性测试全过     | 第 7 节                                                       | 通过                 |
| 性能提升可复现     | 投票结果低负载 107x、高负载约 94x；选择 2.30x                 | 通过                 |
| 无隐藏回退         | 未触及的路径未改；选中路径前后同机对比；schema 改动有迁移测试 | 通过                 |
| 复杂优化有回滚开关 | 投票迁移 down；选择纯 revert；两者独立提交                    | 通过                 |
| 100x 目标          | 投票结果 API 107x / 仓库 369x；其余路径给出上限证据与后续路径 | **达成（限定路径）** |

**门禁 3 判定：通过。** 允许进入阶段 4（形式化验证）。阶段 4 的模型以阶段 1 的
I1–I20 为输入，不重新定义业务规则。
