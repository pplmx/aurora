# 阶段 8：死代码与重复实现复审

**日期：** 2026-12-11  
**基线提交：** `71e99fbb`（tree `6576c37d33a1efdd3d109caca39d286b5bd8616e`）  
**范围：** 根模块（`cmd/`、`internal/`、`e2e/`、`tools/`）与嵌套模块 `desktop/`；函数级可达性、生产代码重复实现、依赖整洁。  
**性质：** 只读审计；唯一写入是本文档。未改生产代码、测试或 `go.mod`，未提交。  
**前置：** [phase0-deadcode.md](phase0-deadcode.md)、[phase2-refactor.md](phase2-refactor.md)、
[phase6-iteration.md](phase6-iteration.md)、[phase7-iteration.md](phase7-iteration.md)、
[risk-register.md](risk-register.md)。

> 审计期间工作区已有并行任务的未提交改动，因此全部测量在 `git archive HEAD` 的只读快照
> `/tmp/aurora-audit-head` 上完成；快照与 `71e99fbb` 逐文件一致（抽查 `sha256sum` 与
> `git show HEAD:<path>` 相同）。其它任务集成后应按第 10 节在最终 HEAD 重跑。

## 1. 结论

1. **阶段 6–7 没有引入函数级死代码。** 根模块 `deadcode` 73 条记录（含 1 条
   `e2e/testmain.go` 的 `TestMain` 工具误报），`deadcode -test` 只剩这 1 条；
   desktop 4 条，`-test` 后 0。staticcheck U1000 与 `go vet` 在两个模块均 0 告警。
   阶段 6 生产代码净增 246 行（`+383/-137`，9 个 `internal/infra/sqlite` 文件），
   阶段 7 生产代码净增 **0** 行；新增的 FTS 助手、Outbox 与导入路径代码都有生产
   调用点。
2. **可立即安全删除的可执行生产代码为 0 行。** 无争议的清理是 4 处失效或错位注释，
   共 15 行注释需要删除或移回原位，不改变任何行为。
3. **新的重复实现**：阶段 6 把 7 个 `ListMatching*` 包装体变成同一个 14–16 行模板
   （dupl 组总计 100 行克隆）。抽泛型助手可净省约 40–60 行，但会引入闭包参数、
   降低可读性；列为“需评审、低优先”，不计入安全删除上限。
4. **阶段 0 漏报 1 项**：`internal/api/middleware/ratelimit.go:61-67` 的
   `FixedWindowLimiter.Allow`（5 行代码）生产零调用，只有 7 处同包测试直接调用；
   与阶段 2 保留的 test-only 导出同性质，建议保留，或按阶段 2 的同一政策单独处理。
5. **必须保留**：17 个被 desktop 生产代码直接调用的根模块符号、1 个传递依赖
   （`touchesAcrossCJK`）、47 条测试基础设施记录（内存仓储、构造函数、区块链/存储
   reset、fetcher 选项等）、生成的繁体 i18n 表、140 + 28 行 FTS 迁移 SQL（与约
   42 行 Go 生成器镜像）、预留错误码。
6. **“删一半”仍不可达，而且比阶段 2 时更远。** 当前生产 49,904 行、测试 98,786 行、
   总计 148,690 行；一半总代码是 74,345 行，**大于全部生产代码 49,904 行**。
   删掉所有生产代码也只减少 33.6%（离 50% 差 24,441 行），而剩余 24,441 行只能来自
   测试（硬约束禁止）。按证据可删的生产代码上限约 90–110 行（0.18%–0.22%）。
7. **依赖：0 个未使用依赖。** 根模块 `go mod tidy -diff` 干净；desktop 报 2 行
   `go.sum` 差异：阶段 7 的 `929872af` 在 `internal/domain/nft` 新增 rapid 属性测试，
   desktop 测试又导入该包，tidy 因此需要 rapid 的校验和。不影响构建与测试，不是
   未使用依赖，见第 7 节。

> **集成后注（2026-12-11）：** 审计完成后 lead 已执行 `cd desktop && go mod tidy`，
> 只补齐 `go.sum` 的 2 行 rapid 校验和（提交 `14dab275`）；本节与第 7 节的
> `exit 1` 是审计时点的记录，最终 HEAD 上两个模块的 `go mod tidy -diff` 均为空。

## 2. 方法与命令

### 2.1 只读快照

```bash
cd /workspace/aurora
git status --porcelain                 # 审计开始时为空；之后出现并行任务的改动
git archive HEAD | tar -x -C /tmp/aurora-audit-head
sha256sum /tmp/aurora-audit-head/internal/infra/sqlite/lottery.go
git show HEAD:internal/infra/sqlite/lottery.go | sha256sum   # 两个哈希相同
```

### 2.2 工具与结果

