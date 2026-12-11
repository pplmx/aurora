# 阶段 9 迭代报告：并行导入预检、再属性化与 R15 修复设计

**日期：** 2026-12-11  
**起点：** `db6b64b5`（阶段 8 之后）  
**本轮提交：** 见第 8 节（全部本地，未推送）  
**关联：** [phase9-import-parallel.md](phase9-import-parallel.md) ·
[phase9-properties.md](phase9-properties.md) · [phase9-audit-window.md](phase9-audit-window.md) ·
[phase8-iteration.md](phase8-iteration.md) · [risk-register.md](risk-register.md)

## 1. 结论

1. **导入预检并行化落地**：10k 条导入 **5.32s → 2.76s（1.93x）**，1k 条
   0.49s → 0.25s（1.96x）；预检本身 247ms → 16ms（15.4x）。叠加阶段 8 的
   批处理，10k 导入从阶段 7 的 7.34s 降到 **2.76s（2.66x）**。
2. **又 8 条历史 Bug 属性化**：B024、B025、B027、B034、B076、B094、B096、
   B103；60 条高风险 Bug 的映射变为 **41 属性 / 16 回归 / 3 条原豁免
   （已补回归）/ 0 间接**。
3. **R15 修复设计完成（未实现）**：比较 5 个方案，推荐 **A2：把审计行写进操作
   自己的 SQLite 事务**——恢复“committed ⇔ 恰好一条 events 行”，无 schema/迁移
   变更；`/tmp` 原型显示每次操作 **−17% 到 −32%**（少一次提交/fsync）。
   这是一次明确的 v1.82 契约收紧（审计写失败改为整笔回滚），需单独实现轮。
4. **设计还发现一个独立缺口**：`CreateToken` 从不发布审计事件，所以“每个
   committed token 操作都有审计”即使不崩溃也不成立；记为 R17，纳入 A2 的
   实现范围。
5. 导入剩余成本结构变化：FTS5 写 CPU 约 1.38s 现在占新 2.76s 的约 **50%**，
   成为最大单项；`VerifyRecord` 预检已从约 2.4s 降到约 0.16s。

## 2. 导入预检并行化

详见 [phase9-import-parallel.md](phase9-import-parallel.md)。实现：

- `importPrecheckRecord` 把 `Validate` + `VerifyRecord` 收成一个纯函数；
  `importPrechecks` 用 `min(GOMAXPROCS, 16, N)` 个 worker，通过原子索引领取
  记录，每条记录在 worker 内取**值拷贝**，只写自己的结果槽。
- 后续的重复/存在性检查、accepted 收集、512 条/1MiB 分块与 `SaveBatch` 仍按
  文档顺序串行，结果消费按索引；拒绝下标/原因、accepted 顺序、块边界与并行度
  无关。
- 小文档（<64 条）走原来的顺序预检；逐条回退路径完全不变。
- 语义测试：83 条混合文档（合法无钥/Unicode、非法 seed、NUL 名称、非 hex
  proof、真实 VRF、篡改 proof、文档内重复、坏 proof 重复、已存在 ID、不可读 ID）
  在“逐条路径 / 强制 1 worker / 生产并行路径”三者下 `ImportResult` 与存储行
  逐项相同；生产路径的批量块数也被断言。
- 基准（同机、交替运行、既有 bench 文件未改）：10k 5.32s → 2.76s；1k 0.49s →
  0.25s；预检 1k 真 VRF 记录 247ms → 16ms。load 31–120，方向在多次运行一致。

## 3. 再属性化 8 条历史 Bug

详见 [phase9-properties.md](phase9-properties.md)。新增覆盖：

| Bug  | 不变量                                                                             |
| ---- | ---------------------------------------------------------------------------------- |
| B024 | CORS 只在 Origin 与 allow-list 精确相等时回显，永不 `*`；近邻拼写被拒              |
| B027 | 限流按 socket peer 分桶，轮换 XFF/X-Real-IP 不能绕过；可信代理后预算独立           |
| B025 | fetch 前重验源 URL：阻止地址 → `ErrInvalidSource`、fetcher 0 次、不落库            |
| B034 | 生产 transport 连接前钩子拒绝所有阻止/不可解析地址，与 `checkDialDestination` 一致 |
| B076 | handler 把任意 limit/offset 原始串钳制到文档窗口，返回 id 与对应切片一致           |
| B094 | Create 快照包含全部 WAL 已提交行、无 sidecar，产物可 Verify                        |
| B096 | restore 的 undo 快照 WAL 完整；archive 别名必须拒绝                                |
| B103 | 多库 restore 在随机 promotion 失败点全有或全无，无 `.tmp` 残留                     |

每个属性默认 100 组生成输入；9 个模拟旧实现的反证在 `/tmp` 干净检出上均失败
（证据在报告 §4）。原回归测试全部保留。

## 4. R15 修复设计

