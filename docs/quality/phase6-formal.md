# 阶段 6：I3 授权额度与 I14 篡改检测的形式化补强

**日期：** 2026-12-11  
**工具：** TLA+ / TLC 2.19（`tla2tools.jar` v1.7.4，Java 27.0.1.1）  
**模型目录：** [formal/](../../formal/README.md)  
**输入不变量：** [phase1-properties.md](phase1-properties.md) 的 I3、I14（其余 I1–I20 的状态仍以阶段 4 为准）  
**运行：** `TLA2TOOLS=/path/to/tla2tools.jar just formal`

## 1. 结论

1. **I3 与 I14 从“属性/回归”提升为“模型证明（抽象）”**：新增
   `formal/tla/Allowance.tla` 与 `formal/tla/Integrity.tla`，TLC 分别穷举
   19683 与 124 个 distinct state，没有不变式违例；连同阶段 4 的五个模型，
   `just formal` 的七个检查全部输出 `Model checking completed. No error has been
   found.`。
2. **I3 的模型覆盖了真实的三条额度路径**：`Approve` 覆盖写、
   `Increase/DecreaseAllowance` 的 `MIN(MaxInt64, ...)` / `MAX(0, ...)` 饱和、
   `TransferFrom` 的条件扣减；归纳论证给出 `0 <= allowance <= MaxInt64` 对任意
   账户数成立。抽象边界（缺行等价 0、只建模成功调用）写在第 4.1 与第 6 节。
3. **I14 的模型表达了“加载即已校验”**：`LoadedVerified` 是状态不变量
   `loaded => Verified(mem)`；只有 `Verified(disk)` 成立时 `LoadAccept` 才发布
   持久化行，篡改行（摘要保持旧值）只能走 `LoadReject`。反例变体证明：如果
   `LoadAccept` 跳过摘要校验，TLC 在 3 个状态内报违例（第 5 节）。
4. **拒绝路径可达，不是被守卫“真空”禁用**：在 `/tmp` 副本上加
   `NoRejectionYet == lastLoad /= "rejected"` 的见证运行给出
   `Tamper → LoadReject` 的三状态轨迹；常规模型的 `-coverage 1` 运行里
   `LoadReject` 也在 58:116 的统计中被执行。
5. **没有把“验证 SHA-256 / 磁盘”冒充成模型结论**：模型把摘要抽象为
   `<<height, prev, data>>` 的单射编码，假设哈希无碰撞；工作量证明、重挖、
   SQLite 扫描/IO 失败均未建模。`VerifyIntegrity` 没有外部可信锚点，因此
   “重算摘要并重写一致尾部”的篡改不在检测范围内（第 6 节逐条说明）。

## 2. 模型、结果与映射

七个检查的 TLC 结果（`just formal` 一次完整运行，2026-12-11 15:38 +08:00）：

| 模型            | 常量（cfg）                            | TLC 结果（generated / distinct states） | 对应实现                                                                              |
| --------------- | -------------------------------------- | --------------------------------------: | ------------------------------------------------------------------------------------- |
| `Token.tla`     | 3 账户、初始 3、上限 6、单次 <= 2      |                           1366 / **84** | `domain/token/service_{mint,transfer,burn}.go`、`sqlite/token_balances.go`            |
| `Nonce.tla`     | 2 身份、每身份 3 次 claim              |                             25 / **16** | `infra/events/replay.go ClaimNextNonce`（SQLite UPSERT）                              |
| `Voting.tla`    | 2 voter、2 candidate、2 session        |                           837 / **361** | `app/votingapp/castvote.go`、`sqlite/voting.go` claims、`results.go`                  |
| `Ledger.tla`    | 2 种 payload、最多 3 块                |                             15 / **15** | `infra/blockchain/block.go appendBlock`、`load.go`、`VerifyIntegrity`                 |
| `NFT.tla`       | 2 NFT、3 actor、操作上限 4             |                           953 / **289** | `domain/nft/service.go`、`sqlite/nft.go`                                              |
| `Allowance.tla` | 3 actor、额度上限 2、金额上限 2        |                     1240030 / **19683** | `domain/token/service_approve.go`、`service_transfer.go`、`sqlite/token_approvals.go` |
| `Integrity.tla` | 2 种 payload、最多 3 行（含 height 0） |                           389 / **124** | `infra/blockchain/load.go`（reload + fail-closed）、`chain_verify.go VerifyIntegrity` |

