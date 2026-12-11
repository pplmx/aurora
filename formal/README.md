# TLA+ 形式化模型

这里放阶段 4、阶段 6、阶段 7、阶段 10 与阶段 11 的核心不变量模型。模型是对 Go 实现的
**抽象建模**，不是从代码自动抽取：每个动作都对应一个具体函数/事务边界，阶段 4
的映射见 [docs/quality/phase4-formal.md](../docs/quality/phase4-formal.md)，
I3/I14 的补充映射见 [docs/quality/phase6-formal.md](../docs/quality/phase6-formal.md)，
I18 审计 outbox 的补充映射见
[docs/quality/phase7-formal.md](../docs/quality/phase7-formal.md)，I16 备份/恢复
完整性的补充映射见
[docs/quality/phase10-formal.md](../docs/quality/phase10-formal.md)，I4 创建唯一
与 I15 oracle 排序的补充映射见
[docs/quality/phase11-formal.md](../docs/quality/phase11-formal.md)。

## 模型与不变量

| 模型                | 对应实现                                                                                            | 检查的不变量                                                                                                                     |
| ------------------- | --------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------- |
| `tla/Token.tla`     | `internal/domain/token`、`infra/sqlite/token_*`                                                     | 供应量 = Σ 余额；余额非负；类型边界                                                                                              |
| `tla/Create.tla`    | `domain/token/service_queries.go`、`infra/sqlite/token.go`                                          | I4：每个 token id 至多成功创建一次；重复 create 不写 supply/余额；创建事务原子                                                   |
| `tla/Nonce.tla`     | `infra/events/replay.go`                                                                            | 每 (token, owner) 的 nonce 连续、唯一、不重号                                                                                    |
| `tla/Voting.tla`    | `app/votingapp`、`infra/sqlite/voting*`、`session_vote_claims`                                      | claims 与 ballots 一致；每 voter/session 一张票；tally 等于选票数；draft 无选票；End 后选票集冻结                                |
| `tla/Ledger.tla`    | `infra/blockchain/block.go`、`load.go`                                                              | 高度连续、prev/hash 链接、内存与持久化一致                                                                                       |
| `tla/NFT.tla`       | `domain/nft/service.go`、`sqlite/nft.go`                                                            | 单一 owner；burn 后保留历史；操作计数                                                                                            |
| `tla/Allowance.tla` | `domain/token/service_approve.go`、`service_transfer.go`、`infra/sqlite/token_approvals.go`         | I3：0 <= allowance <= MaxInt64；approve 覆盖、增减饱和、transferFrom 条件扣减                                                    |
| `tla/Integrity.tla` | `infra/blockchain/load.go`、`chain_verify.go`                                                       | I14：加载链全部通过校验；摘要未重写的篡改行在 Load 时被拒绝                                                                      |
| `tla/Outbox.tla`    | `infra/events/handlers.go`、`outbox.go`、`event_store.go`；`domain/token/service_*.go` 的提交后发布 | I18：无幻影、无重复、入 outbox 后不静默丢失；捕获后最终可见（弱公平 + 最终投递成功）；两条捕获路径都失败时允许丢失               |
| `tla/Backup.tla`    | `infra/backup/restore.go`、`verify.go`、`service.go`、`files.go`                                    | I16：成功恢复的 live 字节 = 校验通过字节；失败恢复回滚到 pre-restore 内容且无临时文件残留；归档名字/校验和绑定；校验失败不可提升 |
| `tla/Oracle.tla`    | `infra/sqlite/oracle.go`                                                                            | I15：latest = 最大 timestamp（同秒取最早插入）；历史严格按 (timestamp, insertion) 排序、无丢失/重排                              |

## 运行

需要 Java 17+ 与 `tla2tools.jar`（TLA+ v1.7.4）：

```bash
curl -L -o /tmp/tla2tools.jar \
  https://github.com/tlaplus/tlaplus/releases/download/v1.7.4/tla2tools.jar
TLA2TOOLS=/tmp/tla2tools.jar just formal
```

`just formal` 依次运行十一个 TLC 检查；每个配置在 `tla/*.cfg`。`Outbox.cfg` 除
`INVARIANT Inv` 外还检查时序性质 `PROPERTY Live`。没有把 `tla2tools.jar`
提交进仓库（2.2MB 二进制、带自己的发布周期）。

## 范围、假设与限制

