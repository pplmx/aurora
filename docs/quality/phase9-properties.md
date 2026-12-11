# 阶段 9：再属性化 8 条历史 Bug

**日期：** 2026-12-11  
**基线提交：** `db6b64b5`（任务开始时）；验证期间并行任务另提交 `774185cf`
（只改 `internal/app/lotteryapp/` 与它自己的文档，本轮未触碰）  
**输入：** [phase1-bug-map.md](phase1-bug-map.md) 中仍标为「替代回归」的 24 条、
[phase8-properties.md](phase8-properties.md) §7 的未覆盖清单  
**范围：** 仅新增测试文件和本文档；未改生产代码、未改既有测试、未改共享映射
（`phase1-bug-map.md`、`final-report.md`、`risk-register.md` 由 lead 维护）、
未触碰 `bench/`、`formal/`、`justfile`、`internal/app/lotteryapp/` 与
`internal/infra/sqlite/lottery.go`。

## 1. 结论

1. **新增 8 条历史 Bug 的 rapid 属性测试**：B024、B027、B025、B034、B076、B094、
   B096、B103，分布在 5 个包、9 个新测试文件、10 个属性测试（每个默认 100 组
   生成输入）。
2. 本轮选的都是**有真实生成输入空间**的不变量：中间件按 peer/转发头分桶与 CORS
   授权集合、保存/抓取/拨号三层 SSRF 判定、分页参数钳制、Create 侧与 Restore 侧
   的 WAL 快照完整性、别名拒绝、多库恢复的全有或全无。没有把单一 sentinel →
   状态码的映射表改写成「生成器遍历同一张表」。
3. **每个新属性都做了修复前反证**：在 `/tmp` 用 `git archive HEAD` 建干净检出，
   只复制新测试文件，先确认未打补丁时全部通过；再逐个把对应旧行为改回去，9 个
   模拟全部按预期失败（B096 两个属性各一个模拟）。证据见第 4 节，完整输出在
   `/tmp/phase9-prefix-evidence.txt`（本地证据，不入库）。
4. 阶段 9 结束后映射口径：60 条高风险 Bug 中 **属性测试 41 条**
   （阶段 8 的 33 + 本轮 8），**替代回归 16 条**，**豁免 3 条**。实际数字由 lead
   更新到 [phase1-bug-map.md](phase1-bug-map.md)；本文只提供逐条证据。
5. 没有删除、跳过或弱化任何既有回归测试；B024/B027/B025/B034/B076/B094/B096/
   B103 的原回归测试全部保留。

> **阶段 10 更新：** B004/B036/B046/B050/B052/B056/B064/B097/B100 已由
> [phase10-properties.md](phase10-properties.md) 属性化；剩余 7 条
> （B008/B016/B021/B023/B030/B067/B111）的原因以阶段 10 报告为准。

## 2. 方法与边界

- **生成器：** `pgregory.net/rapid v1.3.0`，每个属性默认 100 组输入；失败时打印
  seed、完整生成值和复现命令。生成值刻意让参数可区分：不同 origin、不同 peer/
  客户端、不同地址族与端口、不同分页串、不同库名/行值/失败位置，参数互换或
  错位会使断言失败。
- **贴近真实路径：**
    - B024/B027 直接调用生产中间件，并用 `PeerIP → ClientIP → RateLimit` 的
      真实装配顺序（与 `internal/api/router.go` 一致）；
    - B025 走真实 `oracleapp.FetchDataUseCase`、真实 `oracle.InmemRepo`，只替换
      fetcher 端口并统计调用次数；
    - B034 取真实 `NewFetcherWithTimeout` 安装的 `securityTransport` 的
      `ControlContext` 钩子（连接前最后一道策略）；
    - B076 走真实 `TokenHandler.List` 和真实 `tokenapp.ListTokensUseCase`，
      fake service 只记录 handler 交给 storage 的 limit/offset；
    - B094/B096/B103 使用真实 SQLite 文件、真实 `BackupService`、真实
      `VACUUM INTO`/rename/rollback 路径，只在已存在的 `removeSidecarFn` 注入点
      模拟 promotion 后失败。