复跑命令（七个检查都输出 `Model checking completed. No error has been found.`，
进程退出码 0）：

```bash
cd /workspace/aurora
TLA2TOOLS=/tmp/tla2tools.jar just formal
```

`tla2tools.jar` 不入库；下载方式见 [formal/README.md](../../formal/README.md)。
模型不是从 Go 代码自动抽取的，新增动作与实现的映射如下：

| 模型动作                                        | 实现位置                                                           | 原子性来源 / 语义来源                                                                                                  |
| ----------------------------------------------- | ------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------------- |
| `Allowance!Approve`                             | `Approve` → `SaveApproval`                                         | 单条 `INSERT OR REPLACE`，金额先过 `ValidateAmount`（正数且 <= MaxInt64）                                              |
| `Allowance!Increase` / `Allowance!Decrease`     | `IncreaseAllowance` / `DecreaseAllowance` → `TryAdjustApproval`    | 单条 UPSERT；`MIN(MaxInt64, MAX(0, amount + delta))`；首次扣减的 INSERT 分支 clamp 到 0（`DecreaseOnFirstTouch` 回归） |
| `Allowance!TransferFrom`                        | `TransferFrom` → `TryDeductApproval`                               | 条件 UPDATE `CAST(amount AS INTEGER) >= ?`；不足则同一事务整体回滚，额度与余额都不变                                   |
| `Integrity!AppendBlock`                         | `appendBlock` + `load.go` 的 `persist` 钩子                        | 链写锁内同一事务写内存与 `blocks` 表；模型只把成功追加当成一个原子动作                                                 |
| `Integrity!Tamper`                              | 应用之外直接改写 `blocks` 行（对应测试的 `UPDATE blocks SET data`) | 摘要保持旧值，模拟越过链写路径的篡改                                                                                   |
| `Integrity!LoadAccept` / `Integrity!LoadReject` | `loadBlocksFromDB` + `Chain.VerifyIntegrity`                       | 校验失败返回 `ErrLedgerCorruption`，不安装 persist/sync 钩子；模型把成功发布与拒绝记录拆成两个动作                     |

## 3. 不变量状态（本轮相关）

阶段 4 第 3 节把 I3、I14 标为“属性/回归”；本轮补模型后，这两条以本节为准。
其余 I1–I20 条目没有重新论证，状态不变，仍以
[phase4-formal.md](phase4-formal.md) 第 3 节为准。

|    # | 不变量                     | 阶段 4 状态 | 阶段 6 状态          | 证据 / 原因                                                                                                                                                                                      |
| ---: | -------------------------- | ----------- | -------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
|   I3 | 0 <= allowance <= MaxInt64 | 属性/回归   | **模型证明（抽象）** | `Allowance!Inv`（TLC 19683 distinct states，§4.1 归纳）；首次扣减 clamp 有 `TestTokenRepository_TryAdjustApproval_DecreaseOnFirstTouch`、`TestTokenAllowanceAdjustmentsSaturate` 等属性/回归支撑 |
|  I14 | 篡改行拒绝加载             | 属性/回归   | **模型证明（抽象）** | `Integrity!LoadedVerified`（TLC 124 distinct states，§4.2 归纳）；拒绝路径有见证轨迹；属性测试 `TestBlockchainRejectsTamperedLedger` 等继续覆盖真实 SQLite 行级行为                              |

## 4. 归纳论证（模型层证明）

