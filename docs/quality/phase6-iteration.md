# 阶段 6 迭代报告：全搜索面索引、I3/I14 形式化与属性补强

**日期：** 2026-12-11  
**起点：** `37c600f2`（阶段 5 迭代之后）  
**本轮提交：** 见第 9 节（全部本地，未推送）  
**关联：** [phase3-performance.md](phase3-performance.md) 第 5–6 节 ·
[phase5-iteration.md](phase5-iteration.md) 第 6 节 ·
[phase6-formal.md](phase6-formal.md) · [risk-register.md](risk-register.md)

## 1. 结论

1. **五个集合搜索全部切到 FTS5 trigram**：lottery、token、NFT、oracle、
   voting（会话/候选人/选民）。100k 行单匹配从 62–355ms 降到 0.49–1.58ms，
   **127–259x**；三字词 594–859x。10k 行只有 6–79x，是数据集规模决定的上限，
   没有把 100k 的数字冒充 10k。
2. **语义等价由 LIKE oracle 钉住，并修掉一个真实分歧**：FTS5 trigram 跳过
   NUL，`lower(col) LIKE` 在 NUL 处停止，索引路径会多返回行。所有索引候选现在
   都用原 LIKE 谓词重检，lottery 也同步补上；属性测试生成含 NUL 的字段，
   修复前可复现多返回，修复后逐项与 LIKE 一致。
3. **I3（授权额度）与 I14（篡改行拒绝加载）从“属性/回归”升级为模型证明
   （抽象）**：新增 `Allowance.tla`（19,683 distinct states）与
   `Integrity.tla`（124），七个 TLC 检查全绿；削弱钳位/跳过摘要校验的变体都被
   抓到。[phase6-formal.md](phase6-formal.md) 给出归纳论证与抽象边界。
4. **历史 Bug 映射闭环**：B111 复核为已有直接 CLI 回归（41 条替代回归、0 条
   间接）；另补两个 transfer-history 分页属性，`properties/` 现有 **37 个**
   属性测试函数。
5. **“删减一半”仍未达成，且本轮证据更强**：当前 Go 代码 146,984 行，其中生产
   代码 49,904 行（34%）；删除“一半代码”（73.5k 行）已经超过全部生产代码，
   只能靠删功能或删测试凑数。本轮没有删功能、没有删/弱化测试；生产代码净
   +239 行（索引实现与共享助手），重复分支被收敛为一个 `searchTable.where`。

## 2. 搜索索引：实现与语义

### 2.1 实现模式

每个表面一个 FTS5 trigram 虚表（`<table>_fts`），索引 `lower(col)` 文本；
`INSERT/UPDATE/DELETE` 三个触发器维护；迁移 000011（token/NFT）、000012
（oracle/voting）与仓库自举路径创建同一套对象并回填旧行。查询路径：

1. 短词（<3 rune）、空词、非法 UTF-8、NUL 词 → 直接 LIKE；
2. 其余词先探测最多 `maxFTSPageMatches=32` 个候选 rowid；
3. 候选不超过上限 → 用 `rowid IN (...)` 取页，并用原 LIKE 谓词重检；
4. 候选过密 → 回退原 LIKE 扫描（探测成本已支付，见 3.4）。

索引/扫描/重检的 WHERE 构造收敛在
`internal/infra/sqlite/search.go` 的 `searchTable.where`，五个仓库共用。

### 2.2 NUL 语义修正（本轮发现的真实分歧）

- 现象：存储文本 `ab\x00cd` 被 trigram 索引成 `abcd`，词 `abc` 命中；
  `lower(col) LIKE '%abc%'` 在 NUL 处停止，不命中。索引路径因此是 LIKE 的
  **超集**。
- 修正：候选统一用 LIKE 谓词重检；lottery 同步补上；每个表面加确定性回归
  （`Test*SearchDropsIndexFalsePositives`），lottery 的 oracle 字母表加入 NUL。
- 代价：单匹配查询多一次谓词求值（约 +36µs，已计入基准）。

## 3. 配对基准

环境：AMD EPYC 7742（128 vCPU）、linux/amd64、Go 1.27.4、CGO_ENABLED=0、
文件库 + WAL，共享机器（运行窗口 load 约 5–20；oracle/voting 复跑起点 11.42）。
同一 benchmark 内 FTS 与 raw LIKE 使用同一 DB、同一查询词、同一 limit/offset，
因此比值不受机器绝对性能影响；跨日绝对数不可直接比较。

### 3.1 lottery（10k/100k，limit 20）

| 数据集 | 词             | 旧 LIKE |  现 FTS |             倍数 |
| ------ | -------------- | ------: | ------: | ---------------: |
| 10k    | `0005000`      |  35.2ms | 0.622ms |        **56.6x** |
| 10k    | `seed`（密集） | 0.336ms | 0.511ms | 0.66x（+0.18ms） |
| 100k   | `0005000`      | 355.6ms | 1.583ms |       **224.7x** |