- **只新增文件：** 未修改任何既有测试或生产代码；B024/B025/B027/B034/B076/B094/
  B096/B103 的既有回归测试仍在原处运行。

## 3. 新增 Bug → 属性测试映射

| Bug  | 缺陷摘要                                                     | 属性测试（文件:测试名）                                                                                                                                      | 生成输入                                                                                                                                                                                                       | 断言的不变量                                                                                                                                                                                                                                                                                        |
| ---- | ------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| B024 | CORS 通配符允许跨域读取内嵌 API key 的 HTML                  | `internal/api/middleware/cors_property_test.go:TestCORSOnlyEchoesExactlyAllowlistedOrigins`                                                                  | allow-list 0–4 个随机 origin；请求 Origin 为随机值、近邻拼写（加 `/`、加后缀、大写、userinfo、`:0`）或精确命中；方法 GET/POST/PATCH/OPTIONS                                                                    | 当且仅当请求 Origin 与 allow-list 成员**精确相等**时回显该 origin；非成员不得到任何 `Access-Control-Allow-Origin`；任何情况都不出现 `*`；`Vary` 含 `Origin`；预检 204 且不进入 handler，非预检 200 且响应体为 handler 内容。近邻拼写变体使前缀/后缀/大小写/子串匹配的实现失败。                     |
| B027 | 限流按可伪造的转发头分桶，可轮换绕过                         | `internal/api/middleware/ratelimit_property_test.go:TestRateLimitKeysOnTheSocketPeerNotForwardedHeaders`；`…:TestRateLimitTrustedProxyKeepsPerClientBudgets` | 随机 limit 1–5、窗口 30–120 s、直接 peer 的 IPv4/IPv6、每请求轮换 `X-Forwarded-For`/`X-Real-IP`/`True-Client-IP`、GET/POST、第二个 peer；可信代理场景随机代理地址与两个客户端                                  | 未受信 peer 的前 `limit` 次必 200，其后任意轮换必 429 且 `Retry-After` 为正整数；不同 peer 的预算互不影响；窗口滚过后恢复；只有 socket peer 位于可信代理列表时，才按转发客户端地址分配预算，且同代理后的不同客户端保持独立预算。                                                                    |
| B025 | 源 URL 主机只在保存时校验，fetch 时不重验                    | `properties/fetch_ssrf_property_test.go:TestFetchRevalidatesSourceURLAgainstSSRF`                                                                            | 先存入公网 URL；随机决定 fetch 前是否把库中 URL 改成阻止字面量（loopback、RFC1918、link-local、CGNAT、multicast、IPv6 ULA/link-local、IPv4-mapped、NAT64、6to4），带随机 userinfo/端口/路径；另有公网 URL 正控 | 阻止 URL：`Execute` 返回 `ErrInvalidSource`、fetcher 被调用 0 次、没有数据落库（证明在拨号前失败关闭）；公网 URL：恰好抓取 1 次且数据落库（证明不是一律拒绝）。                                                                                                                                     |
| B034 | SSRF 只在保存时校验，拨号时可被 DNS rebinding 绕过           | `internal/infra/http/dial_guard_property_test.go:TestDialGuardBlocksEveryBlockedLiteral`                                                                     | 20 类 IPv4/IPv6 地址族（loopback、RFC1918、link-local、CGNAT、reserved、multicast、ULA、IPv4-mapped、NAT64、6to4、文档段，以及公网正控）× 随机端口；另有缺端口、未加括号 IPv6、无法解析的名字等畸形地址        | 生产 transport 的连接前钩子对阻止地址与不可解析地址返回 `ErrBlockedDestination`，对公网字面量返回 nil；与 `checkDialDestination` 的判定逐例一致；只有携带 trusted-proxy 请求级上下文时豁免；端口和书写形式（mapped、zone、大小写）不改变判定。                                                      |
| B076 | token list endpoint 无界                                     | `internal/api/handler/pagination_bound_property_test.go:TestListEndpointsNeverPassAnUnboundedPage`                                                           | token 数 0–150；`limit`/`offset` 原始串覆盖 0、负数、int64 溢出、`2^40`–`2^62`、前导/尾随空白、`+5`、`5.0`、`0x10`、`1e3`、Unicode 数字、非数字文本                                                            | 任意参数都返回 200；handler 交给 storage 的 limit 始终在 [1, 100] 且等于文档钳制（缺省 20、正数取 `min(v,100)`、非法/≤0 回缺省），offset 在 [0, 10000] 且等于对应钳制；响应行数 ≤ limit，且 id 精确等于 `[offset, offset+limit)` 切片——limit/offset 互换或漏传会直接失败。                          |
| B094 | live WAL 库直接拷贝得到陈旧/不一致快照                       | `internal/infra/backup/create_wal_property_test.go:TestCreateSnapshotIncludesEveryWALCommit`                                                                 | 1–3 个 WAL 模式 live 库；每库 1–5 条只存在于 `-wal` 的已提交行（值随机，写连接保持打开）；每库 `wal-i-r` 可区分键                                                                                              | `Create` 成功且产物可通过 `Verify`；archive 中每个库按精确值包含全部已提交 WAL 行；archive 不含 `-wal`/`-shm`/`-journal`（自包含）。checkpoint-then-copy 会因缺行或空库失败。                                                                                                                       |
| B096 | restore 接受别名 live DB 的备份；pre-restore 快照非 WAL 完整 | `internal/infra/backup/restore_binding_property_test.go:TestRestoreUndoSnapshotIsWALComplete`；`…:TestRestoreRefusesGeneratedArchiveAliases`                 | WAL 属性：1–3 个库、每库 1–4 条只存在于 `-wal` 的已提交行（值随机、保持写连接打开）、每库独立 archive 代；别名属性：1–3 个库、随机哪个库被别名、hardlink 与 symlink 两种形式                                   | WAL：Restore 成功；`pre_restore` 存档自身可通过 `Verify`；每条 WAL 已提交行按精确值出现在 undo 快照中；恢复后的库是 archive 代且不再暴露旧行。别名：Restore 必须拒绝（hardlink 报 `aliases`，symlink 报 `not a regular file`）；所有 live 库内容保持不变，不产生 `pre_restore` 目录与 `.tmp` 文件。 |
| B103 | 多库 restore 中途失败留下部分恢复                            | `internal/infra/backup/restore_atomicity_property_test.go:TestMultiDatabaseRestoreIsAllOrNothing`                                                            | 库数 2–4；失败注入位置为随机 promotion 之后；随机一个库在恢复前不存在；随机是否注入失败；每库 `original-i`/`archive-i` 可区分标记                                                                              | 注入失败：Restore 报错并声明已回滚；所有原有库回到 `original-i`，恢复前不存在的库被删除；无 `.tmp` 残留；archive 未被修改。不注入：所有库变为对应的 `archive-i`。任一参数错位（库名、失败位置、标记）都会因精确值断言失败。                                                                         |

