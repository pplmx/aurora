# 阶段 13：I17 SSRF 策略的形式化建模

**日期：** 2026-12-11  
**基线：** `24e627b8`（main；本轮只改 `formal/`、`justfile` 与本文档，未提交）  
**工具：** TLA+ / TLC 2.19（`tla2tools.jar` v1.7.4，Java 27.0.1.1）  
**模型目录：** [formal/](../../formal/README.md)  
**输入不变量：** [phase1-properties.md](phase1-properties.md) 的 I17  
**实现来源：** `internal/netguard/{blocked,host}.go`、`internal/domain/oracle/service.go`、`internal/app/oracleapp/usecase.go`、`internal/infra/http/{fetcher,transport}.go`、`properties/fetch_ssrf_property_test.go`  
**运行：** `TLA2TOOLS=/path/to/tla2tools.jar just formal`

## 1. 结论

1. **I17 有了第 12 个 TLA+ 模型。** 新增
   [formal/tla/SSRF.tla](../../formal/tla/SSRF.tla) 与
   [SSRF.cfg](../../formal/tla/SSRF.cfg)，把 SSRF 策略的四个执行层
   （保存校验、取回重校验、逐跳重定向校验、拨号地址守卫）以及 trusted-proxy
   例外建成一个状态机；`just formal` 现在依次运行十二个检查。
2. **TLC 结果：** SSRF 模型 1 个初始状态、**38,293 generated / 5,484 distinct
   states**、深度 14；`TLA2TOOLS=/tmp/tla2tools.jar just formal` 的 12 个检查
   全部输出 `Model checking completed. No error has been found.`，退出码 0
   （2026-12-11 22:22:17–22:22:31 +08:00，约 14s）。其余 11 个模型的计数与
   阶段 12 报告逐项一致，本轮未修改它们的 `.tla`/`.cfg`。
3. **I17 从“属性（地址类）+ 回归（URL 类）”升级为“有界模型 + 属性 + 回归”。**
   模型检查的是四层各自拒绝 blocked 地址、存储 URL 被改后取回仍重校验、
   逐跳重定向先校验后请求、拨号守卫在 DNS rebinding 下仍拒绝，以及
   trusted-proxy 例外只拨 operator 配置的代理端点。
4. **没有发现模型与 Go 实现的矛盾。** 实现的分层与模型一一对应（§2.3）；
   `hostBlocked` 在保存/取回层对**无法解析的名字**放行（不可达不是 SSRF 通道），
   而 `HostBlocked` 在重定向层、`ValidateDialAddress` 在拨号层对同一情况
   fail closed——这个差异在模型里显式分成 `SaveOK` 与 `RedirectOK`，没有被
   抹平成“所有层都 fail closed”（§3.3）。
5. **反例机制有效。** 在 `/tmp` 副本上做了 6 个“故意破坏”的变体：跳过保存
   校验、跳过取回重校验、跳过逐跳重定向校验、跳过拨号守卫、trusted proxy 例外
   放行任意地址、把 `FetchOK` 弱化为恒真。全部被 TLC 以退出码 12 抓到
   （3 到 722 generated states 不等），轨迹与计数见 §5；另有两个 fail-closed
   专项运行和 1 个“代理例外放行 private 地址”的见证运行。
6. **动作不是空守卫。** `-coverage 1` 显示 `AddSource`、`EditStoredURL`、
   `StartFetch`、`DialDirect`、`DialProxy`、`Respond`、`RedirectTo`、`Reset`
   都执行过（§5.3）。
7. **模型不是对 Go 代码的机械化证明。** 它是手工抽象 + TLC 在有限常量上的
   穷举 + 人工归纳论证（§4）；DNS 多答案/缓存、真实 CIDR、重定向头作用域、
   代理自身出口策略等边界见 §6。I17 之外的 I19–I23 仍是属性/回归覆盖（§7）。

## 2. 模型、结果与映射

### 2.1 十二个检查

`TLA2TOOLS=/tmp/tla2tools.jar just formal` 一次完整运行（2026-12-11 22:22:17
起，退出码 0，12 条 `Model checking completed. No error has been found.`）。
前 11 个模型的 generated/distinct 与阶段 12 报告一致：

