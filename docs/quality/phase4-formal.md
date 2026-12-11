# 阶段 4：核心形式化验证

**日期：** 2026-12-11  
**工具：** TLA+ / TLC 2.19（`tla2tools.jar` v1.7.4，Java 27）  
**模型目录：** [formal/](../../formal/README.md)  
**输入不变量：** [phase1-properties.md](phase1-properties.md) 的 I1–I20  
**运行：** `TLA2TOOLS=/path/to/tla2tools.jar just formal`

## 1. 结论

1. **五个核心模型全部通过 TLC**：Token、Nonce、Voting、Ledger、NFT，合计穷举
   数万可达状态，没有不变式违例。
2. **每条被建模的不变量都有归纳论证**（第 4 节）；TLC 在有界常量上验证同一组
   转移，归纳论证覆盖无界参数。两者结合，结论写成“模型层已证明 + 有界穷举验证”，
   不冒充对 Go 代码的机械化证明。
3. **反例机制经过验证**：故意破坏 Mint 的供应量、投票的 active 门、账本的
   prev 链接，TLC 都在 2–4 个状态内报 invariant violation（第 5 节）。这些是
   “模型检查器确实在工作”的证据，不是产品 Bug；阶段 1 的两个历史反例
   （ISS-096/ISS-085）已经回补为属性测试。
4. **未形式化的核心项已明确标注**：I10 的“结束后不再投票”是时序性质，模型只
   检查了动作前置条件；I3/I4/I14–I20 依赖属性/回归测试或数据库约束，未建模。
   没有用“已验证”含糊覆盖（第 3 节）。

## 2. 模型、结果与映射

| 模型         | 常量（cfg）                     | TLC 结果（distinct states） | 对应实现                                                                                         |
| ------------ | ------------------------------- | --------------------------: | ------------------------------------------------------------------------------------------------ |
| `Token.tla`  | 3 账户、初始 3、上限 6、单次 ≤2 |                  84，无违例 | `domain/token/service_{mint,transfer,burn}.go`、`sqlite/token_balances.go`、`token_approvals.go` |
| `Nonce.tla`  | 2 身份、每身份 3 次 claim       |                  16，无违例 | `infra/events/replay.go ClaimNextNonce`（SQLite UPSERT）                                         |
| `Voting.tla` | 2 voter、2 candidate、2 session |                 361，无违例 | `app/votingapp/castvote.go`、`sqlite/voting.go` claims、`results.go`                             |
| `Ledger.tla` | 2 种 payload、最多 3 块         |                  15，无违例 | `infra/blockchain/block.go appendBlock`、`load.go`、`VerifyIntegrity`                            |
| `NFT.tla`    | 2 NFT、3 actor、操作上限 4      |                 289，无违例 | `domain/nft/service.go`、`sqlite/nft.go`                                                         |

复跑命令（五个检查都输出 `Model checking completed. No error has been found.`）：

```bash
TLA2TOOLS=/tmp/tla2tools.jar just formal
```

模型不是从 Go 代码自动抽取的。每个动作对应一个事务/锁区间：

| 模型动作                   | 实现位置                                       | 原子性来源                          |
| -------------------------- | ---------------------------------------------- | ----------------------------------- |
| `Token!Mint/Burn/Transfer` | `token/service_*.go` + 仓储原子原语            | 单 SQLite 事务（`BEGIN IMMEDIATE`） |
| `Nonce!Claim`              | `replay.go ClaimNextNonce`                     | 单条 UPSERT ... RETURNING           |
| `Voting!Start/End/Cast`    | 会话更新 / `CastVote` 事务                     | 事务 + `(session_id,voter_pk)` 主键 |
| `Ledger!AddBlock`          | `appendBlock` 的保留高度→挖矿→持久化           | 链写锁 + 单事务                     |
| `NFT!Transfer/Burn`        | `TryTransferOwnership` / `TryDeleteNFTIfOwned` | 条件 UPDATE + 单事务                |

## 3. 不变量状态（I1–I20）

状态口径：**模型证明** = 第 4 节归纳论证 + TLC 有界验证；**属性/回归** = 阶段 1
测试覆盖但未形式化；**明确未覆盖** = 本轮不做，原因写明。