```bash
cd /tmp/aurora-audit-head
D=/tmp/aurora-baseline/bin
$D/deadcode ./...
$D/deadcode -test ./...
(cd desktop && $D/deadcode ./...)
(cd desktop && $D/deadcode -test ./...)
CGO_ENABLED=0 go vet ./... && (cd desktop && CGO_ENABLED=0 go vet ./...)
$D/staticcheck -checks=U1000 ./... && (cd desktop && $D/staticcheck -checks=U1000 ./...)
$D/dupl -t 60 ./internal ./cmd ./tools
(cd desktop && $D/dupl -t 60 ./internal ./cmd)
go mod tidy -diff && (cd desktop && go mod tidy -diff)
git ls-files '*.go'
```

| 检查                              | 根模块                            | desktop                           |
| --------------------------------- | --------------------------------- | --------------------------------- |
| `deadcode ./...`                  | 73 条记录                         | 4 条记录                          |
| `deadcode -test ./...`            | 1 条（`TestMain` 误报）           | 0 条                              |
| `staticcheck -checks=U1000 ./...` | 0                                 | 0                                 |
| `CGO_ENABLED=0 go vet ./...`      | 0                                 | 0                                 |
| `dupl -t 60`                      | 91 组；20 组纯生产，克隆 1,008 行 | 33 组；14 组纯生产，克隆 2,099 行 |
| `go mod tidy -diff`               | exit 0（无差异）                  | exit 1（`go.sum` +2 行）          |

说明：

- `deadcode -test` 只报 `e2e/testmain.go:18:TestMain`。该文件不是 `_test.go`，但
  它是测试入口；工具只把 `_test.go` 里的 `TestMain` 当根，因此这是已知误报，不是
  可删代码。
- 根模块默认 `deadcode` 看不到 desktop 模块的调用，所以 `Container.*`、`Server.*`、
  i18n 与 `logger.Close` 等会在根模块被报为不可达；是否可删以 desktop 生产代码为
  准，逐项证据见 4.4.1。
- 额外跑了完整 `staticcheck`（不只 U1000）：只有 3 条既有的 `SA1019`
  （`internal/infra/http/transport.go:45`、
  `internal/infra/http/fetcher_dial_guard_test.go:103`、`:112`，`DialTLS` 弃用）。
  与死代码无关，本次不处理，仅记录。

## 3. 代码量与“删一半”天花板

### 3.1 当前行数

用 `git ls-files '*.go'` 统计（快照内文件与 HEAD 树一致）：

| 模块     |       生产 |       测试 |        合计 | 文件数（生产/测试/合计） |
| -------- | ---------: | ---------: | ----------: | -----------------------: |
| 根模块   |     30,693 |     71,038 |     101,731 |          176 / 294 / 470 |
| desktop  |     19,211 |     27,748 |      46,959 |           78 / 106 / 184 |
| **合计** | **49,904** | **98,786** | **148,690** |      **254 / 400 / 654** |

### 3.2 与阶段 0 / 阶段 2 的对比

- 阶段 0 基线 `44aba9f6`：生产 49,085 行、测试 89,215 行、合计 138,300 行。
  当前相对阶段 0：生产 **+819（+1.67%）**、测试 **+9,571（+10.73%）**、
  合计 **+10,390（+7.51%）**。
- 阶段 2 结束时生产 48,692 行；当前 **+1,212**。阶段 6–7 的净变化是生产
  **+246**，其余增量来自阶段 3–5 与测试/基准。
- 阶段 6–7 合计 55 个文件、`+7,630/-359`；其中生产仅 9 个 sqlite 文件、`+383/-137`，
  其余是属性测试、基准、形式化模型与文档，说明这两轮的增长几乎全在测试侧。

### 3.3 为什么“删一半”不可达

| 口径                 |   行数 | 结论                                                                                     |
| -------------------- | -----: | ---------------------------------------------------------------------------------------- |
| 一半总代码           | 74,345 | **大于全部生产代码 49,904**；删光生产代码也只减少 33.6%，还差 24,441                     |
| 一半生产代码         | 24,952 | 需删除 **50.0% 的生产代码**；等价于整个 desktop（19,211）+ `cmd/aurora`（5,219）+ 522 行 |
| 本轮证据可删生产代码 | 90–110 | 0.18%–0.22%；其中不修改测试的安全删除为 0 行可执行代码                                   |
| 不推荐删除的测试代码 | 98,786 | 硬约束禁止；且它已占总代码 66.4%                                                         |

**结论：** 不是“没找到”，而是算术上不可能。要凑到 74,345 行必须删掉 24,441 行
测试（占测试 24.7%），或删掉一半生产功能/表示层；两者都违反“行为不变、不删测试”
的硬约束。与阶段 2 相比，测试增速（+10.7%）远高于生产（+1.7%），这个目标只会更远。

## 4. 函数级可达性与候选

### 4.1 分类口径

