# 阶段 14 极简重构：六个 ListMatching 包装收敛为一个泛型助手

**日期：** 2026-12-11
**起点：** `7047cbd1`（阶段 13 之后，`main`，工作区干净）
**状态：** 仅工作区改动，未提交、未推送
**关联：** [phase13-iteration.md](phase13-iteration.md) · [phase8-deadcode.md](phase8-deadcode.md) 5.3 · [final-report.md](final-report.md) 5.1

## 1. 结论

1. token、NFT、oracle 与 voting 的 sessions/candidates/voters 六个 `ListMatching*`
   包装体收敛为 `internal/infra/sqlite/search.go` 的一个泛型助手
   `listMatching[T any]`；六个包装体各剩一行调用，文档注释保留；`lottery.go` 未改。
2. 无行为变化：助手逐行复制原六份模板的公共流程（空词 → `likeContains` →
   `searchTable.where` → 无匹配短路 → 分页读）。SQL、排序、分页、错误与
   `ftsAvailable` 语义均未改。
3. 生产代码净 **−44 行**：全仓非测试 Go 50,890 → **50,846**，sqlite 包
   3,876 → **3,832**；测试 +116 行（1 个路由单测）。
4. 新增 `TestListMatchingRoutes`（4 个子用例，0.01s），钉住仓储级用例看不见的路由：
   空词不查库、索引判空短路、索引错误不回落扫描、回退 WHERE/参数/分页与错误透传。
5. 门禁全部退出 0：`just check`、`CGO_ENABLED=0 go test ./...`、`just lint`
   （0 issues）、`CGO_ENABLED=1 go test -race -count=1 ./internal/infra/sqlite/
   ./properties/`；既有测试零修改。
6. “删一半”仍不可达：总 Go 代码 160,212 = 生产 50,846 + 测试 109,366；一半总代码
   80,106 **大于全部生产代码 50,846**。可评审删除上限从 90–110 降至约 **61 行**
   （50 行 test-only 导出 + 约 11 行受守卫保护的 lottery 包装体）。

## 2. 改动

| 文件                                                 |           变化 | 说明                                            |
| ---------------------------------------------------- | -------------: | ----------------------------------------------- |
| `internal/infra/sqlite/search.go`                    |            +22 | 新增 `listMatching[T any]` 助手（含注释与空行） |
| `internal/infra/sqlite/token.go`                     |         +1/−12 | `ListMatchingTokens` 改为一行调用               |
| `internal/infra/sqlite/nft.go`                       |         +1/−12 | `ListMatchingNFTs` 改为一行调用                 |
| `internal/infra/sqlite/oracle.go`                    |         +1/−12 | `ListMatchingSources` 改为一行调用              |
| `internal/infra/sqlite/voting_sessions.go`           |         +1/−12 | `ListMatchingSessions` 改为一行调用             |
| `internal/infra/sqlite/voting_candidates.go`         |         +1/−12 | `ListMatchingCandidates` 改为一行调用           |
| `internal/infra/sqlite/voting_voters.go`             |         +1/−12 | `ListMatchingVoters` 改为一行调用               |
| `internal/infra/sqlite/search_list_matching_test.go` | +116（新文件） | 路由单测，生产计数不含测试                      |
| `internal/infra/sqlite/lottery.go`                   |              0 | 明确不改：repocheck 结构守卫与别名 SQL 在文件中 |

包装体从 12 行模板变成一行；以 token 为例：

```go
// 改前（nft/oracle/voting 三份同构，仅类型、searchTable 与方法名不同）
func (r *TokenRepository) ListMatchingTokens(term string, limit, offset int) ([]*token.Token, error) {
	like, ok := likeContains(term)
	if !ok {
		return r.ListTokens(limit, offset)
	}
	where, args, matched, err := tokenSearch.where(r.db, r.ftsAvailable, term, like)
	if err != nil {
		return nil, err
	}
	if !matched {
		return nil, nil
	}
	return r.listTokens(where, args, limit, offset)
}
```

```go
// 改后，文档注释与类型签名不变
func (r *TokenRepository) ListMatchingTokens(term string, limit, offset int) ([]*token.Token, error) {
	return listMatching(r.db, r.ftsAvailable, term, tokenSearch, r.listTokens, limit, offset)
}
```

助手本体（`search.go`，放在 `searchTable.where` 之后、`ensureFTSTable` 之前）：

```go
func listMatching[T any](database *sql.DB, ftsEnabled bool, term string, search searchTable, list func(string, []any, int, int) ([]*T, error), limit, offset int) ([]*T, error) {
	like, ok := likeContains(term)
	if !ok {
		return list("", nil, limit, offset)
	}
	where, args, matched, err := search.where(database, ftsEnabled, term, like)
	if err != nil {
		return nil, err
	}
	if !matched {
		return nil, nil
	}
	return list(where, args, limit, offset)
}
```

六个调用点只替换集合常量与分页读方法：

