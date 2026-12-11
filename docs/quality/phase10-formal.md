# 阶段 10：I16 备份/恢复完整性的形式化建模

**日期：** 2026-12-11  
**基线：** `de2b3e3f`（main；本轮改动全部在本地，未提交）  
**工具：** TLA+ / TLC 2.19（`tla2tools.jar` v1.7.4，Java 27.0.1.1）  
**模型目录：** [formal/](../../formal/README.md)  
**输入不变量：** [phase1-properties.md](phase1-properties.md) 的 I16（I1–I23 其余条目仍以阶段 4/6/7 与 phase9 报告为准）  
**运行：** `TLA2TOOLS=/path/to/tla2tools.jar just formal`

## 1. 结论

1. **I16 有了专门的模型**：新增 [formal/tla/Backup.tla](../../formal/tla/Backup.tla) 与
   [Backup.cfg](../../formal/tla/Backup.cfg)。TLC 在 2 个配置数据库（其中一个初始
   不存在）上有界穷举 **227 generated / 163 distinct states**、深度 12，安全不变量
   无违例。连同阶段 4/6/7 的八个模型，`just formal` 的 9 个检查全部输出
   `Model checking completed. No error has been found.`，退出码 0（约 11s）。
2. **I16 被拆成可分别检查的五条陈述**：成功恢复的 live 字节等于校验通过的字节；
   验证后归档再变化也不能提升（拷贝绑定验证时观察到的 checksum）；失败恢复在回滚
   成功后把每个 live 数据库恢复为恢复前内容并清掉临时文件；验证失败不触碰任何
   live 文件；被接受的归档名字都在归档目录内、元数据集合与配置一致，且逃逸名字
   在任何文件读取之前被拒绝。模型证明的是这五条安全性质，不声称崩溃/断电下的
   持久性，也不声称回滚自身失败时的原子性（§3、§6）。
3. **一条重要边界被显式建模并给出见证**：`Restore` 在 promotion 失败后调用
   `rollbackRestore`，只有回滚成功才返回“restore failed and was rolled back”。
   如果回滚步骤本身失败，实现返回 joined error 并保留 `.pre_restore` 归档，live
   数据库可能停留在混合代际。模型把“回滚步骤成功”作为环境假设；在 `/tmp` 的
   `rollbackfail` 变体里撤销该假设，TLC 用 8 状态轨迹证明 `AllOrNothing` 会失效
   （170 generated / 124 distinct，§5）。报告没有把这条残余风险写成“已证明”。
4. **反例机制有效**：三个要求的削弱方向都被 TLC 抓到——跳过验证时拷贝/提升
   （`noverify` 21/20，3 状态；`binding` 261/189，9 状态）、promotion 失败后不
   回滚（`norollback` 154/110，7 状态）、接受逃逸数据库名（`hostile` 61/45，
   3 状态，`readNames = {"d2", "../host"}`）。另做两个对照：去掉归档集合精确性
   检查（`noset`，组合不变量下 52/42、3 状态；只查成功内容时 427/340、10 状态，
   最终把未校验的 `junk` 提升为 live）和成功路径见证（`success-witness`
   167/122、8 状态），确认 `RestoredLiveIsVerified` 不是被守卫真空禁用的。
   `-coverage 1` 显示全部 19 个动作都在搜索中执行过（§5）。
5. **没有把模型结论冒充机械化证明**：模型是手工抽象，不建模真实文件系统、
   SQLite、并发或崩溃。归纳论证对任意数据库数成立；TLC 只在 2 个数据库上做有界
   交叉验证（§4、§6）。

## 2. 模型、结果与映射

九个检查的 TLC 结果（`TLA2TOOLS=/tmp/tla2tools.jar just formal` 一次完整运行，
2026-12-11 19:26:50 +08:00，退出码 0，约 11s）：