73 条根模块记录按证据分为三类（c = c1 18 + c2 47；附录 A 给出逐包清单）：

| 分类            | 含义                                         |                  条数 | 可执行生产 LOC |
| --------------- | -------------------------------------------- | --------------------: | -------------- |
| a 安全删除      | 全仓无调用或纯注释残留，不改测试             | 0（4 处注释另见 4.2） | 0              |
| b 需评审/仅测试 | 生产零调用，但删除要改测试或涉及预留表面     |                     8 | 50（含注释）   |
| c 必须保留      | desktop 跨模块 API、测试基础设施、工具误报等 |                    65 | —              |

### 4.2 a 类：可立即清理（仅注释，无行为变化）

| 位置                                        | 问题                                                                                                                              | 证据                                                                                | 清理                      |
| ------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------- | ------------------------- |
| `internal/api/middleware/ratelimit.go:107`  | `// Reset clears all tracked state …` 挂在 `peerIPKey` 上                                                                         | 阶段 2 的 `3b2aa936` 删了 `Reset` 方法但留下注释；全仓 `rg 'Reset clears'` 仅此一处 | 删 1 行                   |
| `internal/api/server.go:66-71`              | `StartOracleScheduler` 的文档块现在紧贴 `StartAuditOutboxDrainer`（函数在 80 行），`StartOracleScheduler` 本身（90 行）反而无文档 | `15f6ea3b` 插入 `StartAuditOutboxDrainer` 时未移动注释                              | 把 6 行移回 90 行函数上方 |
| `internal/infra/sqlite/voting.go:296-300`   | `CountVotesBySession` 的文档块现在紧贴 `CountVotesBySessionGrouped`（函数在 306 行），前者在 334 行无文档                         | `dfda49fe` 插入 grouped 查询时未移动注释                                            | 移 5 行                   |
| `internal/domain/nft/inmem_repo.go:146-148` | `ListNFTs` 的文档块现在紧贴 `ListMatchingNFTs`（函数在 151 行），`ListNFTs`（180 行）无文档                                       | `072d168b` 插入内存搜索时未移动注释                                                 | 移 3 行                   |

合计 15 行注释；不改变任何可执行语句，因此不计入 LOC 上限。这四处的共同原因是
“新函数插在文档注释与原函数之间”，与阶段 2 删除 `Reset` 留下的孤儿注释同类；
阶段 0/2 只查了代码，没有查注释归属。

### 4.3 b 类：需评审/仅测试（生产零调用）

| 符号                                                          | 生产调用                                                                                                                    | 测试调用（示例）                                      | 行数 | 建议                                                                                                  |
| ------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------- | ---: | ----------------------------------------------------------------------------------------------------- |
| `FixedWindowLimiter.Allow`（`middleware/ratelimit.go:61-67`） | **0**；`RateLimit` 走 `limiter.allow`（`ratelimit.go:206`），fetcher 的 `Allow` 是另一个类型（`infra/http/fetcher.go:269`） | `middleware/ratelimit_test.go:20,24,29,36,54,227,235` |    7 | 阶段 0 漏报。保留（5 行收益 < 改 7 处测试）；如做清理，把测试改调 `allow` 或经 `RateLimit` 中间件断言 |
| `logger.With`（`logger/zero.go:210-213`）                     | **0**（全仓 `rg 'logger.With'` 无引用）                                                                                     | `logger/zero_test.go:51`（自测）                      |    4 | 保留：仅自测的 4 行，删除要同步删自测，收益为零                                                       |
| `logger.Printf`（`logger/zero.go:223-227`）                   | **0**                                                                                                                       | `logger/zero_test.go:57,59`（自测）                   |    5 | 同上，保留                                                                                            |
| `NewOracleHandler`（`api/handler/oracle.go:46-52`）           | **0**；生产用 `NewOracleHandlerWithFetcher`（`api/handlers.go:24`）                                                         | 43 处，如 `api/handler/routes_test.go:42`             |    7 | 保留（阶段 2 决策：6 行代码改 43 处测试不划算）                                                       |
| `writeInternalError`（`api/handler/helpers.go:218-221`）      | **0**                                                                                                                       | `api/handler/helpers_test.go:23`                      |    4 | 保留；若清理需同步改 1 处测试                                                                         |
| `wrapCLIErrorf`（`cmd/aurora/cmd/error.go:49-52`）            | **0**                                                                                                                       | `cmd/aurora/cmd/localization_test.go:229`             |    4 | 保留；同上                                                                                            |
| `Server.MetricsHandler`（`api/server.go:144-151`）            | **0**；但注释声明为独立 metrics 端口预留，`api/router.go:37` 也引用                                                         | `api/server_metrics_test.go:34`                       |    8 | 保留（预留表面，删它等于撤回能力）                                                                    |
| `IsBlockedHost`（`netguard/host.go:54-64`）                   | **0**；生产走 `HostBlocked`/`ValidateDialAddress`                                                                           | `netguard/host_test.go:12-30`                         |   11 | 保留（策略单元测试面）                                                                                |

