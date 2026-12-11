# 阶段 8：更多历史 Bug 属性化与 B073/B077 复核

**日期：** 2026-12-11  
**基线提交：** `71e99fbb`  
**输入：** [phase1-bug-map.md](phase1-bug-map.md) 中仍标为「替代回归」的簇、
[phase7-properties.md](phase7-properties.md) 的未覆盖清单  
**范围：** 仅新增测试文件与本文档；未改生产代码、未改既有测试、未改共享映射
（`phase1-bug-map.md`、`phase7-properties.md`、`final-report.md`、`risk-register.md`
由阶段 8 的其他任务维护）。

## 1. 结论

1. **新增 6 条历史 Bug 的属性测试**：B001、B063、B116、B110、B031、B092，
   分布在 4 个包、5 个新测试文件、6 个 rapid 属性（每个默认 100 组生成输入）。
2. **B073/B077 复核成立，原映射是漏检。** 两条缺陷早已被阶段 1 的
   `properties/token_history_paging_property_test.go` 两个属性覆盖，证据见第 4 节；
   本轮没有新增或修改这两个测试，只复核并记录。
3. **阶段 8 结束后映射口径**：60 条高风险 Bug 中 **属性测试 33 条**
   （阶段 1 的 16 + 阶段 7 的 9 + B073/B077 复核 2 + 本轮新增 6）、
   **替代回归 24 条**、**豁免 3 条**。映射由 lead 维护；本文只提供逐条证据
   （第 3、4、6 节）。
4. **每个新属性都做了修复前反证**：在 `/tmp` 用 `git archive HEAD` 建干净检出，
   复制新测试后按历史缺陷逐个改回旧实现，6 个属性全部按预期失败；同一检出不打
   补丁时全部通过（证据见第 5 节）。这些测试不是对当前实现的重复断言。
5. 新增属性覆盖的是「提交 / 回滚与审计」「失败关闭」「配置优先级」「归档路径
   安全」「备份自覆盖别名」五类此前只有示例回归的不变量；没有删除、跳过或弱化
   任何既有回归测试。

> **阶段 9 更新：** B024/B025/B027/B034/B076/B094/B096/B103 已由
> [phase9-properties.md](phase9-properties.md) 属性化；本文的“剩余条目”以阶段 9 为准。

## 2. 方法与边界

- **生成器：** `pgregory.net/rapid v1.3.0`，每个属性默认 100 组输入；失败时打印
  seed、完整生成值和复现命令。生成值刻意让字段可区分（不同密钥、金额、路径拼写、
  优先级层次），参数互换会使断言失败。
- **真实路径优先：**
    - B116 走真实组合根 `container.Open()`（真实 SQLite 仓储）；
    - B110 走真实 `Load()`/`LoadFile()` 与真实 TOML 文件；
    - B031/B092 走真实 `BackupService`、真实 SQLite 文件与 `os.SameFile`；
    - B001/B063 使用包内既有的 `mockRepository`/`mockTxManager`，**并在测试中定义
      一个可计数、可注入故障的事件总线**。事件总线是发布边界本身；要验证「提交后
      发布失败」与「事务回滚后不发布」必须控制这个端口，生产 outbox 的持久化语义由
      `Outbox.tla`（阶段 7）与 `internal/infra/events` 的测试覆盖，不在本属性范围。
- **只新增文件：** 未修改 `properties/` 既有测试、各包既有测试或生产代码；未触碰
  `internal/app/lotteryapp/`、`internal/infra/sqlite/lottery.go`、`bench/`、
  `formal/`、`justfile` 与共享文档。

## 3. 新增 Bug → 属性测试映射