合计：**8 个 bug ID / 10 个属性测试 / 9 个新文件**（其中
`internal/infra/backup/restore_property_helpers_test.go` 是两个 backup 属性共用的
测试辅助）。

## 4. 判别力证据：修复前反证

### 4.1 方法

```bash
mkdir -p /tmp/aurora-phase9-prefix
cd /workspace/aurora
git archive HEAD | tar -x -C /tmp/aurora-phase9-prefix
# 只复制本轮 9 个新测试文件进该检出，确认未打补丁时通过
cd /tmp/aurora-phase9-prefix
GOFLAGS=-buildvcs=false CGO_ENABLED=0 go test -count=1 \
  ./internal/api/middleware/ ./internal/api/handler/ ./internal/infra/http/ \
  ./internal/infra/backup/ ./properties/ \
  -run 'TestCORSOnlyEchoesExactlyAllowlistedOrigins|TestRateLimitKeysOnTheSocketPeerNotForwardedHeaders|TestRateLimitTrustedProxyKeepsPerClientBudgets|TestListEndpointsNeverPassAnUnboundedPage|TestDialGuardBlocksEveryBlockedLiteral|TestCreateSnapshotIncludesEveryWALCommit|TestMultiDatabaseRestoreIsAllOrNothing|TestRestoreUndoSnapshotIsWALComplete|TestRestoreRefusesGeneratedArchiveAliases|TestFetchRevalidatesSourceURLAgainstSSRF'
```