合计 50 行（含注释）。这 8 项全部是“生产零调用但测试在用”，与阶段 0 的 B 类同性质；
本轮没有为凑数改名或删测试。

### 4.4 c 类：必须保留

#### 4.4.1 desktop 跨模块 API（18 条记录）

根模块 `deadcode` 看不到 desktop 模块。以下符号在 desktop 生产代码（非测试）中有
真实调用，删除会破坏桌面构建：

| 根模块符号                                                                 | desktop 生产调用点                                                                  |
| -------------------------------------------------------------------------- | ----------------------------------------------------------------------------------- |
| `Container.LotteryRepository`/`VotingRepository`/`NFTRepository`           | `desktop/internal/deskapp/deskapp.go:182`；`desktop/cmd/aurora-desktop/main.go:255` |
| `Container.OracleRepository`/`Token`/`TokenTransactions`/`NFTTransactions` | `desktop/internal/deskapp/deskapp.go:183`                                           |
| `Container.Fetcher`/`Server.OracleHealthStats`                             | `desktop/internal/deskapp/deskapp.go:184`                                           |
| `Container.Backup`                                                         | `desktop/cmd/aurora-desktop/main.go:256`（方法值 `rt.Services().Backup`）           |
| `Container.PendingAuditList`/`PendingAuditModules`                         | `desktop/cmd/aurora-desktop/main.go:308`/`:323`                                     |
| `Server.Services`                                                          | `desktop/internal/deskapp/deskapp.go:102,170`                                       |
| `i18n.Translator.SetLocale`                                                | `desktop/internal/deskapp/locale.go:105`                                            |
| `i18n.JoinWords`（以及其调用的 `touchesAcrossCJK`）                        | `desktop/internal/nativeui/text.go:29`；`i18n/i18n.go:201` 调用后者                 |
| `i18n.LocalizeVerifyStatus`                                                | `desktop/internal/deskapp/native_lottery.go:59`                                     |
| `logger.Close`                                                             | `desktop/internal/deskapp/deskapp.go:166`                                           |

计数为 17 个直接调用 + `touchesAcrossCJK` 1 个传递依赖。

#### 4.4.2 测试基础设施（47 条记录）

| 范围                                    | 符号 / 数量                                                                                                                                                      | 代表调用点                                                                                       |
| --------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------ |
| NFT/Token/Oracle 内存仓储与无事务构造器 | `nft.NewInmemRepo` 及其 15 个方法、`nft.NewServiceWithoutTx`、`oracle.NewInmemRepo` 及其 11 个方法、`token.NewServiceWithoutTx`、`noOpTxManager.WithTransaction` | `internal/api/handler/routes_test.go:42`、`internal/domain/token/service_test.go:3319`           |
| 事件/审计测试                           | `events.NewBaseEvent`、`NewAuditHandler`                                                                                                                         | `internal/infra/events/outbox_test.go:37`、`integration_test.go:28`                              |
| 领域构造                                | `token.NewToken`、`NewCastVoteUseCaseWithoutTx`                                                                                                                  | `internal/api/handler/token_test.go:503`、`internal/app/votingapp/usecase_test.go:417`           |
| 区块链/存储 reset                       | `blockchain.{Init,Get,ResetForTest,Close}`、`store.{Close,ResetForTest}`                                                                                         | `internal/api/router_test.go:32`、`internal/infra/store/store_test.go`                           |
| fetcher 选项                            | `WithUserAgent`、`NewFetcherWithTimeout`、`WithRateLimit`                                                                                                        | `internal/infra/http/fetcher_test_helpers_test.go:14,18`、`fetcher_test.go:889`                  |
| 属性套件接线                            | `Container.VotingTransactions`                                                                                                                                   | `properties/voting_property_test.go:103` 等 6 处 + `internal/app/container/container_test.go:66` |
| 日志                                    | `logger.Debug`                                                                                                                                                   | `internal/logger/zero_test.go:36,80`                                                             |
| 测试入口误报                            | `e2e/testmain.go:18:TestMain`                                                                                                                                    | 非 `_test.go` 测试入口，工具误报                                                                 |

删除这些只会把真实测试改成手工拼装，不产生任何行为收益；阶段 2 已明确保留，
本轮复核无变化。

#### 4.4.3 生成文件与预留表面

- `internal/i18n/messages_zh_hant.go` 与 `desktop/internal/nativeui/messages_zh_hant.go`
  由 `tools/genzhhant` 从简体表生成（`tools/genzhhant/main.go:186`，
  生成器测试 `main_test.go:94` 会检查是否过期）。desktop 的
  `messages_zh.go`+`messages_zh_hant.go` 是 dupl 最大的纯生产克隆（1,623 行），
  **必须保留**，不得手改生成产物。