| 模型            | 常量（cfg）                                                 | TLC 结果（generated / distinct states） | 对应实现                                                                                     |
| --------------- | ----------------------------------------------------------- | --------------------------------------: | -------------------------------------------------------------------------------------------- |
| `Token.tla`     | 3 账户、初始 3、上限 6、单次 <= 2                           |                           1366 / **84** | `domain/token/service_{mint,transfer,burn}.go`、`sqlite/token_balances.go`                   |
| `Create.tla`    | 2 个 token id、2 个 owner、上限 3、单次 <= 2（8 次尝试）    |                       69441 / **15376** | `domain/token/service_queries.go CreateToken`、`infra/sqlite/token.go SaveToken`             |
| `Nonce.tla`     | 2 身份、每身份 3 次 claim                                   |                             25 / **16** | `infra/events/replay.go ClaimNextNonce`（SQLite UPSERT）                                     |
| `Voting.tla`    | 2 voter、2 candidate、2 session                             |                           837 / **361** | `app/votingapp/castvote.go`、`sqlite/voting.go` claims、`results.go`                         |
| `Ledger.tla`    | 2 种 payload、最多 3 块                                     |                             15 / **15** | `infra/blockchain/block.go appendBlock`、`load.go`、`VerifyIntegrity`                        |
| `NFT.tla`       | 2 NFT、3 actor、操作上限 4                                  |                           953 / **289** | `domain/nft/service.go`、`sqlite/nft.go`                                                     |
| `Allowance.tla` | 3 actor、额度上限 2、金额上限 2                             |                     1240030 / **19683** | `domain/token/service_approve.go`、`service_transfer.go`、`sqlite/token_approvals.go`        |
| `Integrity.tla` | 2 种 payload、最多 3 行（含 height 0）                      |                           389 / **124** | `infra/blockchain/load.go`（reload + fail-closed）、`chain_verify.go VerifyIntegrity`        |
| `Outbox.tla`    | 3 个事件/操作、2 种捕获模式（2 个初始状态）                 |                          **3065 / 820** | `infra/events/{transaction_bus,event_store,handlers,outbox}.go`；`domain/token/service_*.go` |
| `Backup.tla`    | 2 个配置数据库（其中 1 个初始不存在）、归档内外各 1 个名字  |                           227 / **163** | `infra/backup/{restore,verify,service,files}.go`                                             |
| `Oracle.tla`    | 3 条 reading、2 个 timestamp                                |                         2553 / **1009** | `infra/sqlite/oracle.go SaveData / GetLatestData / GetDataBySource`                          |
| `SSRF.tla`      | 6 个抽象 URL、4 个地址 + `noAddr`、1 个 trusted proxy、3 跳 |                        38293 / **5484** | `internal/netguard`、`domain/oracle`、`app/oracleapp`、`infra/http` 的 redirect/dial 路径    |

`Outbox.cfg` 仍同时检查 `INVARIANT Inv` 与 `PROPERTY Live`；其余 11 个 cfg 只
检查 `INVARIANT Inv`。复跑命令见 §9。

### 2.2 SSRF 的抽象对象

真实 `internal/netguard/blocked.go` 的 30 条 CIDR 前缀在这里只保留地址类别，
不逐个枚举（真实范围由 `TestIsBlockedIP` 等单元测试锁定）：

| 抽象                       | 代表值 / 含义                                                                                 |
| -------------------------- | --------------------------------------------------------------------------------------------- |
| `uPub`（public literal）   | 公网 IP 字面量（如 `8.8.8.8`），解析结果固定为 `aPub`                                         |
| `uPriv`（private literal） | loopback / RFC1918 / link-local / metadata 字面量，固定为 `aPriv`                             |
| `uTrans`（translation）    | NAT64 / 6to4 / IPv4-compatible 等翻译形式，固定为 `aTrans`                                    |
| `uFlip`（flippable name）  | 主机名；每次查询可能返回 `aPub`、`aPriv`、`aTrans` 之一或失败，两次不同答案即 rebinding       |
| `uDead`（dead name）       | 查询无答案的名字；保存/取回层放行，重定向层拒绝，拨号层不会建立 socket                        |
| `uBad`（refused URL）      | 被 parser/scheme 检查拒绝的 URL（malformed、缺 scheme、非 http(s)）；所有层都拒绝             |
| `aPub`                     | 允许的公网地址                                                                                |
| `aPriv`                    | loopback/RFC1918/link-local 等 private 类，blocked                                            |
| `aTrans`                   | NAT64/6to4/兼容地址等 translation 类，blocked                                                 |
| `aProxy`                   | operator 配置的 trusted proxy 端点（本身通常也在 blocked 空间）；直接拨号会拒绝，代理路径放行 |
| `noAddr`                   | 查询失败/无法解析的哨兵；不会作为 direct dial 的目标                                          |

`BlockedAddrs = {aPriv, aTrans, aProxy}`，`TrustedProxies = {aProxy}`；
`MaxHops = 3` 表示初始请求 + 最多 2 次重定向。`SSRF.cfg` 用 TLC 常量给出这些
集合，`AddSource`/`EditStoredURL`/`StartFetch`/`RedirectTo`/`DialDirect` 的守卫
都在模型里显式可见。

### 2.3 动作与实现映射