| Bug  | 缺陷摘要                                          | 属性测试（文件:测试名）                                                                                        | 生成输入                                                                                                 | 断言的不变量                                                                                                                                                                                                                         |
| ---- | ------------------------------------------------- | -------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| B001 | 审计事件在事务内发布，回滚后留下幻影事件          | `internal/domain/token/audit_publish_property_test.go:TestFailedTokenMutationsPublishNothing`                  | 随机 Ed25519 密钥、供应量、金额、allowance；Mint/Transfer/TransferFrom/Burn 各跑「提交」与「事务内失败」 | 提交运行恰好发布 1 个事件且状态改变；事务内失败（供应溢出、余额为 0、allowance 为 0）发布 0 个事件且全部可观察量回到操作前。失败场景是真实业务拒绝，不是测试钩子。                                                                   |
| B063 | 已提交操作因审计发布失败被报告为失败，诱导重试    | `internal/domain/token/audit_publish_property_test.go:TestAuditPublishFailureKeepsExactlyOneCommittedMutation` | 同一组随机密钥/金额/allowance 下 7 个发布点：Mint/Transfer/TransferFrom/Burn/Approve/Increase/Decrease   | 发布失败运行的可观察状态与健康总线运行**逐字段相同**（只落账一次，未回滚、未重复）；`errors.Is(err, ErrAuditPublishFailed)` 成立，调用方能识别「已提交、勿重试」；失败总线记录 0 个事件。                                            |
| B116 | token 读路径把不存在的 token 当成零余额/空历史    | `properties/token_read_fail_closed_property_test.go:TestUnknownTokenReadsFailClosed`                           | 真实 SQLite 组合根；随机 owner key、随机供应量、1–4 个随机不存在的 token id、随机探针 key                | 未知 token 的 `GetTokenInfo`/`GetBalance`/`GetAllowance`/`GetTransferHistory`（按 owner 与全 token 两条）一律 `ErrTokenNotFound`；已知 token + 未知但合法的 32 字节账户仍返回 0/空历史，区分「未知 token」与「已知 token、空账户」。 |
| B110 | `cmd/api` 不读 `config/aurora.toml`，静默跑默认值 | `internal/config/config_precedence_property_test.go:TestConfigPrecedenceEnvFileDefaults`                       | 随机 TOML 值、随机「该键是否出现」、随机 env 覆盖、`Load()` 与 `LoadFile()` 两种入口、`$HOME` 发现路径   | `server.host`/`server.port`/`api.key` 满足 env > file > default；`log.level`/`log.path`/`db.path` 满足 file > default；显式文件入口与发现入口对同一文件给出同一结果。                                                                |
| B031 | 备份元数据中的 database 名可路径穿越              | `internal/infra/backup/archive_name_property_test.go:TestArchiveDatabaseNameNeverEscapesTheArchive`            | 随机 `../`/`..\` 深度、`sub/`、`/abs/`、嵌套、`.`/`..`/空名；归档外放置一个校验和一致的合法 victim DB    | `Verify` 与 `Restore` 都拒绝非纯文件名的 database 名；同一构造下随机良性文件名必须被接受（防止「一律拒绝」蒙混）。修复前 `Verify` 会 stat/hash/open 归档外的 victim 文件并接受归档。                                                 |
| B092 | 备份目标就是 live DB（或其别名）时 O_TRUNC 清库   | `internal/infra/backup/self_overwrite_property_test.go:TestCreateRefusesEveryAliasOfTheLiveDatabase`           | 7 种指向同一 live 文件的拼写：原路径、`./`、`sub/..`、文件符号链接、目录符号链接、硬链接、相对路径       | 输出目录包含 live DB 时 `Create` 必须拒绝并报 `into itself`，live 数据库标记行保持存在；同一 source 指向独立输出目录时必须成功、可 `Verify`、备份内标记行存在且 live 库不受影响。                                                    |

合计：**6 个 bug ID / 6 个属性测试 / 5 个新文件**。

## 4. B073/B077 复核：早已是属性测试，原映射漏检

### 4.1 证据

| 编号 | phase1-bug-map 症状                          | 已存在的属性测试                                                                                       | 缺陷来源（测试注释中的 issue） | 原回归测试（仍保留）                                                                                         |
| ---- | -------------------------------------------- | ------------------------------------------------------------------------------------------------------ | ------------------------------ | ------------------------------------------------------------------------------------------------------------ |
| B073 | transfer history 未按 owner 过滤，分页计数错 | `properties/token_history_paging_property_test.go:TestTransferHistoryPagesPartitionTheStream`          | TASK-093 / ISS-086             | `infra/sqlite/token_multi_owner_paging_regression_test.go:TestGetTransferEventsByOwner_MultiOwnerPagination` |
| B077 | token history 分页跨过不可读行导致漏页/重页  | `properties/token_history_paging_property_test.go:TestTransferHistoryPagingIgnoresUnreadableAuditRows` | TASK-074 / ISS-066             | `infra/sqlite/token_event_reader_test.go:TestGetTransferEventsByOwner_MalformedEventDoesNotShortenPage`      |

两个测试由提交 `5d16c612`（2026-12-11 15:19，“test(properties): pin
transfer-history paging to the readable stream”）引入，早于阶段 7 基线
`7c0394ea`（16:37）。阶段 7 的 [phase7-properties.md](phase7-properties.md) §4
仍把 B073/B077 写成「需要专门的 SQLite 脏行 fixture，超出本轮领域属性范围」，
与当时的测试树矛盾——这是漏检，不是覆盖缺口。

### 4.2 不变量对应关系

- **B073：** 以 owner 过滤后的完整读取为 oracle；任意页大小的分页拼接必须按顺序
  逐事件等于完整读取，不重不漏；每个返回事件必须实际涉及该 owner（同时覆盖转出
  与转入）；token 全量流同样按页分区。
- **B077：** 在真实 events 表两条转账之间注入不可读审计行后，可读流是 oracle；
  任意页大小的分页拼接必须精确分区可读流。短页不再被当作结束标记的充分条件
  （测试在短页后继续读取），因此「坏行占用 SQL LIMIT 槽位」会破坏拼接结果。
- 两个属性都跑在真实组合根上，每个默认 100 组生成输入。

### 4.3 复核命令与结果

```bash
cd /workspace/aurora
CGO_ENABLED=0 go test -count=1 ./properties/ \
  -run 'TestTransferHistoryPagesPartitionTheStream|TestTransferHistoryPagingIgnoresUnreadableAuditRows' -v
