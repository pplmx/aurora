# 阶段 13 迭代报告：CreateToken 审计、FTS 块内补索引与 SSRF 形式化

**日期：** 2026-12-11  
**起点：** `24e627b8`（阶段 12 之后）  
**本轮提交：** 见第 8 节（全部本地，未推送）  
**关联：** [phase13-create-audit.md](phase13-create-audit.md) ·
[phase13-fts-scale.md](phase13-fts-scale.md) · [phase13-formal-ssrf.md](phase13-formal-ssrf.md) ·
[phase12-iteration.md](phase12-iteration.md) · [risk-register.md](risk-register.md)

## 1. 结论

1. **R17 已关闭**：`CreateToken` 现在生成 `token.create` 事件，并在创建事务内
   与 token 行/owner 余额一起提交；默认 SQLite 装配成功创建 ⇔ 恰好一条 events
   行、0 pending、0 post-commit Publish；fallback 保留旧 `Publish` 与
   `ErrAuditPublishFailed`。重复/失败创建无事件；8 并发同 symbol 恰好 1 token +
   1 事件。`token history` 仍是 transfer-only，不新增查询面。
2. **FTS 72k 扩展性改善**：批量补索引从全局 `rowid NOT IN (SELECT ...)` 改为
   本块 id→rowid 列表；72k 导入 **19.28s → 11.65s（1.66x）**，每块锁 p50
   118→54ms、锁和 −50%、首/末块 37/183→34/67ms；10k 1.38→1.35s **无回退**；
   base==fts、112/112 LIKE oracle、触发器恢复/后续维护/陈旧 rowid 均有测试。
3. **I17 SSRF 完成形式化**：新增 `SSRF.tla`（38,293 generated / 5,484 distinct
   states）；`just formal` 现有 **12 个模型**全绿。模型证明无直连阻止地址、
   每跳重定向重验、保存 URL 改写不可绕过 fetch 校验、可信代理例外只拨代理地址、
   畸形/未知目标 fail closed；六个削弱变体均被 TLC 抓到。
4. **顺带修复一个既有偶发属性测试**：`TestZeroAddressOwnershipRules` 在 rapid
   抽到 mint recipient 与 transfer recipient 相同 near-zero 地址时预期余额错误；
   改为读 mint 后的实际余额计算增量，20 次重复通过。
5. **不变量状态**：I1–I24 现为 **18 条模型证明（抽象）**（新增 I17）、
   **5 条属性覆盖**（I19–I22、I24）、**1 条回归覆盖**（I23）。
6. **“删一半”仍不可达**：当前总代码 **160,140** 行 = 生产 50,890 + 测试
   109,250；一半总代码 80,070 行仍大于全部生产代码。

## 2. R17：CreateToken 审计事件

详见 [phase13-create-audit.md](phase13-create-audit.md)。

- 新事件：`TokenCreatedEvent`，`EventType="token.create"`、module `token`、
  aggregate id = token id；payload 可打印 JSON：name/symbol/total_supply/
  owner(base64)/decimals；无 block height（创建不写区块）。
- 写入顺序：`SaveToken → SetAccountBalance → 构造事件 → recordEvent(tx) →
  commit`；捕获失败返回错误 → 整体回滚；捕获成功跳过 post-commit Publish；
  fallback（bus 无 recorder / nil tx）保留旧 publish + sentinel 包装。
- 实证：默认装配 create 恰好 1 条 token.create（payload/agg/module 断言）、
  pending 0、无 block、token+余额存在、history 创建后为空/转账后 1 条；
  捕获失败 → token/account/event/pending 全 0；fallback 成功/失败；
  duplicate → `ErrTokenExists`、无第二条事件、不覆盖；8 并发同 symbol →
  1 成功 + 7 `ErrTokenExists`、1 token/1 event；API/CLI smoke 通过。
- 既有 A2 测试只调整 fixture 顺序（先用健康 bus 建 fixture，再装失败 bus），
  断言未改；无 schema/迁移。
- 限制：history 查询面不变（transfer-only）；历史旧 token 无补写；fallback 的
  commit→publish 窗口仍在；create 无区块高度可定位。

## 3. FTS 块内补索引

详见 [phase13-fts-scale.md](phase13-fts-scale.md)。

- 旧路径：每个块 `INSERT INTO fts SELECT ... WHERE rowid NOT IN (SELECT rowid
  FROM fts)`，成本随全部已索引行数增长；72k 首/末块锁 36/187ms。
- 新路径：插入后按本块 id 查 `rowid`，再 `INSERT INTO fts ... WHERE rowid IN
  (...)`（400 参数/批）；触发器摘除/重建、替换清理、复用 rowid 清理、
  `>=16`/WithTx/小块路由均不变。
- 数据（同 harness 交错 3 轮）：72k 总时间中位 **19,284.8 → 11,649.2ms
  （1.66x，−39.6%）**；锁 p50/p95/max 117.7/179.8/196.7 →
  53.5/84.4/94.8ms；锁和 −50%；10k **1,376.7 → 1,347.2ms（−2.1%）**；
  72k 库 137,524→137,168KiB。
- 正确性：base==fts、missing/orphan/index-text=0、触发器 3、integrity ok；
  112/112 LIKE oracle；块内重复 id、807 条多子块、陈旧 rowid 复用、后续
  UPDATE/DELETE 维护均有测试；两个变异被测试抓住。