| 模型动作 / 谓词             | 实现位置                                                                                                                                                                                                        | 语义与原子性假设                                                                                             |
| --------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------ |
| `AddSource` / `SaveOK`      | `oracle.Service.AddSource`（`service.go:299`）→ `validateSourceURL`（`:122`）→ `hostBlocked`（`:84`）→ `netguard.IsBlockedIP`（`blocked.go:77`）                                                                | 保存前同步校验：malformed、blocked 字面量、解析到 blocked 的名字拒绝；无法解析的名字放行。拒绝不写 store     |
| `EditStoredURL`             | 直接 repository/SQL 写入（`SaveSource`/`UpdateSource` 或测试里的手工覆盖）；不经过 domain 校验                                                                                                                  | 建模“源保存后被改 URL”的 TOCTOU；模型不声称数据库自身会拒绝 blocked URL                                      |
| `StartFetch` / `FetchOK`    | `oracleapp.FetchDataUseCase.executeWithChain`（`usecase.go:107`）→ `oracle.ValidateSourceURL`（`:129`）→ 才调用 fetcher                                                                                         | 每次取回先重校验 store 里的 URL；失败返回 `ErrInvalidSource` 且 fetcher 不会被调用（属性测试计数为 0）       |
| `RedirectTo` / `RedirectOK` | `checkRedirectAllowed`（`fetcher.go:79`）：scheme 检查 → `netguard.HostBlocked`（`host.go:99`）；解析错误包装成 `ErrBlockedDestination`                                                                         | 每个 redirect hop 在下一个请求前校验；拒绝即中止整个 fetch                                                   |
| `DialDirect` / `DialOK`     | `checkDialDestination`（`fetcher.go:67`）→ `netguard.ValidateDialAddress`（`host.go:73`），挂在 `net.Dialer.ControlContext` 上                                                                                  | net/http 在 URL 校验之后再次解析，拨号守卫看具体 `host:port`；unparseable 地址 fail closed                   |
| `DialProxy`                 | `securityTransport.RoundTrip` 注入 `proxyDialState`（`transport.go:90`–`:94`）；transport 的 Proxy 包装在选中 operator 代理时置 `proxied`（`transport.go:46`–`:56`）；`checkDialDestination` 看到后跳过地址校验 | 例外只改变“拨号目标是代理”；代理地址来自 transport 配置，不由请求 URL 选择；URL 层校验在代理路径上仍然先执行 |
| `Respond` / `Reset`         | 2xx 响应结束 / 下一次 fetch（测试与重试循环）                                                                                                                                                                   | 不建模响应体、状态码、重试退避                                                                               |

## 3. I17 的精确状态

### 3.1 升级前后

| 项目     | 阶段 1 / 阶段 11 时点                          | 本轮之后                                                                                                    |
| -------- | ---------------------------------------------- | ----------------------------------------------------------------------------------------------------------- |
| I17 陈述 | 私网/保留/翻译地址在保存、重定向、拨号时都被拒 | 同左，另明确取回重校验、存储 URL 变更、trusted-proxy 例外与 fail-closed 边界                                |
| 覆盖方式 | 属性（地址类）+ 回归（URL 类）                 | **模型（抽象）+ 属性 + 回归**                                                                               |
| 证据     | `netguard` 属性测试 + fetcher 回归（阶段 6/7） | `SSRF.tla`/`SSRF.cfg`：38,293 generated / 5,484 distinct；§5 六个变体；原有 `netguard`/fetcher 测试继续保留 |
| 结论强度 | 具体实现路径的测试覆盖                         | 四层路径的有界穷举 + 人工归纳；**不**代替真实 CIDR、DNS 多答案与代理出口策略的测试                          |

### 3.2 分层口径

| 层            | 精确陈述                                                                                                                                                     | 模型动作 / 不变量                                                                                | 现有测试（不完全列举）                                                                                                                                                                                   |
| ------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 保存          | malformed URL、blocked 字面量、解析到 blocked 地址的名字被拒；无法解析的名字放行（不可达）；拒绝时不写 store                                                 | `AddSource`、`SaveOK`；`SavedOnlyAllowed`                                                        | `TestAddSource_URLValidation`、`TestTheBlockedAddressIsNamedInTheError`                                                                                                                                  |
| 取回          | 每次取回对 store 里的 URL 重新应用同一套 domain 校验，且发生在调用 fetcher 之前；保存后改 URL/旧记录/rebinding 都不能跳过它                                  | `StartFetch`、`FetchOK`；`SourceFetchValidated`、`ChainStartsAtSnapshot`                         | `TestValidateSourceURL_FetchTimeContract`、`TestFetchRevalidatesSourceURLAgainstSSRF`（属性；断言 fetcher 调用 0 次）                                                                                    |
| 重定向        | 每个 hop 在下一个请求前校验：非 http(s)/malformed、解析失败、blocked 答案都拒绝；`MaxRedirects = 10` 的链长上限另由实现保证，模型用 `MaxHops = 3` 表示有界链 | `RedirectTo`、`RedirectOK`；`RedirectHopsValidated`、`NoUnknownRedirect`、`NoMalformedRequested` | `TestCheckRedirectAllowed`、`TestCheckRedirectAllowed_CapsChain`、`TestFetcher_RedirectToPrivateIPBlocked`、`TestFetcher_RedirectToLocalhostBlocked`、`TestFetcher_RedirectToUnresolvableHostBlocked` 等 |
| 拨号          | URL 层校验之后，net/http 再次解析；dial guard 看具体地址，public → private 的 rebinding 仍被拒；unparseable 地址 fail closed                                 | `DialDirect`、`DialOK`；`NoDirectDialToBlocked`、`DirectDialsParsed`                             | `TestIsBlockedIP`、`TestValidateDialAddress`、`TestFetcherConstructorsInstallDialGuard`、`TestNewFetcher_DialContextBlocksPrivateDestination`                                                            |
| trusted proxy | transport 选中 operator 配置的代理时，例外只跳过“代理端点地址”的检查；请求 URL/redirect 仍走 URL 层校验；例外不能把任意客户端可选地址变成拨号目标            | `DialProxy`；`ProxyDialsTrusted`                                                                 | `TestCheckDialDestination_AllowsTrustedProxyEndpoint`、`TestNewSecurityTransportFromTracksConfiguredProxy`                                                                                               |

