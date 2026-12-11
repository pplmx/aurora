# 阶段 10 迭代报告：I16 形式化、最后一批属性化与 FTS 批量索引原型

**日期：** 2026-12-11  
**起点：** `de2b3e3f`（阶段 9 之后）  
**本轮提交：** 见第 8 节（全部本地，未推送）  
**关联：** [phase10-formal.md](phase10-formal.md) · [phase10-properties.md](phase10-properties.md) ·
[phase10-fts-bulk.md](phase10-fts-bulk.md) · [phase9-iteration.md](phase9-iteration.md) ·
[risk-register.md](risk-register.md)

## 1. 结论

1. **I16 完成形式化**：新增 `Backup.tla`，TLC 227 generated / 163 distinct
   states；`just formal` 9 个模型全绿。模型证明五条安全性质（成功恢复字节 =
   验证字节、失败且回滚成功 = 恢复前内容、验证失败不触碰、归档名字/校验和绑定、
   逃逸名字在读取前拒绝），并明确 `AllOrNothing` 条件于回滚本身成功。
2. **剩余回归型 Bug 再属性化 9 条**：B004、B036、B046、B050、B052、B056、
   B064、B097、B100；60 条高风险 Bug 的映射变为 **50 属性 / 7 回归 / 3 条原
   豁免（已补回归）/ 0 间接**。剩余 7 条均有具体原因（多进程时序、状态码映射表、
   接线布尔或调用顺序）。
3. **FTS 批量索引原型给出 GO**：10k 导入 2,607ms → **1,373ms（1.90x）**，FTS
   CPU 成本 1,498ms → 590ms（约 −61%），最大写锁 156ms → 59ms，库容 +3.3%；
   LIKE oracle、触发器恢复、DDL 事务性、块失败回退、SIGKILL、WAL 并发、迁移
   自举均通过。**尚未实现**到仓库；报告给出 SaveBatch 内的实现草图与测试计划。
4. 若 FTS 批量索引按原型实现，导入预计从当前 2.76s 再降到约 1.4–1.6s（叠加
   阶段 8/9 后相对阶段 7 约 4.5–5x），但仍不是 100x；不改变本报告对 100x 边界
   的结论。

## 2. 剩余回归型 Bug 属性化

详见 [phase10-properties.md](phase10-properties.md)。新增 9 个 bug ID / 12 个
属性（默认 100 组生成输入）：

| Bug  | 不变量                                                 |
| ---- | ------------------------------------------------------ |
| B004 | 随机并发 mix 下 token 事务不出现 SQLITE_BUSY，余额守恒 |
| B036 | 随机宽权限的旧日志文件在 init 后收紧到私有权限（Unix） |
| B046 | oracle scheduler 每次抓取都写一条链上观察              |
| B050 | 投票 cast 的 ballot 与账本块在生成失败点下同成同败     |
| B052 | 账本 append/height 在依赖缺失或失败时 fail closed      |
| B056 | 运行期/重载期生成的账本损坏均被拒绝                    |
| B064 | restore 只暂存校验绑定字节，校验后篡改不能提升         |
| B097 | 备份/恢复准备失败保留上一份已验证集合，live 集不变     |
| B100 | 恢复出的数据库副本保持私有权限（Unix）                 |

每个属性都有 `/tmp` 旧实现反证（10 个模拟全部失败）。剩余 7 条与原因：
B008（多进程高度竞争）、B016/B021/B023（sentinel→HTTP 映射表，生成属性只会重复
表）、B030（接线布尔）、B067（lottery 序列化调用顺序）、B111（CLI 进程级；
已有 fix 同提交的直接回归）。

## 3. I16 备份恢复形式化

详见 [phase10-formal.md](phase10-formal.md)。模型元素：源数据库字节与
metadata/checksum、验证、staged 拷贝、逐库 promotion、失败 rollback；2 个
配置数据库（一个初始不存在）覆盖替换与新建两条回滚分支。证明的五条：

- `RestoredLiveIsVerified`：成功恢复的 live 字节 = 验证时观察的字节 =
  metadata checksum 字节，且是可读 SQLite；
- `AllOrNothing`：失败且回滚成功 ⇒ live 回到恢复前、staged 清空、无残留；
- `RejectedTouchesNothing`：验证失败不触碰 live/staged；
- `VerifiedArchivesBound`：接受的归档名字恰为配置集合，checksum 绑定；
- `OnlyArchiveFilesRead`：逃逸名字在任何文件读取前被拒绝。

反例变体：去掉 checksum 绑定（261/189）、接受未验证归档（21/20）、失败不回滚
（154/110）、接受逃逸名字（61/45）均被 TLC 报违例；成功见证证明不变量非空。
**边界**：`AllOrNothing` 条件于回滚成功；`rollbackfail` 见证（170/124）显示
回滚自身失败会留下混合代际与 `.pre_restore`。模型不覆盖 fsync/断电/rename
持久性、WAL 细节、权限、inode 别名与并发 Restore。

## 4. FTS 批量索引原型