详见 [phase9-audit-window.md](phase9-audit-window.md)（670 行）。要点：

- 窗口地图：W1 提交后→Publish 前（Mint/Transfer/TransferFrom/Burn 行号精确）、
  W2 Publish 内 handler Save 前、W3 Save+Enqueue 双失败、W4 handler panic、
  W6 CLI 单次 drain、W8 API/桌面 drainer；Approve 系列没有 block 事务（W10）。
- 5 个方案对比：A1 事务内写 `pending_events`（+21–31%）、**A2 事务内直接写
  `events`（推荐，−17–32%）**、B 事务外 intent+对账（幻影/丢失二选一，需新表）、
  C 链上重建（block 缺 amount/nonce/signature/spender，且 approve 无 block）、
  D 接受并监控（W1 完全不可见）。
- A2 不变量：默认 SQLite 装配内 committed ⇔ 恰好一条 `events` 行，不依赖
  drainer；无 schema/迁移，纯代码 revert 可回滚。代价：默认装配不再产生
  `ErrAuditPublishFailed`，审计写失败改为整笔回滚（契约收紧）。
- 原型仅 `/tmp`：A2 176–235µs/op vs baseline 258–324µs/op；A1 332–391µs/op；
  `SIGKILL` 后 A2 `events=1 pending=0`，回滚事务 `blocks=1 events=0`。
- 报告给出 AC1–AC8、两提交落地（基础设施 → 行为切换）、old→new→old 演练与
  升级后监控；**本文不声称已实现修复**。

## 5. 不变量状态

I1–I24 的分类不变（14 模型 / 9 属性 / 1 回归，见 [phase8-iteration.md](phase8-iteration.md)
第 5 节）；本轮：

- I18 仍是“条件恰好一次”的模型结论，R15 修复设计不改模型状态，只给实现路线；
- 新增的属性化不改变 I1–I24 的模型/属性分类，只加强 I15–I17 等的生成输入覆盖；
- CreateToken 的审计缺口（R17）不属于既有 I18 的“有事件的操作”，需要实现 A2
  时一并决定是否发布 create 事件。

## 6. 门禁

| 检查                    | 结果                                                            |
| ----------------------- | --------------------------------------------------------------- |
| `just verify`           | **通过**，退出码 0，2m30s                                       |
| 根 `just race`          | **通过**，退出码 0，2m33s（properties race 148.7s）             |
| 全量桌面 race           | **通过**（阶段 9 复跑）：nativeui 974.3s、deskapp 13.5s，exit 0 |
| `just formal`（8 模型） | **通过**，8× `No error has been found.`                         |
| 导入基准                | 10k **2.76s**（1.93x vs 阶段 8 5.32s）；1k 0.25s；预检 15.4x    |
| 新增属性                | 8 个 bug ID、10 个属性；触及 5 包全绿；定向 race 通过           |
| lint / 格式 / markdown  | lint 0 issues；gofmt/goimports 无差异；rumdl 全部 clean         |

复跑：

```bash
cd /workspace/aurora
CGO_ENABLED=0 go test ./bench -run '^$' -bench 'ImportEndToEnd' -benchtime=3x -count=1
CGO_ENABLED=1 go test -race -count=1 ./internal/app/lotteryapp/
just verify
just race
TLA2TOOLS=/tmp/tla2tools.jar just formal
```

## 7. 未完成与残留风险

- **R15 未实现**：设计推荐 A2；这是行为契约变更，必须单独评审/实现，不在本轮。
- **R17 CreateToken 无审计事件**：与 A2 同批处理或明确记为产品决定。
- **导入 FTS CPU**：约 1.38s（50%）仍是串行；批处理与并行预检后不能再靠加
  并行度消除，索引 CPU/批量重建是后续候选。
- **并发同 ID / 块前缀（R16）**：批处理窗口仍比逐条路径大；不声称并发导入有
  序列化保证。
- **16 条仅回归 Bug**：多进程/并发、状态码映射、装配顺序、权限、账本故障、
  WAL/字节绑定等，原因见 phase9-properties §6，未转换。
- **“删一半”**：仍以阻塞证据保持未达成（总代码 152,478 行，生产 50,257 行）。

## 8. 本轮提交（本地，未推送）

| 提交       | 内容                                                                 |
| ---------- | -------------------------------------------------------------------- |
| `774185cf` | 导入 Validate/VerifyRecord 预检并行化（1.93x）+ phase9 报告          |
| `c4b5153b` | 8 条历史 Bug 属性化（B024/B025/B027/B034/B076/B094/B096/B103）+ 报告 |
| `f874595a` | R15 审计崩溃窗口修复设计（A2，原型与验收标准）+ 报告                 |
| 本文件等   | 阶段 9 迭代报告、bug-map/最终报告/风险表更新                         |

全部提交在 `main` 上、各自可独立回滚；按仓库约定不执行 `git push`。