# 结果：
# --- PASS: TestTransferHistoryPagesPartitionTheStream (0.67s)   [rapid] OK, passed 100 tests
# --- PASS: TestTransferHistoryPagingIgnoresUnreadableAuditRows (0.43s) [rapid] OK, passed 100 tests
# ok github.com/pplmx/aurora/properties 1.115s
```

`CGO_ENABLED=1 go test -race` 定向复跑同样通过（第 6 节）。阶段 8 的 lead
已在工作区把 `phase1-bug-map.md` 的 B073/B077 两行改为「属性测试 + 回归」，
并从 [phase7-properties.md](phase7-properties.md) §4 删除旧的未覆盖行；本文不重
复修改共享映射。

## 5. 判别力证据：修复前反证

### 5.1 方法

```bash
mkdir -p /tmp/aurora-phase8-prefix
cd /workspace/aurora
git archive HEAD | tar -x -C /tmp/aurora-phase8-prefix
# 把 5 个新测试文件复制进该检出，先确认未打补丁时通过
```

在 `/tmp/aurora-phase8-prefix` 上运行 6 个新属性，全部通过：

```text
ok github.com/pplmx/aurora/internal/domain/token 0.093s
ok github.com/pplmx/aurora/internal/config 0.047s
ok github.com/pplmx/aurora/internal/infra/backup 0.772s
ok github.com/pplmx/aurora/properties 1.300s
```

随后每个模拟在独立的一次性副本上进行：复制检出、只改回与该 Bug 对应的旧行为、
运行对应属性，记录退出码与失败行。生产工作区从未被修改。

### 5.2 模拟结果

| Bug  | 模拟的修复前行为                                                                   | 观察到的失败（退出码 1）                                                                                                                            |
| ---- | ---------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------- |
| B001 | 把 Mint/Transfer/TransferFrom/Burn 的 publish 移回事务内（`SetBlockHeight` 之后）  | `audit_publish_property_test.go:220: mint: rolled-back run published 1 phantom event(s), want 0`                                                    |
| B063 | 7 个发布点改回 `return nil, err`，去掉 `errdetail.Wrap(ErrAuditPublishFailed, …)`  | `audit_publish_property_test.go:360: mint: error after a post-commit publish outage = event store unavailable, want ErrAuditPublishFailed`          |
| B116 | 删除 `GetBalance`/`GetAllowance`/`GetTransferHistory` 的 `requireToken` 存在性守卫 | `token_read_fail_closed_property_test.go:107: GetBalance("Z") = <nil>, want ErrTokenNotFound`                                                       |
| B110 | 令 `loadConfigFileIfPresent` 直接返回 nil（从不读取配置文件）                      | `config_precedence_property_test.go:184: log.level = "info", want "a" (file=true)`                                                                  |
| B031 | 令 `validateDatabaseName` 直接返回 nil（不校验数据库名）                           | `archive_name_property_test.go:149: Verify accepted hostile database name "sub/victim-a"`                                                           |
| B092 | 删除 `create.go` 中的 `os.SameFile` 自覆盖守卫                                     | `self_overwrite_property_test.go:136: Create into the live database's directory via alias variant 1 ("…/data/./aurora.db") succeeded, want refusal` |