| 包装体                     | searchTable             | 分页读              |
| -------------------------- | ----------------------- | ------------------- |
| `ListMatchingTokens`       | `tokenSearch`           | `r.listTokens`      |
| `ListMatchingNFTs`         | `nftSearch`             | `r.listNFTs`        |
| `ListMatchingSources`      | `oracleSearch`          | `r.listSources`     |
| `ListMatchingSessions`     | `votingSessionSearch`   | `r.listSessions`    |
| `ListMatchingCandidates`   | `votingCandidateSearch` | `r.listCandidates`  |
| `ListMatchingVoters`       | `votingVoterSearch`     | `r.listVoters`      |

## 3. 行为等价论证

原六份包装体逐行相同，新助手按同一顺序完成同样的判断：

| 原包装体语句（六份相同）                                                       | 助手 / 调用点                                    | 等价理由                                                                                                                                                                                                              |
| ------------------------------------------------------------------------------ | ------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `like, ok := likeContains(term)`                                               | 同一行                                           | 同一函数、同一实参、同一 `like`/`ok` 使用方式                                                                                                                                                                         |
| `if !ok { return r.ListX(limit, offset) }`                                     | `if !ok { return list("", nil, limit, offset) }` | 六个 `ListX` 的定义都是 `return r.listX("", nil, limit, offset)`（token.go:232、nft.go:350、oracle.go:256、voting_sessions.go:55、voting_candidates.go:64、voting_voters.go:76），`list` 就是 `r.listX`，参数逐字相同 |
| `where, args, matched, err := xSearch.where(r.db, r.ftsAvailable, term, like)` | `search.where(database, ftsEnabled, term, like)` | 实参仍为 `r.db`、`r.ftsAvailable`、`term`、`like`；`searchTable` 常量未改，`where` 本体未改                                                                                                                           |
| `if err != nil { return nil, err }`                                            | 同一判断                                         | 错误不包装、不吞、不回落扫描                                                                                                                                                                                          |
| `if !matched { return nil, nil }`                                              | 同一判断                                         | 索引证明无候选时仍直接返回空页，不执行分页读                                                                                                                                                                          |
| `return r.listX(where, args, limit, offset)`                                   | `return list(where, args, limit, offset)`        | `list` 是原方法值，签名同为 `func(string, []any, int, int) ([]*T, error)`；limit/offset 原样传入                                                                                                                      |

其余等价性依据：

1. **泛型只做静态替换。** `r.listTokens` 等方法值把 `[]*token.Token` 与参数
   `[]*T` 统一，`T` 分别为 `token.Token`、`nft.NFT`、`oracle.DataSource`、
   `voting.Session`、`voting.Candidate`、`voting.Voter`；六处调用都由编译器推断，
   无显式类型实参、无接口断言、无反射、无运行时分支。`go build` 与全量测试已证实
   六处均能推断。
2. **分页读一行未改。** 六个 `listX` 的 SELECT、`ORDER BY`、`LIMIT ? OFFSET ?`、
   扫描与解码都在原文件原位置，`searchTable` 常量与 `likeContains`、
   `searchTable.where`、`ftsQueryTerm`、`ftsCandidates` 也未改。
3. **空词仍不触库。** 改前空词直接调 `ListX`，改后 `list("", nil, ...)`，都在
   `where` 之前返回。新增单测用 `nil` DB 证明这条路径没有数据库访问。
4. **`ftsAvailable` 读取时机不变。** 改前改后都在调用时读取字段并按值传入
   `where`，不存在提前/延后读取。
5. **lottery 保持原样。** `internal/repocheck` 的
   `TestTheThreeSurfacesShareOneDrawSearch` 要求
   `LotteryRepository.ListMatching` 方法体内出现 `lotterySearch.where(` 与
   `likeContains(`；其 `list` 还带 VRF key `LEFT JOIN` 的别名 SQL。本轮不折叠它，
   `go test ./internal/repocheck` 通过。
6. **既有测试零修改。** 没有改动任何现有测试文件；token/NFT/oracle/voting 的
   LIKE oracle、密集词回退、索引维护、false positive、索引错误路径全部原样通过。

## 4. 测试

新增 `internal/infra/sqlite/search_list_matching_test.go`（116 行，1 个测试函数、
4 个子用例，0.01s）。仓储级用例只能看到“结果相同”，看不到路由；这些子用例直接
调用助手，钉住 `list` 是否被调用及收到的实参：

| 子用例       | 场景                                                 | 断言                                                                                                  |
| ------------ | ---------------------------------------------------- | ----------------------------------------------------------------------------------------------------- |
| 空词分页     | `term="  \t "`，`db=nil`、`ftsEnabled=true`          | `list` 只调用 1 次，收到 `""`、`nil` args、原 limit/offset；`nil` DB 证明未查库                       |
| 索引判空短路 | 空 FTS 表 + 3 字符以上词，`broad=false`              | 返回 `(nil, nil)`，`list` 调用 0 次                                                                   |
| 索引错误     | 索引表缺失，`ftsEnabled=true`                        | 返回错误，`list` 调用 0 次（错误不回落扫描）                                                          |
| 扫描回退     | `term=" Go "`（2 字符），`db=nil`、`ftsEnabled=true` | 收到 `WHERE lower(id)… OR lower(name)…`、`["%go%","%go%"]`、limit/offset 透传；`errors.Is` 保住原错误 |