| 模型            | 常量（cfg）                                                | TLC 结果（generated / distinct states） | 对应实现                                                                               |
| --------------- | ---------------------------------------------------------- | --------------------------------------: | -------------------------------------------------------------------------------------- |
| `Token.tla`     | 3 账户、初始 3、上限 6、单次 <= 2                          |                           1366 / **84** | `domain/token/service_{mint,transfer,burn}.go`、`sqlite/token_balances.go`             |
| `Nonce.tla`     | 2 身份、每身份 3 次 claim                                  |                             25 / **16** | `infra/events/replay.go ClaimNextNonce`（SQLite UPSERT）                               |
| `Voting.tla`    | 2 voter、2 candidate、2 session                            |                           837 / **361** | `app/votingapp/castvote.go`、`sqlite/voting.go` claims、`results.go`                   |
| `Ledger.tla`    | 2 种 payload、最多 3 块                                    |                             15 / **15** | `infra/blockchain/block.go appendBlock`、`load.go`、`VerifyIntegrity`                  |
| `NFT.tla`       | 2 NFT、3 actor、操作上限 4                                 |                           953 / **289** | `domain/nft/service.go`、`sqlite/nft.go`                                               |
| `Allowance.tla` | 3 actor、额度上限 2、金额上限 2                            |                     1240030 / **19683** | `domain/token/service_approve.go`、`service_transfer.go`、`sqlite/token_approvals.go`  |
| `Integrity.tla` | 2 种 payload、最多 3 行（含 height 0）                     |                           389 / **124** | `infra/blockchain/load.go`（reload + fail-closed）、`chain_verify.go VerifyIntegrity`  |
| `Outbox.tla`    | 3 事件/操作                                                |                          3004 / **782** | `infra/events/handlers.go`、`outbox.go`、`event_store.go`；`domain/token/service_*.go` |
| `Backup.tla`    | 2 个配置数据库（其中 1 个初始不存在）、归档内外各 1 个名字 |                           227 / **163** | `infra/backup/{restore,verify,service,files}.go`                                       |

`Outbox.cfg` 同时检查 `INVARIANT Inv` 与 `PROPERTY Live`；其余八个 cfg 只检查
`INVARIANT Inv`。`Backup.cfg` 的常量是 `DBNames = {"d1", "d2"}`、
`InitiallyMissing = {"d2"}`：`d1` 覆盖“替换已有数据库”，`d2` 覆盖“恢复出一个
原先不存在的数据库”，因此一个配置同时覆盖 rollback 的两条分支（恢复旧内容 /
删除新文件）。

复跑命令（九个检查都输出 `Model checking completed. No error has been found.`）：

```bash
cd /workspace/aurora
TLA2TOOLS=/tmp/tla2tools.jar just formal
```

`tla2tools.jar` 不入库，下载方式见 [formal/README.md](../../formal/README.md)。
模型不是从 Go 代码自动抽取的；Backup 的动作映射如下：

| 模型动作                                        | 实现位置                                                                                               | 语义来源 / 原子性假设                                                                                                          |
| ----------------------------------------------- | ------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------ |
| `Init`                                          | 一个已存在的安装 + 一个内容自洽的归档                                                                  | 模型不从 `Create` 开始；归档被视为合法输入，`Create` 的两阶段写入不在本模型内（§6）                                            |
| `VerifyRejectNoRead`                            | `verifyArchiveContents`：metadata 自校验、`validateDatabaseName`、`validateUniqueArchiveDatabaseNames` | 名字/唯一性检查在文件循环之前，失败时未 stat/hash/open 任何 `.db`                                                              |
| `VerifyRejectBadFile`                           | `verifyDatabaseFile`                                                                                   | 先比对 SHA-256，再用 SQLite 打开并确认至少一张表；失败返回错误                                                                 |
| `VerifyRejectSet`                               | `validateArchiveDatabaseSet`                                                                           | 文件都已读取/校验后，归档名字集合必须与配置完全一致                                                                            |
| `VerifyAccept`                                  | `verifiedArchiveMetadata`                                                                              | 返回内存 metadata，并把每个文件实际观察到的 hash 记入 `DatabaseChecksums`；Restore 后续只与这份内存值比较，不重读归档 metadata |
| `Prepare(n)`                                    | `prepareRestore`：`vacuumInto`（pre-restore 快照）+ `copyFileAtomicWithHash` + checksum 比对           | 每个动作把“快照当前 live 内容”和“拷贝归档字节”视作一个原子步骤；拷贝 hash 必须等于验证时观察值                                 |
| `PrepareFail`                                   | `prepareRestore` / `writePreRestoreMetadata` 的任一错误路径                                            | 快照、拷贝、chmod/fsync、写 pre-restore metadata 失败都汇入同一分支；只 `cleanupRestoreTemps`，live 未动                       |
| `PrepareDone`                                   | `prepareRestore` 成功返回                                                                              | 所有 `dest.tmp` 已就绪、pre-restore 归档完整                                                                                   |
| `Promote(n)`                                    | `promoteRestore`：`os.Rename(tmp, dest)`、`removeSidecars`、`syncDirFn`                                | 一个数据库的 rename + 清理 + 目录 fsync 视作一个原子步骤                                                                       |
| `PromoteFail`                                   | `promoteRestore` 的 rename/sidecar/sync 错误                                                           | 失败点可以在任意数据库之前/之后；已 promoted 的数据库进入 rollback                                                             |
| `PromoteDone`                                   | `Restore` 返回 nil                                                                                     | 全部数据库已 rename，临时文件清理完成                                                                                          |
| `Rollback(n)`                                   | `rollbackRestore`                                                                                      | 对已 promoted 的数据库按任意顺序恢复：有旧文件则用 pre-restore 快照，原先不存在则删除；模型把顺序抽象成集合                    |
| `RollbackDone`                                  | `rollbackRestore` + `cleanupRestoreTemps`                                                              | 全部回滚后返回“restore failed and was rolled back”；staged 临时文件清空                                                        |
| `TamperArchive(n)`                              | 归档 `.db` 被改写而 metadata 未同步（外部直接改写文件，绕过 `Create`）                                 | 外部动作；验证前被 checksum 拒绝，验证后、拷贝前被 Prepare 的绑定检查拒绝                                                      |
| `CorruptTag` / `BlessJunk` / `CorruptBoth`      | 运维或攻击者改写 `metadata.json`（含重新计算 metadata 自校验）                                         | metadata 的 `checksum` 字段只是损坏检测，不是签名；攻击者可以重算，因此模型允许自洽但内容错误的 metadata                       |
| `ForeignMeta` / `DuplicateMeta` / `HostileMeta` | 归档 metadata 列出未配置名字、重复名字、`../host` 这类逃逸名字                                         | 对应 `validateArchiveDatabaseSet` / `validateUniqueArchiveDatabaseNames` / `validateDatabaseName` 的拒绝路径                   |

