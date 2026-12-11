# 阶段 12 迭代报告：A2 事务内审计、60/60 属性覆盖与 FTS 极值演练

**日期：** 2026-12-11  
**起点：** `e33c9f86`（阶段 11 之后）  
**本轮提交：** 见第 8 节（全部本地，未推送）  
**关联：** [phase12-audit-atomic.md](phase12-audit-atomic.md) ·
[phase12-properties.md](phase12-properties.md) · [phase12-formal-audit.md](phase12-formal-audit.md) ·
[phase12-fts-extreme.md](phase12-fts-extreme.md) · [risk-register.md](risk-register.md)

## 1. 结论

1. **A2 落地（R15 默认装配关闭）**：token 的 7 个写操作在业务事务内写审计行；
   默认 SQLite 装配下 committed ⇔ 恰好一条 `events` 行，不再有“提交后、发布前”
   崩溃窗口，也不再调用 post-commit `Publish`。fallback（非事务装配/旧 pending）
   完整保留 `ErrAuditPublishFailed` 与 outbox 语义。v1.82 契约按设计收紧：
   默认装配审计写失败 = 整笔回滚 + 普通可重试数据库错误。
2. **60/60 高风险 Bug 属性覆盖**：最后 3 条原豁免（B003/B048/B099）转为生成
   属性，映射变为 **60 属性 / 0 回归 / 0 豁免**。每个 Bug 都有直接属性测试 +
   原回归测试。
3. **Outbox 模型更新为 captured/fallback 两模式**：captured 证明
   `CommittedAudited`（提交即捕获、无 drainer），fallback 保留旧的
   publish/park/lost 与条件 liveness。TLC 3,065 generated / 820 distinct
   states；三组削弱变体被抓到。
4. **FTS 极值演练给出诚实的 NO-GO 边界**：72k（压缩 64 MiB）导入 19.3–19.6s，
   仅比逐条基线快 **1.12x**（10k 是 1.84x）；应用自己的导出格式上限是
   **59,503 条**（15.7s）；每块补索引成本随已索引行数增长（首/末块锁
   36→187ms）。选择性搜索在 72k 仍有 82–451x，但稠密词无收益。
5. **演练发现并修复一个真实缺陷 D1**：并发 busy 后的逐条回退走
   `INSERT OR REPLACE`，不触发 FTS delete 触发器，留下孤儿索引行
   （base 72,000 / fts 72,001）；提交 `8401278e` 在写入前按 id 清旧索引行，
   新增回归测试。
6. **“删一半”仍不可达**：当前总代码 **158,895** 行 = 生产 50,719 + 测试
   108,176；一半总代码 79,448 行仍大于全部生产代码。

## 2. A2：事务内审计事件

详见 [phase12-audit-atomic.md](phase12-audit-atomic.md)。实现与证据：

- 新增可选 `token.EventRecorder`（`RecordInTx(*sql.Tx, Event)`）、
  `SQLiteEventStore.RecordInTx`（plain INSERT）、`TransactionAuditBus`
  （Publish→SyncEventBus，RecordInTx→store）。
- Mint/Transfer/TransferFrom/Burn 在 block 事务回调内、业务写之后捕获事件
  （block height 已设置）；三个 allowance 操作包进一个
  `txManager.WithTransaction`，业务写与捕获同事务。捕获失败返回错误 → 整体
  回滚；捕获成功跳过 post-commit Publish。
- fallback：bus 不实现 EventRecorder 或 tx 为 nil（no-op tx manager/内存装配）
  时走旧 post-commit Publish + `ErrAuditPublishFailed`/outbox。
- 实证：7 个操作在真实 SQLite 上各恰好 1 行 events、0 pending、0 次 Publish；
  捕获失败 → 无 block/余额/供应量/allowance/event/pending，错误不是 sentinel；
  结构化崩溃窗口测试证明 events 行在操作事务上、提交前对第二连接不可见，旧实现
  `e33c9f86` 上同一断言失败；8 并发 mint 唯一事件；API 默认失败为 500
  `INTERNAL_ERROR`，CLI 为普通可重试错误；fallback sentinel/outbox 测试不变。
