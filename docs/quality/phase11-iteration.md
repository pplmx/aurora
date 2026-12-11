# 阶段 11 迭代报告：FTS 批量索引落地、60/60 Bug 覆盖与 I4/I15 形式化

**日期：** 2026-12-11  
**起点：** `b3a0e1af`（阶段 10 之后）  
**本轮提交：** 见第 8 节（全部本地，未推送）  
**关联：** [phase11-fts-bulk-impl.md](phase11-fts-bulk-impl.md) ·
[phase11-properties.md](phase11-properties.md) · [phase11-formal.md](phase11-formal.md) ·
[phase10-iteration.md](phase10-iteration.md) · [risk-register.md](risk-register.md)

## 1. 结论

1. **FTS 批量索引从原型落地为生产路径**：10k 导入 2.66–2.73s → **1.42–1.50s
   （1.77–1.95x）**，1k 228–234ms → 110–114ms（2.0–2.1x）；库容 +3.2–3.4%。
   叠加阶段 8/9，10k 导入从阶段 7 的 7.34s 降到约 **1.42s（约 5.2x）**。
2. **60/60 高风险历史 Bug 全部有属性覆盖**：最后 7 条（B008/B016/B021/B023/
   B030/B067/B111）转为生成/集成属性，映射变为 **57 属性 / 0 回归 / 3 条原
   豁免（均有独立回归）**。这是“每个修复过的 Bug 转成属性测试”这一目标在 60 条
   高风险集合上的收口。
3. **I4 与 I15 完成形式化**：新增 `Create.tla`（69,441 generated / 15,376
   distinct）与 `Oracle.tla`（2,553 / 1,009）；`just formal` 现有 **11 个模型**
   全绿。I1–I24 中 **17 条模型证明**、6 条属性、1 条回归。
4. **FTS 批量实现保留了精确语义**：Like oracle、逐条/批量行字节一致、替换与
   rowid 复用、触发器恢复、注入失败回滚、WithTx/小批次回退、迁移/自举、并发
   读者与 race 都有测试；4 个变异体被测试抓住。
5. **“删一半”仍不可达**：当前总代码 **156,398** 行 = 生产 50,497 + 测试
  105,901；一半总代码 78,199 行仍大于全部生产代码。

## 2. FTS 批量索引落地

详见 [phase11-fts-bulk-impl.md](phase11-fts-bulk-impl.md)。实现：

- `SaveBatch` 仅在 `r.exec == nil && r.ftsAvailable && len(records) >= 16` 时走
  批量路径；其余（WithTx、小批次、无索引）保持原逐条事务路径。
- 单事务内顺序：删除本块 id 的旧 FTS 行（替换语义）→ DROP 三个触发器 →
  prepared 插入记录与 VRF key → 再清一次复用 rowid 的旧索引行 → 一条
  `insert-select lower(...) ... WHERE rowid NOT IN` 补索引 → 以与自举/迁移
  相同的 DDL 重建触发器 → COMMIT。任一步失败，数据与 DDL 一起回滚。
- 原型未覆盖的两个边角已处理：块内替换的旧索引行清理；删除最大 rowid 后的
  复用导致 `NOT IN` 跳过陈旧行。二者都有变异测试证明。
- 语义证据：同 40 条记录逐条/批量写入后 `GetByID` 全字段相等；16 词 × 3 分页
  与 LIKE oracle 逐 id/顺序一致；100 组生成数据（NUL/通配符/反斜杠/Unicode/
  短词）一致；替换不泄漏 FTS 行；触发器 DDL 与迁移快照逐字相同；注入失败块
  回滚；迁移 12/`Down(3)`/`Up(0)` 与 `Up(9)` 自举路径一致；并发读者与 race 绿。
- 基准（同机交错，实现树 vs `b3a0e1af`）：10k 2,655–2,728ms → 1,432–1,502ms；
  1k 228–234ms → 111–114ms；10k 库 20,448→21,128 KiB（+3.3%）。
- 限制：只测到 10k；64 MiB（约 72k 条）未演练；`NOT IN` 补索引每块
  O(已索引行数)；WithTx 批量路径仍逐条；写锁/搜索延迟未在本轮重测。

## 3. 60/60 Bug 属性覆盖

详见 [phase11-properties.md](phase11-properties.md)。最后 7 条：

| Bug  | 属性测试                                                          | 不变量                                                                  |
| ---- | ----------------------------------------------------------------- | ----------------------------------------------------------------------- |
| B008 | `TestMultiProcessHeightReservationNeverOverwritesCommittedBlocks` | 2–4 并发句柄+滞留进程不覆盖已提交块；高度连续；整链可 Verify            |
| B016 | `TestTokenDecimalsBoundaryIsAClientError`                         | 完整 int8 decimals：负值 400，0–127 成功，绝不 500                      |
| B021 | `TestMintSupplySaturationIsAClientError`                          | 供应饱和边界 400、无 500、供应量不变                                    |
| B023 | `TestTransferCreditSaturationIsAClientError`                      | 余额饱和边界 400、无 500、事务回滚后双方余额不变                        |
| B030 | `TestConfiguredAPIKeyAndAuditSubscriptionAreWired`                | 生成的 API key 生效（缺失/错误 401），token transfer 恰好一条进 history |
| B067 | `TestLotteryAuditBlockCarriesTheVerifiedDecision`                 | 链上 Verified = 独立 VerifyRecord 的 ProofVerified，不再恒 false        |
| B111 | `TestCLITokenOperationsLandInHistory`                             | CLI 随机金额/收件人操作在 history --json 中金额/from/to/高度精确匹配    |