- **有界模型检查，不是全称证明。** TLC 穷举给定常量下的所有可达状态；常数
  取值见各 `.cfg`（账户 3、候选人 2、会话 2、区块 3、NFT 2、操作上限 4；
  额度模型 3 个 actor、上限与金额各 2；完整性模型 2 种 payload、最多 3 行；
  outbox 模型 3 个事件/操作；backup 模型 2 个配置数据库（其中 1 个初始不存在）、
  1 个归档内的未配置名字、1 个逃逸到归档外的名字；创建模型 2 个 token id、
  2 个 owner、供应上限 3、单次金额上限 2；oracle 模型 3 条 reading、2 个
  timestamp）。
- **动作原子性。** 每个 TLA+ 动作对应实现里一个数据库事务/链写锁保护的区间；
  实现用 `BEGIN IMMEDIATE`、链写锁和行级条件 UPDATE 把并发收敛为可串行化，
  因此模型用交错而非细粒度指令级并发。
- **未建模的部分**：进程崩溃/磁盘错误、审计 outbox 的 wall-clock 退避节奏
  与进程重启、HTTP/CLI 表示层、Ed25519 签名验证（模型假设只有持钥者能触发
  动作）、SQLite 外键行为。这些由阶段 1 的回归/属性测试覆盖，不能由本模型证明。
- **Allowance/Integrity 的两个边界**：`Allowance.tla` 把缺行等价为 0，把 `MaxInt64` 抽象成
  cfg 里的 `MaxAllowance`，并要求 `MaxAmount <= MaxAllowance`；失败调用按事务
  回滚建模为状态不变。`Integrity.tla` 把摘要抽象成 `<<height, prev, data>>` 的
  单射编码，假设哈希无碰撞；不建模 SHA-256 工作量证明与重挖，也不建模磁盘/扫描
  错误。`VerifyIntegrity` 没有外部锚点，因此“重算摘要并重写一致尾部”的篡改
  不在检测范围内。
- **反例验证**：对 Token/Voting/Ledger、Allowance/Integrity、Outbox、Backup
  以及 Create/Oracle 做过“故意破坏”的对照运行，确认 TLC 会报 invariant
  violation（见阶段 4、6、7、10、11 报告的“反例”一节）。
- **Outbox 的边界**：`Outbox.tla` 只建模“操作提交后发布一条审计事件”的协议，
  不建模真实事务/锁/多进程交错。`NoPhantom`、`NoDuplicate`、
  `CapturedWhenEnqueued` 是安全不变量；`Live` 依赖每个待投递事件被反复尝试
  （弱公平）且投递最终成功，永久失败的投递方会让事件一直留在 outbox。
  直接 Save 与 outbox 入队都失败时审计事件可能丢失（上层拿到
  `ErrAuditPublishFailed`，操作保持已提交），因此模型**不**声称无条件的
  exactly-once。崩溃窗口、退避节奏与反例命令见
  [docs/quality/phase7-formal.md](../docs/quality/phase7-formal.md)。
- **Backup 的边界**：`Backup.tla` 把存档内容抽象成内容 token（token 同时充当
  SHA-256，假设无碰撞），把 metadata 自校验抽象成 `<<names, dup, sums>>`，
  不建模 fsync/断电/崩溃、`VACUUM INTO` 的 WAL 细节、sidecar/权限/符号链接、
  并发 Restore、以及回滚步骤自身失败。“失败恢复全部回到 pre-restore 内容”
  依赖回滚成功：真实实现回滚失败时返回 joined error 并保留 `.pre_restore`
  归档，这条残余风险在模型外。`os.SameFile` 的 inode 别名检查也未建模，
  由 `restore_binding_property_test.go` 覆盖。反例、边界与精确计数见
  [docs/quality/phase10-formal.md](../docs/quality/phase10-formal.md)。
- **Create 的边界**：`Create.tla` 把一次 create 的 `GetToken` 预检、`SaveToken`
  （`ON CONFLICT(id) DO NOTHING`）与 `SetAccountBalance` 抽象成 Begin + 原子
  Commit；冲突时 RowsAffected 为 0、服务返回 `ErrTokenExists`、事务回滚，模型
  用“重复 Commit 不改持久状态”表达。未建模符号归一化/校验、事务失败、busy
  timeout、崩溃与磁盘错误；token id 被当成不可变原子。反例与计数见
  [docs/quality/phase11-formal.md](../docs/quality/phase11-formal.md)。
- **Oracle 的边界**：`Oracle.tla` 只建模单一 source，reading id 视为互不相同，
  rowid 视为稳定插入序；`INSERT OR REPLACE` 复用 id 导致重新分配 rowid、
  `VACUUM` 重编号隐式 rowid、`LIMIT/OFFSET` 分页以及并发读写都不在模型内。
  latest 的“同秒取最早插入”与实现的 `ORDER BY timestamp DESC, rowid ASC` 一致。
  反例与计数见
  [docs/quality/phase11-formal.md](../docs/quality/phase11-formal.md)。