- 性能：真实 token 写路径 3 次配对运行，p50 **−6.2% ~ −7.6%**，均值
  **−6.3% ~ −8.2%**；原因是少一次提交/fsync。
- 无 schema/迁移；回滚为纯代码 revert；旧 pending 行仍由 drainer 消费。
- 限制：**R17 CreateToken 仍无审计事件**；历史已丢失事件不可恢复；fallback
  装配仍保留提交后窗口（模型明确两模式）。

## 3. 60/60 Bug 属性覆盖

详见 [phase12-properties.md](phase12-properties.md)。最后 3 条：

| Bug  | 属性测试                                          | 不变量/反证                                                                                          |
| ---- | ------------------------------------------------- | ---------------------------------------------------------------------------------------------------- |
| B003 | `TestConcurrentTokenMutationsNeverSelfDeadlock`   | 2–16 worker 随机 grant/spend/mint/burn 全部完成、无 SQLITE_BUSY、守恒；旧实现报 `database is locked` |
| B048 | `TestLotteryResetLifecycleKeepsChainHandleUsable` | 随机参与者/seed/winner，reset→db-info→create→verify 同进程可用；旧实现 `sql: database is closed`     |
| B099 | `TestCreateToleratesGeneratedLiveWriterLoad`      | 持 `BEGIN EXCLUSIVE` 的写者下备份等待/成功/Verify/含全部已提交行；旧实现 `SQLITE_BUSY`               |

每个属性都有 `/tmp` 旧实现反证。最终映射：**60 属性 / 0 替代回归 / 0 豁免 /
0 间接**；60 条高风险 Bug 全部同时保留原回归测试。

## 4. I18 形式化更新与 FTS 极值演练

**Outbox 两模式**（[phase12-formal-audit.md](phase12-formal-audit.md)）：
captured 模式（默认装配）把业务写与 events 行合成一个原子 `CommitCaptured`，
证明 `CommittedAudited`（committed ⇒ captured ∧ visible）且没有 publish/park/
lost/drain 动作；fallback 模式保留旧动作与 fallback-only 不变量。TLC
3,065/820（captured 61/38 + fallback 3,004/782），`Live` 3 分支 2,460 states；
反例：captured 提交不写事件、fallback 重复投递、fallback 丢 outbox 行均被
抓到。

**FTS 72k 演练**（[phase12-fts-extreme.md](phase12-fts-extreme.md)）：

- 72k 压缩文档导入 19,280/19,615/19,646ms（3 次），141 块；逐条基线
  21,980–22,246ms → bulk 仅 **1.12x**（10k 为 1.84x）；首/末块锁 36→187ms，
  说明 `rowid NOT IN (SELECT rowid FROM fts)` 随已索引行数增长。
- 应用自身导出格式（缩进 JSON）72k 达 77.96MB，超过 64MiB；bench 形状上限
  **59,503 条**（15,677ms）。压缩 JSON 最小记录可到 207,469 条（69,921ms）。
- 正确性：base=fts=72,000，116/116 LIKE oracle，触发器 3，integrity ok，
  SIGKILL 四个时点恢复为 512 的完整块前缀，重导入 exists 语义正确。
- 搜索 72k：选择性词 0.45–2.03ms vs LIKE 166–224ms（82–451x）；稠密词
  0.71ms vs 0.36ms（无收益）；无命中词两者 ~160–200ms。
- WithTx：72k SaveBatch 19,600ms，schema_version 13→13，confirmed 逐条路径；
  concurrent 同文档导入**非串行**：一个进程可能等锁 5,006–5,011ms 后
  SQLITE_BUSY、回退逐条；同 id 逐块 last-writer-wins。
