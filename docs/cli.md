# CLI 参考

`aurora` 是纯 CLI 二进制，不启动 HTTP 服务。所有模块共用同一个 SQLite
数据库（默认 `./data/aurora.db`，可用 `[db] path` 或 `$HOME/aurora.toml` 覆盖）。

```bash
aurora --help                     # 命令总览
aurora <module> --help            # 模块参数
aurora version                    # 版本、构建时间、Go 工具链
```

本文按命令分组，可直接跳到关心的一块：

- [Shell 补全](#shell-补全)
- [抽奖（VRF）](#抽奖vrf)
- [投票（Ed25519）](#投票ed25519)
- [NFT（Ed25519 签名）](#nfted25519-签名)
- [代币（FT）](#代币ft)
- [预言机](#预言机)
- [运维命令](#运维命令)
    - [账本](#账本)
    - [备份](#备份)
    - [自检](#自检)
    - [迁移](#迁移)
- [确认门](#确认门)
- [错误与退出码](#错误与退出码)
- [配置诊断](#配置诊断)
- [日志与文件权限](#日志与文件权限)
- [语言](#语言)
- [交互式界面](#交互式界面)

## Shell 补全

`aurora` 自带 Cobra 生成的补全脚本，按各 shell 的惯例加载即可：

```bash
source <(aurora completion bash)              # 当前会话
aurora completion bash > ~/.bash_completion   # 登录时加载（bash）
autoload -U compinit && compinit              # zsh：把 `aurora completion zsh` 的输出放进 fpath
```

补全覆盖子命令、flag 与已注册的枚举值（例如 `--type` 的合法取值）；脚本内容随命令
树自动更新，不需要仓库另存一份。`completion` 命令本身已本地化；四个子命令
（`bash`、`zsh`、`fish`、`powershell`）各自的 `--help` 长文由 Cobra 生成，保持英文
（描述的是脚本本身，不是 Aurora 的行为）。

读取与写入命令都支持 `--json`：输出**一个**文档（stdout 无横幅），字段与 REST
一致，可直接 `| jq`；文档里的字段值不随界面语言变化（例如 `version` 的 `name`
固定为 `Aurora`，表格标题才是翻译后的）。

`--json` 只改变**成功**时的输出。失败时 stdout 为空，原因写在 stderr 上
（`❌ Error: …`，见[错误与退出码](#错误与退出码)），退出码非零——没有一份
「错误 JSON」。脚本要以退出码为准，不要用「stdout 能否解析成 JSON」判断成败：
空 stdout 是失败，不是空结果；空结果仍是一份文档（例如 `{"data":null}`）。

字段一致不等于外层一致：`oracle source list` 打印裸数组，而 `GET
/api/v1/oracle/sources` 返回 `{"sources":[...]}`。这是 REST 侧有意保留的包装
（同一个模块的 `/oracle/query` 与 `/oracle/latest` 也包装成 `{"data":...}`），
CLI 侧按上表的「数组」处理；`blockchain blocks` 两侧都是分页对象。元素字段相同，
脚本先取外层键再按元素读。

| 命令                                                                                                                                                                         | 输出                                                                                                                                                         |
| ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| 列表：`lottery history`、`token list`、`token history`、`nft list`、`nft history`、`voting candidate list`、`voting voter list`、`voting session list`、`oracle source list` | 数组；空集合 `[]`                                                                                                                                            |
| 分页：`blockchain blocks`                                                                                                                                                    | `{"blocks","total","limit","offset"}`，与 `/blockchain/blocks` 同形；空账本是 `"blocks": []`（不是 `null`）                                                  |
| 单条读取：`lottery verify`、`token info`/`balance`/`allowance`、`nft get`、`oracle latest`、`voting results`                                                                 | 对应 REST 文档                                                                                                                                               |
| 读数页：`oracle data`                                                                                                                                                        | `{"data":[…]}`——它是一条数据源的一页读数，不是单条读取；空页是 `"data": []`                                                                                  |
| 创建：`lottery create`、`nft mint`、`voting candidate add`、`voting session create`                                                                                          | 创建结果，含 `id`                                                                                                                                            |
| 代币写：`token mint`/`transfer`/`approve`/`transfer-from`/`burn`                                                                                                             | 含 `id`、`block_height`、`timestamp`（unix 秒）                                                                                                              |
| 投票写：`voting vote`、`voting session start`/`end`                                                                                                                          | 投票回执 `{id,session_id,candidate_id,block_height}` / 会期文档（与列表同形）                                                                                |
| NFT 写：`nft transfer` / `nft burn`                                                                                                                                          | 操作记录 / `{"status":"burned"}`                                                                                                                             |
| `lottery export` / `import`                                                                                                                                                  | `{"path","exported"}` / `{"total","imported","rejected"}`                                                                                                    |
| 迁移：`migrate status`/`up`/`down`/`repair`                                                                                                                                  | `{"current","dirty","applied","pending"}`                                                                                                                    |
| 备份：`backup create`/`verify`/`restore`                                                                                                                                     | `{"dir",…}` / `{"path","status"}` / `{"path","status","undo"}`                                                                                               |
| 模板：`oracle template list`/`add`                                                                                                                                           | 模板数组 / 新数据源文档                                                                                                                                      |
| `lottery stats` / `lottery db-info`                                                                                                                                          | `{"total","db_path","latest_block"}`（无记录时省略 `latest_block`）/ `{"path","size_bytes","blocks"}`                                                        |
| `blockchain verify` / `version` / `doctor`                                                                                                                                   | `{"valid","length","head","first_broken_index"}` / `{"name","version","build_time","go_version"}` / `{"version","checks":[{"name","status","detail"}],"ok"}` |

`lottery import`、`lottery verify` 与 `blockchain verify` 一样：即使打印了文档，
只要有被拒或失败的项，退出码仍非 0，脚本先看 `$?` 再看字段。

链上有两个「块数」，四个命令各报其中一个，口径写在标签里：

- **审计记录数**（`height > 0`，不含创世块）：`blockchain blocks` 的
  `Audit records`、`lottery db-info` 的 `Audit records` 与 `{"blocks"}` 字段；
- **链长**（含创世块）：`blockchain verify` 的 `Blocks (including genesis)`、
  `doctor` 的 `ledger blocks including genesis`。

同一个库前两个报 1、后两个报 2 是正常的。标签写明「含创世块」就是为了避免把两者
当成一处数错，改口径时四处要一起改。

**没有 JSON 模式的命令**：`token create` 与 `voter register` 会打印一次性私钥，
`oracle source add`/`enable`/`disable`/`delete` 的响应可能带上游请求头（凭据），
`oracle fetch` 依赖真实网络、无法在离线测试里固定形状——这几类留在人读输出，
或改用 REST/`doctor`。`lottery reset` 也只有一个结论句（`✅ Database reset
complete!`），没有字段可给：它删掉的是记录本身，成功之后库里只剩「没有记录」这一
事实，要确认结果就再读一次 `lottery history` 或 `stats`。

脚本对这几条命令不要传 `--json`：不认识的 flag 会让命令在写入前就失败退出。

## 抽奖（VRF）

```bash
aurora lottery create -p "A,B,C,D" -s "seed" -c 3   # -c 默认取 lottery.defaultCount
aurora lottery history
aurora lottery history --limit 100 --offset 0
aurora lottery history --search beta   # 按 id/seed/参与者/中奖者过滤（存储层）
aurora lottery stats                 # 统计信息
aurora lottery verify <id或区块高度>  # 复验 VRF 证明与中奖者
aurora lottery verify <id 或 seed 子串> # 也支持子串匹配
aurora lottery export draws.json     # 原子写入（新文件 0600），空库导出 []
aurora lottery import draws.json     # 重复记录会被拒绝并逐条报告
aurora lottery db-info               # 数据库路径、占用（含 -wal/-shm）与区块数
aurora lottery reset --confirm       # 清空抽奖记录
```

`lottery verify` 的表格先给出结论（`✅ 抽奖记录已验证！`，老记录无可验证公钥时改用
确定性匹配的结论），再用 `🔍 校验项:` 列出这一结论依据的检查——`--json` 里对应
`checks` 数组与 `integrity_ok`/`proof_verified`。

人读输出的字段块按列对齐：同一块内所有值从同一列开始，例如

```text
   ID:           MTK
   Name:         MyToken
   Total Supply: 1000000
```

中文块同理，宽度按终端显示列计算（一个汉字或全角标点占两列），所以
`总供应量：` 与 `ID：` 后面的值仍然对齐。这一步只影响空白，标签与值的文本不变；
脚本应当读 `--json`，不要解析这些空格。

`aurora doctor` 的检查行在标签前多一个状态标记（`✔`/`▲`/`✖`），标记占单独一列，
后面的标签仍然对齐——否则报了警告的那一行会把值推后一列。`blockchain verify`
的结论块同样对齐。

`lottery import` 的文档读取上限为 64 MiB（桌面端的 File → Import 与拖放导入
走同一个读取函数），超限会在解析前直接报错，而不是先把整个文件读进内存。

`lottery history` 的 `--limit` 默认 0（列出 offset 之后的全部记录），大于 0
时只从存储层读取该页并打印本页数量与偏移；`--offset` 默认 0。两个参数都拒绝
负数。`--search`/`-s` 在 id、seed、参与者与中奖者上做不区分大小写的过滤，
与 API 的 `q` 是同一次存储层读取，分页也在命中集内；过滤未命中与「库里没有
记录」是两种不同的提示，带过滤时表头打印命中数（`Matches:`），不冒充整库总数。
每条记录按 `ID`、`Seed`、`Winners`、`Participants`、`Block Height`、`Timestamp`
分行打印；完整记录（含 VRF 证明与中奖地址）由 `--json` 提供。

`verify` 的解析顺序：精确 ID → 整数区块高度 → ID/seed 子串；多个子串命中时取
最新的一条。

以下任一情况判定为失败：记录没有中奖者、VRF 输出或证明不是合法 hex、中奖者与
输出不符、证明对不上存储公钥。失败时退出码非零且只打印一次原因；通过时才打印
`✅`。`--json` 模式结论一致：文档照常输出（字段 `integrity_ok`），退出码仍以
结论为准，脚本先看 `$?` 再看字段。

## 投票（Ed25519）

```bash
aurora voting candidate add -n "Name"              # -p 党派、-m 纲领均可省略
aurora voting candidate list --limit 100 --offset 0
aurora voting candidate list --search alice      # 按 id、名称、党派或纲领过滤
aurora voting voter register -n "Name"    # 打印密钥对
aurora voting voter list                  # 含是否曾经投过票
aurora voting voter list --limit 100 --offset 0
aurora voting voter list --search alice   # 按名称或公钥过滤
aurora voting session create -t "Title" -d "Desc" -c <cand-id> [-c <cand2>] \
  --start-time <t> --end-time <t>
aurora voting session list --limit 100 --offset 0
aurora voting session list --search draft  # 按 id、标题或状态过滤
aurora voting session start -s <session-id>
aurora voting vote -v <voter-pk> -c <candidate-id> -s <session-id> -k <priv-key>
aurora voting results -s <session-id>
aurora voting session end -s <session-id>
```

新建会期的状态是 `draft`，必须在时间窗内执行 `voting session start` 后才会
接收选票；`voting session end`、未知状态或时间窗之外都会拒绝投票，因此会期
生命周期不是可选的展示信息。每个会期每位选民只能投一票，但同一选民仍可在
后续会期投票；`voting voter list` 的状态是历史标记，不是当前会期资格。

`voting candidate list`、`voting voter list` 与 `voting session list` 的
`--limit` 默认 0（列出 offset 之后的全部记录），大于 0 时只从存储层读取该页
并打印本页数量与偏移；`--offset` 默认 0。三个命令都拒绝负数分页参数。

## NFT（Ed25519 签名）

```bash
aurora nft mint -n "MyNFT" -d "Description" -c "<creator-key>" \
  --image <url> -t <token-uri>          # image/token-uri 可选
aurora nft transfer --nft <id> --from <owner> --to <address> -k "<private-key>"
aurora nft get --nft <id>
aurora nft list                                         # 全部 NFT
aurora nft list --owner <pubkey>                        # 只看某个持有者
aurora nft list --search star                           # 按 id 或名称过滤（与 --owner 互斥）
aurora nft history --nft <id>
aurora nft history --nft <id> --limit 100 --offset 0
aurora nft burn --nft <id> --owner <owner> -k "<private-key>" --confirm
```

`nft history` 的 `--limit` 默认 0（列出 offset 之后的全部操作），大于 0 时只读
该页并打印本页数量与偏移；`--offset` 默认 0。已销毁 NFT 的审计链仍可翻页读取。

## 代币（FT）

```bash
aurora token create -n "MyToken" -s "SYMBOL" --supply 1000000 [-d 8]  # 打印 owner 密钥对
aurora token list
aurora token list --limit 100 --offset 0
aurora token list --search gold           # 按 id、名称或符号过滤
aurora token info -t <token-id>
aurora token mint -t <token-id> --to <address> --amount 100 -k "<private-key>"
aurora token transfer -t <token-id> --from <addr> --to <address> --amount 50 -k "<key>"
aurora token balance -t <token-id> --owner <address>
aurora token history -t <token-id> [--owner <address>] --limit 50 --offset 0
aurora token approve -t <token-id> --owner <addr> --spender <addr> --amount 100 -k "<key>"
aurora token allowance -t <token-id> --owner <addr> --spender <addr>
aurora token transfer-from -t <token-id> -o <owner> --to <addr> -a <amount> \
  -s <spender> -k "<spender-key>"
aurora token burn -t <token-id> --from <addr> --amount 10 -k "<key>" --confirm
```

`-d/--decimals` 默认 8，取值 0..127；显式传 `0` 会被尊重。
`token list` 的 `--limit` 默认 0（列出 offset 之后的全部记录），大于 0 时只
读取该页并打印本页数量与偏移；`--offset` 默认 0。`--search` 在存储层按 id、
名称或符号过滤，所以能找到不在当前页的代币；带过滤时表头改用「匹配」而不是
「总计」，避免把「没匹配上」说成「库里没有」。
`token history` 省略 `--owner` 时分页读取整个代币的转账流水；提供该参数时只
返回该账户发出或收到的转账。它的 `--limit` 默认 **50**（与其他列表的 0 不同：
流水按代币累计，通常只会越读越多），`--offset` 默认 0。

## 预言机

```bash
aurora oracle source list
aurora oracle source list --limit 100 --offset 0
aurora oracle source list --search weather   # 按 id、名称、类型或 URL 过滤
aurora oracle source add -n "btc" -u "https://api.example.com/price" \
  -t json -m GET -p "data.price" -i 60        # -t/-m/-p/-i 可选
aurora oracle source add -n "private" -u "https://api.example.com/private" \
  --headers '{"Authorization":"Bearer ...","X-API-Key":"..."}'
aurora oracle source enable --id <source-id>
aurora oracle source disable --id <source-id>
aurora oracle source delete --id <source-id> --confirm
aurora oracle template list
aurora oracle template add -t <template-name>
aurora oracle fetch -i <source-id>
aurora oracle data -i <source-id> --limit 10
aurora oracle latest -i <source-id>
```

`--method` 必须是 HTTP token；`--headers` 接受 JSON 对象，名称必须是 token，
值不能包含除 tab 外的控制字符。非法 JSON、CR/LF 或超过长度上限会在写入前
拒绝。`Host` 会覆盖实际请求的虚拟主机并在同源重定向中保留，跨源重定向则清除；
`Content-Length`、`Transfer-Encoding`、`Trailer` 以及仅大小写不同的重复头名
也会在写入前拒绝。`Proxy-Authorization` 等代理凭据和代理/逐跳头同样不写入
数据源；代理凭据应放在 `HTTP_PROXY`/`HTTPS_PROXY` 的 URL 中。`interval` 上限
30 天；越界会在写入前拒绝（更大的值会让调度器溢出成“永远到期”的抓取风暴）。
刷新间隔从一次成功抓取结束时开始计算；失败抓取从失败结束时按 1s、2s、4s……
指数退避，最长 5 分钟，慢请求不会吞掉退避窗口。

`User-Agent` 的显式空值表示不发送该头；只有省略时才会使用 Aurora 的默认标识。
`Accept` 只要配置了就保留（包括空值）；`Content-Type` 为空时仍补
`application/json`。

`oracle source list` 的 `--limit` 默认 0（列出 offset 之后的全部记录），大于
0 时只读取该页并打印本页数量与偏移；`--offset` 默认 0。`oracle data` 的
`--limit` 默认 **10**，只读取该源最近的这些读数，上限 100；`oracle latest` 没有
该选项，固定读最新一条。调度器不受该选项影响，仍会枚举全部数据源。

**`-l 0` 不都是「不限」**，两个历史类命令例外，它们的 `0` 与不传一样回落到默认值：

| 命令            | `-l 0` 的实际行为                     | 为什么                                                      |
| --------------- | ------------------------------------- | ----------------------------------------------------------- |
| `oracle data`   | 回落 10（上限 100）                   | 「最近的 0 条读数」不是有意义的请求，无上限会扫完整张读数表 |
| `token history` | 回落 50（上限 100，offset 上限 1000） | 流水按代币累计，通常越读越多，默认取最近一屏                |

其余列表（`lottery history`、`token list`、`nft history`、`voting * list`、
`oracle source list`、`blockchain blocks`）的 `-l 0` 表示列出全部。脚本若要「不分页」，
在这两个历史命令上不能传 0。

源还没有读数时，`oracle data` 打印 `📊 Oracle Data:` 与缩进的 `(none)`，
`oracle latest` 打印 `📈 Latest Data:` 与一句说明，不会只留一句无标题的
`No data found`——空结果是正常状态，不是错误，`--json` 仍是 `{"data":null}`。

## 运维命令

```bash
aurora doctor                # 配置/数据库/迁移/账本/outbox 一次自检（--json 可脚本化）
aurora backup create ./backups/backup-$(date +%Y%m%d)    # WAL 完整快照 + 元数据
aurora backup verify ./backups/backup-$(date +%Y%m%d)    # 校验内容哈希与表结构
aurora backup restore ./backups/backup-$(date +%Y%m%d) --confirm

aurora migrate status         # 当前 / 已应用 / 待应用
aurora migrate up             # 应用全部待迁移
aurora migrate up 2           # 应用接下来两步
aurora migrate down --confirm # 回滚一步
aurora migrate repair --confirm # 清除失败迁移留下的脏标记

aurora blockchain verify      # 校验本地区块链的哈希连续性
aurora blockchain blocks      # 审计记录（最新在前，排除创世块）
aurora blockchain blocks -l 50 -p 100
aurora blockchain blocks -s transfer   # 按记录文本或解码后的记录过滤（不区分大小写）
```

### 账本

`aurora blockchain verify` 打印区块数、头区块哈希前缀与校验结论，链无效时再给出
第一处断点的原因；退出码非 0。头前缀是与另一台机器对照时的锚点，`--json` 里是
完整的 64 位哈希，与 REST 的 `/api/v1/blockchain/verify` 和桌面 Blockchain 页是
同一份完整性报告。

`aurora blockchain blocks` 把每条载荷渲染成与桌面账本页相同的记录：`模块 · 动作 ·
对象`，后面跟可读事实（中奖者、参与者数、seed 等），认不出的载荷原样打印。记录的
词汇（模块、动作、事实标签）跟随界面语言，标点也跟随（中文用 `：`、`；` 与全角
括号）：中文下是 `抽奖 · A（中奖者：A；参与者：2；种子：seed-abc）`，模块与动作同名时
只写一次。事实的值是链上数据，不翻译。
`-l` 默认 20（`0` 表示全部），`-p` 按条目计偏移，`-s` 同时匹配存储文本、解码后的
句子与高度——查 `transfer` 或 `Winners` 都能命中，过滤时打印的是匹配条数。

可读句子只是阅读帮助：`--json` 里的 `payload` 始终是原始字节，审计时以它为准。
`blocks` 输出与 `/api/v1/blockchain/blocks` 相同的分页信封，stdout 只有这一个文档，
可直接交给 jq。

信封里的 `limit` 是**本次请求实际用的上限**，两种界面在取值为 0 时含义不同：
CLI 的 `-l 0` 表示「不限」，因此 `limit` 会是 `0`；REST 的 `limit=0`（或非法值）
按默认 20 处理，`limit` 会是 `20`。脚本若要判断「这一页是否被截断」，比较
`len(blocks)` 与 `limit` 时先排除 `limit == 0`（不限）这一种情况。

「还没有记录」「没有匹配」「这一页为空」是三种不同的提示，脚本可以按退出码
或文本区分：

- 还没有记录：`No module has written a record yet.` / `(none)` / `No tokens yet` /
  `No lottery records found`；
- 没有匹配：`No record matches "…".` / `No draw matches "…".`；
- 这一页为空：`No entries on this page; use --offset to reach earlier ones or drop
  --limit to list everything.`（分页命令在 `--limit`/`--offset` 下取不到行时用它，
  覆盖 `lottery history` 与投票的三个列表）。

第三种最容易与「命令静默失败」混淆，所以它一定带一句说明而不是只打印计数。

三者都排在标题行下面，缩进一级：标题行给出这一页或全库的记录数（`Total: 0`、
`Lotteries on this page: 0 (offset 0)`、`Matches: 0`），空提示说明为什么是 0。只
打印一句 `No tokens yet` 的做法已统一——那句话丢掉了计数，读的人和脚本都看不出
是库为空还是这一页为空。

同一个列表的标题在两种模式下都带计数：不给分页选项时是 `Total tokens: 3` 这类
全库计数，给了 `--limit`/`--offset` 时是 `Tokens on this page: 2 (offset 0)` 这类
本页计数。`blockchain blocks` 的两个数不同时都给：`Audit records on this page:
2 shown of 3`；一页装得下时只给总数 `Audit records: 3`。它的 `--limit` 默认 20，
所以小账本不给选项也是一页。只有冒号、没有数字的标题（曾经的 `Candidates:`、`Data Sources:`）已全部
去掉——那种写法读起来像小标题，空库和有记录时长得一样，要读完行数才知道是哪种。

`--offset` 单独出现也算分页：`voting candidate list --offset 9` 在非空库里取不到
行时给出「这一页为空」，而不是 `(none)`——后者说的是库里没有记录，与事实不符。
这条规则对每个带分页选项的列表都成立，包括 `token list`、`oracle source list`、
`nft history`：只要给了 `--limit` 或 `--offset`，空结果描述的是这一页，不是整个库。

### 备份

备份目录不能被指定为数据库自身所在目录（会把 live DB 覆盖成快照）；`backup create`
先写同目录临时文件再原子改名，失败不会破坏上一份可用备份。`db.path` 若使用磁盘型
SQLite `file:` URI，备份与恢复会先解码到真实文件路径；`:memory:` 或 `mode=memory`
数据库没有可备份的磁盘状态，会在创建输出目录前直接报错。

`backup restore` 会先把当前数据库快照成 `<备份目录>.pre_restore`，并写成可校验的
完整备份；恢复错了用 `aurora backup restore <备份目录>.pre_restore --confirm`
回滚，命令结束时会打印这条路径。

撤销快照**按源目录名占位，不按次数累积**：反复恢复同一个备份只会覆盖同一个
`.pre_restore`（实测连做 5 次，磁盘占用与目录数都不变）。只有沿着撤销链逐级回溯
——恢复 `bk.pre_restore`，再恢复 `bk.pre_restore.pre_restore`——才会一层层留下
快照，每层是一份完整数据库大小。不再需要那条链时，删掉对应的
`<备份目录>.pre_restore*` 目录即可，它们不是恢复路径的一部分。

`backup create` 的 `--json` 输出 `{"dir","size","checksum","schema_version"}`
（`dir` 是输出目录，里面固定是 `aurora.db` 与 `metadata.json`），`backup verify`
输出 `{"path","status":"verified"}`。

### 自检

`doctor` 按固定顺序检查五项：配置来源（配置文件权限放开到同组或其他用户可读时给出
警告并建议 `chmod 600`——它可能保存 `[api] key`）、数据库路径与占用、迁移版本、账本完整性
（含头区块高度与哈希前缀，便于在两台机器间对照）、审计 outbox 积压（有待投递事件时
同时给出最老一条已等待的时长——数量在繁忙节点上可能正常，只有这个时长持续增长才
说明补偿循环卡住）。`ok` 为通过（待执行迁移也属正常，详情里给出条数），`warn`
（待投递事件、读不到 `migrations/` 目录）不改变退出码，`fail`（账本断链、dirty
迁移）使退出码为非 0。表格标题带构建版本（`🩺 Doctor (0.0.1)`）；`--json` 输出
`{"version","checks":[{"name","status","detail"}],"ok":bool}`，`version` 让一份粘贴
同时说明构建与体检结果，`name` 是稳定的英文键
（`config`/`database`/`migrations`/`ledger`/`outbox`）。

### 迁移

迁移命令（`migrate status|up|down|repair`）都支持 `--json`，输出同一个状态文档
`{"current","dirty","applied","pending"}`——包括「已经是最新」「已到底部」
「本就干净」这些空操作路径。表格模式下 `migrate up`/`down` 在版本行之后列出本次
实际应用/回滚的版本（升序，如 `Applied: 5, 6, 7` 与 `Rolled back: 5, 6, 7`）；
无事可做时 `up` 省略该行、`down` 给出「没有可回滚的迁移」。

`[migrate] autoRun = true` 时，CLI 会在执行任何命令前先应用待执行迁移；REST 服务与
桌面窗口不跑迁移，它们的仓储在首次打开时自建所需表。

迁移失败时，记录的目标版本会被标记为 dirty，此后 `up` 与 `down` 都拒绝执行——
运行器无法判断半执行的 SQL 是否已提交，这是有意的安全选择。`migrate repair`
只清除这个标记，不撤销也不重跑失败的迁移；确认表结构后，再用 `up` / `down`
把版本推进或回退到正确位置。没有它时，唯一的出路是删库重建。

## 确认门

破坏性命令先确认再执行，与桌面端弹窗同一语义：

| 命令                              | 作用                   |
| --------------------------------- | ---------------------- |
| `token burn`                      | 永久销毁代币           |
| `nft burn`                        | 永久销毁 NFT           |
| `oracle source delete`            | 删除数据源及其调度条目 |
| `migrate down` / `migrate repair` | 回滚迁移 / 清除脏标记  |
| `backup restore`                  | 用备份覆盖当前数据库   |
| `lottery reset`                   | 清空抽奖记录           |

都接受 `-y` / `--confirm`。缺少确认时以非零退出码拒绝，脚本先看 `$?` 再看输出。

## 错误与退出码

失败时打印一行错误前缀：英文界面为 `❌ Error: ...`，中文界面为
`❌ 错误：...`，同时写结构化日志。退出码恒为非零。

stderr 上不一定只有这一行。`[log] path` 生效时日志写进该目录的 `aurora.log`，
没有配置日志路径时**日志回退到 stderr**，于是同一次失败会先出现一行
`ERR Application error error="..."` 再出现错误前缀——两行内容不同，前一行是日志。
使用了配置文件时还会多一行 `Using config file: ...`。脚本按前缀 `❌` 找那行错误，
不要假设 stderr 只有一行。

默认 SQLite 装配下，审计事件与 token 写入在同一事务提交：审计写失败会让整笔
操作回滚并打印普通错误前缀，命令可以安全重试，不会出现“已提交”警告。创建代币
（`token create`）也写一条不含 `block_height` 的 `token.create` 事件；`token history`
仍只显示转账。只有事件总线无法在操作事务内记录事件的兜底装配，才会在
“操作已提交、审计事件发布失败”时打印“已提交、请勿重试”的专用警告——此时重试
会造成第二次扣款或增发，这条警告优先于通用错误格式，退出码同样非零。

`lottery import`、`lottery verify` 与 `blockchain verify` 即使打印了完整文档，
只要有被拒或失败的项，退出码仍非零（见上文各节）。

## 配置诊断

- **显式 `--config` 缺失或语法错误直接中止**，不会静默回退到默认数据库。只有
  `$HOME` / `./config` 两处默认搜索都找不到配置时，才使用内置默认值。
- **全局 `--http-timeout` 覆盖 `[http] timeout`**，即 CLI 读取预言机数据源时的
  出站请求超时；接受 `30s`、`1m` 这样的时长，或直接写秒数 `10`。无法解析的值
  在命令执行前报错退出，不会静默退回默认的 10s。同一个键也作用于服务端的出站
  抓取，见 `config/aurora.toml`。
- **配置里的时长同样校验**：`[http] timeout`、`http.rateLimit.window`、
  `oracle.scheduler.checkInterval` 写成 `1am` 这类无法解析的值时，CLI 在命令
  执行前、`aurora-api` 在绑定端口前中止并指出具体键。`0s` 与负值不算错误，仍
  回退到默认值；但字符串形式不会绕过这条规则——`net/http` 会把非正的客户端
  超时当作完全不超时。
- **环境变量不是通用配置来源**：CLI 的设置来自 `--config`/自动发现的配置文件
  与内置默认值。`AURORA_API_KEY`、`AURORA_SERVER_HOST`、`AURORA_SERVER_PORT`
  由 `aurora-api` 与桌面端使用的 `config.Load` 显式绑定，CLI 不读它们；也不存在
  形如 `AURORA_LOG_LEVEL` 或 `HTTP.TIMEOUT` 的通用覆盖。语言环境变量
  （`LC_ALL`、`LANGUAGE`、`LC_MESSAGES`、`LANG`）只影响界面语言。

## 日志与文件权限

- `[log] level/path` 在命令执行前加载，默认写入 `./logs/aurora.log`。
- Unix-like 系统上，日志目录为 `0700`、文件为 `0600`；数据库目录同样以 `0700`
  创建，文件本身 `0600`。已存在的父目录保持原有权限，`MkdirAll` 只作用于新建
  层级。
- 日志文件不可用时，结构化回退日志写入 `stderr`，`stdout` 只保留命令结果。
- `[log] level` 无法解析时（例如写成 `warning`，合法值是 `warn`），启动时向
  `stderr` 警告并退回 `info`。
- 日志按追加写入，不做自动轮转；长期运行请用 logrotate、systemd-journald 等
  外部机制按大小或时间切分。

## 语言

所有输出遵循 `LC_ALL` → `LANGUAGE` → `LC_MESSAGES` → `LANG` 的优先级；全未设置
时才使用 `[i18n] locale`。

本地化范围包括 `aurora <cmd> --help`，以及命令结果中的字段名、分页偏移、状态、
操作类型和完整错误路径；必填/未知参数、位置参数数量、未知命令建议和未知帮助
主题同样跟随语言。

`[i18n] locale` 接受 `en`/`zh` 或对应的 BCP 47 标签（`zh-CN`、`zh-Hans` 为简体；
`zh-Hant`、`zh-TW`、`zh-HK` 为繁体）。

无法识别的文件系统、网络或数据库技术细节原样保留，避免翻译掩盖排障信息。

## 交互式界面

CLI 只提供命令。需要表单式操作时使用桌面端：它的原生窗口与 CLI 共用同一份
SQLite 数据库和 app 层实现，因此一条命令写入的记录在窗口里立即可见，反之亦然。
`aurora-api` 只提供 JSON 接口，没有静态页面。