## 3. I16 的精确状态

阶段 1 把 I16 写成“备份恢复内容 = 校验通过的字节；篡改被拒”，阶段 4 标为
“属性”。**阶段 4 状态：属性；阶段 10 状态：模型证明（抽象）+ 属性/回归。**
本轮补模型后，I16 以本报告为准：

| I16 子项                   | 精确陈述                                                                                                                            | 模型检查                                           | 强度 / 条件                                                                                                                                       |
| -------------------------- | ----------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------- |
| SuccessLiveIsVerified      | 成功恢复的每个 live 数据库字节 = 验证时观察到的归档字节 = metadata 记录的该库 checksum，且这些字节是可读的 SQLite 数据库            | `RestoredLiveIsVerified` + TLC 163 distinct states | 安全；模型假设内无条件成立                                                                                                                        |
| CopyBoundToVerifiedHash    | 验证之后归档再变化时，Prepare 的拷贝 hash 不再等于验证观察值，恢复失败；变化的字节不能被提升                                        | `Prepare` 守卫 + `binding` 反例（§5）              | 安全；依赖 SHA-256 无碰撞                                                                                                                         |
| FailedRestoreRollsBack     | 恢复报告失败（且回滚步骤成功）后，每个 live 数据库等于恢复开始时的内容；原先不存在的数据库被删除；`dest.tmp` 不残留                 | `AllOrNothing` + `norollback` 反例（§5）           | 安全；**条件**于回滚成功（§5 `rollbackfail`、§6）                                                                                                 |
| VerificationFailureIsInert | 验证失败在 planRestore/prepareRestore 之前返回：live、staged、promoted 均不变                                                       | `RejectedTouchesNothing`                           | 安全；在模型假设内无条件成立                                                                                                                      |
| ArchiveNamesBound          | 被接受的归档名字恰好是配置数据库集合；名字必须是归档目录内的普通文件名；重复、未配置、逃逸名字被拒，且逃逸名字不会被 stat/hash/open | `VerifiedArchivesBound` + `OnlyArchiveFilesRead`   | 安全；`hostile`/`noset` 反例验证判别力（§5）                                                                                                      |
| RollbackFailure            | 回滚步骤自身失败 ⇒ 实现返回 joined error 并保留 `.pre_restore`，live 可能混合代际                                                   | **不保证**；`rollbackfail` 边界见证（§5）          | 残余风险：模型把回滚可靠性作为环境假设；报告不把它写成 I16 已满足                                                                                 |
| Alias / inode              | 归档文件与 live 文件是同一 inode（硬链接/符号链接）时在 promote 前拒绝                                                              | **未建模**                                         | 由 `restore_binding_property_test.go` 的 `TestRestoreRefusesGeneratedArchiveAliases` 覆盖；Create 侧别名由 `self_overwrite_property_test.go` 覆盖 |
| Durability / crash         | rename 与 fsync 的顺序、断电、进程崩溃、WAL/SHM sidecar、权限位、符号链接                                                           | **未建模**                                         | 由 `staged_durability_test.go`、`directory_sync_test.go`、`wal_snapshot_regression_test.go` 等覆盖                                                |

**口径修正（finding）。** 任务描述里的 `AllOrNothing` 若写成“任何报告失败的恢复都
让所有 live 数据库回到 pre-restore 内容”，比实现的实际契约强：`Restore` 只有在
`rollbackRestore` 返回 nil 时才保证这一点，并返回
`restore failed and was rolled back`；回滚失败时返回 `errors.Join`，错误文本点名
“rollback restored databases”，`.pre_restore` 归档保留给人工恢复。模型据此把
`AllOrNothing` 的条件写明为“失败且回滚成功”，并用 `rollbackfail` 见证说明撤销该
假设后不变量确实会破。这是把契约写准确，不是发现新缺陷。