以下论证对任意账户数/任意链长成立；TLC 在 cfg 的小常量上穷举同一组转移，
两组结果相互独立。

### 4.1 Allowance：0 <= allowance <= MaxAllowance

模型把每个 `(owner, spender)` 的额度放在函数 `allowance` 中，`TypeOK` 要求
`allowance ∈ [Actors → [Actors → 0..MaxAllowance]]`；`MaxAllowance` 抽象实现里的
`MaxInt64`，cfg 取小值；模块用 `ASSUME MaxAmount <= MaxAllowance` 把这一约束
交给 TLC 检查（对应 `ValidateAmount` 的 `BitLen() <= 63`）。

- **Init**：所有键为 0，落在 `0..MaxAllowance`。
- **Approve**：`amount ∈ 1..MaxAmount`，且 `MaxAmount <= MaxAllowance`，所以新值
  在范围内；语义对应 `SaveApproval` 的覆盖写。
- **Increase**：设当前 `c ∈ [0, MaxAllowance]`、`a ∈ 1..MaxAmount`，转移为
  `min(c + a, MaxAllowance)`，结果仍在 `[0, MaxAllowance]`。这正是
  `TryAdjustApproval(+delta)` 的 SQL `MIN(CAST(? AS INTEGER), MAX(0, ...))`。
- **Decrease**：转移为 `max(c - a, 0)`，结果仍在范围内；首次触碰（缺行视为
  0）得到 0，覆盖 `DecreaseOnFirstTouch` 修复的 INSERT 分支。
- **TransferFrom**：仅当 `c >= a` 时触发，新值为 `c - a`，仍在范围内；不足时
  条件 UPDATE 影响 0 行，事务回滚，模型表现为该动作不触发（stutter）。

因此 `NonNegative ∧ WithinMax` 对 `Next` 归纳成立；TLC 的 19683 个 distinct
state 是该论证在小常量上的穷举交叉验证。模型只建模成功的调用：失败调用
（零/超限金额、额度不足、签名错误、token 不存在）在实现里不改任何额度行，
在模型里就是状态不变的 stutter。

### 4.2 Integrity：loaded ⇒ Verified

模型中的持久化行是 `[height, prev, data, digest]`，摘要定义为单射编码

```text
Digest(row) = <<row.height, row.prev, row.data>>
```

`Verified(rows)` 要求：高度从 0 连续、每行 `digest = Digest(row)`、`prev` 指向前一
行的 `digest`（首行 `prev = 0`）。状态变量：`disk`（`blocks` 表的持久化行）、
`mem`（已发布到内存的链）、`loaded`（是否已有成功加载的链）、`lastLoad`
（最近一次加载结果）。

- **Init**：`disk = mem = <<GenesisRow>>`，创世行满足 `Verified`；`loaded = FALSE`。
- **AppendBlock**：要求 `loaded ∧ disk = mem` 且行数未到上限；新行取
  `height = Len(disk)`、`prev = tail.digest`、`digest = Digest(new)`，同时追加到
  `disk` 与 `mem`。由归纳假设 `Verified(mem)`，新链仍满足高度连续、摘要重算和
  prev 链接；`disk = mem` 也保持。
- **Tamper**：只改 `disk[i].data`，保留旧 `digest`；并有守卫拒绝“恰好把摘要改
  回去”的写入，因此一次篡改后 `disk` 永久失去 `Verified`。`mem` 不变。
- **LoadAccept**：要求 `Verified(disk)`，随后 `mem' = disk`、`loaded' = TRUE`、
  `lastLoad' = "accepted"`。对应 `loadBlocksFromDB` + `VerifyIntegrity` 通过后安装
  persist/sync 钩子的路径。
- **LoadReject**：要求 `¬Verified(disk)`，只记录 `lastLoad' = "rejected"`，不改
  `disk`/`mem`/`loaded`；对应 `bindChainToDB` 返回 `ErrLedgerCorruption`、拒绝进入
  写路径的路径。

