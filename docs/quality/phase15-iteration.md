# 阶段 15 迭代报告：I19/I24 形式化与 I23 schema 等价

**日期：** 2026-12-12  
**起点：** `f7904bc5`（阶段 14 之后）  
**本轮提交：** 见第 7 节（全部本地，未推送）  
**关联：** [phase15-formal-import-id.md](phase15-formal-import-id.md) ·
[phase15-schema.md](phase15-schema.md) · [phase14-iteration.md](phase14-iteration.md) ·
[risk-register.md](risk-register.md)

## 1. 结论

1. **I19 完成形式化**：新增 `RecordID.tla`（17,185 generated / 1,768 distinct
   states）。证明存储 ID = F(seed, output)、验证 accept ⇔ ID 匹配、被篡改/外部
   提供的 ID 被拒绝；信任输入 ID 的缺陷开关给出精确反例。
2. **I24 完成形式化**：新增 `Import.tla`（1,944 generated / 1,020 distinct
   states）。在 14 条记录/块大小 2/clean+failing 双场景上证明批处理导入的
   `ImportResult` 与存储集与逐条路径完全一致；首块失败全量重放、后续块失败
   后缀重放；跳过 exists 检查、后续块全量重放或不重放均给出精确反例。
3. **I23 补结构不变量测试**：迁移 1..12 与仓储自举的 116 个共有对象归一化 DDL
   全部相等（含 7 个 FTS 虚表、35 个影子表、21 个触发器），000010–12 的触发器
   SQL 与 `ensureFTSTable` 逐条相等；up/down/up 与“自举→迁移”幂等均通过；
   变异（改 lower(new.seed)、去掉 NOT NULL）会被测试以具体对象/SQL 抓住。
4. **不变量覆盖收口**：I1–I24 现为 **22 条 TLA+ 模型证明**、**1 条属性覆盖**
   （I20 VRF 密码学）、**1 条结构不变量测试**（I23 schema 等价）。没有仅靠示例
   回归、也没有未说明的条目。
5. **“删一半”仍不可达**：总代码 **160,946** 行 = 生产 50,846 + 测试 110,100；
   一半总代码 80,473 行仍大于全部生产代码。

## 2. I19：记录 ID 推导

详见 [phase15-formal-import-id.md](phase15-formal-import-id.md)。

- 模型：记录含 seed/output/derived id；`Create`/`Import(s,o,id)`/`CopyStored`/
  `TamperId`/`Verify`/`StoreAccepted`；F 为有限域单射（抽象 SHA-256 前 16 hex）。
- 不变量：`StoredIdDerived`、`VerifyAcceptsIffMatch`（双向）、
  `TamperedRejected`、`StoredIdUnique`、`TypeOK`。
- 缺陷开关 `TrustInput=TRUE`：160/142 反例（错误 ID 被接受）；只查
  `StoredIdDerived` 1404/509、只查 `TamperedRejected` 1322/500；TamperId→reject
  见证 1322/500；`-coverage 1` 所有 7 个动作被执行。
- 边界：不建模 SHA-256 截断/碰撞、hex/长度校验、VRF 绑定（I20 属性覆盖）。

## 3. I24：批处理导入等价

详见 [phase15-formal-import-id.md](phase15-formal-import-id.md)。

- 模型：逐条参考机 `SeqStep` + 批处理机（`BatchCommit`/`BatchFailFirst`/
  `BatchFailLater`/`ReplayStep`/`Finish`）；14 条记录、块大小 2、clean/failing
  双场景；缺陷开关 `SkipLookupCheck`、`ReplayMode`。
- 不变量：`ResultMatchesSequential`（Imported + 逐条拒绝序列相等）、
  `StoredMatchesSequential`、`NoDoubleWrite`、`ExistingRowsPreserved`。
- 反例：跳过 exists 检查（9/9，覆盖已有行）；后续块失败全量重放（2977/1555，
  Imported 相等但拒绝序列 15≠8）；不重放后缀（752/412，Imported 2≠6、存储缺行）；
  首块重放起点错位（1883/989，丢掉位置 0 的 invalid）。见证覆盖批成功/首块全量
  重放/后缀重放/失败写后重复 ID 重试。