结果：5 个包全部 `ok`，10 个属性各 `[rapid] OK, passed 100 tests`。随后每个模拟
在独立的一次性副本上进行（`cp -a` 干净检出 → 只改回对应旧行为 → 运行一个属性），
生产工作区从未被修改。

### 4.2 模拟结果

| Bug  | 模拟的修复前行为                                              | 观察到的失败（退出码 1）                                                                                                                                                                              |
| ---- | ------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| B024 | `CORS` 对所有 Origin 回显 `Access-Control-Allow-Origin: *`    | `cors_property_test.go:93: allow-listed origin "http://a.aa" got ACAO "*", want the exact origin echoed`                                                                                              |
| B027 | `clientRateKey` 改为优先取 `X-Forwarded-For`/`X-Real-IP`      | `ratelimit_property_test.go:129: peer [2001:0:0::1]:1024 with spoofed X-Forwarded-For="2001:0:0::2" got status 200, want 429: rotating a client-supplied forwarding header must not buy a new budget` |
| B025 | 删除 `oracleapp` 中 fetch 前的 `ValidateSourceURL` 重验       | `fetch_ssrf_property_test.go:175: fetch from blocked source URL "http://feed:secret@127.0.0.1:1/data" succeeded; the request would have been dialed into internal space`                              |
| B034 | `checkDialDestination` 直接返回 nil（拨号层不应用策略）       | `dial_guard_property_test.go:270: dial guard accepted "10.0.0.1" (err <nil>); a blocked or unparseable destination must fail closed`                                                                  |
| B076 | `TokenHandler.List` 以 `limit, offset := 0, 0` 调用用例       | `pagination_bound_property_test.go:120: limit="0" reached storage as 0, want 20 (default 20, cap 100)`                                                                                                |
| B094 | Create 的快照改回裸 `.db` 拷贝（不读取 `-wal`）               | `create_wal_property_test.go:69: created backup does not verify: invalid database: alpha; a snapshot missing WAL frames is not a complete backup`                                                     |
| B096 | pre-restore 快照从 `VACUUM INTO` 改回裸 `.db` 拷贝            | `restore_binding_property_test.go:118: pre-restore archive is not verifiable: invalid database: alpha; the undo copy must be a complete archive an operator can restore`                              |
| B096 | 删除 `planRestore` 中的 `os.SameFile` 别名守卫                | `restore_binding_property_test.go:201: restore accepted an archive whose hardlink database "beta" aliases the live database; a self-restore must be refused`                                          |
| B103 | `rollbackRestore` 改为直接返回 nil（不回滚已 promotion 的库） | `restore_atomicity_property_test.go:97: alpha after a rolled-back restore = "archive-0" (present true), want original-0; a failed multi-database restore must not leave a partially promoted set`     |

完整输出保存在 `/tmp/phase9-prefix-evidence.txt`（本地证据，不入库）。结论：9 个
模拟全部按预期失败，同一批测试在当前 `HEAD` 上全部通过，具备区分修复前后的能力。

## 5. 验证命令与结果

### 5.1 格式与静态检查

```bash
cd /workspace/aurora
gofmt -l -s <9 个新测试文件>      # 无输出
goimports -l <9 个新测试文件>     # 无输出
CGO_ENABLED=0 go vet ./...        # 退出码 0
golangci-lint run ./internal/api/middleware/ ./internal/api/handler/ \
  ./internal/infra/http/ ./internal/infra/backup/ ./properties/
# 结果：0 issues
```

### 5.2 触及包

```bash
CGO_ENABLED=0 go test -count=1 ./internal/api/middleware/ ./internal/api/handler/ \
  ./internal/infra/http/ ./internal/infra/backup/ ./properties/
# 结果：5 个包全部 ok
# internal/api/middleware 0.044s；internal/api/handler 0.878s；
# internal/infra/http 1.359s；internal/infra/backup 9.363s；properties 15.018s
```