补充两个实现事实：

- 保存与取回共用 `oracle.ValidateSourceURL`（`validateSourceURL` 的导出形式）；
  取回路径在 `internal/app/oracleapp/usecase.go` 的 `executeWithChain` 里，
  先于 fetcher 调用执行，因此“store 被改成 blocked URL”在请求发出前失败，
  并沿用 `oracle.ErrInvalidSource`（REST 映射 400 `INVALID_SOURCE`）。
- `checkRedirectAllowed` 是自定义 `CheckRedirect`，替换了 net/http 默认回调，
  所以十跳上限必须由它自己执行；模型没有重复建模这个数字上限，只建模每个
  hop 的目的地策略（§6）。

### 3.3 fail-closed 的精确边界

| 输入                                   | 保存 / 取回（`SaveOK`、`FetchOK`）                                       | 重定向（`RedirectOK`）                                | 拨号（`DialOK` / `ValidateDialAddress`）                    |
| -------------------------------------- | ------------------------------------------------------------------------ | ----------------------------------------------------- | ----------------------------------------------------------- |
| malformed / 非 http(s) URL             | 拒绝                                                                     | 拒绝                                                  | 不会到达（请求前已拒绝）                                    |
| blocked 字面量（private/translation）  | 拒绝                                                                     | 拒绝                                                  | 拒绝                                                        |
| 名字解析到 blocked 地址                | 拒绝                                                                     | 拒绝                                                  | 拒绝具体地址（含 URL 校验之后 rebinding 到 blocked 的情况） |
| 名字当前无法解析（`uDead`）            | **放行**：不可达，fetch 会在 dial 层失败，不构成 SSRF 通道               | 拒绝：`HostBlocked` 返回 error，policy 包装成 blocked | 解析失败发生在 `ControlContext` 之前，不会建立连接          |
| 无法解析的拨号地址（`not-an-address`） | 不适用                                                                   | 不适用                                                | 拒绝（`ValidateDialAddress` 的 parse 失败路径）             |
| DNS 一次查询返回多个地址               | 真实实现检查答案里的每个地址；模型抽象成“一次查询一个答案或失败”（本节） | 同左                                                  | dial guard 只看 net/http 最终选中的具体地址                 |

“保存/取回放行无法解析的名字”是 `hostBlocked` 的显式选择（注释理由：不可达
不是 SSRF 通道；若一律拒绝会在 DNS 临时故障时误拒合法公网 endpoint）。模型
把这个 fail-open 保留在 `SaveOK` 的 `a = NoAddr /\ u \in NameURLs` 分支，
把重定向/拨号的 fail-closed 放在 `RedirectOK`（要求 `a /= NoAddr`）和
`ValidateDialAddress` 的 parse 失败路径，不把两层混成同一口径。

## 4. 归纳论证（模型层证明）

以下论证对任意 fetch 次数、任意 redirect 链长成立；TLC 只在 cfg 的
6 URL / 3 跳 / 3 类地址上穷举同一组转移。`MaxHops` 是常量，但每个 append 都
带守卫、每次拨号都记录，因此论证不依赖 `MaxHops = 3` 这个具体数字。

- **SavedOnlyAllowed。** 唯一写 `saved` 的动作是 `AddSource`，它的接受分支
  以 `SaveOK(u, a)` 为守卫，并在同一步写 `saved` 与 `saveSeen[u] = a`；
  `EditStoredURL` 只写 `stored`，不碰 `saved`。`saved`/`saveSeen` 从不回退，
  所以已保存集合里的每个 URL 都带着通过校验时的观察地址。拒绝分支是
  stutter（不写 store），符合“拒绝不落库”。
- **SourceFetchValidated。** `StartFetch` 是唯一初始化 `chain` 的动作：ok
  分支写 `chain = <<stored>>`、`seen = <<a>>`，其中 `FetchOK(stored, a)` 为真；
  失败分支写空 `chain`。其他动作只会 `Append(chain, u)`，不替换 `chain[1]`；
  `Reset` 清空整条链。因此任何非空 `chain` 的第一个元素都通过了取回重校验。
- **ChainStartsAtSnapshot。** `StartFetch` 同时写 `src = stored` 与
  `chain[1] = stored`，此后 `src` 不再改变（`EditStoredURL` 只在 `ready` 阶段
  改 `stored`），`Append` 保留第一个元素。于是请求链的首项始终等于取回开始时
  快照的 store 值。
- **RedirectHopsValidated。** 第 2 个及以后的 hop 只能由 `RedirectTo` 的
  `Append` 产生；接受分支以 `RedirectOK(u, a)` 为守卫，并在同一步追加
  `u` 与观察地址 `a`。`RedirectOK` 要求 `u` 不是 malformed、`a /= NoAddr`、
  `a \in AddrChoices(u)` 且 `a \notin BlockedAddrs`。`chain`/`seen` 长度始终
  相等（`TypeOK`），所以每个 redirect hop 都有对应的、通过校验的观察记录。