- 预留错误码：`NOT_TOKEN_OWNER`、`DUPLICATE_TRANSFER` 在
  `internal/api/handler/helpers.go:41-72` 有分类、`docs/api.md:239-241` 明确声明
  “当前不会产生”，`internal/repocheck/reserved_error_codes_test.go:52` 锁定恰好
  这两个。删除等于撤回文档承诺。
- `migrations/000010–000012`：历史迁移，只增不改；见 5.4 与 6.2。

### 4.5 阶段 0 遗留项复核

阶段 0 B 类保留项（`NewOracleHandler`、`writeInternalError`、`wrapCLIErrorf`、
`Server.MetricsHandler`、`IsBlockedHost`、fetcher 三个选项、
`Container.VotingTransactions`）全部仍在且仍为 test-only/预留，与阶段 2 的保留理由
一致。**唯一漏报是 `FixedWindowLimiter.Allow`**：阶段 0 只列了 `Reset`，未列同文件
的 `Allow`；两者在阶段 2 中只删了 `Reset` 和 `colonText`。

## 5. 重复实现（dupl）

### 5.1 总量与变化

- 根模块：91 组（阶段 0 为 88 组），其中 **20 组全部文件是生产代码**，克隆行合计
  1,008。按文件集比较，阶段 6 新增 5 组测试内的 LIKE oracle 克隆（如
  `token_search_test.go`/`voting_search_test.go`）和 1 组生产克隆（5.3 的
  `ListMatching*` 模板），另有 3 组旧签名消失，净 +3；测试内克隆不是删除候选。
- desktop：33 组（与阶段 0 相同），其中 14 组纯生产，克隆行合计 2,099；其中
  1,623 行是生成的繁简 i18n 表，必须保留。

> dupl 的“克隆行”是各组各副本行数之和，不等于可删除行数；合并后仍要保留入口、
> 参数与测试接线。下面的“预计净省”已扣除助手/包装成本。

### 5.2 纯生产克隆：可行动项

| A                                                                                                                                                                           | B                               | 克隆行 | 判断 / 预计净省                               |
| --------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------- | -----: | --------------------------------------------- |
| `sqlite/lottery.go:291-306`、`token.go:240-253`、`nft.go:357-370`、`oracle.go:263-276`、`voting_sessions.go:77-90`、`voting_candidates.go:86-99`、`voting_voters.go:97-110` | 7 个 `ListMatching*` 的同一模板 |    100 | **阶段 6 新增**；需评审，净省约 40–60；见 5.3 |
| `events/event_store.go:234-252` vs `:254-272`                                                                                                                               | `GetByType` / `GetByModule`     |     38 | 保留：仅 WHERE 列不同，参数化收益小、已覆盖   |
| `events/event_store.go:41-63` vs `replay.go:29-52`                                                                                                                          | 打开数据库 + 建表 + 收紧权限    |     47 | 保留：触及启动路径，阶段 0 判为中风险         |
| `sqlite/lottery.go:55-80`、`nft.go:55-80`、`token.go:55-80`                                                                                                                 | 仓储构造器三份                  |     78 | 保留：入口启动路径，阶段 0 已判不合并         |
| `app/tokenapp/burn.go:1-53` vs `mint.go:1-53`                                                                                                                               | 铸造/销毁同构                   |    106 | 保留：泛化降低可读性                          |
| `cmd/aurora/cmd/token_write.go:53-96` vs `:98-141`                                                                                                                          | CLI 写入流程两份                |     88 | 保留：显式命令流程更易读                      |
| `api/handler/token.go:77-103` vs `:186-212`                                                                                                                                 | Transfer/TransferFrom           |     54 | 保留：显式 handler 写法                       |
| `api/handler/voting.go:154-194` 三份                                                                                                                                        | 投票 handler 三段同构           |     39 | 保留                                          |
| `cmd/aurora/cmd/oracle_source.go:168-188` vs `:190-210`                                                                                                                     | enable/disable                  |     42 | 可选低优先，净省约 20；未计入上限             |
| 其余 11 组                                                                                                                                                                  | CLI/handler/tokenapp 小同构     |    416 | 不合并：均为显式表示层或已评估收益 < 风险     |

desktop 的 14 组纯生产克隆以 nativeui 表单/列表同构为主（`voting.go:149-251` 98 行、
`token_write.go` 48 行等），没有阶段 6–7 新增项；UI 显式代码合并需要回归窗口，建议
保留。

### 5.3 阶段 6 的新克隆：`ListMatching*` 模板

七个方法现在都是同一段逻辑：

