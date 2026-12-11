# 阶段 8 迭代报告：导入批处理、更多属性化与死代码复审

**日期：** 2026-12-11  
**起点：** `71e99fbb`（阶段 7 之后）  
**本轮提交：** 见第 8 节（全部本地，未推送）  
**关联：** [phase8-import-batch.md](phase8-import-batch.md) · [phase8-properties.md](phase8-properties.md) ·
[phase8-deadcode.md](phase8-deadcode.md) · [phase7-iteration.md](phase7-iteration.md) ·
[risk-register.md](risk-register.md)

## 1. 结论

1. **lottery 导入批处理落地**：10k 条导入 **7.34s → 5.14s（1.43x）**，1k 条
   0.70s → 0.48s（1.46x）；提交次数从 10,000 降到 20。按 **512 条 / 1 MiB 估算
   FTS 文本** 分块，把单次写锁持有控制在约 76–500ms（busy timeout 5s 的约
   1/10–1/65）；首块失败整篇重放、后续块失败只重放未提交后缀，混合文档、
   重复、读/写失败的结果与逐条路径逐项一致。
2. **又 6 条历史 Bug 属性化**：B001、B031、B063、B092、B110、B116；同时复核
   发现 B073/B077 早已被阶段 1 的分页属性覆盖（阶段 7 报告漏检，已更正）。
   60 条高风险 Bug 的映射变为 **33 属性 / 24 回归 / 3 条原豁免（已补回归）/
   0 间接**。
3. **死代码复审**：阶段 6/7 没有引入函数级死代码（`deadcode -test` 只剩
   `TestMain` 误报；staticcheck U1000、vet 均 0）；可执行代码的安全删除为
   **0 行**，只有 4 处错位注释（已修）与 desktop `go.sum` 缺失校验和（已 tidy）。
4. **“删一半”仍不可达，且更远**：当前 Go 代码 **150,535** 行 = 生产 50,133 +
   测试 100,402；一半总代码 75,268 行 **大于全部生产代码 50,133 行**。按证据可删
   生产代码上限约 90–110 行（注释/仅测试导出/重复收敛），不碰测试与功能。
5. 新增不变量 I24：批处理导入与逐条导入的结果/存储状态等价（含块失败后缀
   重放）；I1–I24 均有模型/属性/回归状态。

## 2. 导入批处理

详见 [phase8-import-batch.md](phase8-import-batch.md)。实现要点：

- app 层新增未导出 `batchWriter` 能力（`SaveBatch(records) error`，单次调用全有
  或全无）；`*sqlite.LotteryRepository` 用一条事务实现；不修改
  `lottery.Repository` 端口，未实现能力的仓储/fake 完全走旧路径。
- `ImportRecords` 先只读预检（Validate → VerifyRecord → 文档内重复 → GetByID
  冲突），再分块写入。块边界同时受 512 条与 1 MiB 估算索引文本约束：仅按条数
  无法覆盖“少量超大记录”的 64 MiB 文档。
- 失败语义：首块失败 → 全篇逐条重放；后续块失败 → 保留已提交前缀计数/拒绝项，
  从失败块首条文档下标开始重放。后者是必要的：写失败记录未入库，其后的同 ID
  记录必须重新尝试，不能沿用预检的 `exists`。
- 已提交前缀的 `ImportResult` 合并经过精确证明与测试：混合文档（非法/proof/
  exists/重复/读失败/写失败）、块失败、`WithTx`、真实 SQLite。
- 收益边界：`VerifyRecord`（约 33.7%）与 FTS 写 CPU（约 28.8%）未变；批处理只
  移除逐记录提交（约 21.1%）与部分提交放大。剩余约四分之三的成本需要并行验证
  或索引 CPU 优化，不在本轮范围。

## 3. 历史 Bug 属性化

详见 [phase8-properties.md](phase8-properties.md)。新增 6 个 bug ID / 6 个属性：

| Bug  | 不变量                                                                          |
| ---- | ------------------------------------------------------------------------------- |
| B001 | 提交的 token 操作恰好发布 1 个审计事件；事务内失败发布 0 个且全字段回滚         |
| B063 | 审计发布失败时操作仍只落账一次，返回 `ErrAuditPublishFailed` 可识别“勿重试”     |
| B116 | 未知 token 的四条读路径全部 `ErrTokenNotFound`；已知 token + 空账户仍返回 0/空  |
| B110 | 配置优先级 env > file > default；发现路径与显式文件路径一致                     |
| B031 | 备份 database 名不能逃逸归档目录；良性名必须仍被接受                            |
| B092 | Create 拒绝 live DB 的所有别名（`.`、`..`、符号链接、硬链接、相对路径）且不截断 |

B073/B077 复核：两者由 `properties/token_history_paging_property_test.go` 的
`TestTransferHistoryPagesPartitionTheStream` 与
`TestTransferHistoryPagingIgnoresUnreadableAuditRows` 覆盖，测试早于阶段 7 基线；
阶段 1 映射与阶段 7 报告的“未覆盖”是漏检，已更正（阶段 8 报告 §4 给出命令与证据）。

## 4. 死代码与重复实现复审