**“验证失败不可提升”的两个层次。** 第一层是 `Restore` 在任何 live 文件被触碰前
调用 `verifiedArchiveMetadata` 并在失败时直接返回；模型用 `VerifyReject*` 与
`RejectedTouchesNothing` 表达。第二层是验证与拷贝之间的 TOCTOU：`prepareRestore`
用验证时观察到的 hash 比对刚拷贝的字节，归档在两步之间被换掉会失败；模型用
`Prepare` 的 `archive[n] = observed[n]` 守卫与 `binding` 反例表达。真实实现里
`copyFileAtomicWithHash` 计算的是实际写出的字节 hash，模型假设“拷贝原子且完整”。

**本轮没有重新论证的条目。** I1–I15、I17–I23 的状态保持阶段 4/6/7 与 phase9 报告
的结论，本阶段只处理 I16；其中 I15（oracle latest）、I17（netguard 地址类）、
I19（lottery 记录 ID）、I20（VRF 绑定）、I21–I23（搜索/FTS/schema 等价）仍是
属性/回归覆盖，没有新增模型。Backup 包内 I16 之外的性质——`Create` 的两阶段写入
与崩溃恢复、权限位、sidecar 清理、WAL 快照完整性、inode 别名拒绝——同样保持
属性/回归，不因本模型升级。

**`.pre_restore` 不是“残留临时文件”。** 失败的恢复会清空 `dest.tmp`（`staged =
NoStaged`），但按设计保留 `<archive>.pre_restore` 归档（含 metadata 与每个原有
数据库的 VACUUM INTO 快照），供运维重新 Verify/Restore；模型用未被清除的
`preSnap` 表示它。`AllOrNothing` 的“无残留”指替换用的临时文件与新增 live 文件，
不指这份有意保留的撤销副本。

## 4. 归纳论证（模型层证明）

以下论证对任意数据库数成立；TLC 只在 cfg 的 2 个数据库上穷举同一组转移，两者
独立。变量含义：`live[n]` 是数据库 n 的当前内容；`startLive` 在验证通过时捕获
本次恢复开始时的内容；`archive[n]` 是归档文件内容；`meta.sums[n]` 是 metadata
记录的 checksum；`observed[n]` 是验证时观察到的归档字节；`preSnap[n]` 是
pre-restore 快照；`staged[n]` 是 `dest.tmp` 的内容；`promoted` 是已 rename 但尚未
回滚的集合；`needRollback` 是仍需回滚的集合；`readNames` 是验证实际读取的文件名。

`Hash` 在模型里是恒等函数（内容 token 同时充当 SHA-256），并假设无碰撞；
metadata 自校验是单射编码 `<<names, dup, sums>>`。这两个抽象把“SHA-256 不一致
则拒绝”和“metadata 自校验失败则拒绝”分别变成一个等式判定。

### 4.1 RestoredLiveIsVerified（成功 ⇒ 已验证字节）

- `VerifyAccept` 只在 `MetaFilesOK`（每个 `meta.sums[n] = FileBytes(n)` 且
  `FileBytes(n) \in SqliteBytes`）与 `MetaSetOK` 时发生，并把
  `observed[n] = archive[n]` 固定下来。
- 之后 `phase \in VerifiedPhases`；只有 `phase = "idle"` 的外部 metadata 动作能
  改 `meta`，所以 `observed[n] = meta.sums[n]` 在本次恢复的剩余步骤中一直成立。
- `Prepare(n)` 的守卫要求 `archive[n] = observed[n]`，并把
  `staged[n] := archive[n]`；因此 `staged[n] = observed[n]`。
- `Promote(n)` 是唯一修改 `live[n]` 的动作：`live[n] := staged[n]`。
  `PromoteDone` 要求 `promoted = DBNames`，而 `Promote` 只在 `staged[n] /= NoFile`
  时执行，所以每个 n 都被提升过；于是 `live[n] = observed[n]`。
- 结合本小节第一段与 `SqliteBytes` 定义，成功状态的 `observed[n]` 是校验通过的
  可读 SQLite 字节。故 `RestoredLiveIsVerified` 归纳成立。

### 4.2 AllOrNothing（失败且回滚完成 ⇒ 恢复前内容）

