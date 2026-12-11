# 阶段 14 迭代报告：搜索/索引形式化、207k 复测与包装体收敛

**日期：** 2026-12-11  
**起点：** `7047cbd1`（阶段 13 之后）  
**本轮提交：** 见第 7 节（全部本地，未推送）  
**关联：** [phase14-formal-search.md](phase14-formal-search.md) ·
[phase14-fts-207k.md](phase14-fts-207k.md) · [phase14-shrink.md](phase14-shrink.md) ·
[phase13-iteration.md](phase13-iteration.md) · [risk-register.md](risk-register.md)

## 1. 结论

1. **I21/I22 完成形式化**：新增 `Index.tla`（285 generated / 29 distinct）与
   `Search.tla`（161/32）；`just formal` 现有 **14 个模型**全绿。Index 的削弱
   变体精确复现阶段 12 的真实缺陷 D1（REPLACE 不触发 delete trigger →
   孤儿/重复索引行）；Search 证明候选重检与短词/密集词回退缺一不可。
2. **FTS 207k 复测完成**：压缩 207k 导入 **69.9s → 18.5s（3.77x）**；真实
   64MiB 导出格式上限 59,503 条 **15.7s → 9.8s（1.60x）**；72k 11.65→11.2s；
   207k 每块锁 25–71ms（阶段 12 为 153–323ms），无块 >100ms。
3. **打开时回填成本已量化**：完整索引重开 207k 250ms/72k 110ms；旧库缺索引
   形态一次性回填 207k 2.48s/72k 3.11s（持写锁）；索引清空最坏 3.8–4.5s。
4. **包装体收敛**：token/NFT/oracle/voting 的 6 个 `ListMatching*` 收敛为一个
   泛型 helper，生产代码 **50,890 → 50,846（−44 行）**；lottery 因 repocheck
   结构守卫与别名 SQL 保留。
5. **不变量状态**：I1–I24 现为 **20 条模型证明（抽象）**、**3 条属性覆盖**
   （I19、I20、I24）、**1 条回归覆盖**（I23）。
6. **“删一半”仍不可达**：总代码 160,212 行 = 生产 50,846 + 测试 109,366；
   一半总代码 80,106 行仍大于全部生产代码；剩余可评审删除约 61 行
   （50 行 test-only 导出 + lottery 包装体 11 行）。

## 2. I21/I22 形式化

详见 [phase14-formal-search.md](phase14-formal-search.md)。

- **Index.tla（I22）**：基表行（id/text/rowid 复用）+ 索引 map；Insert/Update/
  Delete/Replace/BulkRebuild；两个开关 `DeleteTriggerOnReplace` 与
  `ExplicitDeleteFix`。默认（触发器不响应 REPLACE + 显式按 id 删除）通过；
  关闭 fix 后 TLC 给出 D1 等价反例（36/15，4 状态：孤儿 rowid + 同 id 双条目），
  文本变化变体给出陈旧文本；`Replace` 可达性见证 44/15。
- **Search.tla（I21）**：候选集 + LIKE oracle；selective 重检、短词 fallback、
  稠密 fallback、NUL 假阳性 fixture。跳过重检/短词回退/稠密回退/候选缺项各有
  精确反例（3/3、4/4、5/5、5/5）；四条搜索分支都有见证，不变量非空。
- 边界：2 行/3 rowid/2 文本与 5 term/MaxProbe=2 的有界模型；不建模真实
  tokenizer、转义、Unicode 折叠、分页、并发、SQLite rowid 内部规则；这些仍由
  属性/回归测试覆盖。

## 3. FTS 207k 复测

详见 [phase14-fts-207k.md](phase14-fts-207k.md)。

| 语料                          |   本轮中位 |       阶段 12/13 对照 |      变化 | 锁 p50/p95/max   |
| ----------------------------- | ---------: | --------------------: | --------: | ---------------- |
| minimal 207,469（64MiB 压缩） | 18,542.5ms | 69,921.4ms（阶段 12） | **3.77x** | 24.5/55.0/71.4ms |
| bench 59,503（真实导出格式）  |  9,801.0ms | 15,677.0ms（阶段 12） | **1.60x** | 55.0/86.1/90.9ms |
| 72k unique                    | 11,214.5ms | 11,649.2ms（阶段 13） |     −3.7% | 52.1/78.4/89.1ms |

- 正确性：base==fts（207,469/59,503/72,000），missing/orphan/text=0，触发器 3，
  integrity ok，全字段差异 0，LIKE oracle 68/68、100/100、112/112；59,503 导出
  67,108,280B 被 `ReadImportFile` 接受。
- 打开回填：完整索引重开 110–250ms；缺索引旧库一次性 2.48/3.11s；清空最坏
  3.8–4.5s，均持写锁，升级时可接受、非常规启动成本。
- WithTx 72k：确认逐条（schema_version 13→13；DDL 探针 13→14），SaveBatch
  约 19.9–20.7s、整事务 20.3–21.1s，持锁 20s+，设计如此。