详见 [phase8-deadcode.md](phase8-deadcode.md)。在 `71e99fbb` 的只读快照上：

- `deadcode ./...`：根 73 条（含 `e2e/testmain.go:TestMain` 工具误报）、desktop
  4 条；`deadcode -test`：根 1 条（同一误报）、desktop 0。
- `staticcheck -checks=U1000` 与 `go vet`：两个模块均 0。
- `dupl -t 60`：根 91 组（20 组纯生产，克隆 1,008 行）、desktop 33 组（14 组纯
  生产，其中 1,623 行为生成的繁体 i18n）。
- 可立即安全删除的可执行生产代码 **0 行**；4 处错位注释（15 行）已修，desktop
  `go.sum` 缺 2 行 rapid 校验和已 tidy。
- 新重复：7 个 `ListMatching*` 包装体（dupl 组 100 行克隆），收敛预计净省
  40–60 行，但会牺牲可读性，列为低优先评审项，不计入安全上限。
- 阶段 0 漏报 1 项：`FixedWindowLimiter.Allow` 生产零调用、仅同包测试使用；
  与既有 test-only 导出同性质，保留。
- “删一半”证据：一半总代码 75,268 > 全部生产 50,133；删光生产也只减少 33.3%
  （离 50% 还差 25,135 行，只能来自测试，硬约束禁止）。

## 5. 不变量目录更新

I1–I23 状态见 [phase7-iteration.md](phase7-iteration.md) 第 6 节，本轮不变。
新增：

|    # | 不变量                                             | 状态        | 证据                                                                                                      |
| ---: | -------------------------------------------------- | ----------- | --------------------------------------------------------------------------------------------------------- |
|  I24 | 批处理导入与逐条导入的结果、拒绝原因与存储状态等价 | 属性 + 回归 | `TestImportRecordsBatchMatchesSequentialOnMixedDocument`、块失败后缀重放、B062 属性、真实 SQLite 导入测试 |

合计：**14 条模型证明（抽象）**（I1–I3、I5–I14、I18）、**9 条属性覆盖**
（I4、I15–I17、I19–I22、I24）、**1 条回归覆盖**（I23）。

## 6. 门禁

| 检查                    | 结果                                                                 |
| ----------------------- | -------------------------------------------------------------------- |
| `just verify`           | **通过**，退出码 0，2m56s                                            |
| 根 `just race`          | **通过**，退出码 0                                                   |
| `just formal`（8 模型） | **通过**，8× `No error has been found.`                              |
| 导入基准                | 10k 5.14s（1.43x）；1k 0.48s；本轮本机复跑 5.067s                    |
| 批处理语义测试          | 混合文档/块失败/真实 SQLite/`WithTx`/B062 全绿；app+sqlite race 绿   |
| lint / 格式 / markdown  | lint 0 issues；gofmt/goimports 无差异；`rumdl check docs/quality` 绿 |

复跑：

```bash
cd /workspace/aurora
CGO_ENABLED=0 go test ./bench -run '^$' -bench 'ImportEndToEnd' -benchtime=3x -count=1
CGO_ENABLED=1 go test -race -count=1 ./internal/app/lotteryapp/ ./internal/infra/sqlite/
CGO_ENABLED=0 go test -count=1 ./properties/ -run TestLotteryImportIsIdempotentAcrossReimports
just verify
just race
TLA2TOOLS=/tmp/tla2tools.jar just formal
```

## 7. 未完成与残留风险

- **批处理崩溃粒度**：失败/崩溃的提交单位从“单条”变为“块前缀”；重跑仍按
  `exists` 拒绝，不覆盖审计字段，但一次崩溃最多留下 512 条已提交、其余未导入。
- **并发同 ID check-then-act 窗口**：批路径预检到写入之间的窗口比逐条路径更大；
  并发导入同一文档仍可能依赖 `INSERT OR REPLACE` 的最后写入，未新增锁。
  （既有逐条路径同样存在该窗口，不是本轮引入的语义保证。）
- **剩余成本**：`VerifyRecord`/FTS CPU 仍占约四分之三；并行验证或索引优化是下一
  个候选，预计远小于 100x。
- **审计崩溃窗口（R15）**：未修；需要 transactional outbox 架构评审。
- **死代码**：函数级已清；`ListMatching*` 重复收敛 40–60 行属可选重构，未做。
- **“删一半”**：仍以阻塞证据保持未达成。

## 8. 本轮提交（本地，未推送）

| 提交       | 内容                                                   |
| ---------- | ------------------------------------------------------ |
| `1a32bb27` | 4 处错位文档注释移回所属函数                           |
| `14dab275` | desktop go.sum 补 rapid 校验和                         |
| `92d46d3e` | 6 条历史 Bug 属性化 + phase8-properties 报告           |
| `ec242631` | 死代码/重复实现复审报告                                |
| `8567c0ca` | lottery 导入批处理（512 条/1MiB 分块、后缀重放）+ 报告 |
| 本文件等   | 阶段 8 迭代报告、bug-map/最终报告/风险表更新           |

全部提交在 `main` 上、各自可独立回滚；按仓库约定不执行 `git push`。