**归纳结论**：

1. `mem` 在所有可达状态都满足 `Verified`：Init 成立；`AppendBlock` 保持；
   `LoadAccept` 由守卫保证；`Tamper`/`LoadReject` 不改 `mem`。
2. 所以 `LoadedVerified ≡ loaded => Verified(mem)` 成立；这正是 I14 的“加载状态
   意味着所有行通过校验”。
3. 拒绝之后 `disk` 仍然无效：`AppendBlock` 需要 `disk = mem`，而 `mem` 已验证，
   无效的 `disk` 不可能等于它；`LoadAccept` 被守卫禁用；`Tamper` 的守卫保证不会
   修复摘要。因此 `RejectedIsCorrupt ≡ lastLoad = "rejected" => ¬Verified(disk)`
   也归纳成立。

**抽象边界**：这里的“摘要”是 `<<height, prev, data>>` 的单射编码，不是 SHA-256；
模型证明的是“只要校验函数被调用且摘要按假设无碰撞，篡改行无法进入已加载状态”，
不证明真实 SHA-256 的抗碰撞性，也不证明攻击者无法重挖一个自洽的链（第 6 节）。

## 5. 反例（模型检查器有效性验证）

在 `/tmp/formal-i3-i14/` 下复制新模型，每次只削弱一个转移，用同一份 `.cfg`
运行 TLC；原模型文件没有改动。三个变体都被抓到：

| 变体               | 破坏方式                                                                 | TLC 结果                                                                                                            |
| ------------------ | ------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------- |
| `allowance-lower`  | `Decrease` 去掉 `MAX(0, ...)` 钳位，直接写 `current - amount`            | `Invariant Inv is violated`；38 states generated / 20 distinct；2 状态轨迹，额度从 0 变成 **-1**                    |
| `allowance-upper`  | `Increase` 去掉 `MIN(MaxAllowance, ...)` 钳位，直接写 `current + amount` | `Invariant Inv is violated`；83 states generated / 36 distinct；3 状态轨迹，额度 1 + 2 = **3 > MaxAllowance=2**     |
| `integrity-digest` | `LoadAccept` 把 `Verified(disk)` 换成只查高度/prev 链接的 `StructureOK`  | `Invariant Inv is violated`；6 states generated / 5 distinct；3 状态轨迹，篡改后的创世行（data=`d1`、旧摘要）被接受 |

**拒绝路径可达的见证运行**：在 `/tmp` 副本里把
`NoRejectionYet == lastLoad /= "rejected"` 作为 `INVARIANT` 运行，TLC 报
`Invariant NoRejectionYet is violated`，轨迹为
`Init → Tamper(创世行 data: "Genesis" → "d1") → LoadReject`，3 个状态、
6 states generated / 5 distinct。它证明“被篡改的行确实会被拒绝”不是空洞的守卫。

同一模型的覆盖统计（`-coverage 1`）也显示拒绝动作被搜索执行：

```text
<AppendBlock ...>: 6:6
<LoadAccept ...>: 1:8
<LoadReject ...>: 58:116
```

复现方式（变体文件在 `/tmp`，不提交）：

```bash
mkdir -p /tmp/formal-i3-i14/allowance-lower
cp formal/tla/Allowance.tla formal/tla/Allowance.cfg /tmp/formal-i3-i14/allowance-lower/
# 按上表改一行后：
cd /tmp/formal-i3-i14/allowance-lower
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -config Allowance.cfg Allowance.tla
```

`integrity-digest` 的复现同理：复制 `Integrity.tla`/`Integrity.cfg`，把
`LoadAccept` 的守卫换成只检查高度与 prev 链接的谓词。

## 6. 范围、假设与未覆盖

- **不是对 Go 代码的机械化证明。** TLA+ 模型是手工抽象，Go 实现没有被抽取或
  翻译验证；第 2 节的映射表给出动作与实现位置、原子性假设。