- **NoMalformedRequested / NoUnknownRedirect / NoBlockedLiteralRequested。**
  这三个是独立于“检查是否被调用”的 harm-level 谓词：malformed URL 在
  `SaveOK`/`RedirectOK` 中都被排除；redirect hop 的 `seen` 必须是非 `NoAddr`
  的解析结果；private/translation 字面量 URL 只可能被 URL 层拒绝，不可能进入
  `chain`。它们同时也是“策略被弱化”而不仅“检查被跳过”时的判据（§5 的
  `policy_accepts_blocked_literal`）。
- **NoDirectDialToBlocked。** `directDials` 只在 `DialDirect` 的接受分支增长，
  该分支要求 `d /= NoAddr` 且 `DialOK(d)`，即 `d \in Addrs \ BlockedAddrs`；
  `d` 取自重解析的 `LookupChoices(chain[Len(chain)])`，与 URL 层校验时的答案
  可以不同——这正是 rebinding 窗口；集合从不缩小，所以历史拨号同样满足。
- **DirectDialsParsed。** `NoAddr` 是单独的失败分支，不写入 `directDials`；
  `BlockedAddrs`/`Addrs` 由 cfg 给出，`NoAddr \notin Addrs` 由 `ASSUME` 保证。
  因此 direct dial 集合里的每个元素都是已解析的具体地址。
- **ProxyDialsTrusted。** `DialProxy` 没有“从 URL 解析目标地址”的分支：它只
  写入常量 `ProxyAddr`，而 `ASSUME` 保证 `ProxyAddr \in TrustedProxies`；
  `proxyDials` 没有其他写动作。URL 层校验与 `chain` 的构造不依赖路由，所以
  代理路径同样带着 `SourceFetchValidated`/`RedirectHopsValidated` 的证据。

## 5. 反例与见证（检查器有效性验证）

在 `/tmp/formal-ssrf/<variant>/` 下复制 `SSRF.tla` 与 `SSRF.cfg`，每个变体只
削弱一处，并把 cfg 的 `INVARIANT Inv` 换成只检被破坏的那条不变量。仓库中的
模型文件没有被改动。全部违例运行退出码为 **12**。

### 5.1 六个反例

| 变体                             | 破坏方式                                                      | 被检的不变量                | TLC 结果（generated / distinct）与轨迹要点                                                                                                         |
| -------------------------------- | ------------------------------------------------------------- | --------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------- |
| `skip_save_validation`           | `AddSource` 去掉 `SaveOK` 守卫，直接写 store                  | `SavedOnlyAllowed`          | **3 / 3**；`Init → AddSource(uPriv)`，终态 `stored = uPriv`、`saved = {uPriv}`                                                                     |
| `skip_fetch_revalidation`        | `StartFetch` 不做 `FetchOK`，直接 `chain = <<stored>>`        | `SourceFetchValidated`      | **50 / 29**；`Init → AddSource(uFlip) → StartFetch`，终态 `chain = <<uFlip>>`、`seen = <<aPriv>>`（取回层没有重新校验）                            |
| `skip_redirect_revalidation`     | `RedirectTo` 不判 `RedirectOK`，直接 `Append(chain, u)`       | `RedirectHopsValidated`     | **715 / 165**；`Init → StartFetch(uPub) → DialDirect(aPub) → RedirectTo(uPriv)`，终态 `chain = <<uPub, uPriv>>`、`seen = <<aPub, aPriv>>`          |
| `skip_dial_guard`                | `DialDirect` 删掉 `~DialOK(d)` 分支，blocked 地址也记录并继续 | `NoDirectDialToBlocked`     | **425 / 104**；`AddSource(uFlip) → StartFetch（看到 aPub）→ DialDirect（重解析到 aPriv）`，终态 `directDials = {aPriv}`                            |
| `proxy_bypass_arbitrary`         | `DialProxy` 记录 URL 解析出的任意地址 `d` 而不是 `ProxyAddr`  | `ProxyDialsTrusted`         | **172 / 58**；`StartFetch(uPub) → DialProxy`，终态 `proxyDials = {aPub}`（不是配置的代理端点）                                                     |
| `policy_accepts_blocked_literal` | 把 `FetchOK(u, a) == SaveOK(u, a)` 弱化成恒真                 | `NoBlockedLiteralRequested` | **103 / 52**；`EditStoredURL(uPriv) → StartFetch`，终态 `chain = <<uPriv>>`（即使 `FetchOK` 被改得永远为真，harm-level 谓词仍抓到 blocked 字面量） |

其中 `skip_fetch_revalidation` 的 `AddSource(uFlip)` 走的是保存层“查询失败”
分支（`saveSeen[uFlip] = noAddr`），这正是真实 `hostBlocked` 对无法解析名字
放行的抽象；变体随后允许 `uFlip` 在取回时按 blocked 答案进入请求链，因此
`SourceFetchValidated` 违例。

### 5.2 三个补充运行