详见 [phase10-fts-bulk.md](phase10-fts-bulk.md)。原型在 `/tmp` 复用真实
`lotteryapp`/`sqlite`/`migrate` 包，按 `SaveBatch` 分块路径对比：

| 10k 臂                  |     中位 ms | 最大写锁 ms | 库 KiB |
| ----------------------- | ----------: | ----------: | -----: |
| 当前逐行触发器          |     2,607.3 |       155.9 | 20,464 |
| **批量索引（推荐）**    | **1,372.9** |    **58.8** | 21,132 |
| 只改 FTS、保留逐条 Exec |     1,715.2 |        79.7 | 21,132 |
| 整导入单事务（诊断）    |     1,162.0 |       631.0 | 21,708 |
| 无 FTS（生产插入下界）  |     1,109.6 |        34.1 |  9,972 |
| 逐块整表 rebuild        |     9,173.6 |       943.2 | 34,460 |

- 推荐路径：`SaveBatch` 内仅在 `exec == nil && ftsAvailable && len(records) >= 16`
  时，事务内 DROP 三个触发器 → 按本块 id 删除旧 FTS 行 → prepared 插入记录与
  VRF key → `INSERT INTO fts SELECT lower(...) WHERE rowid NOT IN` → 重建触发器
  → COMMIT；任一步失败整体回滚。无需 API/迁移变更。
- 正确性：1k/10k × 19 词 × 5 种分页 = 190 组 LIKE oracle 逐 id/顺序一致；删除
  FTS 行后索引查询为空、oracle 命中，证明索引确实被读取；后续单条写入仍被触发器
  维护；DDL 提交/回滚、块失败回退、SIGKILL 六场景、WAL 并发读者、迁移/自举均
  验证。
- 未实现到仓库；下一边界：64 MiB 最大文档（约 72k 条）、`WithTx` 下批量路径、
  `NOT IN` 在大规模下的成本、race detector 尚未在真实实现上跑。

## 5. 不变量状态

I1–I24 原有分类更新为：**15 条模型证明（抽象）**（新增 I16）、**8 条属性覆盖**
（I4、I15、I17、I19–I22、I24）、**1 条回归覆盖**（I23）。I18 仍是条件
exactly-once 模型，R15 的 A2 实现仍待后续轮次。

## 6. 门禁

| 检查                    | 结果                                                         |
| ----------------------- | ------------------------------------------------------------ |
| `just verify`           | **通过**，退出码 0，2m41s                                    |
| 根 `just race`          | **通过**，退出码 0，2m48s（properties race 164.0s）          |
| `just formal`（9 模型） | **通过**，9× `No error has been found.`，约 11s              |
| 全量桌面 race           | 本轮未改生产代码；阶段 9 的 974.3s 结果仍适用（见第 7 节）   |
| 新增属性                | 9 个 bug ID / 12 个属性；7 个包全绿；定向 race 通过          |
| FTS 原型                | 190 组 LIKE oracle 一致；DDL/触发器/SIGKILL/WAL/迁移自举通过 |
| lint / 格式 / markdown  | lint 0 issues；gofmt/goimports 无差异；rumdl 全部 clean      |

复跑：

```bash
cd /workspace/aurora
TLA2TOOLS=/tmp/tla2tools.jar just formal
CGO_ENABLED=0 go test ./properties/ ./internal/logger/ ./internal/app/oracleapp/ ./internal/app/votingapp/ ./internal/ledger/ ./internal/infra/blockchain/ ./internal/infra/backup/ ./internal/infra/sqlite/ -count=1
just verify
just race
```

## 7. 未完成与残留风险

- **FTS 批量索引未实现**：原型 GO，但 64 MiB 极值文档、`WithTx` 批量路径、
  大规模 `NOT IN` 成本与真实实现 race 尚未验证；实现时需保留 “块失败回退逐条”
  与触发器恢复的原子性。
- **R15/R17 未实现**：A2 设计已就绪；CreateToken 审计缺口仍开放。
- **R16**：批处理崩溃粒度/并发同 ID 窗口不变。
- **剩余 7 条仅回归 Bug**：B008/B016/B021/B023/B030/B067/B111，原因见
  phase10-properties §6；不为了覆盖率写无判别力的映射属性。
- **全量桌面 race**：本轮没有生产代码改动（仅测试/形式化/文档），阶段 9 的
  nativeui 974.3s 结果仍适用；下一次生产改动后应复跑。
- **“删一半”**：仍以阻塞证据保持未达成（总代码 154,260 行，生产 50,257 行）。

## 8. 本轮提交（本地，未推送）

| 提交       | 内容                                                       |
| ---------- | ---------------------------------------------------------- |
| `2f5d513f` | Backup.tla（I16）+ 第 9 个 `just formal` 检查 + 报告       |
| `a9fda17b` | 9 条历史 Bug 属性化 + phase10-properties 报告              |
| `a2ec027b` | FTS 批量索引原型 GO + phase10-fts-bulk 报告 + bug-map 更新 |
| 本文件等   | 阶段 10 迭代报告、最终报告/风险表更新                      |

全部提交在 `main` 上、各自可独立回滚；按仓库约定不执行 `git push`。