```go
like, ok := likeContains(term)
if !ok { return r.ListX(limit, offset) }
where, args, matched, err := xSearch.where(r.db, r.ftsAvailable, term, like)
if err != nil { return nil, err }
if !matched { return nil, nil }
return r.listX(where, args, limit, offset)
```

共享的语义已经收敛在 `internal/infra/sqlite/search.go` 的 `searchTable.where`
（60-89 行），剩下的重复是“取词 → 调 where → 调分页读”的接线。可以引入
`searchPage[T]` 泛型助手把 7 处变成一行调用，净省约 40–60 行；代价是每个调用点传
两个方法值，且 `sql.DB`/`ftsAvailable` 变成显式参数。**结论：需要评审，不建议本轮
为了行数做这个抽象**；它属于“表达重复”而不是“死代码”。

### 5.4 迁移 SQL 与自举 schema

- `migrations/000010-000012` 的去注释 SQL 共 **140 行 up + 28 行 down**；对应的
  Go 生成器 `internal/infra/sqlite/search.go:91-132`（`ensureFTSTable`）约 42 行，
  为 7 张 FTS 表和 21 个触发器生成同样的对象。
- 逐项核对：7 张表名（`lottery_records_fts`、`tokens_fts`、`nfts_fts`、
  `data_sources_fts`、`voting_sessions_fts`、`candidates_fts`、`voters_fts`）、
  列清单、`<name>_ai/_ad/_au` 触发器名、`lower(new.col)` 回填表达式与迁移完全一致。
- **能否从一处生成？** 不建议把历史迁移改成从 Go 生成：迁移文件是已发布的历史，
  两条启动路径（CLI 跑迁移；API/desktop 自举）必须都保留；引入代码生成只改变维护
  方式，不减少 Go 生产行数（SQL 行也不计入 Go LOC）。更合适的低成本控制是补一个
  schema 等价测试：分别用自举与迁移建库，比较 `sqlite_master` 中 28 个对象的 SQL。
  当前只有行为级 I23 回归（`internal/infra/migrate/*_search_migration_test.go`），
  没有逐字 schema 对比；这是建议，不是删除项。

### 5.5 已知且保留的重复

- `infra/events/outbox.go:134` 的 `backoff` 与 `app/oracleapp/scheduler.go` 的指数
  退避：参数/上限不同且各有时间测试，低于 dupl 60 token 阈值；保留。
- `event_store.GetByType/GetByModule`、`tokenapp` mint/burn、SQLite 仓储构造器、
  handler 同构：阶段 0/2 已逐项评估，理由仍成立（测试基础设施/启动路径/可读性）。

## 6. 阶段 6–7 专项复核

### 6.1 FTS 助手与迁移

- `search.go` 的 6 个函数与常量 `maxFTSPageMatches` 都有生产调用：`likeContains`
  （7 个仓储）、`ftsTable.name` 与 `searchTable.where`（7 个搜索面）、
  `ensureFTSTable`（lottery/token/nft/oracle/voting 五个仓储共 7 张表）；
  `ftsCandidates`/`ftsQueryTerm`/`maxFTSPageMatches` 只被 `where` 使用，均为间接
  但真实的调用链。
- 阶段 5 曾直接写在 `lottery.go` 的 `ftsCandidateRowids` 与内联 SQL 已被
  `8c3fb8e6` 删除，仓库中没有遗留副本（`rg 'ftsCandidateRowids|CREATE VIRTUAL TABLE'`
  仅剩 `search.go` 与迁移文件）。
- `lottery.go:395` 的 `ensureSearchIndex` 是 `ensureFTSTable` 的 1 行包装，有调用点
  （`lottery.go:154`），不是死代码；内联只省 2 行，不建议为此改启动路径。
- 迁移 000010–12 的列/触发器与 Go 生成器一致（见 5.4）；`I23` 的 up/down/up 与
  自举库接受测试已覆盖行为等价。

### 6.2 Outbox

所有新增符号都有生产调用，0 个死符号：

| 符号                                                                               | 生产调用点                                                                                     |
| ---------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------- |
| `NewOutboxDrainer`                                                                 | `internal/app/container/container.go:184`                                                      |
| `OutboxDrainer.Start` / `Run`                                                      | `internal/api/server.go:80` → `cmd/api/main.go:275`、`desktop/internal/deskapp/deskapp.go:180` |
| `OutboxDrainer.DrainOnce`                                                          | `cmd/aurora/cmd/token.go:73`（CLI 短生命周期命令）                                             |
| `PendingStore` 的 `ListDuePending`/`BackoffPending`/`DropPending`/`SaveIdempotent` | `internal/infra/events/outbox.go:108,118,124,115` 与 `event_store.go:145-226`                  |
| `outboxBatch`/`outboxBackoffBase`/`outboxBackoffCap`/`backoff`                     | `outbox.go:108,117,134`                                                                        |

### 6.3 导入路径