- `phase = "failed"` 只有两个来源：`PrepareFail` 或 `RollbackDone`。
    - `PrepareFail` 在 `phase = "preparing"` 时发生，此时 `promoted = {}` 且没有任何
      动作修改过 `live`（`Prepare` 只写 `preSnap`/`staged`/`prepared`），所以
      `live = startLive`；它把 `staged` 清空。
    - 进入 `phase = "promoting"` 需要 `prepared = DBNames`，而 `Prepare(n)` 在
      promotion 之前把 `preSnap[n] = live[n]` 捕获；`prepare` 阶段没有任何动作改变
      `live`，故 `preSnap[n] = startLive[n]` 对所有 n 成立。
- `Promote(n)` 同时把 n 加入 `promoted` 和 `needRollback`；`Rollback(n)` 把
  `live[n]` 设为 `preSnap[n] = startLive[n]` 并从两个集合移除；`RollbackDone`
  要求 `needRollback = {}`，因此 `promoted = {}` 且所有 live 已复原。它同时清空
  `staged`。`cleanupRestoreTemps` 对应模型里的 `staged = NoStaged`。
- 模型回滚顺序抽象成集合、任意顺序；真实实现逆序逐库执行，结论不依赖顺序。

### 4.3 RejectedTouchesNothing（验证失败 ⇒ 零副作用）

- 三个 `VerifyReject*` 动作只从 `phase = "idle"` 出发，只写 `phase`、`readNames`、
  `failPoint`；`live`、`startLive`、`staged`、`prepared`、`promoted` 都在
  UNCHANGED 中。初始 `startLive = live`，之后没有动作在 `idle` 改 live，故
  `live = startLive` 成立，且 `prepared = {}`、`staged = NoStaged`、
  `promoted = {}`。

### 4.4 VerifiedArchivesBound（验证通过 ⇒ 名字/checksum 绑定）

- `VerifyAccept` 要求 `MetaSetOK`（`meta.names = DBNames`）、`MetaUnique`
  (`~meta.dup`)、`MetaFilesOK`（每个名字的 `FileBytes` 等于 `meta.sums` 且在
  `SqliteBytes` 中）。metadata 只能在 `idle` 被改，之后冻结；因此进入
  `VerifiedPhases` 后名字集合与每个 observed hash 都保持绑定。

### 4.5 OnlyArchiveFilesRead（验证只读归档内的文件）

- `readNames` 只在验证动作里赋值：`VerifyRejectNoRead` 赋空集；另外三个动作的守卫
  都含 `MetaNamesSafe`，即 `meta.names` 全部在 `Names3`（配置名 + 未配置的普通
  文件名 `d3`）中，因此赋给 `readNames` 的集合是 `Names3` 的子集。`FileBytes` 对
  `Names3` 之外的名字返回归档外的 host 文件内容——只有去掉 `MetaNamesSafe` 的
  削弱变体才会把 `../host` 放进 `readNames`（§5）。

### 4.6 与 Go 实现的精化关系

模型动作与实现的对应见 §2 表。原子性假设：`Prepare` 对应一次
`vacuumInto` + `copyFileAtomicWithHash` 的数据库级步骤；`Promote` 对应一次
`os.Rename` + sidecar 清理 + 目录 fsync；`Rollback` 对应一次
`copyFileAtomic` + `os.Rename`（或删除）。真实实现没有跨数据库文件系统事务，
模型靠“动作可交错 + 失败后回滚”表达；安全不变量对交错顺序不敏感，因此可以用
数据库级集合抽象。

## 5. 反例与见证（检查器有效性验证）

在 `/tmp/formal-i16/<variant>/` 下复制新模型，每次只削弱一处，用同一份
`Backup.cfg` 运行 TLC；仓库中的模型文件没有被改动。组合 `Inv` 的违例退出码为
12（`Invariant Inv is violated`）；为定位具体子项，另用只含单条不变量的 cfg 复跑。

