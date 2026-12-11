# 阶段 7 迭代报告：I18 形式化、Bug 属性化与导入写放大

**日期：** 2026-12-11  
**起点：** `7c0394ea`（阶段 6 之后）  
**本轮提交：** 见第 9 节（全部本地，未推送）  
**关联：** [phase7-formal.md](phase7-formal.md) · [phase7-properties.md](phase7-properties.md) ·
[phase7-import.md](phase7-import.md) · [phase6-iteration.md](phase6-iteration.md) ·
[risk-register.md](risk-register.md)

## 1. 结论

1. **I18 完成形式化（条件保证）**：新增 `Outbox.tla`，TLC 3,004 generated /
   782 distinct states，另对时序性质 `Live` 做 2,346 distinct state 检查；
   `just formal` 八个模型全绿。模型证明 NoPhantom / NoDuplicate / SavedVisible /
   CapturedWhenEnqueued 四条无条件安全性质，以及“已捕获事件在公平 drain 下最终
   可见”的条件时序性质；**明确不宣称无条件 exactly-once**。
2. **形式化发现一个模型外的残余风险**：操作已提交、审计事件尚未发布/入队时进程
   退出，会丢失审计且不产生错误或 outbox 行（崩溃窗口）。它不违反已建模的不变量，
   但属于审计完整性风险，已写入 [risk-register.md](risk-register.md) R15 与
   phase7-formal §6。
3. **9 条历史 Bug 从“仅回归”升级为属性 + 回归双层**：B062、B069、B071、B072、
   B075、B082、B085、B086、B088；60 条高风险 Bug 的状态变为 **25 条属性 /
   32 条回归 / 3 条原豁免（均已补回归）/ 0 条间接**。新增 9 个包级属性测试，
   `properties/` 现 38 个测试函数。
4. **导入与 FTS 写放大已量化**：10k 条导入 7.24s（1,381 条/s），没有单一瓶颈：
   写路径 54.3%（逐记录提交 21.1%、FTS 触发器 28.8%），VRF 校验 33.7%；FTS 使
   库容 9,956→20,448 KiB（2.05x）。批处理预计只能到 4.9–5.1s（1.4–1.5x），
   本轮只记录提案，不改生产代码。
5. **全量桌面 race 补跑通过**：`GOMAXPROCS=4 just desktop-race` 退出码 0，
   nativeui 978.8s（约 16.3 分钟），deskapp 13.5s，无 data race。
6. **不变量目录扩展**：新增 I21（搜索与 LIKE 语义等价）、I22（FTS 索引与基表
   一致）、I23（迁移与自举 schema 等价），合计 I1–I23 均有模型/属性/回归状态，
   见第 6 节。

## 2. I18：审计 outbox 的“条件恰好一次”

详见 [phase7-formal.md](phase7-formal.md)。摘要：

- 模型变量：操作状态（pending/committed/aborted）、审计表（append-only、按
  event id 去重）、outbox（pending_events）、每个事件的捕获结果
  （none/saved/parked/lost）。
- **无条件安全**：
    - `NoPhantom`：可见审计事件 ⇒ 对应操作已提交（publish 在事务提交之后）。
    - `NoDuplicate`：每个 event id 至多一行（主键 + 每操作 UUID + 幂等投递）。
    - `SavedVisible`：直接 Save 成功 ⇒ 事件可见。
    - `CapturedWhenEnqueued`：outbox 入队成功 ⇒ 投递前不会静默丢失。
- **条件时序**：`CommittedCaptured(e) ~> Visible(e)`，前提是每个事件弱公平、
  drainer 持续运行、投递最终成功（仅瞬时失败）。
- **两条损失路径被显式建模/标注**：
    - `PublishLost`：Save 与 Enqueue 都失败 → 操作保持已提交，上层得到
      `ErrAuditPublishFailed`，审计可能丢失（见证轨迹可达，14/14 state）。
    - 提交后→发布前的崩溃窗口：模型外，真实实现没有补偿，列为 R15。
- 反例变体：publish-before-commit（8/8 state）、去掉按 id 去重（268/135）、
  投递失败丢 outbox 行（77/53）均被 TLC 抓到；去掉公平性后 `Live` 被违例
  （3004/782），证明时序检查非空洞。

## 3. 历史 Bug 属性化

详见 [phase7-properties.md](phase7-properties.md)。本轮新增 9 个属性测试文件：