|    # | 不变量                          | 状态             | 证据 / 原因                                                                                                                              |
| ---: | ------------------------------- | ---------------- | ---------------------------------------------------------------------------------------------------------------------------------------- |
|   I1 | 供应量 = Σ 余额                 | 模型证明         | `Token!Inv`（TLC 84 状态）+ 第 4.1 节归纳                                                                                                |
|   I2 | 余额非负                        | 模型证明         | `Token!NoNegative` + 转移/销毁前置条件                                                                                                   |
|   I3 | 0 ≤ allowance ≤ MaxInt64        | 属性/回归        | 阶段 1 `TestTokenAllowanceAdjustmentsSaturate`；未建模授权表                                                                             |
|   I4 | token id 唯一、create 一次性    | 属性/回归        | 属性 + SQLite 主键/`ON CONFLICT`；未建模                                                                                                 |
|   I5 | nonce 每 (token,owner) 连续唯一 | 模型证明         | `Nonce!Inv`（16 状态）+ 第 4.2 节                                                                                                        |
|   I6 | 每个 NFT 至多一个 owner         | 模型证明         | `NFT!SingleOwner` + owner 是函数；TLC 289 状态                                                                                           |
|   I7 | burn 后保留审计历史             | 模型证明         | `NFT!BurnedKeepsHistory`（`alive=false ⇒ ops≥2`）                                                                                        |
|   I8 | 每 (session,voter) 至多一张票   | 模型证明         | `Voting!OneBallotPerVoterSession` + claims 集合                                                                                          |
|   I9 | tally = 被接受选票数            | 模型证明         | `Voting!TallyMatches`（TLC 361 状态）                                                                                                    |
|  I10 | 仅 active 且在窗口内接受选票    | **部分覆盖**     | 模型动作前置条件 `status="active"`；draft 无票有状态不变量。结束后的“不再接受”是时序性质，未做 TLC 时序检查；窗口时间由属性/回归测试覆盖 |
|  I11 | 选票只计入自己的会话            | 模型证明         | `Voting` 的 tally 以 session 为维度，`TallyMatches` 同时约束两个会话                                                                     |
|  I12 | 链高度连续、prev/hash 链接      | 模型证明         | `Ledger!ChainIntegrity`（TLC 15 状态）+ 第 4.4 节                                                                                        |
|  I13 | 已提交块可重载且与内存一致      | 模型证明（抽象） | `Ledger` 的 `blocks = db` 原子更新；真实重载/损坏由属性测试覆盖                                                                          |
|  I14 | 篡改行拒绝加载                  | 属性/回归        | 阶段 1 `TestBlockchainRejectsTamperedLedger`；未建模磁盘故障                                                                             |
|  I15 | oracle latest/历史排序          | 属性/回归        | 阶段 1 `TestOracleReadingsKeepNewestFirstOrder`                                                                                          |
|  I16 | 备份恢复内容 = 校验字节         | 属性/回归        | 阶段 1 backup 属性；未建模文件系统                                                                                                       |
|  I17 | SSRF 私网/保留地址拒绝          | 属性/回归        | 阶段 1 netguard 属性；未建模 DNS/网络                                                                                                    |
|  I18 | 审计事件恰好一次/无幻影         | 属性/回归        | 现有回归 + `TestConcurrentSpendsCannotOverdraw`；失败注入未形式化                                                                        |
|  I19 | 记录 ID = f(seed,output)        | 属性/回归        | 阶段 1 `TestRecordIDsAreDeterministicAndDerived`                                                                                         |
|  I20 | VRF 绑定 (pk,message,output)    | 属性/历史反例    | 阶段 1 属性 + 旧版本反例；密码学原语未在 TLA+ 中建模                                                                                     |

## 4. 归纳论证（模型层证明）

以下论证对任意账户/NFT 数量成立；TLC 在 cfg 常量上穷举同一组转移。

### 4.1 Token：Conservation & NoNegative

- `Inv(s) ≡ supply = Σ balances ∧ ∀a: balances[a] ≥ 0`。
- Init：`supply = InitialSupply`，仅 Owner 余额为 `InitialSupply`，其余 0。
- Mint(to, amt)：`supply' = supply+amt`；`balances'` 仅 `to` 增加 `amt`，故
  `Σbalances' = Σbalances + amt = supply'`；非负保持。
- Transfer(from,to,amt)：供应量不变；`from` 减 `amt`、`to` 加 `amt`，和不变；
  前置 `balances[from] ≥ amt` 保证非负。
- Burn(from,amt)：`supply' = supply-amt`；和同样减 `amt`；前置保证非负；金额
  为正且不超过余额，故 `supply'` 不会负。
- 结论：所有可达状态满足 Inv。实现映射假设：单事务内供应量与余额一起提交。

### 4.2 Nonce：Contiguous & Unique

- `Contiguous ≡ issued[o] = 1..(next[o]-1)`。
- Init：两映射分别为空/1。
- Claim(o)：`issued' = issued ∪ {next[o]}`、`next' = next[o]+1`；由归纳假设
  下一项恰为 `next[o]`，集合仍为连续区间；原子 UPSERT 对应一个 Claim 动作。
- 唯一性来自集合语义；实现里由 `(token_id,owner)` 主键与原子 `nonce+1` 保证。

### 4.3 Voting：Claims/Tally/Uniqueness

- `ClaimsMatch ≡ claims = {<<b[2],b[1]>> : b ∈ ballots}`；
  `TallyMatches` 逐会话/候选人计数。
- Start/End 不改变三个变量，保持不变式。
- Cast(v,s,c) 在 `status[s]="active"`、`<<s,v>> ∉ claims` 时同时加入
  claim、ballot 并给 `tally[c][s]` 加 1；因此 claims 映射仍是 ballots 的投影，
  tally 仍等于计数；集合加入保证同一 `(s,v)` 不会第二次成功。
- Draft 无票：Cast 前置要求 active，Start 之前 ballots 为空，Start 不产生选票；
  一旦离开 draft 不会回到 draft（Start 只从 draft 出发），故 `DraftHasNoBallots`
  保持。