完整输出保存在 `/tmp/phase8-prefix-evidence.txt`（本地证据，不入库）。结论：6 个
属性在对应旧实现上均按预期失败、在当前 `HEAD` 实现上均通过，具备区分修复前后的
能力，而不是无判别力的重复断言。

## 6. 验证命令与结果

### 6.1 格式与静态检查

```bash
cd /workspace/aurora
gofmt -l -s <5 个新测试文件>      # 无输出
goimports -l <5 个新测试文件>     # 无输出
CGO_ENABLED=0 go vet ./...       # 退出码 0
golangci-lint run ./internal/domain/token/... ./internal/config/... \
  ./internal/infra/backup/... ./properties/...
# 结果：0 issues
```

### 6.2 触及包

```bash
CGO_ENABLED=0 go test -count=1 \
  ./internal/domain/token/ ./internal/config/ ./internal/infra/backup/ ./properties/
# 结果：4 个包全部 ok
# internal/domain/token 0.115s；internal/config 0.085s；
# internal/infra/backup 1.750s；properties 12.043s
```

`properties` 的 12s 是既有属性测试（真实组合根 + 100 组输入）的常规耗时，本轮
新增的 B116 属性单独运行约 0.16s。

### 6.3 根模块全量

```bash
CGO_ENABLED=0 go test ./... -count=1
```

首次运行除 `internal/repocheck` 外全部 ok。`internal/repocheck` 当时有两项失败，
都不是本轮改动引入的：

1. `TestDocumentationAnchorsResolve`：工作区中的
   [phase7-properties.md](phase7-properties.md) 新增了指向本文档的链接，而本文档
   尚未创建；写入本文件后重跑通过。
2. `TestTheExportPathChecksBothHalvesOfARecord`：失败来自另一并行任务对
   `internal/app/lotteryapp/portability.go` 的未提交导入批处理重构
   （`git status` 显示该文件与 `internal/infra/sqlite/lottery.go` 的改动不属于本
   任务）；本任务未触碰这两个文件，按约定不代为修改。