| 运行                                           | 做法                                                                                          | TLC 结果（generated / distinct）与轨迹要点                                                                                                 |
| ---------------------------------------------- | --------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------ |
| `proxy_bypass_arbitrary` 的 blocked 见证       | 同一变体，把不变量换成 `proxyDials \cap BlockedAddrs = {}`（副本里定义 `NoBlockedProxyDial`） | **429 / 107**；`Init → AddSource(uFlip) → StartFetch（seen = aPub）→ DialProxy`，终态 `proxyDials = {aPriv}`                               |
| `skip_redirect_revalidation` 的 unknown 运行   | 同一变体，cfg 换成 `INVARIANT NoUnknownRedirect`                                              | **720 / 170**；`Init → StartFetch(uPub) → DialDirect(aPub) → RedirectTo(uFlip)`，终态 `chain = <<uPub, uFlip>>`、`seen = <<aPub, noAddr>>` |
| `skip_redirect_revalidation` 的 malformed 运行 | 同一变体，cfg 换成 `INVARIANT NoMalformedRequested`                                           | **722 / 172**；同上但 redirect 目标是 `uBad`，终态 `chain = <<uPub, uBad>>`、`seen = <<aPub, noAddr>>`                                     |

这说明三个 fail-closed 谓词不是空守卫：`RedirectOK` 被绕过时，无法解析的
redirect 目标（unknown）和 malformed URL 都会立刻被各自的 harm-level 不变量
抓到。

### 5.3 动作覆盖

`-coverage 1` 在 `/tmp` 副本上运行（避免在仓库里留下统计文件），全部动作
至少执行一次：

```text
<AddSource ...>: 406:15552
<EditStoredURL ...>: 1045:10368
<StartFetch ...>: 384:2592
<DialDirect ...>: 1092:2460
<DialProxy ...>: 600:984
<Respond ...>: 576:924
<RedirectTo ...>: 1104:3564
<Reset ...>: 276:1848
```

覆盖值按 TLC 的 `<action>: <新增状态>:<执行次数>` 读：stutter 的拒绝分支
（`AddSource` 被拒、`RedirectTo` 被拒等）也出现在执行计数里，说明“拒绝路径”
确实可达，不是空守卫。

## 6. 范围、假设与未覆盖

- **不是对 Go 代码的机械化证明。** 模型是手工抽象，Go 实现没有被抽取或翻译
  验证；§2.3 给出每个动作对应的实现位置与原子性假设。TLC 在 6 URL/3 跳的
  有限常量上穷举，§4 的归纳论证负责“任意次数/任意链长”，但论证本身是人工的。
- **DNS 多答案与顺序。** 真实 `hostBlocked` 在一次查询里遍历所有返回地址，
  任一 blocked 即拒绝；模型把一次查询抽象成“一个答案或失败”。因此对于
  “同时返回 public 和 private 的答案集”，模型可能用 public 答案在 URL 层
  放行，再靠 dial guard 在具体地址上拒绝；真实实现在 URL 层就会拒绝。这个
  抽象对 direct dial 的最终安全性没有放宽（dial guard 仍在），但代理路径的
  URL 层判断会比真实实现少一层证据（见下一节 §6 的代理边界）。DNS TTL、resolver 缓存、
  `/etc/hosts`、split-horizon、DoH 都不在模型内。
- **DNS rebinding 的时点。** 模型只区分“URL 校验时的答案”和“dial 时的答案”；
  不建模真实 DNS 缓存的 TTL、连接复用时不再解析第二次、HTTP keep-alive
  复用旧连接等时点。模型也没有对 `HostBlocked` 的 2s 解析超时与
  `net.Dialer.Timeout` 的竞态做时序建模。
- **重定向链。** 模型覆盖“初始请求 + 最多 2 次 redirect”（`MaxHops = 3`）；
  真实上限是 `maxRedirects = 10`，模型没有复制这个数字。`checkRedirectAllowed`
  的跨源 header 清理、Host 覆盖、`sameURLOrigin` 判定、相对重定向解析都不在
  模型内；这些由 `fetcher_redirect_policy_test.go` 的回归覆盖。
- **trusted proxy 的信任边界。** 模型把代理端点当作 operator 配置的常量
  `ProxyAddr`，只证明“例外只拨这个端点”。它**不**证明代理自身不会把请求
  转发到 blocked 地址，也不建模 `HTTP_PROXY`/`NO_PROXY` 环境变量选择、
  CONNECT 与绝对形式请求的差异、代理认证、代理 DNS 解析、`proxyDialState`
  的 context key 不可伪造（真实实现用未导出 key + transport 覆盖注入）。
  若代理本身不可信或配置错误，URL 层校验是唯一的 SSRF 防线；这是实现注释
  里“proxy's own egress policy must complement”的边界。
- **真实 netguard 范围。** 模型只有 public/private/translation 三类，不枚举
  `internal/netguard/blocked.go` 的 CIDR，也不建模 `Addr.Unmap()`、
  IPv4-mapped IPv6、zone 后缀剥离、bracketed IPv6 解析、NAT64/6to4 嵌入
  IPv4 的具体位运算。这些由 `blocked_test.go`/`host_test.go` 的地址类测试
  锁定，不由模型证明。
