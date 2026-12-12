# 阶段 16 后续深查：基准、WithTx、FTS 维护与审计/配置

**日期：** 2026-12-12  
**基线：** `33a83b52`（目标完成后的四个跟进项）  
**子报告：** [phase16-bench.md](phase16-bench.md) ·
[phase16-withtx.md](phase16-withtx.md) ·
[phase16-fts-maintenance.md](phase16-fts-maintenance.md) ·
[phase16-audit-config.md](phase16-audit-config.md)  
**性质：** 目标完成后的运维/性能深查；两项低风险落地（WithTx 批量、viper 修正），
两项结论为“保持现状/仅设计”（回填分块、VACUUM CLI）。

## 1. 结论

1. **基准：方向与量级复现，绝对值因共享机负载不可比。** 三轮交错测量中，投票
   API 122.9x（文档 107x）、repo 结果 387.5x（369x）、100k 搜索 125.7–857.1x
   （127–859x）、10k 搜索 6.0–77.7x（6–79x）、服务端 JSON 与文档差 ≤2.1%、
   token 审计 p50 −7.6%（文档 −6.2%…−7.6%）。但外部 18–21 核 orbix 基准把 load
   推到 21–44，所有绝对值标注为不可比；同 run 配对比值和一次低负载 smoke 是证据。
2. **已修正的基准口径问题：** 10k 导入“5.5x”混用了 bench/ 基线与 ftsx 新值；
   同 harness 配对是 **5.27x**。lottery 100k 的 225x 在 bench/ 没有配对 LIKE 臂，
   只能判方向。另修正 phase0 内存单位（2,003 GiB，不是 MiB），并记录
   `-benchtime=1x` 会把 FTS 结果抬高约 2.5x。
3. **WithTx 批量写入：GO，已落地。** 调用方事务内 72k SaveBatch 从
   29.3s 降到 **11.6s（2.52x）**，141×512 块 28.6→12.6s（2.27x），池路径无回归。
   关键安全措施是 savepoint：行与触发器 DDL 一起提交/回滚，失败不会把缺少
   触发器的 schema 留在调用方事务里。限制：生产导入仍走池式路径，当前没有
   生产调用方直接受益；长事务持锁，72k 单块超过 5s busy timeout。
4. **FTS 打开回填：分块 NO-GO。** 分块把单语句持锁降到 p95 0.1–0.2s，但总时长
   慢 8–83%，且并发写者最大等待没有下降（3.0–3.1s vs 3.2–3.3s），因为 SQLite
   busy handler 的指数退避会睡过亚毫秒间隙。保留单条原子回填，并在
   `ensureFTSTable` 注释里记录原因。
5. **VACUUM：推荐“先 FTS5 optimize 再 VACUUM”，但只给设计。** 同 id 替换的膨胀在
   FTS5 segment 墓碑里：只 VACUUM 对 `_fts_data` 无效；optimize 把墓碑变空闲页；
   optimize+VACUUM 把 72k/207k 从 190.9/112.5MiB 降到 133.8/83.0MiB
   （−29.9%/−26.2%），耗时 2.5s/1.7s，需约 2 倍空闲空间。任何其他连接持事务时
   VACUUM 等满 5s 后 `SQLITE_BUSY`，所以 `aurora db vacuum` 必须是显式停服操作；
   本轮未实现 CLI，避免在产品未确认停机文案时引入破坏性入口。
6. **审计兜底窗口：生产不可达，已加守卫。** 生产只有 2 处 token 服务装配
   （CLI 与 container），都传 `TransactionAuditBus` 和真实 txManager；兜底只服务
   测试、bench 与非事务装配。新增 `RecordsAuditInTx()` 与两个组合根守卫测试，
   临时换回普通 bus 会使守卫失败。
7. **viper：删除无效的 AutomaticEnv，钉住 3 个显式变量。** 文档只承诺
   `AURORA_API_KEY`/`AURORA_SERVER_HOST`/`AURORA_SERVER_PORT`；裸 AutomaticEnv
   实际匹配 `HTTP.TIMEOUT`/`LOG.LEVEL` 这类未文档化名字，并优先于 BindEnv/配置/
   默认值。未采用 SetEnvPrefix 方案，避免无声扩大约 18 个键的环境面。
8. **推送：未执行。** `main` 相对 `origin/main` **ahead 85+、behind 0**，工作区
   干净；远程是 `git@github.com:pplmx/aurora.git`。是否推送由用户决定。

## 2. 基准复核（摘要）

详见 [phase16-bench.md](phase16-bench.md)（环境、原始日志、三轮表、稳定机协议）。

| 指标            |                                     本轮复现 |                   文档 | 判定               |
| --------------- | -------------------------------------------: | ---------------------: | ------------------ |
| 投票 API        |        195.2–196.1ms → 1.585–1.610ms，122.9x | 191.2ms → 1.79ms，107x | 复现（新臂更快）   |
| repo GetResults |      2049.7–2087.7ms → 5.328–5.361ms，387.5x |                   369x | 复现               |
| 100k 选择性搜索 |                        125.7–857.1x（18 组） |               127–859x | 复现               |
| 10k 搜索        |                                    6.0–77.7x |                  6–79x | 复现               |
| 10k 导入        |             7.53–7.57s → 1.427–1.464s，5.27x |    7.34s → 1.34s，5.5x | 方向成立，幅度 −4% |
| 服务端 JSON     | history 387.5µs、balance 82.2µs、NFT 177.7µs |     380.9/81.6/174.0µs | 复现（≤2.1%）      |
| token 审计      |                              p50 −6.8%…−8.1% |            −6.2%…−7.6% | 复现               |