- 边界：记录类别固定 fixture；不建模 JSON/正则/VRF、SQLite 锁/rowid、事务崩溃、
  512 条/1MiB 块预算与预检 worker 池。

## 4. I23：schema 等价结构测试

详见 [phase15-schema.md](phase15-schema.md)。

- DB A（迁移 1..12）126 对象、DB B（按组合根顺序自举）135 对象；**共同 116 对象
  归一化 DDL 全等，漂移 0**；10 个迁移独有 + 19 个自举独有对象以精确 allowlist
  列明，allowlist 过期也会失败。
- FTS 63 对象（7 虚表/35 影子表/21 触发器）两侧逐一相等；000010–12 源文本与
  `ensureFTSTable` 生成的 7 张表/21 个触发器逐条相等，名称集合双向一致。
- up/down/up 到 9/10/11 与“自举→迁移”均以全量快照相等断言；头部版本重复
  `Up(0)` 无变化；变异测试（触发器 lower、表 NOT NULL）被准确定位。
- 口径边界：严格“两库 schema 完全相同”不成立；6 个分页索引只在仓储打开时创建
  （000012 之后加入），迁移-only 库缺少它们只影响查询计划，不影响正确性；已在
  报告 R21 记录。

## 5. 不变量状态

I1–I24：**22 条模型证明（抽象）**（I1–I19、I21、I22、I24）、**1 条属性覆盖**
（I20 VRF 密码学）、**1 条结构不变量测试**（I23 迁移/自举 schema 等价）。
I20 无法用 TLA+ 建模真实 Ed25519/VRF 常数，保留属性 + 历史反例；I23 是结构性
等价而非状态机，用全量对象快照证明。**没有仅靠示例回归的条目。**

## 6. 门禁

| 检查                     | 结果                                                                              |
| ------------------------ | --------------------------------------------------------------------------------- |
| `just verify`            | **通过**，退出码 0，2m35s                                                         |
| 根 `just race`           | **通过**，退出码 0，2m50s（properties race 166.2s）                               |
| `just formal`（16 模型） | **通过**，16× `No error has been found.`（RecordID 17185/1768、Import 1944/1020） |
| 全量桌面 race            | 本轮无生产代码改动；阶段 14 的 nativeui 966.0s 结果仍适用                         |
| schema 结构测试          | 116 共有对象 DDL 全等；FTS 63 对象；up/down/up 幂等；变异被抓                     |
| lint / 格式 / markdown   | lint 0 issues；gofmt/goimports 无差异；rumdl 全部 clean                           |

复跑：

```bash
cd /workspace/aurora
TLA2TOOLS=/tmp/tla2tools.jar just formal
CGO_ENABLED=0 go test ./internal/infra/migrate/ ./internal/infra/sqlite/ -count=1
just verify
just race
```

## 7. 未完成与残留风险

- **I20**：VRF 密码学只能属性/历史反例覆盖，无法在 TLA+ 证明真实密码学。
- **I23 边界（R21）**：6 个分页索引只在仓储打开时创建；迁移-only 读写方可能
  缺少这些索引，只影响查询计划。
- **FTS WithTx/回填/墓碑**：WithTx 20s+ 持锁；旧库回填 2.5–4.5s；并发同 id
  替换膨胀（R18/R20）。
- **fallback 审计窗口**：默认装配 A2 已关闭；非事务装配/旧 pending 保留。
- **“删一半”**：仍以阻塞证据保持未达成（总代码 160,946 行，生产 50,846 行）。
- **“全系统 100x”**：仍受 CLI/fsync/驱动/VRF 地板限制；已达成路径见最终报告。

## 8. 本轮提交（本地，未推送）

| 提交       | 内容                                                      |
| ---------- | --------------------------------------------------------- |
| `50449be2` | I23 schema 等价结构测试 + phase15-schema 报告             |
| `6be42686` | RecordID.tla/Import.tla（I19/I24，第 15/16 个模型）+ 报告 |
| 本文件等   | 阶段 15 迭代报告、最终报告/风险表更新                     |

全部提交在 `main` 上、各自可独立回滚；按仓库约定不执行 `git push`。