| 变体           | 破坏方式                                                                                 | TLC 结果（组合 `Inv`）                                                                                                                                                                                                                                         | 单独打开的子不变量                                                                                                                          |
| -------------- | ---------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------- |
| `binding`      | `Prepare` 去掉 `archive[n] = observed[n]` 守卫（拷贝不再比对验证时 hash）                | `261 generated / 189 distinct`，9 状态：`Init → VerifyAccept → Prepare(d1) → TamperArchive(d2) → Prepare(d2) → PrepareDone → Promote(d1) → Promote(d2) → PromoteDone`；终态 `live = [d1 \|-> "d1", d2 \|-> "junk"]`，`observed = [d1 \|-> "d1", d2 \|-> "d2"]` | `RestoredLiveIsVerified`                                                                                                                    |
| `noverify`     | `VerifyAccept` 去掉 `MetaFilesOK`（不比对 checksum、不检查 SQLite 可读）                 | `21 / 20`，3 状态：`Init → TamperArchive(d1) → VerifyAccept`；`observed[d1] = "junk"`                                                                                                                                                                          | `VerifiedArchivesBound`；只查 `RestoredLiveIsVerified` 时 `485 / 399`、9 状态到 success，`live = observed = [d1 \|-> "junk", d2 \|-> "d2"]` |
| `norollback`   | `PromoteFail` 直接进入 `phase = "failed"`（promotion 失败后不 rollback）                 | `154 / 110`，7 状态：`Init → VerifyAccept → Prepare×2 → PrepareDone → Promote(d1) → PromoteFail`；终态 `phase = "failed"`、`live[d1] = "d1"`、`startLive[d1] = "orig-d1"`、`promoted = {d1}`                                                                   | `AllOrNothing`                                                                                                                              |
| `hostile`      | `MetaNamesSafe == TRUE`（去掉 `validateDatabaseName`）                                   | `61 / 45`，3 状态：`Init → HostileMeta(d1) → VerifyRejectSet`；`readNames = {"d2", "../host"}`                                                                                                                                                                 | `OnlyArchiveFilesRead`                                                                                                                      |
| `noset`        | `MetaSetOK == TRUE`（去掉归档集合精确性检查）                                            | `52 / 42`，3 状态：`Init → ForeignMeta → VerifyAccept`，`meta.names = {d1, "d3"}` 仍被接受                                                                                                                                                                     | `VerifiedArchivesBound`；只查 `RestoredLiveIsVerified` 时 `427 / 340`、10 状态，`TamperArchive(d1)` + 元数据漏掉 d1 后把 `junk` 提升为 live |
| `rollbackfail` | 增加 `RollbackFail`：回滚步骤本身失败时直接进入 `failed`（边界见证，不是仓库模型的行为） | `170 / 124`，8 状态：`… → Promote(d1) → PromoteFail → RollbackFail`；终态 `phase = "failed"`、`live[d1] = "d1"`、`promoted = {d1}`                                                                                                                             | `AllOrNothing`（说明该不变量条件于回滚成功）                                                                                                |

三个“必须”的方向都在上表：失败后不回滚（`norollback`）、跳过校验（`noverify` /
`binding`）、逃逸名字（`hostile`）。另外两个变体验证相邻契约：归档集合精确性
（`noset`）与回滚失败边界（`rollbackfail`）。`rollbackfail` 的失败顺序取“第一次
回滚失败即停”，真实实现会继续尝试其余数据库；这是对残余风险的**悲观**抽象，足以
证明该路径不在保证范围内。

两个见证运行：

| 见证              | 做法                                                                  | TLC 结果                                                                                                                                                                                                                                |
| ----------------- | --------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `success-witness` | 加 `NoSuccess == phase /= "success"` 作为 `INVARIANT`，去掉组合 `Inv` | `Invariant NoSuccess is violated`；`167 / 122`；8 状态轨迹 `Init → VerifyAccept → Prepare×2 → PrepareDone → Promote×2 → PromoteDone`，终态 `live = [d1 \|-> "d1", d2 \|-> "d2"]`，`promoted = {d1, d2}`                                 |
| `coverage`        | 仓库模型副本上跑 `-coverage 1`                                        | 全部 19 个动作都被执行；关键动作计数：`Prepare 3:8`、`PrepareFail 16:16`、`Promote 12:16`、`PromoteFail 16:16`、`Rollback 20:24`、`RollbackDone 4:16`、`TamperArchive 15:50`、`HostileMeta 8:8`、`ForeignMeta 8:8`、`DuplicateMeta 4:8` |

`-coverage 1` 的原始摘录（在 `/tmp` 副本上运行，避免在仓库里留下统计文件）：

```text
<VerifyRejectNoRead ...>: 16:16
<VerifyRejectBadFile ...>: 15:15
<VerifyRejectSet ...>: 4:4
<VerifyAccept ...>: 1:1
<Prepare ...>: 3:8
<PrepareFail ...>: 16:16
<PrepareDone ...>: 4:4
<Promote ...>: 12:16
<PromoteFail ...>: 16:16
<PromoteDone ...>: 4:4
<Rollback ...>: 20:24
<RollbackDone ...>: 4:16
<TamperArchive ...>: 15:50
<CorruptTag ...>: 4:4
<BlessJunk ...>: 4:4
<CorruptBoth ...>: 4:4
<ForeignMeta ...>: 8:8
<DuplicateMeta ...>: 4:8
<HostileMeta ...>: 8:8
```

`PrepareFail`、`PromoteFail`、`RollbackDone` 与三个 metadata 篡改动作都不是空守卫；
失败与回滚路径确实在状态图里。

复现方式（变体文件在 `/tmp`，不提交）：

```bash
mkdir -p /tmp/formal-i16/binding
cp formal/tla/Backup.tla formal/tla/Backup.cfg /tmp/formal-i16/binding/
# 按上表改一处后：
cd /tmp/formal-i16/binding
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -config Backup.cfg Backup.tla
```