- 阶段 7 的生产代码变化为 **0 行**（`git diff a4d5f0aa..71e99fbb -- '*.go' ':!*_test.go'`
  为空）；`phase7-import.md` 只做基准与文档，未改导入路径。
- 新增的 `bench/import_bench_test.go` 辅助函数全部被同文件基准使用，`staticcheck
  U1000` 与 `deadcode -test` 均无未使用项；`SaveBatch` 只是提案，不存在半成品代码。
- 没有需要删除的测试基础设施；不为了数字删除基准或属性测试（硬约束）。

### 6.4 未使用测试夹具

`staticcheck -checks=U1000` 在根模块和 desktop 均为 0；`deadcode -test` 除
`TestMain` 误报外为 0，说明阶段 6–7 新增的测试辅助（LIKE oracle、rapid 生成器、
导入基准构造器）都有真实使用，没有“孤立的测试夹具”。

## 7. 依赖整洁

| 模块    | `go mod tidy -diff`      | 结论                                                                                                |
| ------- | ------------------------ | --------------------------------------------------------------------------------------------------- |
| 根模块  | exit 0，无输出           | 0 个未使用依赖；`pgregory.net/rapid` 只被测试使用，tidy 视为直接依赖                                |
| desktop | exit 1，`go.sum` 缺 2 行 | 不是未使用依赖；阶段 7 的 nft 属性测试把 `pgregory.net/rapid` 带入 desktop 的包加载图，校验和未同步 |

desktop 的差异：

```text
+pgregory.net/rapid v1.3.0 h1:vBvO0VSqti75J1jjYqpgPNBLKMd1+gxa9fYo7vk/Exc=
+pgregory.net/rapid v1.3.0/go.mod h1:dPlE4OBBxgXPqkP79flB6sJL1dx5azpI7HQ9MY9Z7uk=
```

`go mod why -m pgregory.net/rapid` 的链路是
`desktop/internal/deskapp`（测试）→ 根模块 `internal/domain/nft` → `nft.test` →
`pgregory.net/rapid`。desktop 测试导入 nft 的入口在
`desktop/internal/deskapp/native_nft_read_test.go:6` 等；阶段 7 的 `929872af` 给 nft
加了 rapid 属性测试后，tidy 开始需要这 2 行。对照：阶段 2 的 `3b2aa936` 快照里
nft 还没有属性测试，desktop 的 tidy 当时是 exit 0。根模块 `go.sum` 已有这两行，
只有 desktop 的外层 `go.sum` 缺。修复只需 `cd desktop && go mod tidy`（只改
`go.sum`，不改 `go.mod`），不涉及删除；建议把“两个模块分别跑
`go mod tidy -diff`”加进门禁（当前 `just verify` 不检查依赖整洁，`justfile` 只在
`desktop-update-mygo` 里调用 tidy）。

## 8. 与风险清单的关系

| 风险             | 本次结论                                                                                                 |
| ---------------- | -------------------------------------------------------------------------------------------------------- |
| R3 “删一半”      | 证据更新：一半总代码 74,345 > 全部生产 49,904；本轮可删 ≤ 约 110 行（0.22%），结论仍为不可达，非“未找全” |
| R6 搜索语义      | 维持阶段 6 关闭结论；本次复核未发现 FTS 死代码，7 个 `ListMatching*` 都有生产调用                        |
| R7 迁移不可逆    | 000010–12 仍只增不改；新的候选只是建议补 schema 等价测试，不要求改迁移                                   |
| R14 FTS 写放大   | 本次未改索引/触发器；`ensureFTSTable` 与迁移都保留                                                       |
| R15 审计崩溃窗口 | 属正确性/架构风险，不是死代码；Outbox 符号全部有生产调用，删除任何一项都改变行为                         |

审计没有引入新风险；唯一新增的卫生问题是 desktop 的 `go.sum` 落后（第 7 节）。

## 9. 限制与相邻发现

- `deadcode` 只分析函数；导出的类型、常量、结构体字段和接口方法没有全仓穷举。
  `staticcheck U1000` 也不检查导出符号（否则会与 deadcode 重复）；跨模块调用用
  `rg` 人工核对。
- 分析基于默认构建标签与单个 GOOS；`desktop/cmd/aurora-desktop/automation_e2e.go`
  的 `e2e` 构建标签文件未纳入默认 `deadcode`/`vet` 运行。
- `dupl -t 60` 只看 token 阈值以上的克隆；低于阈值的重复（如 Outbox 与 oracle
  scheduler 的退避）靠人工核对。测试内部的克隆没有逐组复核，也不作为删除建议。
- 行数为 `wc -l` 的物理行（含注释与空行），不是有效代码行；“可删”均为上限估计，
  未执行删除，因此没有删除后的全量测试证据。
- 完整 `staticcheck` 的 3 条 `SA1019` 是既有弃用告警（`DialTLS`），不属死代码，
  未在本次处理。