- **D1 修复**：回退的 `INSERT OR REPLACE` 不触发 FTS delete 触发器，留下
  base=72,000/ fts=72,001 的孤儿行；`8401278e` 在 `saveLotteryRecord` 插入前
  按 id 删除旧索引行，单条替换回归测试通过。
- GO/NO-GO：10k 批量收益成立；**“72k 线性外推 1.8–1.9x”不成立**；并发等价
  串行不成立；WithTx 不走 bulk 是设计选择。

## 5. 不变量状态

I1–I24：**17 条模型证明（抽象）**、6 条属性覆盖（I17、I19、I20、I21、I22、
I24）、1 条回归覆盖（I23）。I18 在 captured 模式证明 committed ⇒ visible；
fallback 模式保留条件 exactly-once 与旧窗口。R17 CreateToken 仍不在 I18 的
“有审计事件的操作”范围内。

## 6. 门禁

| 检查                     | 结果                                                                  |
| ------------------------ | --------------------------------------------------------------------- |
| `just verify`            | **通过**，退出码 0，2m32s                                             |
| 根 `just race`           | **通过**，退出码 0，2m57s（properties race 173.0s）                   |
| `just formal`（11 模型） | **通过**，11× `No error has been found.`（Outbox 3065/820）           |
| 全量桌面 race            | **通过**：nativeui 976.1s、deskapp 13.7s，GOMAXPROCS=4，exit 0        |
| 导入基准                 | 10k bulk 1.42–1.50s；72k 19.3–19.6s（1.12x）；64MiB 压缩文档 207k 70s |
| 新增属性                 | 3 条豁免转属性；映射 60/0/0；定向 race 通过                           |
| lint / 格式 / markdown   | lint 0 issues；gofmt/goimports 无差异；rumdl 全部 clean               |

复跑：

```bash
cd /workspace/aurora
TLA2TOOLS=/tmp/tla2tools.jar just formal
CGO_ENABLED=0 go test ./internal/domain/token/ ./internal/infra/events/ ./internal/app/container/ ./internal/infra/sqlite/ ./internal/api/ ./cmd/aurora/cmd/ ./properties/
just verify
just race
```

## 7. 未完成与残留风险

- **R17 CreateToken 无审计事件**：A2 只覆盖 7 个有事件的写操作；CreateToken
  仍不发布事件，需要产品决定或同批补 create 事件。
- **fallback 装配仍保留 R15 窗口**：非事务总线/旧 pending 路径的提交→发布
  窗口没有消失；I18 模型明确两模式。
- **R18 FTS 极值**：72k 只快 1.12x；真实 64MiB 导出格式上限 59.5k；207k 压缩
  极值 70s；`NOT IN` 成本随索引增长；WithTx 不走 bulk；未测断电/WAL 损坏。
- **R16 并发同文档**：非串行，busy 回退与 last-writer-wins 已文档化；D1 修复
  消除了回退留下的孤儿索引行，但不承诺并发导入语义。
- **3 条豁免已不存在**：B003/B048/B099 均有属性 + 回归。
- **“删一半”**：仍以阻塞证据保持未达成（总代码 158,895 行，生产 50,719 行）。

## 8. 本轮提交（本地，未推送）

| 提交       | 内容                                                          |
| ---------- | ------------------------------------------------------------- |
| `60fc2438` | A2 基础设施：EventRecorder / RecordInTx / TransactionAuditBus |
| `ac57fdce` | A2 行为切换：7 个 token 操作事务内审计 + 契约/文档/测试/基准  |
| `80cd1dc6` | 3 条原豁免属性化（60/0/0）                                    |
| `70b8eaf9` | Outbox 两模式模型 + phase12-formal-audit 报告                 |
| `8401278e` | 修复替换记录留下孤儿 FTS 行（D1）                             |
| `e6bb9871` | 72k FTS 极值/并发/崩溃演练报告                                |
| 本文件等   | 阶段 12 迭代报告、最终报告/风险表更新                         |

全部提交在 `main` 上、各自可独立回滚；按仓库约定不执行 `git push`。