- **有界常量。** TLC 只穷举 cfg 中的小常量（Allowance：3 actor、上限 2；Integrity：
  2 payload、最多 3 行）；第 4 节的归纳论证负责任意参数，但论证本身是人工的，
  未经证明助手检查。
- **Allowance 的具体假设**：缺行等价于额度 0（`GetApproval` 返回 nil 与返回
  0 在 I3 上观察等价）；只建模成功调用，失败调用按事务回滚是状态不变；不建模
  余额、供应量、nonce、签名、token 存在性、expiry、审计事件。余额/供应量由
  `Token.tla` 覆盖。`MaxAllowance`/`MaxAmount` 是 TLC 的有界参数，二者必须满足
  `MaxAmount <= MaxAllowance`，否则“配置错误”本身会导致违例，而不是实现 Bug。
- **Integrity 的具体假设**：摘要抽象为 `<<height, prev, data>>` 的单射编码，
  假设哈希无碰撞；不建模真实 SHA-256、nonce/difficulty/target 与重挖成本。
  `Tamper` 只建模“改 payload 但保留旧摘要”的篡改（对应
  `TestBlockchainRejectsTamperedLedger` 与 `TestNewWithDB_RejectsInvalidPersistedGenesis`），
  并显式拒绝“修复摘要”的写入；改写 `prev`/`digest` 字段同样会被 `Verified` 拒绝，
  但没有单独建模。**重要限制**：`VerifyIntegrity` 没有外部可信锚点，攻击者若
  重算摘要并重写一致的尾部，内部校验可能通过；本模型不声称能检测这种攻击。
  篡改后真实实现的 `syncFromDB` 会让下一次 append 报 `ErrLedgerCorruption`；
  模型用 `disk = mem` 守卫关闭该动作，不建模这个错误返回值。
- **IO 与进程语义**：SQLite 扫描失败、不可读文件、磁盘/IO 错误、崩溃恢复、
  genesis seeding、append 时的 `syncFromDB` 路径均未建模；它们由
  `TestLoadBlocksFromDB_RejectsUnscannableRow`、`TestNewWithDB_RejectsHeightGap`、
  `TestChain_AddBlock_RejectsCorruptLedgerAtSync` 等回归/属性测试覆盖。
- **并发与时序**：实现用 `BEGIN IMMEDIATE`、链写锁、条件 UPDATE 把并发收敛为
  可串行化，模型用原子动作交错表达；没有建模锁等待、busy timeout，也没有
  liveness 检查。

## 7. 门禁 6 验收

| 验收项               | 证据                                                                                | 结论 |
| -------------------- | ----------------------------------------------------------------------------------- | ---- |
| I3 有模型与归纳论证  | `Allowance.tla`：TLC 19683 distinct states、1.24M generated；§4.1 归纳              | 通过 |
| I14 有模型与归纳论证 | `Integrity.tla`：TLC 124 distinct states；§4.2 归纳；`Tamper → LoadReject` 见证轨迹 | 通过 |
| 反例机制有效         | 3 个削弱变体均被 TLC 报违例（第 5 节，含 exact state 数）                           | 通过 |
| 新检查进入可复跑门禁 | `just formal` 七个检查全绿，退出码 0；新增两个 cfg/模型已入库                       | 通过 |
| 范围与未覆盖明确     | 第 6 节逐条列出抽象边界（SHA-256/PoW/IO/无外部锚点）                                | 通过 |
| 不改动他人范围       | 仅提交 `formal/`、`justfile`、本报告；没有改 Go 代码、其他质量文档或仓库历史        | 通过 |

**门禁 6 判定：通过。** 本轮只补 I3/I14；其余不变量状态与阶段 4 相同。模型文件、
cfg 与运行配方已入库；`tla2tools.jar` 仍不入库，下载方式见
[formal/README.md](../../formal/README.md)。