既有测试未改：`search_repo_test.go`、`*_search_test.go`、`search_property_test.go`
等全部保留并通过；全量测试同时覆盖 `internal/repocheck` 的 lottery 结构守卫。

| 检查       | 命令                                                                                                | 结果                                                                                              |
| ---------- | --------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------- |
| 格式 + vet | `just check`                                                                                        | 退出 0；gofmt/goimports 无差异，vet 无输出                                                        |
| 全量测试   | `CGO_ENABLED=0 go test ./...`                                                                       | 退出 0；sqlite 18.198s、properties 19.318s、repocheck 1.966s                                      |
| lint       | `just lint`                                                                                         | `0 issues.`，退出 0                                                                               |
| race       | `CGO_ENABLED=1 go test -race -count=1 ./internal/infra/sqlite/ ./properties/`                       | 退出 0；sqlite 122.124s、properties 167.658s                                                      |
| markdown   | `rumdl check docs/quality/phase14-shrink.md`                                                        | clean（本文件）                                                                                   |

## 5. 行数与删除上限

口径沿用 `final-report.md`：`git ls-files` 的已跟踪 Go 文件，生产 = 非
`_test.go` 行数。

| 口径                 |     改动前 |     改动后 |  变化 |
| -------------------- | ---------: | ---------: | ----: |
| 生产（全仓非测试）   |     50,890 | **50,846** |   −44 |
| 其中 sqlite 包       |      3,876 |  **3,832** |   −44 |
| 测试                 |    109,250 |    109,366 |  +116 |
| 总 Go 代码           |    160,140 |    160,212 |   +72 |

Diff 账目：六个包装体 `+6/−72`（每个净 −11），助手 `+22`（本体 21 行 + 1 行空行），
合计 **−44**。助手成本低于六份模板的删除量；本次净省落在阶段 8 预估的 40–60 行内。

“删一半”仍不可达，且本轮只改变其中极小的一部分：

| 口径                 |   行数 | 结论                                                                                                                             |
| -------------------- | -----: | -------------------------------------------------------------------------------------------------------------------------------- |
| 一半总代码           | 80,106 | **大于全部生产代码 50,846**（差 29,260）；删光生产也只减 31.7%                                                                   |
| 一半生产代码         | 25,423 | 需删除 50% 生产功能/表示层，违背“不破坏现有功能”                                                                                 |
| 本轮已实现可评审删除 |     44 | 占生产 0.087%                                                                                                                    |
| 剩余可评审上限       |  约 61 | 50 行 test-only 导出（阶段 8 4.3，未变）+ 约 11 行 lottery 包装体；后者需同时改 `lottery.go` 与 repocheck 守卫，不在本轮写作用域 |

与阶段 8 的结论一致：安全删除的可执行生产代码为 0 行，剩余项都是“表达重复”或
test-only 表面，删除它们要动测试或预留接口，收益与风险不成比例。本轮把
`ListMatching*` 重复项从 90–110 的复审上限中兑现了 44 行，其余 61 行保持原判。

## 6. 复跑命令

```bash
cd /workspace/aurora
just check
CGO_ENABLED=0 go test ./...
just lint
CGO_ENABLED=1 go test -race -count=1 ./internal/infra/sqlite/ ./properties/
gofmt -l -s $(fd -e go -E desktop .)
goimports -l $(fd -e go -E desktop .)
rumdl check docs/quality/phase14-shrink.md

# 行数
git ls-files '*.go' | grep -v '_test\.go$' | xargs cat | wc -l
git ls-files '*_test.go' | xargs cat | wc -l
git diff --numstat
```

## 7. 未完成与边界

- `lottery.go` 的 `ListMatching` 未折叠：repocheck 结构守卫要求其方法体保留
  `likeContains(` 与 `lotterySearch.where(`，且该文件的 `list` 带 VRF 别名 SQL；
  折叠需同时改守卫测试，本轮明确不做。
- 未提交、未推送；本轮改动只留在工作区，便于评审。
- 本轮只以生产 LOC 为指标：生产 −44，测试因新增路由单测 +116，总 Go 行数 +72。
- 未跑 `just verify`/桌面门槛：改动只在根模块 `internal/infra/sqlite`，桌面模块与
  覆盖率底线包（domain/app）未触及；已跑的表内门禁覆盖本层要求。
- `final-report.md` 与 `phase8-deadcode.md` 中的 90–110 等数字未改（共享文档不在
  写作用域）；本文件记录本轮实测值，后续汇总时以本文件为准。