- 唯一语义差异：旧全局 `NOT IN` 会顺带修复块外历史缺失索引行；新路径只保证
  本块 1:1，但仓储打开时 `ensureSearchIndex` 仍全量回填，经 API 不可达该状态。
- 限制：WithTx 仍逐条；207k 未重测；并发导入未重测；WAL checkpoint 尖峰仍在；
  未新增慢 72k 测试。

## 4. I17 SSRF 形式化

详见 [phase13-formal-ssrf.md](phase13-formal-ssrf.md)。

- 模型层：保存时 source 校验、fetch 前重验、每跳 redirect 重验、拨号前
  `checkDialDestination`、可信代理例外；抽象 IP 集合/URL 与 1 proxy/6 URL/
  4 地址常量，MaxHops=3。
- 不变量：`SavedOnlyAllowed`、`SourceFetchValidated`、`RedirectHopsValidated`、
  `NoDirectDialToBlocked`、`DirectDialsParsed`、`ProxyDialsTrusted`、
  `NoMalformedRequested`、`NoUnknownRedirect`、`NoBlockedLiteralRequested`。
- TLC 38,293 / 5,484 distinct；六个削弱变体（跳过 fetch/redirect 重验、跳过
  dial guard、proxy 任意绕过、跳过保存校验、接受阻止字面量）均被抓到。
- 口径细节：保存/fetch 对无法解析的名字 fail-open（不可达不是 SSRF 通道），
  redirect/dial 对同一情况 fail-closed；模型分开表达。
- 边界：DNS 抽象为单次答案、不建模多 A/AAAA/TTL/缓存；真实 30 条 CIDR 未枚举；
  MaxHops=3 只是有界抽象；trusted-proxy 只证明例外拨代理地址，不证明代理出口
  策略；socket 创建后的 ControlContext、并发、响应体/限流未建模。

## 5. 不变量状态

I1–I24：**18 条模型证明（抽象）**（I1–I3、I5–I18，其中 I17 本轮升级）、
**5 条属性覆盖**（I19–I22、I24）、**1 条回归覆盖**（I23）。I18 在 captured
模式证明 committed ⇒ visible；fallback 保留条件 exactly-once。R17 的 create
事件让“所有 token 写操作都有审计”在默认装配成立（create 无区块，但有事件）。

## 6. 门禁

| 检查                     | 结果                                                            |
| ------------------------ | --------------------------------------------------------------- |
| `just verify`            | **通过**，退出码 0，2m41s                                       |
| 根 `just race`           | **通过**，退出码 0，2m55s（properties race 170.8s）             |
| `just formal`（12 模型） | **通过**，12× `No error has been found.`（SSRF 38293/5484）     |
| 全量桌面 race            | **通过**：nativeui 969.5s、deskapp 13.6s，GOMAXPROCS=4，exit 0  |
| 导入基准                 | 10k **1.339s**；72k 11.65s（1.66x）；库 137.2MiB                |
| 新增测试                 | create audit 6 个测试面；FTS 块内索引/陈旧 rowid；SSRF 模型反例 |
| lint / 格式 / markdown   | lint 0 issues；gofmt/goimports 无差异；rumdl 全部 clean         |

复跑：

```bash
cd /workspace/aurora
TLA2TOOLS=/tmp/tla2tools.jar just formal
CGO_ENABLED=0 go test ./internal/domain/token/ ./internal/app/container/ ./internal/api/ ./cmd/aurora/cmd/ ./internal/infra/sqlite/ ./properties/
CGO_ENABLED=0 go test ./bench -run '^$' -bench 'ImportEndToEnd' -benchtime=3x -count=1
just verify
just race
```

## 7. 未完成与残留风险

- **fallback 审计窗口**：默认装配 A2 已关闭 R15；非事务总线/旧 pending 的
  commit→publish 窗口仍在，模型明确两模式。
- **R18 FTS 极值**：72k 已改善到 11.65s（1.66x），但 207k/WithTx/并发仍未复测；
  `ensureFTSTable` 打开时的一次性回填仍是全局 `NOT IN`。
- **R16 并发同文档**：非串行；busy 回退与 last-writer-wins 仍成立；D1 已修。
- **SSRF 边界**：DNS rebinding 时序、代理出口策略、真实 CIDR 全集未形式化；
  I17 的状态结论是模型层，不是 Go 代码机械化证明。
- **3 条原豁免已不存在**：60/60 高风险 Bug 全部有属性 + 回归。
- **“删一半”**：仍以阻塞证据保持未达成（总代码 160,140 行，生产 50,890 行）。

## 8. 本轮提交（本地，未推送）

| 提交       | 内容                                                       |
| ---------- | ---------------------------------------------------------- |
| `ed1b84b0` | 修复零地址属性的生成碰撞（测试稳定性）                     |
| `01ae748f` | R17：CreateToken 审计事件 + 测试/文档/契约同步             |
| `b7fdd2cb` | FTS 块内补索引（72k 1.66x）+ 测试 + phase13-fts-scale 报告 |
| `a08e5963` | SSRF.tla（I17）+ 第 12 个 formal 检查 + 报告               |
| 本文件等   | 阶段 13 迭代报告、最终报告/风险表更新                      |

全部提交在 `main` 上、各自可独立回滚；按仓库约定不执行 `git push`。