本文档创建后复跑：文档锚点失败消失，`internal/repocheck` 仍只因上述并行任务的
`TestTheExportPathChecksBothHalvesOfARecord` 失败；其余包全部 ok。为隔离该外部
改动，在 `/tmp/aurora-phase8-prefix`（`git archive HEAD` + 本轮 5 个新测试文件，
不含工作区的其他未提交改动）运行：

```bash
GOFLAGS=-buildvcs=false CGO_ENABLED=0 go test ./... -count=1
# 结果：全部包 ok，包括 internal/repocheck、cmd/aurora/cmd、properties（12.637s）
```

（`-buildvcs=false` 只用于让非 git 目录的检出能构建测试辅助二进制；与代码无关。）
因此工作区唯一的全量失败可归因于并行任务的未完成重构，而不是本轮新增文件。

### 6.4 定向 race

```bash
CGO_ENABLED=1 go test -race -count=1 ./internal/domain/token/ \
  -run 'TestFailedTokenMutationsPublishNothing|TestAuditPublishFailureKeepsExactlyOneCommittedMutation'
CGO_ENABLED=1 go test -race -count=1 ./internal/config/ -run 'TestConfigPrecedenceEnvFileDefaults'
CGO_ENABLED=1 go test -race -count=1 ./internal/infra/backup/ \
  -run 'TestArchiveDatabaseNameNeverEscapesTheArchive|TestCreateRefusesEveryAliasOfTheLiveDatabase'
CGO_ENABLED=1 go test -race -count=1 ./properties/ \
  -run 'TestUnknownTokenReadsFailClosed|TestTransferHistoryPagesPartitionTheStream|TestTransferHistoryPagingIgnoresUnreadableAuditRows'
# 结果：ok 1.790s / ok 1.137s / ok 5.069s / ok 19.172s，无 data race
```

### 6.5 多种子重复

