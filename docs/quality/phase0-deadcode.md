# 阶段 0：依赖与死代码分析

**分析日期：** 2026-12-11  
**基线提交：** `44aba9f6`  
**范围：** 根模块（`cmd/`、`internal/`、`tools/`、`e2e/`）与嵌套模块 `desktop/`。  
**判据：** 沿用 [ablation.md](../ablation.md)：导出符号在非测试的生产代码中是否有真实调用者；
测试基础设施与跨模块（桌面）调用单独分类，不按“生产零调用”直接删除。

> 本文件是阶段 2 的输入，不是删除许可。每一项在删除前仍需复核调用点、跑全量测试
> 与关键路径基准；结论变化时更新本文件。

**阶段 2 执行记录（2026-12-11）：** “确定安全”2 项、事件类型模型、i18n
`LoadLocaleFile`/`AvailableLocales` 已删除（生产 ~393 行、绑定测试 954 行）；结果、
行为不变证明与“删一半不可达”的阻塞证据见
[phase2-refactor.md](phase2-refactor.md)。本文件保留阶段 0 时点的分析。

## 1. 方法与证据

全程只读，未执行 `gofmt -w`、未改 `go.mod`、未删代码。

```bash
cd /workspace/aurora
go mod tidy -diff && (cd desktop && go mod tidy -diff)   # 两个模块均无输出，exit 0

# 函数级可达性（工具安装到仓库外）
GOBIN=/tmp/aurora-baseline/bin go install golang.org/x/tools/cmd/deadcode@latest
/tmp/aurora-baseline/bin/deadcode ./...              # 根模块
/tmp/aurora-baseline/bin/deadcode -test ./...        # 计入测试调用
(cd desktop && /tmp/aurora-baseline/bin/deadcode ./...)
(cd desktop && /tmp/aurora-baseline/bin/deadcode -test ./...)

CGO_ENABLED=0 go vet ./... && (cd desktop && CGO_ENABLED=0 go vet ./...)
/tmp/aurora-baseline/bin/staticcheck -checks=U1000 ./...
/tmp/aurora-baseline/bin/dupl -t 60 ./internal ./cmd ./tools
```

- `deadcode`（只用函数）：根模块 104 行 / 99 个符号；desktop 5 个符号。
- `deadcode -test`：根模块只剩 2 条（其中 `e2e/testmain.go:TestMain` 是工具对非
  `_test.go` 测试入口的误报）；desktop 为 0。说明其余“生产零调用”符号都有真实测试
  在使用，属于测试基础设施。
- `go vet`（含 unreachable 分析器）与 staticcheck U1000/SA 系列均为 0 告警。
- `dupl -t 60`：根模块 88 组、desktop 33 组，绝大多数在测试内部。

## 2. 未用依赖

**结论：0 个。** 两个模块 `go mod tidy -diff` 无差异；每个直接 `require` 都能找到
导入文件。

| 模块                                  | 生产导入文件 | 测试导入文件 | 说明                                              |
| ------------------------------------- | -----------: | -----------: | ------------------------------------------------- |
| `filippo.io/edwards25519`             |            2 |            1 | VRF 与账本签名                                    |
| `github.com/go-chi/chi/v5`            |            9 |           12 | 路由与中间件                                      |
| `github.com/google/uuid`              |            8 |            0 | 领域 ID / 事件 ID                                 |
| `github.com/rs/zerolog`               |            1 |            1 | `internal/logger`                                 |
| `github.com/spf13/cobra`              |           24 |            5 | CLI                                               |
| `github.com/spf13/pflag`              |            0 |            2 | cobra 传递依赖；仅测试直接使用，tidy 视为直接依赖 |
| `github.com/spf13/viper`              |           12 |           28 | 配置                                              |
| `github.com/stretchr/testify`         |            0 |          309 | 测试依赖                                          |
| `modernc.org/sqlite`                  |           13 |           14 | 纯 Go SQLite                                      |
| desktop `github.com/egoist/mygo`      |           52 |           76 | 桌面 UI；`tool` 指令 + `just desktop-package`     |
| desktop `github.com/pplmx/aurora`     |           27 |           44 | `replace ../` 的根模块                            |
| desktop `github.com/spf13/viper`      |            2 |            3 | 桌面配置                                          |
| desktop `github.com/stretchr/testify` |            0 |          102 | 桌面测试                                          |

## 3. 死 API 候选

### A. 可删除（全仓零调用，无测试依赖）

| 位置                                       | 符号                       | 证据                                                                        | 生产 LOC |
| ------------------------------------------ | -------------------------- | --------------------------------------------------------------------------- | -------: |
| `internal/api/middleware/ratelimit.go:108` | `FixedWindowLimiter.Reset` | `deadcode -test` 仍报告；`rg -n '\.Reset\(' internal/api/middleware` 无调用 |        5 |
| `desktop/internal/nativeui/text.go:34`     | `colonText`                | 仅 `label_text_test.go` 自测；生产走 `i18n.Colon()`                         |        4 |