不可独立复现项：lottery 100k 225x 没有 bench/ 配对 LIKE 臂（只有 FTS 侧
1.608–1.624ms，与文档 1.583ms 一致）；10k 导入三处数字来自不同 harness。
方法边界：共享机外部负载、overlay FS、`-benchtime` 依赖；报告给出固定二进制、
≥1s benchtime、三轮交错、双向 A/B 的稳定机协议。

## 3. WithTx 批量写入

详见 [phase16-withtx.md](phase16-withtx.md)。

- `WithTx` 复制体继承只写能力 `ftsBulkWritable`；读仍走 LIKE（连接池看不到未提交
  行）。`SaveBatch` 在调用方事务内用 `SAVEPOINT aurora_lottery_bulk_fts` 包住
  触发器提升写入；失败 `ROLLBACK TO`+`RELEASE`，行与 DDL 一起还原。
- 72k：调用方事务 + 4 并发读者 29,277.5→11,640.5ms（2.52x）；141×512 块
  28,554.0→12,606.6ms（2.27x）；无额外负载 20,930.6→7,714.6ms（2.71x）；池路径
  +1.9%（噪声）。正确性：16 次带载运行 base==fts==72,000，触发器 3，
  integrity ok，146k–442k 次并发读采样 0 错；SIGKILL 恢复、回滚、失败注入、
  复用 rowid 均通过。
- 限制：生产导入不经过 WithTx，链上创建是单条；长事务写锁 11.6s（72k 单块）
  超过 5s busy timeout；事务内读仍 LIKE；每块提升触发器使 schema_version +6。

## 4. FTS 回填与 VACUUM

详见 [phase16-fts-maintenance.md](phase16-fts-maintenance.md)。

- 分块回填：7 张表、4 种形态、chunk=2048；单语句持锁 2.5–4.6s，分块 p95
  0.055–0.208s，但总时长 +8%–83%，并发写者最大等待仍 3.0–3.1s；SIGKILL 后
  部分索引可幂等续做（34,816/72,000 → 补 37,184 行，3.0s），但整体不优于
  单条回填。**NO-GO**，仅加注释。
- VACUUM：只 VACUUM 72k 190,916→187,748KiB（−1.7%），`_fts_data` 不变；
  optimize 单独把墓碑转 freelist；optimize+VACUUM 72k→133,776KiB（−29.9%）、
  207k→83,020KiB（−26.2%）。备份的 `VACUUM INTO` 不清墓碑，bloat 快照仍很大。
  建议 `aurora db vacuum -y`（内部 optimize 7 表 → VACUUM → checkpoint，输出
  前后大小/耗时/integrity），必须停服；本轮不实现。

## 5. 审计与配置

详见 [phase16-audit-config.md](phase16-audit-config.md)。

- 生产装配：CLI `newTokenService` 与 `container.Open`（API/桌面共用）都传
  `TransactionAuditBus` + 真实 SQLite txManager；`recordEvent` 的兜底只在 bus 无
  recorder 或 tx 为 nil 时触发，生产两条件均不成立。剩余 62 处兜底用户都是
  测试/bench/内存装配；`NewServiceWithoutTx` 生产零调用。
- 新增 `RecordsAuditInTx()` 只读能力判定，container/CLI 各加守卫测试；换普通
  bus 后守卫失败。方案 B（严格构造器）与 C（删除兜底）未采用，取舍已文档化。
- viper：删除 `cmd/aurora/cmd/root.go` 与 `internal/config/config.go` 的
  `AutomaticEnv()`；保留 3 个显式 `BindEnv`。新增
  `TestInitConfig_IgnoresDottedEnvKeys` 与 `TestLoad_EnvSurfaceIsExplicit`，
  恢复 AutomaticEnv 时两者失败。

## 6. 门禁（本轮最终代码）

| 检查                   | 结果                                                         |
| ---------------------- | ------------------------------------------------------------ |
| `just verify`          | **通过**，3m59s（共享机 load 56–85，耗时高于空载）           |
| 根 `just race`         | **通过**，3m15s（properties race 191.0s）                    |
| 全量桌面 race          | 运行中/结果见提交说明；本轮生产改动涉及 config/lottery/token |
| 10k 导入复跑           | **1.407s**（`ImportEndToEnd/10000`，负载下）                 |
| lint / 格式 / markdown | lint 0 issues；gofmt/goimports 无差异；rumdl 全部 clean      |
| 推送                   | 未执行；`main` ahead 78、behind 0、工作区干净                |

## 7. 建议

1. **VACUUM 入口**：若接受“停服 + 约 2 倍空闲空间”，实现 `aurora db vacuum -y`
   （optimize→VACUUM→checkpoint），并在 CLI 文档/三语 i18n/repocheck 中固化；
   否则维持手工 `sqlite3` 方案。
2. **基准**：在空载专用机按 phase16-bench 协议重跑；为 lottery 100k 补一个同进程
   LIKE 对照 bench，消除“225x 不可独立复现”的缺口；修正文档中的 10k 导入口径。
3. **WithTx**：当前无生产调用方；若未来做“预检+同事务批量写入”，可直接使用该
   能力；512 条块约 90ms，避免单块 72k 的长写锁。
4. **推送**：等你明确指示后再 `git push`；当前分支无落后提交，推送是快进。

## 8. 本轮提交

- `9069f963` test(audit): guard the production transactional audit wiring
- `da96b89c` fix(config): drop the ineffective AutomaticEnv surface
- `45b0950a` perf(lottery): bulk-write FTS inside a caller transaction
- `a9816cf6` docs(quality): record why backfill stays atomic and how to reclaim bloat
- `8b030a42` docs(quality): verify benchmark claims on a loaded shared machine
- 本文件及修正为 docs 提交

全部本地提交，未推送。