- **保存/取回层只证明“检查被应用”。** `SavedOnlyAllowed`、`SourceFetchValidated`
  的守卫与不变量使用同一个 `SaveOK`/`FetchOK` 定义；它们能抓到“检查没有被
  调用/没有记录”，但不能单独证明“`IsBlockedIP` 的 CIDR 列表完整”。
  后者由 `TestIsBlockedIP` 的地址类表与属性测试负责；模型另有
  `NoBlockedLiteralRequested` 这类独立于检查定义的 harm-level 谓词来抓策略
  被弱化的情况（§5.1）。
- **URL 解析细节。** `url.Parse` 的错误分类、userinfo、端口范围、空 host、
  `:0`、IPv6 方括号、大小写 scheme 等都抽象成 `uBad`/合法 URL 两类；模型
  没有逐步复现 `validateSourceURL` 的每条错误。实际拒绝逻辑由
  `TestAddSource_URLValidation` 覆盖。
- **拨号守卫的时点。** `ControlContext` 在 socket 创建之后运行；模型把
  “拒绝”抽象成没有记录拨号，不建模 socket 建立/关闭的系统调用顺序。真实
  实现里 blocked 地址不会完成连接，但本地可能短暂创建并关闭 socket。
- **响应处理与资源边界。** 2xx/3xx、响应体 10 MiB 上限、JSON path 提取、
  速率限制、超时、重试、错误脱敏（`sanitizeFetchError`）都不属于 I17，不在
  模型内。
- **并发与多进程。** 模型把每次保存/取回/redirect/拨号当成原子步骤，不建模
  并发 `EditStoredURL` 与 fetch 的交错、多进程同时改 store、后台 scheduler
  与 CLI 同时 fetch；实现里 fetch 在 `executeWithChain` 一开始读取 source
  快照，模型用 `src` 变量表达这一点，但没有证明真实事务/锁下的并发语义。
- **不做 liveness 声明。** 模型只有安全不变量，没有公平性，也没有“fetch 最终
  成功/失败”的时序性质；任务不要求。

## 7. 剩余仅属性/回归覆盖的不变量

本轮只升级 I17。I1–I16、I18 此前已由阶段 4/6/7/10/11/12 的模型覆盖；仍未
建模的条目保持阶段 7/11 的口径：

| 条目 | 不变量                                                | 状态                   | 证据                                                             |
| ---- | ----------------------------------------------------- | ---------------------- | ---------------------------------------------------------------- |
| I17  | 私网/保留/翻译地址在保存、取回、重定向、拨号时都被拒  | **模型 + 属性 + 回归** | `SSRF.tla` 38,293/5,484 + `netguard`/fetcher 测试（本轮，§2–§5） |
| I19  | 记录 ID = f(seed, output)，verify 重算而不是信任 JSON | 属性                   | `TestRecordIDsAreDeterministicAndDerived`（阶段 6/11）           |
| I20  | VRF 证明绑定 (pk, message, output)；换任一者失败      | 属性 + 旧版本反例      | VRF 属性测试 + 阶段 1 的旧版本复现                               |
| I21  | 五个搜索面的结果/顺序 = LIKE oracle                   | 属性                   | 6 个 LIKE oracle 属性 + NUL 回归（阶段 6）                       |
| I22  | FTS 索引与基表一致（增删改/替换/回填）                | 属性 + 回归            | 每表面维护/回填/误报测试（阶段 6）                               |
| I23  | 迁移与自举创建的索引 schema 等价、可重复执行          | 回归                   | 000010–000012 up/down/up + 自举库接受测试                        |

合计：**18 条有不变量模型**（I1–I18，其中 I17 为本轮新增）、**4 条属性覆盖**
（I19–I22）、**1 条回归覆盖**（I23），没有未说明的条目。阶段 1 的 I17 证据
没有被删除：`properties/fetch_ssrf_property_test.go`、`internal/netguard/*_test.go`
与 fetcher 的 redirect/dial 回归继续作为具体实现路径的测试，与模型互补。

## 8. 门禁 13 验收