### B. 生产零调用、测试只在自测它（需评审）

| 位置                                                                              | 符号 / 范围                                                 | 生产引用 |     测试 | 建议                                                                                                                                    |
| --------------------------------------------------------------------------------- | ----------------------------------------------------------- | -------: | -------: | --------------------------------------------------------------------------------------------------------------------------------------- |
| `internal/domain/events/types_{lottery,nft,oracle,token,voting}.go`、`helpers.go` | 12 个具体事件类型 + 24 个 getter + `base64DecodeField`      |        0 | 同包自测 | **最大单笔**。约 326 行 + 5 个自测文件；保留 `Event` 接口、`BaseEvent`、`NewStoredEvent`（事件存储/总线在用）。删前确认没有外部解码需求 |
| `internal/i18n/i18n.go:453`                                                       | `LoadLocaleFile`                                            |        0 |   1 文件 | 自 2026-04-05 引入后未接任何入口。二选一：补入口，或删除（约 30 行）                                                                    |
| `internal/i18n/i18n.go:268`                                                       | `Translator.AvailableLocales`                               |        0 |   1 文件 | 随上一项处理（约 8 行）                                                                                                                 |
| `internal/api/handler/oracle.go:50`                                               | `NewOracleHandler`                                          |        0 |    43 处 | 生产用 `NewOracleHandlerWithFetcher`；可改测试后删除（6 行）                                                                            |
| `internal/api/handler/helpers.go:219`                                             | `writeInternalError`                                        |        0 |     1 处 | 可删（6 行），测试同步改                                                                                                                |
| `cmd/aurora/cmd/error.go:51`                                                      | `wrapCLIErrorf`                                             |        0 |     1 处 | 可删（4 行），测试同步改                                                                                                                |
| `internal/api/server.go:149`                                                      | `Server.MetricsHandler`                                     |        0 |     1 处 | 注释声明为独立 metrics 端口预留；评审后决定（14 行）                                                                                    |
| `internal/netguard/host.go:58`                                                    | `IsBlockedHost`                                             |        0 |     3 处 | 生产走 `HostBlocked`/`ValidateDialAddress`；保留为策略单测面或删（10 行）                                                               |
| `internal/infra/http/fetcher.go:187/197/222`                                      | `WithUserAgent` / `NewFetcherWithTimeout` / `WithRateLimit` |        0 |     5 处 | 测试用来构造受限 fetcher；按测试基础设施保留                                                                                            |
| `internal/app/container/ports.go:181`                                             | `Container.VotingTransactions`                              |        0 |     1 处 | 与 `Services` 接口对称；保留或整组评审                                                                                                  |

### C. 根模块 deadcode 误报，桌面生产在用（必须保留）

`Container.{LotteryRepository,VotingRepository,NFTRepository,OracleRepository,Token,
TokenTransactions,NFTTransactions,Fetcher,Backup,PendingAuditList,PendingAuditModules}`、
`api.Server.{Services,OracleHealthStats}`、`i18n.Translator.SetLocale`、`i18n.JoinWords`、
`i18n.LocalizeVerifyStatus`、`logger.Close` 均被 `desktop/internal/deskapp` 或桌面
`main` 调用。根模块的 `deadcode` 看不到另一个模块，不能据此删除。

### D. 测试基础设施（生产零调用，保留）

`domain/{nft,oracle}.NewInmemRepo`、`nft/token.NewServiceWithoutTx`、
`votingapp.NewCastVoteUseCaseWithoutTx`、`token.NewToken`、`events.NewBaseEvent`
（注释明确说明仅供测试）、`events.NewAuditHandler`、`blockchain.{Init,Get,Close,
ResetForTest}`、`store.{Close,ResetForTest}`、`logger.{Debug,Printf}`、desktop
`Runtime.Router`/`App.Services`/`auroraTheme*`。删除它们只会把真实测试改成手工拼装。

## 4. 重复实现（生产代码，阶段 2 候选）