| Bug       | 簇        | 属性断言                                                                                        |
| --------- | --------- | ----------------------------------------------------------------------------------------------- |
| B069      | 序列化    | 17–40 位奇数尾数字/小数/指数形式，`extractByPath` 与完整 Fetcher 返回精确 lexeme                |
| B071      | 序列化    | 随机二进制密钥的 token 审计 payload 全可打印、base64 字段位置精确                               |
| B072      | 序列化    | NFT mint payload 的 owner 字段严格等于生成公钥的 base64                                         |
| B075      | 排序/分页 | 同秒 lottery draw 按 `(timestamp DESC, block_height DESC, id)` 全序；重复读稳定；任意页大小分区 |
| B082      | 输入边界  | 随机畸形 base64 一律 400 `INVALID_BASE64`，绝不 500                                             |
| B085/B086 | 输入边界  | 仅全零 owner/recipient 被拒；near-zero 地址必须接受；拒绝无副作用                               |
| B088      | 输入边界  | NFT mint/transfer 仅全零地址被拒；near-zero 接受                                                |
| B062      | 幂等      | 重复导入同一文档 0 条导入、全部 `exists`，不覆盖 Verified/VRF key                               |

每个属性默认 100 组生成输入；新增文件在临时检出的旧实现上逐项反证失败（证据见
phase7-properties §5.2）。未转换的相邻条目及原因（B016/B021/B023、B024/B027/B030、
B067、B073/B077、B076、B001/B063、B004/B008、B110/B111/B116）一并记录。

## 4. 导入与 FTS 写放大

详见 [phase7-import.md](phase7-import.md)。测量基线 `7c0394ea`（抽奖写路径与
当前 HEAD 无差异），AMD EPYC 7742 / 128 vCPU / Go 1.27.4 / CGO=0 / modernc
sqlite v1.62.0，共享机 load 12.7–103.3，11 次运行方向一致。

10,000 条（3x 主测 A）：

| 项                         |      数值 | 占导入 |
| -------------------------- | --------: | -----: |
| `ImportRecords` 端到端     |   7.242 s |  100%  |
| `repo.Save` 逐条           |   3.931 s |  54.3% |
| — 逐记录事务提交           |   1.530 s |  21.1% |
| — FTS5 触发器写放大        |   2.088 s |  28.8% |
| — 基础 INSERT/vrf-key      |   0.199 s |   2.7% |
| `VerifyRecord`             |   2.441 s |  33.7% |
| `GetByID` 冲突检查         |   0.317 s |   4.4% |
| 其余（解码/Validate/残差） |   0.970 s |  13.4% |

- FTS 字节写放大：库容 9,956 → 20,448 KiB（**2.05x**，+1.05 KiB/record，
  索引约占 51.3%）。
- 逐记录提交+提交放大合计约 **30.8%**，是最大单项可移除成本；批处理提案
  （`SaveBatch` + 分块 + 失败回退逐条）预计 10k 导入 **4.9–5.1 s（1.4–1.5x）**，
  但 FTS CPU（19.1%）与 VRF（33.7%）仍在，故本轮不实现，留作独立评审。
- 与既有 `BenchmarkLotteryRepository/Save` 交叉核对：410.7µs/record vs 本基准
  381.6–393.1µs/record，量级一致。

## 5. 桌面 race

`GOMAXPROCS=4 just desktop-race`（`CGO_ENABLED=1 go test -race -count=1
-timeout 40m ./...`）退出码 0：

```text
ok desktop/appicon 1.659s
ok desktop/cmd/aurora-desktop 1.037s
ok desktop/cmd/automation-shot 1.013s
ok desktop/internal/deskapp 13.458s
ok desktop/internal/nativeui 978.831s
```

开始 load 7.16，运行中因并行工作流升至约 100；无 data race。日志
`/tmp/desktop-race.log`。阶段 6 的“全量桌面 race 未重跑”缺口关闭。

## 6. 不变量目录 I1–I23

状态口径：**模型** = TLA+ 归纳论证 + TLC 有界验证；**属性** = rapid/LIKE oracle
等生成输入测试；**回归** = 现有示例回归。未建模项的原因在 phase4/6/7 报告中。