| 验收项                   | 证据                                                                                                                                                                                                                                      | 结论 |
| ------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---- |
| 新模型进入 `just formal` | `SSRF.tla`/`SSRF.cfg`；`just formal` 12 个检查、退出码 0、12 条 `No error has been found.`；SSRF 38,293/5,484，其余 11 个计数与阶段 12 一致                                                                                               | 通过 |
| SSRF 各层路径都有动作    | §2.3 列表；`-coverage 1` 显示 `AddSource`/`StartFetch`/`RedirectTo`/`DialDirect`/`DialProxy` 等全部执行过                                                                                                                                 | 通过 |
| 核心不变量可读且非空     | `SavedOnlyAllowed`、`SourceFetchValidated`、`ChainStartsAtSnapshot`、`RedirectHopsValidated`、`NoDirectDialToBlocked`、`ProxyDialsTrusted`、`DirectDialsParsed`、`NoMalformedRequested`、`NoBlockedLiteralRequested`、`NoUnknownRedirect` | 通过 |
| 反例机制有效             | 6 个变体全部以退出码 12 报违例；另有 3 个补充运行；计数与轨迹见 §5                                                                                                                                                                        | 通过 |
| fail-closed 口径精确     | §3.3 分开保存/取回（无法解析放行）与重定向/拨号（拒绝）；模型 `SaveOK`/`RedirectOK` 不同分支                                                                                                                                              | 通过 |
| 不夸大模型结论           | §6 列出 DNS 多答案/rebinding 时点、真实 CIDR、重定向链、代理信任、URL parser、拨号时点、并发与响应处理等边界；§3.1 明确“不代替测试”                                                                                                       | 通过 |
| 既有模型不回归           | `just formal` 11 个旧检查计数与阶段 12 报告一致；未修改旧 `.tla`/`.cfg`                                                                                                                                                                   | 通过 |
| 范围控制                 | 只改 `formal/tla/SSRF.{tla,cfg}`、`formal/README.md`、`justfile` 与本文档；无 Go 代码、其它文档改动；无 commit/push                                                                                                                       | 通过 |

**门禁 13 判定：通过。** I17 现在有覆盖保存/取回/重定向/拨号/代理五条路径的
有界模型和归纳论证；模型同时保留了实现里“保存/取回对无法解析名字放行”的
fail-open，以及“重定向/拨号对未知地址 fail closed”的差异，没有用一句“全部
fail closed”掩盖。

## 9. 精确复跑命令

```bash
cd /workspace/aurora

# 十二个模型（SSRF 为第 12 个；Outbox 另含 PROPERTY Live）
TLA2TOOLS=/tmp/tla2tools.jar just formal

# 只跑 SSRF
java -cp /tmp/tla2tools.jar tlc2.TLC \
  -deadlock -config formal/tla/SSRF.cfg formal/tla/SSRF.tla

# 动作覆盖（在副本上跑，避免在仓库里留下统计文件）
rm -rf /tmp/formal-ssrf/coverage && mkdir -p /tmp/formal-ssrf/coverage
cp formal/tla/SSRF.tla formal/tla/SSRF.cfg /tmp/formal-ssrf/coverage/
cd /tmp/formal-ssrf/coverage
java -cp /tmp/tla2tools.jar tlc2.TLC \
  -deadlock -coverage 1 -config SSRF.cfg SSRF.tla

# 反例/见证变体（各复制一份模型后改一处；见 §5）
mkdir -p /tmp/formal-ssrf/skip_dial_guard
cp formal/tla/SSRF.tla formal/tla/SSRF.cfg /tmp/formal-ssrf/skip_dial_guard/
cd /tmp/formal-ssrf/skip_dial_guard
sed -i 's/INVARIANT Inv/INVARIANT NoDirectDialToBlocked/' SSRF.cfg
# 按 §5.1 删除 DialDirect 的 ~DialOK(d) 分支，然后：
java -cp /tmp/tla2tools.jar tlc2.TLC -deadlock -config SSRF.cfg SSRF.tla
```

`tla2tools.jar` 不入库，下载方式见 [formal/README.md](../../formal/README.md)：

```bash
curl -L -o /tmp/tla2tools.jar \
  https://github.com/tlaplus/tlaplus/releases/download/v1.7.4/tla2tools.jar
```

其余变体的唯一改动：

- `skip_save_validation`：`AddSource` 接受分支去掉 `IF SaveOK(u, a)` 判断，
  只保留写 `stored`/`saved`/`saveSeen` 的分支；cfg 换成
  `INVARIANT SavedOnlyAllowed`。
- `skip_fetch_revalidation`：`StartFetch` 不做 `FetchOK`，固定写
  `phase' = "fetching"`、`chain' = <<stored>>`、`seen' = <<a>>`；cfg 换成
  `INVARIANT SourceFetchValidated`。
- `skip_redirect_revalidation`：`RedirectTo` 去掉 `RedirectOK` 判断，固定
  `Append(chain, u)`/`Append(seen, a)`；cfg 换成
  `INVARIANT RedirectHopsValidated`（或 `NoUnknownRedirect` /
  `NoMalformedRequested`）。
- `skip_dial_guard`：`DialDirect` 删除 `ELSE IF ~DialOK(d)` 分支，让 blocked
  `d` 也进入 `phase' = "awaiting"` 并写入 `directDials`；cfg 换成
  `INVARIANT NoDirectDialToBlocked`。
- `proxy_bypass_arbitrary`：`DialProxy` 从
  `LookupChoices(chain[Len(chain)])` 取任意 `d` 写 `proxyDials' = proxyDials
  \cup {d}`，不再写 `ProxyAddr`；cfg 换成 `INVARIANT ProxyDialsTrusted`。
  在副本模块的 `====` 之前加 `NoBlockedProxyDial == proxyDials \cap BlockedAddrs = {}`
  并把 cfg 换成该不变量，即得到 blocked 见证运行。
- `policy_accepts_blocked_literal`：把 `FetchOK(u, a) == SaveOK(u, a)` 改成
  `FetchOK(u, a) == TRUE`；cfg 换成 `INVARIANT NoBlockedLiteralRequested`。