`binding` 删除 `Prepare` 里的 `/\ archive[n] = observed[n]`；`noverify` 删除
`VerifyAccept` 里的 `/\ MetaFilesOK`；`norollback` 把 `PromoteFail` 的
`phase' = "rollingback"` 改成 `phase' = "failed"` 并补 `staged' = NoStaged`；
`hostile` 把 `MetaNamesSafe` 定义改成 `TRUE`；`noset` 把 `MetaSetOK` 改成 `TRUE`；
`rollbackfail` 追加一个 `RollbackFail` 动作并加入 `Next`；`success-witness` 追加
`NoSuccess == phase /= "success"` 并把 cfg 的 `INVARIANT` 换成 `NoSuccess`。

## 6. 范围、假设与未覆盖

- **不是对 Go 代码的机械化证明。** TLA+ 模型是手工抽象，Go 实现没有被抽取或翻译
  验证；§2 给出每个动作对应的实现位置与原子性假设。TLC 在 2 个数据库上有界
  穷举，归纳论证负责任意数据库数，但论证本身是人工的。
- **有界常量。** cfg 取 2 个配置数据库：`d1` 已存在、`d2` 初始不存在，因此同时
  覆盖替换旧库与新建库两条 rollback 分支；归档名字宇宙含 1 个未配置普通名 `d3`
  与 1 个逃逸名 `../host`。更大的数据库数不会引入新的转移类型（每个库在
  `Prepare`/`Promote`/`Rollback` 中是同构副本），但没有逐个枚举。
- **回滚可靠性是环境假设（残余风险）。** 模型不建模 `rollbackRestore` 内部的
  `copyFileAtomic`/`os.Rename`/sidecar 删除失败。真实实现遇到这类失败会返回
  joined error 并保留 `.pre_restore` 归档，此时 live 可能混合代际，且最初不存在
  的数据库可能已经无法用旧内容恢复（没有 pre-restore 副本）。§5 的
  `rollbackfail` 见证证明撤销该假设会让 `AllOrNothing` 失效；这条风险没有消除，
  只是被明确记录。恢复现场依赖人工把 `.pre_restore` 归档重新 Verify/Restore。
- **文件系统与持久性未建模。** `os.Rename` 的原子性、文件与目录 fsync 的顺序、
  断电/崩溃（包括 rename 已发生但目录项未持久化的窗口）、磁盘写满、I/O 错误、
  Windows 上 `syncDirFn` 直接返回 nil 的差异都不在模型内。`Prepare`/`Promote`/
  `Rollback` 被当作原子步骤，这正是 `staged_durability_test.go`、
  `directory_sync_test.go`、`backup_permissions_unix_test.go` 等回归测试覆盖的
  层次，不能由本模型证明。
- **SQLite 细节未建模。** `VACUUM INTO` 是否包含全部已提交 WAL 帧、WAL/SHM/
  rollback journal sidecar 的删除、`sqlite_master` 至少一张表的判定、数据库文件
  的打开错误都被抽象成“内容 token / 可读 SQLite 集合”。`create_wal_property_test.go`
  与 `wal_snapshot_regression_test.go` 覆盖真实 SQLite 行为。
- **inode 别名与自恢复未建模。** `planRestore` 用 `os.SameFile` 拒绝归档文件与
  live 文件同 inode（硬链接、符号链接、`./` 拼写、符号链接目录），防止“从自己
  恢复到自己的 inode”这类静默自恢复。模型没有 inode 身份，因此这层保证由
  `restore_binding_property_test.go` 的 `TestRestoreRefusesGeneratedArchiveAliases` 覆盖；
  Create 侧“备份写进 live 文件”的别名由 `self_overwrite_property_test.go` 覆盖。
- **权限/符号链接/归档目录本身未建模。** `restrictBackupFile`/`restrictBackupDir`
  的 0600/0700、pre-restore 目录拒绝符号链接、归档目录被替换等路径不在模型内。
- **并发未建模。** `Restore` 是运维命令，代码没有跨调用的互斥；两个 Restore 并发
  运行、或恢复期间有进程写 live DB 的交错，模型没有证明。模型也把每个动作当成
  原子步骤，不建模 `SQLITE_BUSY`/busy_timeout 或 WAL 写锁。
- **`Create` 侧未建模。** I16 的输入“备份 metadata/checksums”在模型里被当作
  合法归档。`create.go` 的两阶段（snapshot-all → promote-all → metadata）与
  `create_recovery.go` 的崩溃恢复不在本模型内；它们由 `backup_test.go`、
  `create_recovery_test.go`、`create_wal_property_test.go` 覆盖。若要证明
  “Create 成功 ⇒ 归档可 Verify”，需要另建模型。