旧 LIKE 数取自阶段 5 同机配对记录；现 FTS 含 LIKE 重检，比阶段 5 的
0.565ms 慢约 8.8%（0.622ms），换来与 LIKE 的严格等价。

### 3.2 token / NFT（10k/100k，limit 20）

| 表面  | 词型      | 10k FTS / LIKE    | 10k 倍数 | 100k FTS / LIKE    | 100k 倍数 |
| ----- | --------- | ----------------- | -------: | ------------------ | --------: |
| token | 单匹配 id | 0.771ms / 12.67ms |    16.4x | 0.564ms / 146.17ms |  **259x** |
| token | 名称      | 0.381ms / 11.72ms |    30.8x | 0.460ms / 136.51ms |  **297x** |
| token | 三字词    | 0.166ms / 12.17ms |    73.1x | 0.181ms / 134.36ms |  **744x** |
| NFT   | 单匹配 id | 0.986ms / 5.90ms  |     6.0x | 0.490ms / 62.08ms  |  **127x** |
| NFT   | 名称      | 0.451ms / 5.57ms  |    12.3x | 0.385ms / 59.69ms  |  **155x** |
| NFT   | 三字词    | 0.164ms / 5.61ms  |    34.1x | 0.153ms / 58.73ms  |  **383x** |

### 3.3 oracle / voting（100k，limit 20；10k 见 3.5）

| 表面       | 单匹配 | 名称 | 三字词 |
| ---------- | -----: | ---: | -----: |
| oracle     |   295x | 334x |   859x |
| sessions   |   224x | 281x |   723x |
| candidates |   268x | 327x |   794x |
| voters     |   163x | 215x |   594x |

### 3.4 密集词：有界回退，不是免费

探测 33 个候选后回退 LIKE，绝对成本 0.2–0.5ms，但相对原 LIKE 更慢：

| 表面       | FTS（含探测+回退） | raw LIKE |  比值 |
| ---------- | -----------------: | -------: | ----: |
| token      |            0.365ms |  0.126ms | 0.35x |
| NFT        |            0.373ms |  0.105ms | 0.28x |
| oracle     |            0.358ms |  0.141ms | 0.39x |
| sessions   |            0.586ms |  0.129ms | 0.22x |
| candidates |            0.632ms |  0.137ms | 0.22x |
| voters     |            0.385ms |  0.099ms | 0.26x |

这些词在 100k 数据下也是亚毫秒级；是否值得为零点几毫秒引入索引统计/两阶段
决策，留作后续评审，不在本轮隐藏或调参掩盖。

### 3.5 结论边界

- **100x 只在足够大的数据集与选择性词上成立**：100k 单匹配 127–259x、三字词
  383–859x；10k 为 6–79x。
- FTS 成本近似常数（0.15–1.6ms），LIKE 随行数线性增长，所以倍数由数据规模
  决定；不能把 100k 的倍数写成 10k 的性质。
- 密集词回退是刻意设计，代价已量化；不宣称“所有查询都更快”。

## 4. 形式化：I3 与 I14

详见 [phase6-formal.md](phase6-formal.md)。摘要：

- `Allowance.tla`：Approve 覆盖写、Increase/Decrease 的 `MIN/MAX` 饱和、
  TransferFrom 条件扣减；`Inv = TypeOK ∧ NonNegative ∧ WithinMax`，TLC
  1,240,030 generated / **19,683 distinct**，无违例。
- `Integrity.tla`：持久化行、摘要与启动重载；`LoadAccept` 只发布
  `Verified(disk)`，`Tamper` 保留旧摘要且不能被修复，`LoadedVerified` 与
  `RejectedIsCorrupt` 成立；389 generated / **124 distinct**。
- 七个模型（原五个 + 新两个）一次 `just formal` 全绿；三个削弱变体分别以
  -1 额度、超上限额度、未校验摘要的 LoadAccept 被 TLC 报违例。
- 抽象边界：摘要为 `<<height,prev,data>>` 单射编码、假设无碰撞；不建模真实
  SHA-256/PoW、IO/崩溃、锁等待与 liveness；`VerifyIntegrity` 无外部锚点，
  重算摘要并重写一致尾部的攻击不在检测范围。

## 5. 属性测试与历史 Bug 映射

- `properties/token_history_paging_property_test.go`：
    - 属主过滤的 transfer history 必须被任意页大小精确划分（全量读为 oracle，
      无重无漏，事件必须涉及该 owner，收发两侧都算）；
    - 在真实 `events` 表注入畸形审计行后，分页仍必须恰好覆盖可读流（B077）。
    - 各 100 组生成输入；两个测试均通过 race。
- B111 复核：`TestTokenHistory_HappyPath` 是 fix 26f8caaf 同提交的直接 CLI
  回归（create→mint→transfer 后 `token history` 报告 1 行 50）；此前映射为
  “间接”是分类错误，已更正为 41 条替代回归、0 条间接。