- 审计期间工作区有其它任务的未提交改动（`internal/app/lotteryapp/portability.go`、
  `internal/infra/sqlite/lottery.go` 等），本报告的 file:line 与行数均以
  `71e99fbb` 快照为准；集成后若这些文件改变，需重跑并复核第 5.3 节与附录 A 的行号。

## 10. 复跑命令

```bash
cd /workspace/aurora
D=/tmp/aurora-baseline/bin

$D/deadcode ./... && $D/deadcode -test ./...
(cd desktop && $D/deadcode ./... && $D/deadcode -test ./...)

CGO_ENABLED=0 go vet ./... && (cd desktop && CGO_ENABLED=0 go vet ./...)
$D/staticcheck -checks=U1000 ./... && (cd desktop && $D/staticcheck -checks=U1000 ./...)

$D/dupl -t 60 ./internal ./cmd ./tools
(cd desktop && $D/dupl -t 60 ./internal ./cmd)

go mod tidy -diff
(cd desktop && go mod tidy -diff)

# 行数
git ls-files '*.go' | grep -v '_test\.go$' | xargs wc -l | tail -1
git ls-files '*.go' | grep '_test\.go$' | xargs wc -l | tail -1
git ls-files '*.go' | xargs wc -l | tail -1
```

## 附录 A：根模块 73 条 deadcode 记录的逐包分类

分类：a=安全删除（仅注释）；b=需评审/仅测试；c1=desktop 跨模块 API；
c2=测试基础设施/误报。

| 包                          | 符号（数量）                                                                                                                                                                                        | 分类 |
| --------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---- |
| `cmd/aurora/cmd`            | `wrapCLIErrorf`（1）                                                                                                                                                                                | b    |
| `e2e`                       | `TestMain`（1，工具误报）                                                                                                                                                                           | c2   |
| `internal/api`              | `Server.OracleHealthStats`、`Server.Services`（2）                                                                                                                                                  | c1   |
| `internal/api`              | `Server.MetricsHandler`（1）                                                                                                                                                                        | b    |
| `internal/api/handler`      | `NewOracleHandler`、`writeInternalError`（2）                                                                                                                                                       | b    |
| `internal/api/middleware`   | `FixedWindowLimiter.Allow`（1）                                                                                                                                                                     | b    |
| `internal/app/container`    | `Backup`、`Fetcher`、`LotteryRepository`、`VotingRepository`、`NFTRepository`、`OracleRepository`、`Token`、`PendingAuditList`、`PendingAuditModules`、`TokenTransactions`、`NFTTransactions`（11） | c1   |
| `internal/app/container`    | `VotingTransactions`（1）                                                                                                                                                                           | c2   |
| `internal/app/votingapp`    | `NewCastVoteUseCaseWithoutTx`（1）                                                                                                                                                                  | c2   |
| `internal/domain/events`    | `NewBaseEvent`（1）                                                                                                                                                                                 | c2   |
| `internal/domain/nft`       | `NewInmemRepo` + `inmemRepo` 15 个方法（`WithTx`…`GetOperations`）+ `NewServiceWithoutTx`（17）                                                                                                     | c2   |
| `internal/domain/oracle`    | `NewInmemRepo` + `InmemRepo` 11 个方法（`SaveData`…`DeleteSource`）（12）                                                                                                                           | c2   |
| `internal/domain/token`     | `NewToken`、`noOpTxManager.WithTransaction`、`NewServiceWithoutTx`（3）                                                                                                                             | c2   |
| `internal/i18n`             | `Translator.SetLocale`、`JoinWords`、`touchesAcrossCJK`（3）                                                                                                                                        | c1   |
| `internal/i18n`             | `LocalizeVerifyStatus`（1）                                                                                                                                                                         | c1   |
| `internal/infra/blockchain` | `Init`、`Get`、`ResetForTest`、`Close`（4）                                                                                                                                                         | c2   |
| `internal/infra/events`     | `NewAuditHandler`（1）                                                                                                                                                                              | c2   |
| `internal/infra/http`       | `WithUserAgent`、`NewFetcherWithTimeout`、`WithRateLimit`（3）                                                                                                                                      | c2   |
| `internal/infra/store`      | `Close`、`ResetForTest`（2）                                                                                                                                                                        | c2   |
| `internal/logger`           | `Close`（1）                                                                                                                                                                                        | c1   |
| `internal/logger`           | `Debug`（1）                                                                                                                                                                                        | c2   |
| `internal/logger`           | `With`、`Printf`（2）                                                                                                                                                                               | b    |
| `internal/netguard`         | `IsBlockedHost`（1）                                                                                                                                                                                | b    |

合计 73：a=0、b=8、c1=18、c2=47。a 类的 4 处注释残留见 4.2，不在 deadcode 输出中。