backup 与 properties 的耗时包含既有属性测试，且随机器负载波动；本轮新增的
backup 四个属性合计约 4–8 s，其余属性均在 0.1 s 内。

### 5.3 根模块全量

```bash
CGO_ENABLED=0 go test ./... -count=1
# 结果：全部包 ok（含 internal/repocheck、cmd/aurora/cmd、properties）
```

验证期间并行任务提交了 `774185cf`（仅 `internal/app/lotteryapp/portability.go`、
它的并行测试与 `docs/quality/phase9-import-parallel.md`）；本任务未触碰这些文件。
在包含该提交的当前 `HEAD` 上重跑，全量测试同样全部 ok。

### 5.4 定向 race

```bash
CGO_ENABLED=1 GOMAXPROCS=4 go test -race -count=1 \
  ./internal/api/middleware/ ./internal/api/handler/ ./internal/infra/http/ \
  ./internal/infra/backup/ ./properties/ \
  -run 'TestCORSOnlyEchoesExactlyAllowlistedOrigins|TestRateLimitKeysOnTheSocketPeerNotForwardedHeaders|TestRateLimitTrustedProxyKeepsPerClientBudgets|TestListEndpointsNeverPassAnUnboundedPage|TestDialGuardBlocksEveryBlockedLiteral|TestCreateSnapshotIncludesEveryWALCommit|TestMultiDatabaseRestoreIsAllOrNothing|TestRestoreUndoSnapshotIsWALComplete|TestRestoreRefusesGeneratedArchiveAliases|TestFetchRevalidatesSourceURLAgainstSSRF'
# 结果：ok 1.177s / 1.249s / 1.097s / 33.769s / 1.089s，无 data race
```

### 5.5 多种子重复

上述 10 个属性重复运行 `-count=3`（rapid 每次使用新 seed）全部通过：
middleware 0.079 s、handler 0.085 s、infra/http 0.043 s、backup 17.676 s、
properties 0.026 s，未出现依赖单次幸运输入的情况。

## 6. 仍为「替代回归」的 16 条与原因

阶段 8 结束时口径是属性测试 33 条、替代回归 24 条；本轮转换 8 条后为属性测试
41 条、替代回归 16 条。阶段 1 映射表中仍为「替代回归」的条目如下。它们没有在
本轮属性化的共同原因是：缺陷的可观察信号属于多进程/崩溃窗口、单一装配布尔值、
或逐条状态码映射，生成输入不改变判断；强行属性化会变成对脆弱时序或对既定映射
表的重复。

| 分组                      | 条目                   | 仍为回归的原因                                                                                                                                                                                                                                                |
| ------------------------- | ---------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 多进程 / 连接池时序       | B004、B008             | 需要第二个进程或真实 SQLite busy 竞争；单进程属性无法重建。已有 `token_tx_concurrency_test.go`、`multiprocess_test.go` 覆盖。                                                                                                                                 |
| HTTP 状态码映射           | B016、B021、B023       | 均为单一 sentinel → 状态码/错误码的映射，`TestClassifyError_*` 与 smoke 测试已逐条锁定；生成属性只会重复映射表（与阶段 7/8 的判断一致）。                                                                                                                     |
| 装配 / 接线断言           | B030、B046、B067、B111 | 分别是「API server 是否读取 key 并订阅审计」「scheduler 是否上链记录」「lottery 序列化调用顺序」「CLI 是否接审计 handler」的布尔装配事实；生成输入不改变判断。已有 `token_audit_test.go`、`oracle_scheduler_chain_test.go`、`usecase_test.go`、CLI 回归覆盖。 |
| 文件权限                  | B036、B100             | 断言是「具体 mode 等于 0600/0700」的直接检查；B036 的 logger 包不在本轮写范围，且 `syscall.Umask` 是进程级全局状态；B100 的现有 Unix 测试已覆盖新建与遗留 staging 目录两种情形，生成变体增量有限。                                                            |
| 账本 / 链故障原子性       | B050、B052、B056       | B052 是 3 路 nil 依赖检查，生成空间就是同一张小表；B050 需要投票链事务故障注入、B056 需要损坏账本 SQLite fixture，既有回归已在相应包直接观察这些边界。                                                                                                        |
| WAL / 字节绑定 / 崩溃窗口 | B064、B097             | B064 需要在 Verify 与复制之间替换字节，当前没有可注入 seam；B097 的崩溃点由 staged_durability、metadata_sync、copy_file_atomic 等测试覆盖，单进程属性无法观察写入中途断电。                                                                                   |