| A                                                             | B                                     | 差异 / 合并风险                                                                 |
| ------------------------------------------------------------- | ------------------------------------- | ------------------------------------------------------------------------------- |
| `domain/nft/entity.go` 的 `ValidateRecipient`/`isZeroAddress` | `domain/token/validator.go` 同名      | 同一“拒绝全零 32 字节公钥”规则；哨兵不同；需共享包，中风险                      |
| `app/tokenapp/decode.go` 的 base64 解码                       | `app/nftapp/decode.go`                | token 版无长度校验；合并为带期望长度的 helper，低风险                           |
| `infra/events/outbox.go` 指数退避                             | `app/oracleapp/scheduler.go` 指数退避 | 参数/上限不同且有时序测试；抽 `utils/backoff`，低-中风险                        |
| `infra/events/event_store.go` `GetByType` / `GetByModule`     | 同文件                                | 19 行仅 WHERE 列不同；可参数化固定列名，低风险                                  |
| `infra/events/event_store.go` 构造器                          | `infra/events/replay.go` 构造器       | open + createTables + 权限收紧重复；抽 `openOwnedSQLite` 会触及启动路径，中风险 |
| `infra/sqlite/{lottery,nft,token,voting,oracle}.go` 构造器    | 彼此                                  | 25 行 ×5 同型；抽公共构造 helper，中风险                                        |
| `app/tokenapp/mint.go`                                        | `app/tokenapp/burn.go`                | 53 行结构克隆；泛化会降低可读性，收益约 45 行，不建议                           |
| `app/tokenapp` 8 处 `tokenDTO` 转换                           | 同包                                  | 可抽 `tokenInfoDTO`，低风险                                                     |
| `cmd/aurora/cmd/oracle_source.go` enable/disable              | 同文件                                | 21 行同构，可抽 `setSourceEnabled(bool)`                                        |
| `api/handler/token.go` Approve/Transfer/TransferFrom          | 同文件                                | 27 行同构，显式写法更易读，低优先                                               |

**有意保留的重复：** 自举 schema 与 `migrations/`（新库/旧库两条启动路径）、生成的
`messages_zh_hant.go`（单一事实源在 `tools/genzhhant`）、三个二进制入口各自的
`Version/BuildTime` 变量（`-X` 路径不同）。

## 5. 过期特性开关与配置

- `config/aurora.toml` 的 19 个 key 全部有读取点；`TestEveryConfigKeyAppearsInTheSample`
  与 `TestUnknownSectionsNamesTablesNothingReads` 通过，没有“示例里有、代码不读”的 key。
- 已移除的 `db.type` 不再出现（`internal/config/config.go` 注释说明）。
- **隐含无效开关：** `cmd/aurora/cmd/root.go` 与 `internal/config/config.go` 的
  `viper.AutomaticEnv()` 对带点 key 实际无效（viper 1.21 只用点号拼环境变量名，
  代码没有 `SetEnvKeyReplacer`）；真正生效的是显式 `BindEnv`。建议删除无效调用，
  或增加替换器并补文档——阶段 2 评审。
- **暂缓删除：** `migrations/000002_token_transfers.up.sql` 的 `token_transfers` 表
  生产零引用，但删除历史迁移不可逆；[ablation.md](../ablation.md) 已记录，维持保留。
- **预留错误码：** `NOT_TOKEN_OWNER`、`DUPLICATE_TRANSFER`、`INVALID_SIGNATURE`、
  `STORAGE_NOT_INIT` 没有生产者，但 [api.md](../api.md) 已声明为保留码；删除等于撤回
  文档承诺，维持保留。

## 6. 不可达路径

- `go vet`（unreachable）与 staticcheck U1000/SA 系列：根模块、desktop 均 0 告警。
- 手工扫描 `if false/true`、`for false/true`、`len(x)<0`、`x==nil && x!=nil`、
  空错误分支：无命中。
- 仅确认的“不可达”是第 5 节的预留错误码；按文档保留。

## 7. 缺口

- 未跑全量 `just test`/`just verify`/桌面测试来验证“删除后仍全绿”；删除时逐项验证。
- `deadcode` 只覆盖函数；导出类型、结构体字段、常量、接口方法未做全仓穷举。
- `logger.With` 的工具结论自相矛盾（默认报告不可达，`-test` 不报告，且无调用点），
  未确认前不删除。
- `dupl` 只逐组人工检查了生产 clone；测试内部克隆未逐组核对。
- 未做运行时覆盖率交叉分析；`docs/ablation.md` 已删除项未重复列入。

## 8. 阶段 2 可安全删除的 LOC 估计

| 档位         | 内容                                                                               |                         生产 LOC |
| ------------ | ---------------------------------------------------------------------------------- | -------------------------------: |
| **确定安全** | `FixedWindowLimiter.Reset` + desktop `colonText`                                   |                      **约 9 行** |
| **需评审**   | 类型化事件模型 326 + i18n 38 + 零散 test-only 导出约 63                            | **约 427 行（生产代码的 0.9%）** |
| **不可删**   | 测试基础设施、桌面跨模块 API、自举 schema/migrations、生成的 i18n 表、三套版本变量 |                                — |

**对“删减一半代码”的含义：** 生产代码共 49,085 行，测试代码 89,215 行。硬约束禁止
删除或弱化测试；生产代码里函数级死代码已在此前多轮消融（见
[ablation.md](../ablation.md)）中清完，本轮上限约为 0.9%。阶段 2 将删除全部“确定
安全”项并逐项评审“需评审”项，达不到 50% 时以本表和调用点证据说明阻塞原因，不用
删除功能或测试凑比例。