- 并发 6 次：72k 同文档 3/3、207k 同文档 1/1 双方完整导入，0 SaveBatch 失败、
  0 孤儿；同 id 变体 2 次中 1 次 5,007.9ms busy 后回退，46,400 条全部 exists、
  0 次逐条写；最终仍 last-writer-wins，且**并发同 id 替换使库膨胀**
  （72k 137→182MiB、207k 91→112MiB，FTS 墓碑/空闲页，需 VACUUM）。
- 崩溃 5 次：已提交前缀均为 512 整数倍；重导入 exists 补齐；最终校验通过。
- 搜索 207k：选择性词 **267–689x**；稠密词无收益（全命中 FTS 0.23ms vs LIKE
  0.23ms）；无命中词两者约 355ms。

## 4. 包装体收敛

详见 [phase14-shrink.md](phase14-shrink.md)。

- 6 个 `ListMatching*` 的相同 14 行流程收敛为泛型 `listMatching[T]`；每个包装体
  一行调用；空词等价于 `listX("",nil,...)`，`likeContains`/`where` 实参与短路
  位置不变，SQL/排序/分页未动。
- 生产 Go 行数 50,890→50,846（−44）；测试 +116（新增 helper 路由测试）；既有
  搜索或 LIKE oracle 测试零修改；race 通过。
- 剩余可评审删除约 61 行：50 行 test-only 导出、11 行 lottery 包装体（需改
  repocheck 结构守卫），不改变“删一半不可达”的结论。

## 5. 不变量状态

I1–I24：**20 条模型证明（抽象）**（本轮新增 I21、I22）、**3 条属性覆盖**
（I19、I20、I24）、**1 条回归覆盖**（I23）。剩余属性项的原因：
I19 是纯函数确定性（属性最合适）；I20 是密码学原语（无法在 TLA+ 建模真实
VRF）；I24 是批处理/逐条路径等价（实现级，由属性 + 对照测试覆盖）；
I23 是 schema/迁移结构等价，由集成测试覆盖。

## 6. 门禁

| 检查                     | 结果                                                                    |
| ------------------------ | ----------------------------------------------------------------------- |
| `just verify`            | **通过**，退出码 0，2m36s                                               |
| 根 `just race`           | **通过**，退出码 0，2m57s（properties race 172.9s）                     |
| `just formal`（14 模型） | **通过**，14× `No error has been found.`（Index 285/29、Search 161/32） |
| 全量桌面 race            | **通过**：nativeui 966.0s、deskapp 13.7s，GOMAXPROCS=4，exit 0          |
| 导入基准                 | 10k 1.339s；72k 11.2s；207k 18.5s；59.5k 9.8s                           |
| 新增测试                 | helper 路由测试；既有搜索/LIKE oracle 全绿                              |
| lint / 格式 / markdown   | lint 0 issues；gofmt/goimports 无差异；rumdl 全部 clean                 |

### 6.1 桌面 race

`GOMAXPROCS=4 just desktop-race` 在 `.git` 最终代码上复跑：appicon 1.65s、
aurora-desktop 1.04s、automation-shot 1.02s、deskapp 13.7s、nativeui 966.0s，
40m timeout，退出码 0。

复跑：

```bash
cd /workspace/aurora
TLA2TOOLS=/tmp/tla2tools.jar just formal
CGO_ENABLED=0 go test ./internal/infra/sqlite/ ./properties/ -count=1
just verify
just race
```

## 7. 未完成与残留风险

- **并发同文档导入**：非串行；5s busy 仍可能（本轮 6 次中 1 次），但回退后
  0 孤儿；同 id last-writer-wins；替换导致 FTS 墓碑膨胀（R20）。
- **R18 极值/WithTx**：207k 已优化到 18.5s；WithTx 仍逐条且持锁 20s+；打开
  回填最坏 4.5s 持写锁；未测 3+ 写者/断电。
- **fallback 审计窗口**：默认装配 A2 已关闭 R15；非事务装配/旧 pending 保留。
- **删除上限**：本轮 −44 生产行；剩余可评审约 61 行；“删一半”仍不可达。
- **形式化边界**：Index/Search 为有界抽象，不建模真实 tokenizer/并发/分页；
  未建模项仍由属性/回归覆盖。

## 8. 本轮提交（本地，未推送）

| 提交       | 内容                                                        |
| ---------- | ----------------------------------------------------------- |
| `2f55d479` | 6 个 ListMatching 包装体收敛（生产 −44 行）+ phase14-shrink |
| `570027e1` | Index.tla/Search.tla（I21/I22，第 13/14 个模型）+ 报告      |
| `4ac104c9` | 207k FTS 复测报告 + 风险/计数更新（docs 另行提交）          |
| 本文件等   | 阶段 14 迭代报告、最终报告/风险表更新                       |

全部提交在 `main` 上、各自可独立回滚；按仓库约定不执行 `git push`。