- **metadata 自校验不是签名。** 模型允许攻击者重算 metadata 的 `checksum`
  （`HostileMeta`/`BlessJunk`/`CorruptBoth`），因为该字段只检测损坏，不提供
  真实性。因此“篡改被拒”的精确含义是：任何与 metadata 不一致的归档字节被拒；
  一个完全自洽、包含可读 SQLite 数据库的恶意归档仍会被接受并恢复——这是备份
  语义，不是模型漏洞。归档来源的可信度不在 I16 范围内。
- **legacy metadata 未建模。** 模型假设每个数据库都有 per-database checksum
  （v1.55+ 归档）。旧归档缺 checksum 时 `verifyDatabaseFile` 仍会用观察到的 hash
  绑定 Restore 的拷贝，但这一支路没有在模型里单独建模。
- **空配置未建模。** `validateArchiveDatabaseSet` 在 `len(s.dbPaths) == 0` 时
  直接返回 nil，Restore 会创建一个空操作；模型假设至少一个配置数据库。
- **不做 liveness 声明。** 模型是单次恢复尝试的安全状态机，没有公平性、没有
  “恢复最终成功”的时序性质；任务不要求，也不声称。
- **不做认证性声明。** 模型不验证归档是否来自可信方、是否是最新备份；它只保证
  恢复到的是 Verify 通过的字节。

## 7. 门禁 10 验收

| 验收项                 | 证据                                                                                                                | 结论 |
| ---------------------- | ------------------------------------------------------------------------------------------------------------------- | ---- |
| I16 有模型与归纳论证   | `Backup.tla`：TLC 227 generated / 163 distinct；§4 五条安全不变量与 `AllOrNothing` 条件的归纳论证                   | 通过 |
| 成功 = 已验证字节      | `RestoredLiveIsVerified`；`binding` 反例（261/189）证明去掉拷贝绑定后不变量失效                                     | 通过 |
| 失败 = all-or-nothing  | `AllOrNothing`；`norollback` 反例（154/110）证明不 rollback 会留下混合代际；`rollbackfail` 见证条件性               | 通过 |
| 归档名字/checksum 绑定 | `VerifiedArchivesBound` + `OnlyArchiveFilesRead`；`hostile`（61/45）与 `noset`（52/42）反例分别抓逃逸名与缺集合检查 | 通过 |
| 验证失败不可提升       | `RejectedTouchesNothing` + `noverify`（21/20）反例；`Prepare` 守卫覆盖 TOCTOU                                       | 通过 |
| 反例机制有效           | 三个要求方向全部被 TLC 报违例（退出码 12），另有两个相邻契约变体与两个见证运行，计数见 §5                           | 通过 |
| 新检查进入可复跑门禁   | `just formal` 九个检查全绿、退出码 0、约 11s；`Backup.cfg` 与 `justfile` 已更新                                     | 通过 |
| 范围与未覆盖明确       | §6 逐条列出回滚失败、fsync/崩溃、SQLite/WAL、inode 别名、并发、Create 侧、legacy/空配置、metadata 非签名            | 通过 |
| 不改动他人范围         | 只改 `formal/`、`justfile`、本报告；没有改 Go 代码、其他质量文档或仓库历史；无 commit/push                          | 通过 |

**门禁 10 判定：通过。** I16 从“属性”提升为“模型证明（抽象）+ 属性/回归”，并
明确保留回滚失败、持久性、inode 别名与并发四类残余风险。模型文件、cfg、运行配方
已入库；`tla2tools.jar` 仍不入库，下载方式见
[formal/README.md](../../formal/README.md)。

## 8. 精确复跑命令

```bash
cd /workspace/aurora

# 九个模型（Backup 为第 9 个；Outbox 另含 PROPERTY Live）
TLA2TOOLS=/tmp/tla2tools.jar just formal

# 只跑 Backup
java -cp /tmp/tla2tools.jar tlc2.TLC \
  -deadlock -config formal/tla/Backup.cfg formal/tla/Backup.tla

# 动作覆盖（在副本上跑，避免在仓库里留下统计文件）
mkdir -p /tmp/formal-i16/coverage
cp formal/tla/Backup.tla formal/tla/Backup.cfg /tmp/formal-i16/coverage/
cd /tmp/formal-i16/coverage
java -cp /tmp/tla2tools.jar tlc2.TLC \
  -deadlock -coverage 1 -config Backup.cfg Backup.tla

# 反例/见证变体（各复制一份模型后改一处，见 §5）
for v in binding noverify norollback hostile noset rollbackfail success-witness; do
  mkdir -p "/tmp/formal-i16/$v"
  cp formal/tla/Backup.tla formal/tla/Backup.cfg "/tmp/formal-i16/$v/"
done
cd /tmp/formal-i16/binding
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -config Backup.cfg Backup.tla
```