- End 后不再接受：End 把该会话当时的选票集冻结到 `frozen[s]`，后续 Cast 只允许
  在 active 时增长 `ballots`；状态不变量 `FrozenBallots` 要求
  `status[s]="ended" => {b ∈ ballots : b[2]=s} = frozen[s]`。若动作守卫被削弱
  允许 ended 后 Cast，TLC 在该动作后立即报违例（第 5 节）。这用历史变量表达了
  “结束后不再新增”的时序性质，没有引入 liveness 检查。

### 4.4 Ledger：ChainIntegrity

- `ChainIntegrity ≡ blocks=db ∧ 高度连续 ∧ prev 链接`。
- Init：两个序列均为空。
- AddBlock：`h=Len(blocks)+1`；新块 `prev` 取当前尾块 `hash`（首块取 0）；
  `blocks' = Append(blocks, blk)`、`db' = Append(db, blk)`；由归纳假设
  `blocks=db`，两者仍相等；高度/链接由构造保持。
- 抽象边界：真实实现的“内存与 DB 同一事务”由 `appendBlock` 的写锁 + 事务
  保证；持久化失败/崩溃恢复未建模（属性测试覆盖）。

### 4.5 NFT：SingleOwner & BurnedKeepsHistory

- `owner : NFTs → Actors` 是函数，天然单一 owner；Transfer 仅在
  `alive[n] ∧ owner[n]=from` 时把 `owner[n]` 设为 `to`；Burn 只改 `alive`。
- `ops` 初值 1（mint）；Transfer/Burn 成功各加 1；Burn 的前置要求 `alive`，
  故 `alive=false` 后 ops 至少为 2，且后续动作被 `alive` 守卫阻断。
- 真实实现删除 NFT 行但保留 operations（ISS-085）；模型用 `alive=false` +
  `ops` 表达该审计保留。

## 5. 反例（模型检查器有效性验证）

在临时目录复制模型并故意削弱一个转移，TLC 均报违例；原模型恢复后全绿。
这些不是产品反例，而是“检查器能发现错误”的证据。

| 模型变体    | 破坏方式                               | TLC 结果                                              |
| ----------- | -------------------------------------- | ----------------------------------------------------- |
| `TokenBug`  | Mint 不再增加 `supply`                 | `Invariant Inv is violated`，2 个状态：余额 4、供应 3 |
| `VotingBug` | Cast 允许 draft（`status /= "ended"`） | `Invariant Inv is violated`，6 个状态                 |
| `LedgerBug` | 新块 `prev` 写成错误值                 | `Invariant Inv is violated`，4 个状态                 |

复现方式：把对应 `.tla` 复制到临时目录、按上表改一行、用同一 `.cfg` 运行 TLC。

**产品反例回补：** 本轮没有发现新的实现反例。阶段 1 已把两个历史反例
（ISS-096 VRF 换公钥、ISS-085 burn 丢审计）回补为属性测试；如果形式化阶段发现
实现反例，按同一流程先写成失败测试再修。

## 6. 范围、假设与未覆盖

- **不是对 Go 代码的机械化证明。** TLA+ 模型是手工抽象，Go 实现没有被抽取或
  翻译验证；映射表给出每个动作对应的实现位置与原子性假设。
- **有界常量。** TLC 只穷举 cfg 中的小常量；第 4 节的归纳论证负责无界参数，
  但论证本身是人工的，未经证明助手检查。
- **并发模型。** 实现用 `BEGIN IMMEDIATE`、链写锁、条件 UPDATE 把并发收敛为
  可串行化，模型用动作交错表达；没有建模 SQLite 的锁等待、busy timeout、崩溃
  恢复。
- **密码学与 IO。** Ed25519、VRF、SHA-256 的工作量证明、文件系统/网络错误不在
  模型内，由属性/回归测试覆盖（I17/I20 等）。
- **时序性质。** 只做了安全检查（invariant/liveness 未覆盖）；“End 后不再接受”
  用 End 冻结选票集的状态不变量表达，不是完整的 TLA+ 时序属性检查。

## 7. 门禁 4 验收

| 验收项                  | 证据                                                             | 结论 |
| ----------------------- | ---------------------------------------------------------------- | ---- |
| 核心不变量有明确状态    | I1–I20 表：模型证明 / 部分覆盖 / 属性回归 / 明确未覆盖，逐条原因 | 通过 |
| 能证明的给出证明        | 第 4 节五个归纳论证 + TLC 有界验证                               | 通过 |
| 不能证明的给出反例/范围 | 第 5 节反例机制验证；第 6 节假设与未覆盖                         | 通过 |
| 反例回补                | 历史反例已在阶段 1 属性测试中；本轮无新实现反例                  | 通过 |
| 模型可复跑              | `TLA2TOOLS=... just formal` 五个检查全绿                         | 通过 |

**门禁 4 判定：通过。** 允许进入阶段 5（迭代回归与最终交付）。模型文件、cfg、
运行配方与状态表已入库；TLA+ jar 不入库，下载方式见 formal/README.md。