|    # | 不变量                                        | 状态         | 证据                                                        |
| ---: | --------------------------------------------- | ------------ | ----------------------------------------------------------- |
|   I1 | 供应量 = Σ 余额                               | 模型         | `Token.tla`（84 distinct）                                  |
|   I2 | 余额非负                                      | 模型         | `Token.tla`                                                 |
|   I3 | 0 ≤ allowance ≤ MaxInt64，增减饱和            | 模型         | `Allowance.tla`（19,683）                                   |
|   I4 | token id 唯一、create 一次性                  | 属性         | `TestTokenCreateIsWriteOnce` + 并发属性                     |
|   I5 | nonce 每 (token,owner) 连续唯一               | 模型         | `Nonce.tla`（16）                                           |
|   I6 | 每个 NFT 至多一个 owner                       | 模型         | `NFT.tla`（289）                                            |
|   I7 | burn 后保留审计历史                           | 模型         | `NFT.tla` + ISS-085 反例                                    |
|   I8 | 每 (session,voter) 至多一票                   | 模型         | `Voting.tla`（361）                                         |
|   I9 | tally = 被接受选票数                          | 模型         | `Voting.tla`                                                |
|  I10 | 仅 active 且在窗口内接受选票                  | 模型 + 属性  | `Voting.tla`（End 冻结）+ 生命周期属性                      |
|  I11 | 选票只计入自己的会话                          | 模型         | `Voting.tla`                                                |
|  I12 | 链高度连续、prev/hash 链接                    | 模型         | `Ledger.tla`（15）                                          |
|  I13 | 已提交块可重载且与内存一致                    | 模型（抽象） | `Ledger.tla` + 属性                                         |
|  I14 | 篡改行拒绝加载                                | 模型         | `Integrity.tla`（124）                                      |
|  I15 | oracle latest/历史排序                        | 属性         | `TestOracleReadingsKeepNewestFirstOrder`                    |
|  I16 | 备份恢复内容 = 校验字节；篡改被拒             | 属性         | backup 两个属性                                             |
|  I17 | 私网/保留/翻译地址在保存、重定向、拨号时被拒  | 属性 + 回归  | netguard 属性 + fetcher 回归                                |
|  I18 | 审计事件无幻影/无重复/已捕获不丢（条件一次）  | 模型         | `Outbox.tla`（782 + liveness 2,346）；崩溃窗口为 R15        |
|  I19 | 记录 ID = f(seed, output)，verify 重算        | 属性         | `TestRecordIDsAreDeterministicAndDerived`                   |
|  I20 | VRF 证明绑定 (pk, message, output)            | 属性 + 反例  | VRF 属性 + 旧版本反例                                       |
|  I21 | 五个搜索面的结果/顺序 = LIKE oracle           | 属性         | 6 个 LIKE oracle 属性 + NUL 回归（阶段 6）                  |
|  I22 | FTS 索引与基表一致（增删改/替换/回填）        | 属性 + 回归  | 每表面维护/回填/误报测试（阶段 6）                          |
|  I23 | 迁移与自举创建的索引 schema 等价、可重复执行  | 回归         | 000010–000012 up/down/up + 自举库接受测试                   |

合计：**14 条模型证明（抽象）**（I1–I3、I5–I14、I18）、**8 条属性覆盖**
（I4、I15–I17、I19–I22）、**1 条回归覆盖**（I23）。没有未说明的条目。

## 7. 门禁

| 检查                    | 结果                                                        |
| ----------------------- | ----------------------------------------------------------- |
| `just verify`           | **通过**，退出码 0                                          |
| 根 `just race`          | **通过**，退出码 0                                          |
| `just formal`（8 模型） | **通过**，8× `No error has been found.`，约 9.8s            |
| 全量桌面 race           | **通过**，nativeui 978.8s，exit 0                           |
| 新增属性测试            | 6 个触及包 + 根全量通过；properties race 153.8s             |
| 导入/FTS 基准           | 10k 7.242s；1k 0.700s；数据有效性测试通过                   |
| lint / 格式 / markdown  | lint 0 issues；gofmt/goimports 无差异；rumdl check 无 issue |

复跑命令：

```bash
cd /workspace/aurora
TLA2TOOLS=/tmp/tla2tools.jar just formal
CGO_ENABLED=0 go test ./bench -run '^TestImportBenchDatasetIsValid$' -count=1 -v
CGO_ENABLED=0 go test ./bench -run '^$' -bench 'Import' -benchtime=1x -count=1
GOMAXPROCS=4 just desktop-race
just verify
just race
```

## 8. 未完成与残留风险

- **审计崩溃窗口（R15）**：提交后、publish/入队前进程退出会丢审计事件，没有
  错误返回也没有 outbox 行；要修需把审计写入放进操作事务（transactional
  outbox），属于架构变更，未在本轮实施。
- **handler panic**：`bus.runHandler` recover 后 `Publish` 可能返回 nil，审计
  handler panic 会静默丢失；未建模、低概率（R15 备注）。
- **FTS 写放大**：10k 导入多付 2.088s（28.8%）与 2.05x 库容；批处理只解决约
  1.4–1.5x，尚未实现。
- **10k 搜索仍低于 100x**（阶段 6 结论），100k 为 127–859x；不把大数据集倍数
  外推。
- **属性测试非穷举**；本轮 9 条属性的生成空间与旧实现反证见
  [phase7-properties.md](phase7-properties.md)，不声称覆盖全部输入。
- **形式化模型是手工抽象**：无崩溃/锁/多进程/真实 SHA-256；I23 只有集成回归，
  没有模型。

## 9. 本轮提交（本地，未推送）

| 提交       | 内容                                                   |
| ---------- | ------------------------------------------------------ |
| `94cc93b6` | Outbox TLA+ 模型 + 第 8 个 `just formal` 检查 + 报告   |
| `929872af` | 9 条历史 Bug 属性化（4 簇）+ phase7-properties 报告    |
| `46689fab` | 导入/FTS 写放大基准 + phase7-import 报告               |
| 本文件等   | 阶段 7 迭代报告、bug-map/最终报告/风险表更新           |

全部提交在 `main` 上、各自可独立回滚；按仓库约定不执行 `git push`。