`rapid` 每次 `Check` 使用新 seed；以上测试各重复运行 `-count=3` 均通过
（token 0.251s、config 0.147s、backup 2.532s、properties 3.756s），未出现依赖
单次幸运输入的情况（例如 B031 前 100 组已覆盖 `../`、`sub/`、`..\`、绝对路径与
特殊名）。

## 7. 仍为「替代回归」的 24 条与原因

本轮转换后（B073/B077 复核 + 本轮 6 条），阶段 1 映射表中仍为「替代回归」的条目
如下。它们没有在本轮属性化的共同原因是：缺陷的可观察信号属于进程/连接时序、
表示层装配或一次性构造场景，单进程、单次组合根内的生成属性无法稳定重建，强行属性
化会变成对脆弱时序或对映射表本身的重复。

| 分组                    | 条目                                           | 仍为回归的原因                                                                                                                                                                                           |
| ----------------------- | ---------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 多进程 / 连接池时序     | B004、B008                                     | 需要第二个进程或真实 SQLite busy 竞争；单进程属性无法重建。已有 `token_tx_concurrency_test.go`、`multiprocess_test.go` 覆盖。                                                                            |
| HTTP 状态码映射         | B016、B021、B023                               | 均为单一 sentinel → 状态码/错误码的映射，`TestClassifyError_*` 与 smoke 测试已逐条锁定；生成属性只会重复映射表（与阶段 7 的判断一致）。                                                                  |
| 中间件 / 装配语义       | B024、B027、B030                               | CORS、转发头、API key 订阅依赖完整路由与中间件装配；既有 middleware/config 回归直接覆盖装配结果。                                                                                                        |
| 网络拨号 / SSRF 时序    | B025、B034                                     | 需要可控 DNS 解析/拨号器或 fetch 时重验的时序；B037/B039/B041 已由属性覆盖 IP 段，B025/B034 由 fetcher_dial_guard 与 usecase 回归覆盖。                                                                  |
| 文件权限 / 进程级副作用 | B036、B100                                     | 权限断言是「具体 mode 等于 0700/0600」的直接检查；B100 的现有 Unix 测试已覆盖新建与遗留 staging 目录两种情形，`syscall.Umask` 是进程级全局状态，生成属性对同一不变量增量有限。                           |
| 链 / 账本故障原子性     | B050、B052、B056、B064、B094、B096、B097、B103 | 需要链回滚、故障注入、WAL 写者、校验后字节替换、崩溃点或多库中途失败等一次性构造；既有回归测试已在相应包直接观察这些边界。B096/B100 与本轮 B031/B092 相邻，但修复点不同（restore 绑定/权限），本轮未动。 |
| 表示层参数钳制          | B076                                           | 无界 list 的修复是 handler 分页上限，属于表示层参数钳制；现有 handler 分页测试已覆盖边界。                                                                                                               |
| 调用顺序 / 接线断言     | B046、B067、B111                               | B067 是 lotteryapp 的序列化调用顺序（本轮明确避开该包）；B046/B111 是「是否接线/是否记录」的装配断言，生成输入不改变判断。                                                                               |

另外，B003、B048、B099 在阶段 1 即为「豁免（已补测）」，不在本轮范围。

## 8. 残余风险

- **生成空间不是证明。** 每个属性默认 100 组输入；rapid 会收缩最小反例，但不能
  覆盖全部输入。B001 的「事务内失败」用供应溢出/余额为零/allowance 为零触发，若
  未来在事务中途增加新的失败点，属性仍应生效，但不会枚举所有失败点。
- **B001/B063 使用测试内事件总线。** 这精确覆盖了「提交与发布」的服务边界；
  outbox 重试、跨进程持久化与崩溃窗口由 `Outbox.tla`、`internal/infra/events` 与
  risk-register R15 负责，本属性不重复证明。B063 证明的是「错误可分类、状态恰好
  一次」，不是服务端强制客户端不重试；拒绝重试仍依赖 CLI/API 的提示与调用方纪律。
- **B110 只覆盖绑定到 env 的键。** `log.*`/`db.path` 没有 env 通道，只验证
  file > default；配置发现只覆盖 `$HOME/aurora.toml` 与显式 `LoadFile`，没有在
  属性内切换工作目录去验证 `./config/aurora.toml` 回退（改 cwd 是进程级全局状态，
  会让并行测试互相污染）。查找顺序的权威回归仍是 `config/config_test.go`。
- **B031 在 Windows 上的判别力较弱。** 反斜杠穿越在 Windows 上会真的逃出临时根
  目录；测试只在自己的临时根内落 victim 文件，逃出根的名字不做落盘，因此这类
  生成用例在 Windows 只验证「拒绝」而不验证「修复前接受」，反证以 Linux 为准。
- **B092 的符号链接变体跳过 Windows**（创建符号链接需要权限）；硬链接要求同一
  文件系统（测试均在系统临时目录内）。属性覆盖 `Create` 的自覆盖，不覆盖
  `Restore` 的别名绑定（B096 仍为回归）。
- **B116 是单库读路径属性。** 每个属性使用独立的真实 SQLite 文件，没有并发读写
  交错；高并发下的读一致性不属于 B116 的缺陷。
- **并行工作区。** 本轮验证期间另一个任务在修改 `internal/app/lotteryapp/` 与
  `internal/infra/sqlite/lottery.go`，全量测试的 `internal/repocheck` 曾因它的
  未完成重构失败；本文档已记录而不代为修复。本任务未改这些文件，也未提交任何
  改动。
- 未执行 git commit / push。

## 9. 变更文件

新增：

- `internal/domain/token/audit_publish_property_test.go`
- `properties/token_read_fail_closed_property_test.go`
- `internal/config/config_precedence_property_test.go`
- `internal/infra/backup/archive_name_property_test.go`
- `internal/infra/backup/self_overwrite_property_test.go`
- `docs/quality/phase8-properties.md`

未修改：生产代码、既有测试、`phase1-bug-map.md`、`phase7-properties.md`、
`final-report.md`、`risk-register.md`、`bench/`、`formal/`、`justfile`。