- 存储层 LIKE oracle 属性测试：lottery / token / NFT / oracle 来源 /
  voting 三个表面各至少一个，另加维护、回填、NUL、密集词、分页测试。
- `properties/` 现有 **37** 个测试函数（阶段 1 的 32 + 阶段 3 的 2 +
  阶段 5 的 1 + 本轮 2），默认 100 组生成输入。

## 6. 重构与“删减一半”复核

- 重复收敛：五个仓库原先各写一份“探测→回退→重检”块，本轮收敛为
  `searchTable.where`；新增的索引 SQL 由 `ensureFTSTable` 统一生成，迁移文件
  与自举路径必须保持一致（测试锁定）。
- 规模：当前 Go 代码 146,984 行 = 生产 49,904 + 测试 97,080；比基线
  `44aba9f6` 生产净 +239 行（+676/−437），测试 +7,865 行（新增属性/回归，
  没有删除或弱化）。
- “删除一半代码”按总代码量需要 73.5k 行，**超过全部生产代码 49.9k**；按生产
  代码需要 ~25k 行。上一轮已把有证据的死代码上限（~393 行）删完，本轮没有
  发现新的可安全批量删除项；再往下只能删表示层/模块/功能，与“不破坏功能”
  冲突。该目标仍以阻塞证据保持“未达成”，不用删测试凑比例。

## 7. 门禁

| 检查                    | 结果                                                         |
| ----------------------- | ------------------------------------------------------------ |
| `just verify`           | **通过**，退出码 0，2m32s（check/test/lint/覆盖率/桌面全套） |
| 根 `just race`          | **通过**，2m25s（properties 140.5s、repocheck 21.0s 等）     |
| `just formal`（7 模型） | **通过**，退出码 0，7× `No error has been found.`            |
| 迁移                    | 000011/000012 up/down/up + 自举库接受 + 旧库回填，全部通过   |
| 覆盖率底线              | 根 13 包 ≥80%；桌面 deskapp 86.2% / nativeui 95.6% ≥70%      |
| lint / 格式             | 根与桌面 `golangci-lint` 0 issues；gofmt/goimports 无差异    |
| 搜索语义                | 6 个 LIKE oracle 属性测试逐项一致；NUL 确定性回归通过        |
| 基准                    | 配对 FTS/LIKE 见第 3 节；原始值保留在命令输出与本文          |

复跑命令：

```bash
cd /workspace/aurora
CGO_ENABLED=0 go test ./internal/infra/sqlite/ ./internal/infra/migrate/ -count=1
CGO_ENABLED=0 go test ./bench -run '^$' -bench 'SearchIndex' -benchtime=300ms -count=1
CGO_ENABLED=0 go test ./bench -run '^$' -bench 'OracleVotingSearchIndex' -benchtime=300ms -count=1
TLA2TOOLS=/tmp/tla2tools.jar just formal
just verify
just race
```

## 8. 未完成与残留风险

- **10k 单匹配未达 100x**（6–79x）：倍数随数据规模增长，100k 才到 127–259x；
  没有用小数据集结果冒充。
- **密集词比 LIKE 慢 2.5–4.6x**（绝对 +0.2–0.5ms）：有界探测 + 回退的已知
  代价；未用缓存或跳过探测去掩盖。
- **FTS 写放大未单独基准**：每条记录多一份索引文本与触发器维护；批量 import
  的代价仍列为后续项（[risk-register.md](risk-register.md) R14）。
- **全量桌面 race 未在本轮重跑**：本轮只改根模块存储层；阶段 5 的窗口 race
  仍有效。**阶段 7 已补跑全量 desktop-race（nativeui 978.8s，exit 0）**，见
  [phase7-iteration.md](phase7-iteration.md) 第 5 节。
- **形式化模型与实现漂移**：模型是手工抽象；改额度原语或 `VerifyIntegrity`
  时必须同步模型与映射表。
- **B003/B048/B099**：阶段 5 已补回归，不再是缺口；B111 已更正为直接回归。

## 9. 本轮提交（本地，未推送）

| 提交       | 内容                                                         |
| ---------- | ------------------------------------------------------------ |
| `8c3fb8e6` | 抽取共享 trigram 搜索助手（lottery 原语迁移）                |
| `c89539dd` | B111 映射更正（直接 CLI 回归）                               |
| `5d16c612` | transfer-history 分页与损坏行属性测试                        |
| `981bcf58` | I3/I14 TLA+ 模型 + `just formal` + phase6-formal 报告        |
| `2d726fff` | token/NFT FTS 索引 + LIKE 重检 + 迁移 000011 + 10k/100k 基准 |
| `0eb9e470` | lottery NUL 搜索误报回归                                     |
| `bb7cd8c3` | oracle/voting FTS 索引 + 迁移 000012 + 10k/100k 基准         |
| 本文件     | 阶段 6 迭代报告与最终报告/风险表更新                         |

全部提交在 `main` 上、各自可独立回滚；按仓库约定不执行 `git push`。
