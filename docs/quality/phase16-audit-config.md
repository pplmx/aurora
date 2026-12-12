# 阶段 16 审计/配置深查：兜底审计窗口与 viper 环境变量债

**日期：** 2026-12-12  
**基线：** `33a83b52`（main；本轮改动全部在工作区，未提交、未推送）  
**范围：** token 审计的兜底（fallback）装配可达性；`viper.AutomaticEnv()` 环境变量面  
**性质：** 只读审计 + 低风险守卫与文档；默认生产装配的运行时行为不变  
**关联：** [phase9-audit-window.md](phase9-audit-window.md) ·
[phase0-deadcode.md](phase0-deadcode.md) · [final-report.md](final-report.md) ·
[../api.md](../api.md) · [../cli.md](../cli.md)

## 1. 结论

1. **生产只有 2 处 `token.NewService` 装配**：CLI 的 `newTokenService`
   （[token.go](../../cmd/aurora/cmd/token.go#L71)）与组合根 `container.Open`
   （[container.go](../../internal/app/container/container.go#L166)）。两处都传入
   `TransactionAuditBus`，事务管理器与数据库链也都是真实实现。
2. **兜底审计窗口在已发布二进制内不可达**：`recordEvent` 只在 bus 不实现
   `EventRecorder`、或事务为 `nil` 时回落到提交后 `Publish`
   （[service.go](../../internal/domain/token/service.go#L228)）。生产两处都不满足
   任一条件；`aurora-api` 与桌面端都经过 `container.Open`，没有第二条装配。
3. **剩余兜底用户全部是测试、基准与内存装配**：全仓共 62 处测试/基准构造（域测试
   49 处、其它 13 处），生产构造只有上面 2 处；`NewServiceWithoutTx` 生产零调用。
   `internal/` 的导入规则使第三方库无法成为 `token` 包的调用方。
4. **方案选 A（保留兜底 + 显式能力判定 + 组合根守卫 + 文档）**：不引入严格构造器
   （B，保护力并不比守卫强、却要改公共构造），不删除兜底（C，会破坏大量测试与
   非事务装配，且对生产正确性没有收益）。实现只有一个小方法、两个守卫测试和文档。
5. **守卫有判别力（已实测）**：把两处生产装配的 `auditBus` 临时换成普通
   `eventBus`，两个新守卫都失败；恢复后通过。行为测试同样会失败，但守卫把原因
   直接指到装配能力上。
6. **viper 选 (b)：删除两处无效的 `viper.AutomaticEnv()`，把环境面钉在 3 个显式
   `BindEnv` 上。** 文档只承诺 `AURORA_API_KEY`、`AURORA_SERVER_HOST`、
   `AURORA_SERVER_PORT`；`AURORA_ENV` 由 `os.Getenv` 直接读取，不经 viper。
7. **改前的实际行为不是“无效”，而是“匹配了没人文档化的名字”**：Viper 的
   AutomaticEnv 把 key 大写后原样查环境变量，带点 key 匹配 `LOG.LEVEL`、
   `API.RATELIMIT.REQUESTS` 这类名字；且它排在 `BindEnv`、配置文件与默认值之前。
   删除后这类旁路不再生效。
8. **不做 (a)**：`SetEnvPrefix("AURORA")` + `SetEnvKeyReplacer(".", "_")` 会把
   约 18 个配置键变成未文档化的 `AURORA_*` 变量（含嵌套键命名歧义），是无声扩大
   环境面，没有需求与文档依据。
9. **新增 2 个判别性环境变量测试**：临时还原 `AutomaticEnv` 后两个测试都失败，
   恢复后通过；3 个文档化的变量仍由既有测试覆盖，优先级链不变。
10. **本轮无提交、无推送**；门禁结果见 §8，限制见 §9。

## 2. 生产装配表

“入口”指最终二进制；“装配位置”是真正构造 `token.TokenService` 的那一行。

| 入口                  | 装配位置                                                                                                                          | 传给 `token.NewService` 的 bus     | 事务管理器                            | 链                                             | 审计写位置 | 守卫                              |
| --------------------- | --------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------- | ------------------------------------- | ---------------------------------------------- | ---------- | --------------------------------- |
| CLI `aurora`          | [token.go](../../cmd/aurora/cmd/token.go#L71)                                                                                     | `*infraevents.TransactionAuditBus` | `*sqlite.TxManager`（`repo.GetDB()`） | `*blockchain.Chain`（`InitWithError`，持久化） | 操作事务内 | `cmd` 包守卫 + `RecordsAuditInTx` |
| REST `aurora-api`     | [server.go](../../internal/api/server.go#L47) → `container.Open` → [container.go](../../internal/app/container/container.go#L166) | 同上                               | 同上                                  | `blockchain.NewWithDB(db)`                     | 操作事务内 | `container` 包守卫                |
| 桌面 `aurora-desktop` | [deskapp.go](../../desktop/internal/deskapp/deskapp.go#L270)（`api.NewServer`）→ `container.Open`                                 | 同上                               | 同上                                  | 同上                                           | 操作事务内 | `container` 包守卫（间接覆盖）    |

- `cmd/api/main.go` 不直接构造 token 服务：它只启动 `api.NewServer`，后者调用
  `container.Open`。桌面端同一路径。
- 两处装配都同时构造了普通 `SyncEventBus` 并订阅审计 handler（兜底/旧 pending
  行投递路径），但传给服务的是包在它外面的 `TransactionAuditBus`
  （[transaction_bus.go](../../internal/infra/events/transaction_bus.go#L49)）。
- 生产链 `*blockchain.Chain` 实现 `BlockTransactionWriter`
  （[block.go](../../internal/infra/blockchain/block.go#L186)），
  `WithBlockTransaction` 用同一个 `txManager` 回调，回调拿到的 `*sql.Tx` 非 nil。

## 3. 兜底窗口的可达性

`recordEvent`（[service.go](../../internal/domain/token/service.go#L228)）的语义：

1. bus 不实现 `EventRecorder` → `captured=false`，调用方在业务事务提交后执行
   `Publish`；发布失败返回 `ErrAuditPublishFailed`（“已提交、勿重试”）。
2. `tx == nil`（事务管理器是 no-op/mock，或 `withWriteTransaction` 拿到 nil）→
   同样回落。`NewServiceWithoutTx` 安装的 `noOpTxManager` 永远传 nil。

生产可达性逐项排除：

| 条件                                   | CLI                                            | API / 桌面（container）                         | 结论         |
| -------------------------------------- | ---------------------------------------------- | ----------------------------------------------- | ------------ |
| bus 不是 `EventRecorder`               | 传 `TransactionAuditBus`，实现 `RecordInTx`    | 同                                              | 不成立       |
| `txManager` 为 nil 或 no-op            | `sqlite.NewTxManager(repo.GetDB())`            | `sqlite.NewTxManager(tokenRepo.GetDB())`        | 不成立       |
| 链不支持块事务、回调拿不到 tx          | 生产链持久化并实现 `BlockTransactionWriter`    | 同                                              | 不成立       |
| `CreateToken`（R17）的审计写           | 直接用 `txManager.WithTransaction`             | 同                                              | 不成立       |
| allowance 系列（无块）                 | `withWriteTransaction` + 真实 txManager        | 同                                              | 不成立       |

因此**默认装配下兜底不可达**：审计行与业务写同事务提交，审计写失败整笔回滚并返回
普通数据库错误。这个结论依赖两个组合根的“装配选择”，而选择是运行时参数、类型
系统不强制——这是 §6 守卫要锁的东西。

兜底本身仍有明确的非生产用户（§4）：它们正是 `phase9-audit-window.md` §5.2
设计里保留 fallback 的原因——内存仓储、fake 链、测试 double 不该被迫实现事务内
记录。兜底装配下的“提交后 Publish / ErrAuditPublishFailed / outbox”窗口没有变化，
`docs/cli.md` 已有面向用户的行为说明。

## 4. 剩余兜底用户清单

| 位置                                                                                                                                                                                           | 构造次数                                        | 装配                                         | 走兜底的原因                           |
| ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------- | -------------------------------------------- | -------------------------------------- |
| [service_test.go](../../internal/domain/token/service_test.go)                                                                                                                                 | 44 处 `NewService` + 2 处 `NewServiceWithoutTx` | mock bus、mock tx manager（回调传 nil）      | bus 无 recorder；事务恒为 nil          |
| [service_create_audit_test.go](../../internal/domain/token/service_create_audit_test.go)                                                                                                       | 1 处                                            | mock bus                                     | 专门覆盖 R17 的兜底发布/失败语义       |
| [service_payload_property_test.go](../../internal/domain/token/service_payload_property_test.go)、[audit_publish_property_test.go](../../internal/domain/token/audit_publish_property_test.go) | 各 1 处                                         | mock bus                                     | 属性测试覆盖兜底路径                   |
| [token_create_audit_test.go](../../internal/app/container/token_create_audit_test.go)                                                                                                          | 3 处                                            | 1 处计数 recorder 包装 + 2 处普通 sync bus   | 前者验证事务内记录，后两者保留兜底语义 |
| [audit_atomic_integration_test.go](../../internal/infra/sqlite/audit_atomic_integration_test.go)                                                                                               | 2 处                                            | `TransactionAuditBus`（默认）与普通 sync bus | 同一文件内对照“事务内捕获”与“兜底投递” |
| [onchain_transaction_atomicity_test.go](../../internal/infra/sqlite/onchain_transaction_atomicity_test.go)                                                                                     | 1 处                                            | 普通 `SyncEventBus`                          | 只关心回滚，不需要审计捕获             |
| [recovery_test.go](../../e2e/recovery_test.go)、[token_e2e_test.go](../../e2e/token_e2e_test.go)                                                                                               | 5 处                                            | e2e 内存 bus + `noOpTxManager`               | 内存装配，无 SQL 事务                  |
| [native_token_test.go](../../desktop/internal/deskapp/native_token_test.go)                                                                                                                    | 1 处                                            | 普通 `SyncEventBus` + 真实 SQLite tx manager | 只缺 recorder 能力，仍走兜底           |
| [token_audit_atomic_bench_test.go](../../bench/token_audit_atomic_bench_test.go)                                                                                                               | 1 处                                            | `atomic` 开关切换两种 bus                    | 基准显式对比两条路径                   |

- 合计：生产 2 处，测试/基准 62 处（域包 49，其它 13）。
- `NewServiceWithoutTx` 在 `internal/` 生产代码中零调用，只被域测试使用。
- “外部库调用方”不存在：`internal/domain/token` 的导入路径含 `internal`，模块外
  代码无法导入；嵌套桌面模块的路径前缀仍是 `github.com/pplmx/aurora`，属于同仓
  调用方，不构成兼容性约束。

## 5. 方案比较与推荐

| 方案 | 做法                                                                                         | 保护力                                                                                     | 改动面 / 风险                                                                      | 结论     |
| ---- | -------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------ | ---------------------------------------------------------------------------------- | -------- |
| A    | 保留兜底；新增 `RecordsAuditInTx` 能力判定；两个组合根加守卫测试；文档写清不可达性与兜底用户 | 装配回退到普通 bus 时测试立即失败，且失败信息指向“兜底被选中”；行为测试继续兜底            | 1 个小方法 + 2 个测试 + 文档；不改变任何运行时路径                                 | **推荐** |
| B    | 新增严格构造器（要求 `EventRecorder`），生产根用它，`NewService` 留给测试                    | 只能约束“用了严格构造器的地方”；新根仍可误用 `NewService`，保护力不比 A 强                 | 改公共构造与调用点；类型上 `TransactionAuditBus` 同时满足 `EventBus`，只多一层包装 | 不推荐   |
| C    | 删除兜底：`recordEvent` 失败即报错，所有装配必须提供 recorder 与真实事务                     | 最强（编译期/运行期强制），但破坏测试 double、e2e、sqlite 兜底回归与 `NewServiceWithoutTx` | 大改测试与公共 API；非事务装配失去表达方式；对生产正确性无新增收益                 | 不推荐   |

选 A 的理由：

1. 生产窗口的闭合已经由实现（A2，R15）完成，本轮缺口是“**这个闭合没有被单独
   钉住**”：成功的 mint 在兜底装配下仍会由订阅的 handler 写出恰好一行 `events`，
   所以只断言“调用后有一行”的成功路径测试区分不了两条装配。
2. 守卫直接断言 `EventRecorder` 能力，失败信息能指出是兜底被选中；不需要改公共
   构造即可获得判别力。
3. 兜底仍被大量测试与非事务装配使用，删除它属于为了“更严格”而扩大改动面。

## 6. 已实现的守卫

**能力判定（生产代码，只读）**：`(*TokenService).RecordsAuditInTx`
（[service.go](../../internal/domain/token/service.go#L176)）。

- 返回 `true` 当且仅当：`txManager` 非 nil、不是 `noOpTxManager`（值或指针），且
  `eventBus` 实现了 `EventRecorder`。
- 方法只回答“这个装配是否具备事务内记录的能力”，不触发任何写入；它存在的理由是
  给组合根的守卫测试一个可断言的接缝，注释已写明。

**组合根守卫**：

| 测试                                                                                                                                         | 断言                                                                                       |
| -------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------ |
| [audit_atomic_wiring_test.go](../../internal/app/container/audit_atomic_wiring_test.go) 的 `TestDefaultWiringUsesTransactionalAuditRecorder` | `container.TokenService` 是 `*token.TokenService` 且 `RecordsAuditInTx()` 为真             |
| [token_audit_atomic_test.go](../../cmd/aurora/cmd/token_audit_atomic_test.go) 的 `TestCLITokenServiceUsesTransactionalAuditRecorder`         | `newTokenService()` 返回的服务 `RecordsAuditInTx()` 为真                                   |
| [audit_wiring_test.go](../../internal/domain/token/audit_wiring_test.go) 的 `TestRecordsAuditInTx`                                           | 普通 bus、`NewServiceWithoutTx`、nil 事务管理器都为假；recorder bus + 真实 tx manager 为真 |

**既有行为测试（不改语义，继续覆盖兜底与契约）**：

- `container`：`TestDefaultWiringRecordsAuditInOperationTransaction`、
  `TestDefaultWiringRollsBackWhenAuditWriteFails`。
- `cmd`：`TestCLITokenWritesCaptureAuditInOperationTransaction`、
  `TestCLIAuditWriteFailureIsOrdinaryError`、`TestCLICleanupDrainsLegacyPendingRows`。
- 域包：`ErrAuditPublishFailed`、fallback publish、`token.create` 兜底等既有测试。

**判别力验证（临时改动，已恢复）**：

1. 把 `container.go` 的 `auditBus` 换成 `eventBus` →
   `TestDefaultWiringUsesTransactionalAuditRecorder` 失败，信息为
   “container.Open must wire the TransactionAuditBus”。
2. 把 `token.go` 的 `auditBus` 换成 `eventBus` →
   `TestCLITokenServiceUsesTransactionalAuditRecorder` 失败。
3. 恢复后两者通过；工作区 `git diff` 不包含这两处临时改动。

## 7. viper 环境变量面

### 7.1 文档承诺的面

| 变量                 | 读取方式                                                                                 | 文档位置                                                                       |
| -------------------- | ---------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------ |
| `AURORA_API_KEY`     | `viper.BindEnv("api.key", ...)`（[config.go](../../internal/config/config.go#L178)）     | README、[../api.md](../api.md)、[config/aurora.toml](../../config/aurora.toml) |
| `AURORA_SERVER_HOST` | `viper.BindEnv("server.host", ...)`（[config.go](../../internal/config/config.go#L184)） | 同上                                                                           |
| `AURORA_SERVER_PORT` | `viper.BindEnv("server.port", ...)`（[config.go](../../internal/config/config.go#L185)） | 同上                                                                           |
| `AURORA_ENV`         | `os.Getenv`（[config.go](../../internal/config/config.go#L355)），不经 viper             | [../api.md](../api.md) §认证                                                   |

监听地址的优先级（flag > env > 配置文件 > 默认）由 `BindEnv` 加 `cmd/api` 的
`resolveAddr` 实现，已有 `TestLoad_EnvOverridesServerHostPort`、
`TestLoad_EnvHostPortWinsWithConfigFilePresent`、
`TestConfigPrecedenceEnvFileDefaults`、`TestResolveAddr_Precedence` 覆盖。

### 7.2 改前行为

- `config.Load()` 与 CLI 的 `initConfig()` 都调用 `viper.AutomaticEnv()`，但没有
  `SetEnvPrefix`/`SetEnvKeyReplacer`。
- Viper 1.21 的 `find` 顺序是：`Set` 覆盖 → 已改变的 flag → AutomaticEnv →
  `BindEnv` → 配置文件 → 默认值。AutomaticEnv 用“key 大写、点号保留”查环境变量，
  所以 `LOG.LEVEL`、`API.RATELIMIT.REQUESTS`、`HTTP.TIMEOUT` 这类变量会生效，且
  优先于显式绑定、配置文件与默认值。
- 文档化的 `AURORA_*` 名字一个都匹配不到 AutomaticEnv，三个能工作的变量全部来自
  `BindEnv`。也就是说：**能生效的是没人文档化的旁路，文档化的面靠显式绑定。**

### 7.3 为什么不做 (a)

给 AutomaticEnv 加 `SetEnvPrefix("AURORA")` 与 `SetEnvKeyReplacer(".", "_")` 会让
下列 key 全部变成环境变量：`AURORA_SERVER_HOST/PORT`、`AURORA_LOG_LEVEL/PATH`、
`AURORA_DB_PATH`、`AURORA_API_KEY`、`AURORA_API_RATELIMIT_*`、
`AURORA_API_CORS_ALLOWEDORIGINS`、`AURORA_ORACLE_SCHEDULER_CHECKINTERVAL`、
`AURORA_LOTTERY_DEFAULTCOUNT`，CLI 侧还有 `AURORA_MIGRATE_*`、
`AURORA_I18N_LOCALE`、`AURORA_HTTP_*`。这：

1. 是未文档化、未测试的新环境面，等于静默扩大运维接口；
2. 嵌套 key 的大小写/分隔符拼写（`RATELIMIT`、`ALLOWEDORIGINS`）没有约定；
3. 没有用户需求或文档依据支持“所有配置都可用环境变量覆盖”。
   若未来要做，应作为独立变更：统一命名规则、全量文档、逐键测试，再把
   `AutomaticEnv` 加回来；而不是为了“让调用有效”顺手打开。

### 7.4 实施的 (b)

- 删除 [config.go](../../internal/config/config.go)（`Load`）与
  [root.go](../../cmd/aurora/cmd/root.go)（`initConfig`）里的
  `viper.AutomaticEnv()`，原位留下“为什么不再调用/重开条件”的注释。
- 保留 3 个显式 `BindEnv`；`AURORA_ENV` 的 `os.Getenv` 不变。
- 行为变化只影响未文档化的“字面带点环境变量”：它们不再覆盖配置。文档化的 3 个
  变量与 `AURORA_ENV` 行为不变。
- 文档同步：[config/aurora.toml](../../config/aurora.toml) 顶部写明环境面；
  [../api.md](../api.md) 增加同义段落；[../cli.md](../cli.md) 的“配置诊断”写明
  CLI 不读通用环境变量。

### 7.5 环境优先级测试

| 测试                                                   | 锁定内容                                                                             |
| ------------------------------------------------------ | ------------------------------------------------------------------------------------ |
| 既有 `TestLoad_EnvOverridesServerHostPort`             | `AURORA_SERVER_HOST`/`PORT` 覆盖默认值                                               |
| 既有 `TestLoad_EnvHostPortWinsWithConfigFilePresent`   | env 覆盖配置文件                                                                     |
| 既有 `TestLoad_EnvKeyStillWinsWithConfigFilePresent`   | `AURORA_API_KEY` 与文件共存                                                          |
| 既有 `TestConfigPrecedenceEnvFileDefaults`（property） | env > 文件 > 默认的随机化属性                                                        |
| 既有 `TestResolveAddr_Precedence`                      | flag > 已解析配置                                                                    |
| 新增 `TestLoad_EnvSurfaceIsExplicit`                   | `LOG.LEVEL`、`API.RATELIMIT.REQUESTS`、`AURORA_LOG_LEVEL`、`AURORA_DB_PATH` 都不生效 |
| 新增 `TestInitConfig_IgnoresDottedEnvKeys`             | CLI 的 `HTTP.TIMEOUT` 字面量不覆盖默认 `10s`                                         |

**判别力验证（临时改动，已恢复）**：在 `Load` 与 `initConfig` 临时恢复
`viper.AutomaticEnv()` 后，`TestLoad_EnvSurfaceIsExplicit` 报 `LOG.LEVEL` /
`API.RATELIMIT.REQUESTS` 生效，`TestInitConfig_IgnoresDottedEnvKeys` 报
`http.timeout=1s`；删除后通过。

## 8. 验证

本轮实际执行（命令均在 `/workspace/aurora`）：

```bash
gofmt -l -s <本轮改动文件>
goimports -l <本轮改动文件>
CGO_ENABLED=0 go test ./...
CGO_ENABLED=0 go vet ./...
golangci-lint run <本轮改动的包>
CGO_ENABLED=1 go test -race -count=1 ./internal/domain/token/ ./internal/app/container/ ./internal/config/ ./cmd/aurora/cmd/
rumdl check docs/quality/phase16-audit-config.md docs/api.md docs/cli.md
```

- `gofmt -l -s` 与 `goimports -l`：本轮改动的 8 个 Go 文件无输出。
- `CGO_ENABLED=0 go test ./...`：退出码 0，全部包 `ok`（含 `cmd/aurora/cmd`、
  `internal/app/container`、`internal/config`、`internal/domain/token`、
  `internal/infra/sqlite` 与 `internal/repocheck`）。
- `CGO_ENABLED=0 go vet ./...`：退出码 0。
- `golangci-lint run`（仓库配置，全仓）：`0 issues`。
- `CGO_ENABLED=1 go test -race -count=1`：四个被触达的包全部 `ok`
  （`domain/token` 2.0s、`app/container` 8.4s、`config` 1.2s、
  `cmd/aurora/cmd` 92.8s）。
- 嵌套桌面模块 `cd desktop && CGO_ENABLED=0 go vet ./...`：退出码 0
  （桌面端经 `container.Open` 复用同一装配，新增方法不改变其编译面）。
- `just coverage-floor`：13 个包全部达标（`domain/token` 91.1%、
  `app/container` 87.2%），`floor 80%: ok`。
- `rumdl check` 对本文与两份被改文档：`No issues found in 3 files`。其中
  `docs/cli.md` 的两行既有表格对齐（MD060）由 `rumdl check --fix` 顺带修正，
  是同一文件内的纯空白变化。
- 临时 mutation 验证（换 bus、恢复 AutomaticEnv）不是门禁的一部分，只为证明新
  测试有判别力；两处临时改动均已恢复，`git diff` 可核对。

## 9. 限制与未决

1. **守卫是测试级约束，不是运行时/编译期强制**：新增第三个组合根时，必须把它
   加进守卫列表，否则仍可能误选兜底。仓库当前只有两个生产构造点，已全部覆盖。
2. **能力判定不等于“记录一定成功”**：`RecordsAuditInTx` 只检查 bus 能力与事务
   管理器类型，无法证明传入的 `EventRecorder` 真会写库；后一半由
   `TestDefaultWiringRollsBackWhenAuditWriteFails` 等行为测试兜住。
3. **兜底装配的崩溃窗口未关闭**：内存/测试装配仍走提交后 `Publish`，
   `ErrAuditPublishFailed` 与 outbox 语义保留；`docs/cli.md` 已说明这是兜底专用。
4. **环境面删除只影响未文档化名字**：形如 `LOG.LEVEL` 的变量不再生效；如果生产
   环境有人依赖它，属于未文档化用法，本轮没有兼容性承诺。
5. **共享阶段文档未改**：[final-report.md](final-report.md) 的“已知债务”条目、
   [phase0-deadcode.md](phase0-deadcode.md) 的 AutomaticEnv 记录保持原样；本轮
   结论以本文为准，未编辑它们（任务约束）。
6. **未运行**：TLA+ `just formal`（不改模型）、桌面行为测试与截图（未改桌面
   模块，只新增根模块方法与测试）；数据库、迁移、API 路由均未改动。
7. **未提交、未推送**：按任务要求停在已实现、已验证的工作区状态。
