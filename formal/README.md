# TLA+ 形式化模型

这里放阶段 4 的核心不变量模型。模型是对 Go 实现的**抽象建模**，不是从代码
自动抽取：每个动作都对应一个具体函数/事务边界，映射见
[docs/quality/phase4-formal.md](../docs/quality/phase4-formal.md)。

## 模型与不变量

| 模型             | 对应实现                                                       | 检查的不变量                                                                                      |
| ---------------- | -------------------------------------------------------------- | ------------------------------------------------------------------------------------------------- |
| `tla/Token.tla`  | `internal/domain/token`、`infra/sqlite/token_*`                | 供应量 = Σ 余额；余额非负；类型边界                                                               |
| `tla/Nonce.tla`  | `infra/events/replay.go`                                       | 每 (token, owner) 的 nonce 连续、唯一、不重号                                                     |
| `tla/Voting.tla` | `app/votingapp`、`infra/sqlite/voting*`、`session_vote_claims` | claims 与 ballots 一致；每 voter/session 一张票；tally 等于选票数；draft 无选票；End 后选票集冻结 |
| `tla/Ledger.tla` | `infra/blockchain/block.go`、`load.go`                         | 高度连续、prev/hash 链接、内存与持久化一致                                                        |
| `tla/NFT.tla`    | `domain/nft/service.go`、`sqlite/nft.go`                       | 单一 owner；burn 后保留历史；操作计数                                                             |

## 运行

需要 Java 17+ 与 `tla2tools.jar`（TLA+ v1.7.4）：

```bash
curl -L -o /tmp/tla2tools.jar \
  https://github.com/tlaplus/tlaplus/releases/download/v1.7.4/tla2tools.jar
TLA2TOOLS=/tmp/tla2tools.jar just formal
```

`just formal` 依次运行五个 TLC 检查；每个配置在 `tla/*.cfg`。没有把
`tla2tools.jar` 提交进仓库（2.2MB 二进制、带自己的发布周期）。

## 范围、假设与限制

- **有界模型检查，不是全称证明。** TLC 穷举给定常量下的所有可达状态；常数
  取值见各 `.cfg`（账户 3、候选人 2、会话 2、区块 3、NFT 2、操作上限 4）。
- **动作原子性。** 每个 TLA+ 动作对应实现里一个数据库事务/链写锁保护的区间；
  实现用 `BEGIN IMMEDIATE`、链写锁和行级条件 UPDATE 把并发收敛为可串行化，
  因此模型用交错而非细粒度指令级并发。
- **未建模的部分**：进程崩溃/磁盘错误/审计 outbox 重试、HTTP/CLI 表示层、
  Ed25519 签名验证（模型假设只有持钥者能触发动作）、SQLite 外键行为。
  这些由阶段 1 的回归/属性测试覆盖，不能由本模型证明。
- **反例验证**：对每个模型都做过一次“故意破坏”的对照运行，确认 TLC 会报
  invariant violation（见阶段 4 报告的“反例”一节）。