另外，B003、B048、B099 在阶段 1 即为「豁免（已补测）」，不在本轮范围。B073/B077
已在阶段 8 复核为属性测试，不在上表。

## 7. 残余风险

- **生成空间不是证明。** 每个属性默认 100 组输入；rapid 会收缩最小反例，但不能
  覆盖全部输入。B024 的 origin 集合、B034 的地址族、B096/B103 的失败位置都是
  有限枚举加随机化，不代表穷尽。
- **B024/B027 测的是中间件单元，不是完整路由。** 两者按 router 的真实顺序组合
  `PeerIP → ClientIP → RateLimit`，但不重建鉴权、日志、body limit 等全套中间件；
  装配本身仍由既有 `middleware_test.go`/`routes_test.go` 覆盖。
- **B027 只验证单 IP 可信代理。** CIDR 形式的 trusted-proxy 条目解析由
  `config` 与 middleware 既有测试覆盖；属性测试使用单 IP，避免把配置解析行为
  混入限流不变量。
- **B025 的 fetcher 是计数 mock。** 属性证明「阻止 URL 在进入 fetch 端口之前
  失败关闭」，不证明真实网络拨号；拨号侧由 B034 属性与 netguard 测试覆盖。真实
  DNS rebinding 没有可控 resolver，属性以「fetch 时库中 URL 已是阻止字面量」
  建模，这正是重验能观察到的状态。
- **B034 直接调用 transport 的 `ControlContext` 钩子**，不发起真实 OS 连接
  （沙箱里 loopback 可能被禁）。该钩子是连接前最后一道策略；主机名在真实拨号前
  已解析为字面量，因此属性用字面量地址覆盖策略本身，不覆盖系统 resolver 行为。
- **B076 使用 fake service。** 它验证的是 handler 交给 storage 之前的分页钳制；
  SQLite 层的分页正确性由 B073/B077 属性覆盖。
- **B094 的 live 写连接是空闲的。** 属性覆盖「已提交帧停留在未 checkpoint 的
  `-wal`」这一形态，不覆盖持续并发写入下的 busy/lock 竞争；后者由 B099 的豁免
  测试与 `live_writer_regression_test.go` 覆盖。
- **B096 只覆盖 WAL 模式与 legacy 元数据（无每库 checksum）。** 带 checksum 的
  新格式由 `metadata_sync`/`restore` 既有测试覆盖；rollback journal 模式不在本
  属性范围。
- **B096/B103 的失败注入点是 `removeSidecarFn`**（包内既有可注入 seam），模拟
  promotion 之后的失败；准备阶段（复制、校验、checksum）在 promotion 之前，本身
  不会留下部分恢复。取消（context cancel）中途 promotion 的回滚有独立既有测试。
- **符号链接在 Windows 需要权限。** 不可用时属性用 `t.Skipf` 跳过该子测试；
  反证以 Linux 为准。
- 未执行 git commit / push。

## 8. 变更文件

新增：

- `internal/api/middleware/cors_property_test.go`
- `internal/api/middleware/ratelimit_property_test.go`
- `internal/api/handler/pagination_bound_property_test.go`
- `internal/infra/http/dial_guard_property_test.go`
- `internal/infra/backup/restore_property_helpers_test.go`
- `internal/infra/backup/restore_atomicity_property_test.go`
- `internal/infra/backup/restore_binding_property_test.go`
- `internal/infra/backup/create_wal_property_test.go`
- `properties/fetch_ssrf_property_test.go`
- `docs/quality/phase9-properties.md`

未修改：生产代码、既有测试、`phase1-bug-map.md`、`phase8-properties.md`、
`final-report.md`、`risk-register.md`、`bench/`、`formal/`、`justfile`、
`internal/app/lotteryapp/`、`internal/infra/sqlite/lottery.go`。