每个属性默认 100 组输入，8 个模拟旧实现的反证全部失败；B008 使用仓库已有的
双句柄“多进程”模型而非字面 OS 子进程（OS 调度不可复现），文档写明覆盖边界。
最终映射：**57 属性 / 0 回归 / 3 豁免（B003/B048/B099，均有独立回归）**。

## 4. I4 与 I15 形式化

详见 [phase11-formal.md](phase11-formal.md)。要点：

- **I4（Create.tla）**：token id 至多成功创建一次；重复 create 不写 supply/
  余额；token 行与 owner 余额在同一原子步写入；supply = Σ 余额；覆盖“两个并发
  create 都读到不存在、DB 主键/ON CONFLICT 选一个赢家”的 TOCTOU 交错。
  TLC 69,441 generated / 15,376 distinct；反例：重复 create 被接受、静默覆盖。
- **I15（Oracle.tla）**：latest = 最大 timestamp，同秒取**最早插入**（rowid
  ASC，与实现和阶段 1 契约一致；任务描述里的“字典序最大”口径被更正）；空历史、
  历史不丢行、严格按全序排列。TLC 2,553 / 1,009；反例：取最后写入、同秒取最后
  插入、按插入顺序返回、丢行。
- 六个削弱变体均被 TLC 抓到；另有成功/覆盖见证证明不变量非空。
- 边界：不建模真实 SQLite 事务、隐式 rowid 稳定性、时钟、分页或并发查询。

## 5. 不变量状态

I1–I24 更新为：**17 条模型证明（抽象）**（本轮新增 I4、I15）、**6 条属性覆盖**
（I17、I19、I20、I21、I22、I24）、**1 条回归覆盖**（I23）。I18 仍是条件
exactly-once 模型；R15/R17 的实现仍待后续轮次。

## 6. 门禁

| 检查                     | 结果                                                           |
| ------------------------ | -------------------------------------------------------------- |
| `just verify`            | **通过**，退出码 0，2m36s                                      |
| 根 `just race`           | **通过**，退出码 0，2m32s（properties race 147.4s）            |
| `just formal`（11 模型） | **通过**，11× `No error has been found.`，约 14–18s            |
| 全量桌面 race            | **通过**：nativeui 972.3s、deskapp 14.0s，GOMAXPROCS=4，exit 0 |
| 导入基准                 | 10k **1.417s**（本机复跑），1k 0.114s；对照阶段 9 的 2.76s     |
| 新增属性                 | 7 个 bug ID；4 个包全绿；定向 race 通过                        |
| lint / 格式 / markdown   | lint 0 issues；gofmt/goimports 无差异；rumdl 全部 clean        |

复跑：

```bash
cd /workspace/aurora
CGO_ENABLED=0 go test ./bench -run '^$' -bench 'ImportEndToEnd' -benchtime=3x -count=1
TLA2TOOLS=/tmp/tla2tools.jar just formal
just verify
just race
```

## 7. 未完成与残留风险

- **R15/R17 未实现**：A2 设计已就绪；CreateToken 审计缺口仍开放。
- **R18 极值/WithTx 边界**：64 MiB（约 72k 条）批量导入未演练；`NOT IN` 成本
  随已索引行数增长；WithTx 路径仍逐条。实现已落地并测试 10k 以内，未把极值
  性能写成结论。
- **R16**：批处理崩溃粒度/并发同 ID 窗口不变。
- **3 条原豁免**（B003/B048/B099）：有独立回归，非属性；保持原豁免口径。
- **全量桌面 race**：阶段 11 有生产代码改动（sqlite 批量写），已复跑。
- **“删一半”**：仍以阻塞证据保持未达成（总代码 156,398 行，生产 50,497 行）。

## 8. 本轮提交（本地，未推送）

| 提交       | 内容                                                            |
| ---------- | --------------------------------------------------------------- |
| `a71bda20` | 最后 7 条 Bug 属性化（60/60 收口）+ phase11-properties 报告     |
| `21aadcec` | FTS 批量索引落地（SaveBatch）+ 测试 + phase11-fts-bulk-impl     |
| `f0ce47b5` | Create.tla/Oracle.tla（I4/I15）+ 第 10/11 个 formal 检查 + 报告 |
| 本文件等   | 阶段 11 迭代报告、最终报告/风险表更新                           |

全部提交在 `main` 上、各自可独立回滚；按仓库约定不执行 `git push`。
