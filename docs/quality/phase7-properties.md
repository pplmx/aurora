# 阶段 7：历史 Bug 属性测试补强

**日期：** 2026-12-11  
**基线提交：** `7c0394ea`（工作区另有并行 agent 的未提交改动，见第 6 节）  
**输入：** [phase1-bug-map.md](phase1-bug-map.md) 中仍标为「替代回归」的簇  
**范围：** 仅新增测试文件与本文档；未改生产代码、未改既有测试。

## 1. 结论

1. **9 条历史 Bug 从「仅回归」升级为「属性测试 + 回归」**，分布在 4 个簇：
   序列化/反序列化（B069、B071、B072）、排序/分页（B075）、输入边界/校验
   （B082、B085、B086、B088）、幂等/重复提交（B062）。
2. 新增 9 个 rapid 属性测试，默认每个 100 组生成输入，全部使用随机生成的
   密钥、数字、记录集或畸形输入；不依赖固定样例，参数互换（from/to、名称/所有者、
   timestamp/height/id 次序）会使断言失败。
3. **在修复前行为上逐一反证失败。** 从 `HEAD` 做临时只读检出，复制新测试后分别
   模拟各 Bug 的旧实现；9 个属性都按预期失败并给出生成输入（证据见 5.2）。
   这证明测试能区分修复前后，而不是对当前实现无判别力。
4. 本次未覆盖的相邻条目仍为「替代回归」，原因见第 4 节；没有删除或弱化任何既有
   回归测试。
5. **阶段 8 更新：** B001/B031/B063/B092/B110/B116 已由
   [phase8-properties.md](phase8-properties.md) 属性化；下表未覆盖清单以阶段 8 为准。
6. **阶段 8 复核更正：** B073/B077 早已由阶段 1 的
   `properties/token_history_paging_property_test.go` 两个属性覆盖
   （`TestTransferHistoryPagesPartitionTheStream` /
   `TestTransferHistoryPagingIgnoresUnreadableAuditRows`）；本文件第 4 节曾把
   它们列为未转换，属于漏检，已移除该行并以
   [phase8-properties.md](phase8-properties.md) 为准。

## 2. 方法与范围

- **生成器：** `pgregory.net/rapid v1.3.0`，每个属性默认 100 组输入；失败时打印
  seed、完整生成值和可复现命令。
- **真实路径：** 领域属性直接调用真实 service/repository，复用各包既有的
  in-package mock/fixture（`NewMockRepository`、`NewInmemRepo`、
  `setupLotteryTestDB`、`fakeTokenServiceFull` 等）；B062 走
  `container.Open()` 的真实 SQLite 组合根；B069 同时覆盖 `extractByPath` 与
  完整 `Fetcher.FetchData`。
- **只新增文件：** 未修改 `properties/` 既有测试、各包既有测试或生产代码。
- **参数判别力：** 生成值刻意让字段可区分，例如 token/NFT 审计载荷同时断言
  from/to、id/name/owner 的精确字段位置；B069 在同一 JSON 对象里放两个不同的
  数字兄弟节点；B075 按 `(timestamp DESC, block_height DESC, id)` 计算期望全序。

## 3. Bug → 属性测试映射

| Bug  | 簇              | 属性测试（文件:测试名）                                                                                    | 断言的不变量                                                                                                                                                                                                               |
| ---- | --------------- | ---------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| B069 | 序列化/反序列化 | `internal/infra/http/fetcher_number_property_test.go:TestExtractByPathPreservesGeneratedNumberLexemes`     | 生成 17–40 位整数（末位为奇数，超出 float64 精度）及带小数/指数形式的数字，`extractByPath` 返回逐字符一致的原始 lexeme；兄弟数字不同，取错叶子即失败。                                                                     |
| B069 | 序列化/反序列化 | `internal/infra/http/fetcher_number_property_test.go:TestFetcherPreservesGeneratedLargeNumbers`            | 同一契约经真实 `Fetcher.FetchData`：`OracleData.Value` 等于源 JSON 数字的精确文本，绝不出现 `1e+16` 之类的 float 格式化。                                                                                                  |
| B071 | 序列化/反序列化 | `internal/domain/token/service_payload_property_test.go:TestAuditPayloadsEncodeGeneratedKeys`              | 随机密钥（含任意二进制字节）经 create/mint/transfer/burn 后，链上 payload 全为可打印 ASCII；`mint\|symbol\|b64(to)`、`transfer\|symbol\|b64(from)\|b64(to)`、`burn\|symbol\|b64(from)` 字段位置精确，base64 解码回原 key。 |
| B072 | 序列化/反序列化 | `internal/domain/nft/service_payload_property_test.go:TestNFTMintPayloadEncodesGeneratedOwner`             | NFT mint payload 为 `id\|name\|b64(owner)`，全可打印，owner 字段严格等于生成的 32 字节公钥的 base64；id/name 字段同样精确。                                                                                                |
| B075 | 排序/分页       | `internal/infra/sqlite/lottery_ordering_property_test.go:TestLotteryListOrderIsTotalAcrossSameSecondDraws` | 同秒/同高度的随机 draw 集，`List`/`ListMatching` 都按 `(timestamp DESC, block_height DESC, id)` 全序返回；重复读取稳定；任意页大小的分页拼接等于全序，不重不漏。                                                           |
| B082 | 输入边界/校验   | `internal/api/handler/base64_property_test.go:TestMalformedBase64IsAClientError`                           | 随机畸形 base64（非法字符、长度非 4 的倍数、中部 padding）经真实 token balance / NFT list handler 一律 400 `INVALID_BASE64`，绝不 500；生成器先自证这些值确实无法被 `StdEncoding.DecodeString` 解码。                      |
| B085 | 输入边界/校验   | `internal/domain/token/validation_property_test.go:TestZeroAddressOwnershipRules`                          | 仅全零 owner 被 `ErrZeroOwner` 拒绝且不落库/不入金；非零 owner 成功且初始余额正确；near-zero（仅 1 个非零字节）owner 必须被接受。                                                                                          |
| B086 | 输入边界/校验   | `internal/domain/token/validation_property_test.go:TestZeroAddressOwnershipRules`                          | mint/transfer 仅全零 recipient 被 `ErrTransferToZero` 拒绝，且供应量/余额无副作用；near-zero recipient 成功并精确入账。                                                                                                    |
| B088 | 输入边界/校验   | `internal/domain/nft/validation_property_test.go:TestNFTZeroAddressRules`                                  | NFT mint 仅全零 owner、transfer 仅全零 recipient 被 `ErrZeroAddress` 拒绝；near-zero 地址被接受；拒绝时集合与所有权不变。                                                                                                  |
| B062 | 幂等/重复提交   | `properties/import_property_test.go:TestLotteryImportIsIdempotentAcrossReimports`                          | 生成带真实 VRF 证明的记录集，首次导入全部成功；篡改已存记录的 `Verified` 与 VRF 公钥后再次导入同一文档：导入 0 条、每条原因均为 `exists`，已存的 `Verified=false` 与空公钥不被覆盖。                                       |

合计：**9 个 bug ID / 9 个属性测试 / 4 个簇**。原有回归测试
（`TestExtractByPath_PreservesExactNumberLexemes`、`TestWritePayloadsArePrintable`、
`TestNFTService_MintPayloadIsPrintable`、`TestLotteryRepository_GetAll_SameSecondIsNewestHeightFirst`、
`TestTokenHandler_Balance_InvalidBase64`、`TestCreateToken_RejectsZeroOwner`、
`TestTokenMutations_RejectZeroRecipient`、`TestMintNFTUseCase_RejectsZeroCreator` 等）
全部保留，未做任何修改。

## 4. 仍为替代回归的条目与原因

以下条目与本次簇相邻，但不在本轮转换范围；`phase1-bug-map.md` 中的状态保持
「替代回归」，本文不改变该映射（映射由总报告维护）：

| 条目           | 仍为回归的原因                                                                                                                                  |
| -------------- | ----------------------------------------------------------------------------------------------------------------------------------------------- |
| B016/B021/B023 | 均为「单一 sentinel → HTTP 状态码/错误码」的映射关系，已由 `TestClassifyError_*` 表驱动测试逐条锁定；生成属性只会重复该映射表，识别力增量很小。 |
| B030/B027/B024 | 需要 HTTP 中间件、转发头或 CORS 的装配语义；现有 handler/middleware 回归覆盖，属性化需要重建整套路由而非领域不变量。                            |
| B067           | 缺陷是「链上审计块在验证前序列化」的特定调用顺序；现有 use case 测试已直接观察该顺序，属性化需要可观测的 chain 序列化钩子。                     |
| B076           | 无界 list 的修复是 handler 分页上限，属于表示层参数钳制，现有 handler 分页测试已覆盖边界。                                                      |
| B004/B008      | 并发/多进程账本高度；属性测试运行在单进程，无法真实重建第二个进程或 SQLite busy 竞争。                                                          |
| B111           | CLI 表面：fix 同提交的直接 CLI 回归已覆盖（阶段 6 复核）；B110/B116 已在阶段 8 属性化。                                                         |
| B003/B048/B099 | 阶段 1 已标注豁免并在后续补测；不属于本轮簇。                                                                                                   |

## 5. 验证命令与结果

### 5.1 当前实现（工作区）

```bash
cd /workspace/aurora

# 新增文件格式
gofmt -l -w <9 个新测试文件>        # 无输出
goimports -l <9 个新测试文件>       # 无输出

# 触及包
CGO_ENABLED=0 go test -count=1 \
  ./internal/infra/http/ ./internal/domain/token/ ./internal/domain/nft/ \
  ./internal/api/handler/ ./internal/infra/sqlite/ ./properties/
# 结果：6 个包全部 ok（properties 约 12s，sqlite 约 5s）

# 根模块全量
CGO_ENABLED=0 go test ./... -count=1
# 结果：全部 ok（properties 约 15s，internal/repocheck 约 2.5s）。
# 说明：中途一次运行时 repocheck 因另一 agent 的 formal/README.md 指向
# 当时尚未创建的 docs/quality/phase7-formal.md 而失败；该文件由对应 agent
# 补齐后已通过。本任务未修改该链接或文件。

# race（properties 包，全量）
CGO_ENABLED=1 go test -race -count=1 ./properties/
# 结果：ok，153.8s

# race（其余新增测试，定向）
CGO_ENABLED=1 go test -race -count=1 ./internal/infra/http/ \
  -run 'TestExtractByPathPreservesGeneratedNumberLexemes|TestFetcherPreservesGeneratedLargeNumbers'
CGO_ENABLED=1 go test -race -count=1 ./internal/domain/token/ \
  -run 'TestAuditPayloadsEncodeGeneratedKeys|TestZeroAddressOwnershipRules'
CGO_ENABLED=1 go test -race -count=1 ./internal/domain/nft/ \
  -run 'TestNFTMintPayloadEncodesGeneratedOwner|TestNFTZeroAddressRules'
CGO_ENABLED=1 go test -race -count=3 ./internal/api/handler/ -run 'TestMalformedBase64IsAClientError'
CGO_ENABLED=1 go test -race -count=1 ./internal/infra/sqlite/ \
  -run 'TestLotteryListOrderIsTotalAcrossSameSecondDraws'
# 结果：全部 ok（sqlite 定向 race 约 33.5s）

# 多种子重复，排除单次幸运种子（-run 表达式与上面相同）
CGO_ENABLED=0 go test -count=5 ./internal/infra/http/ -run 'TestExtractByPathPreservesGeneratedNumberLexemes|TestFetcherPreservesGeneratedLargeNumbers'
CGO_ENABLED=0 go test -count=5 ./internal/domain/token/ -run 'TestAuditPayloadsEncodeGeneratedKeys|TestZeroAddressOwnershipRules'
CGO_ENABLED=0 go test -count=5 ./internal/domain/nft/ -run 'TestNFTMintPayloadEncodesGeneratedOwner|TestNFTZeroAddressRules'
CGO_ENABLED=0 go test -count=5 ./internal/api/handler/ -run 'TestMalformedBase64IsAClientError'
CGO_ENABLED=0 go test -count=3 ./internal/infra/sqlite/ -run 'TestLotteryListOrderIsTotalAcrossSameSecondDraws'
CGO_ENABLED=0 go test -count=3 ./properties/ -run 'TestLotteryImportIsIdempotentAcrossReimports'
# 结果：全部 ok

# lint（触及包）
golangci-lint run ./properties/... ./internal/infra/http/... \
  ./internal/domain/token/... ./internal/domain/nft/... \
  ./internal/api/handler/... ./internal/infra/sqlite/...
# 结果：0 issues
```

### 5.2 修复前行为反证（临时检出，不修改工作区）

用 `git archive HEAD` 在 `/tmp/aurora-prefix` 建立干净检出，复制 9 个新测试，
再按历史缺陷分别改回旧逻辑后运行对应测试。生产工作区从未被修改。

| 模拟的旧行为                                                       | 失败测试      | 观察到的失败                                                                          |
| ------------------------------------------------------------------ | ------------- | ------------------------------------------------------------------------------------- |
| `extractByPath` 去掉 `UseNumber`，数字按 float64 解码并 `%v` 输出  | B069 两个测试 | `OracleData.Value = "1e+16", want "10000000000000001"`                                |
| token mint/transfer/burn payload 用 `%s` 输出原始 key 字节         | B071          | `audit payload "burn\|P000002\|…" contains non-printable byte 0x18`                   |
| NFT mint payload 的 owner 用 `%s` 输出原始字节                     | B072          | `mint payload "…\|aj5Kgdbcbi\|\v\x82…" contains non-printable byte 0x0b`              |
| `lotteryNewestFirst` 只按 `timestamp DESC`，索引改回单列 timestamp | B075          | `List order = [...006 ...004 ...], want [...004 ...006 ...]`（同秒/同高度次序错误）   |
| `decodeKey` 返回未包装的 stdlib base64 错误                        | B082          | `token balance with malformed base64 returned 500, want 400`（body `INTERNAL_ERROR`） |
| 去掉 token `ValidateOwner` 的全零判断                              | B085          | `CreateToken with the all-zero owner = <nil>, want ErrZeroOwner`                      |
| 恢复 B085、仅去掉 recipient 全零判断                               | B086          | `Mint to the all-zero recipient = <nil>, want ErrTransferToZero`                      |
| 去掉 NFT `Validate`/`ValidateRecipient` 的全零判断                 | B088          | `Transfer to the all-zero recipient = <nil>, want ErrZeroAddress`                     |
| 去掉导入的 `GetByID` exists 判断（回落 `INSERT OR REPLACE`）       | B062          | `re-import stored 1 record(s), want 0`                                                |

结论：9 个属性在修复前均失败、在当前 HEAD 均通过，具备判别力。

## 6. 残余风险

- **生成空间不是证明。** 每个属性默认 100 组输入；rapid 会收缩出最小反例，但不能
  覆盖全部输入。数字生成固定 ≥17 位、末位为奇数，专门针对 float64 精度；若未来
  实现改为任意精度但仍改变指数写法，B069 仍会失败（断言是逐字符相等）。
- **B071/B072 只覆盖链上审计 payload。** 事件总线的 JSON payload 已由既有测试和
  HTTP 响应测试覆盖；NFT transfer/burn 的 payload 按设计不携带 key，因此 B072
  只针对 mint 的 owner 字段。
- **B075 是静态库属性的分页/排序。** 两个分页请求之间没有并发写；并发写入下的
  页漂移不在本属性范围。
- **B062 的「不覆盖」以两个可观测标记验证**（`Verified` 与 VRF 公钥行），不是逐
  字节快照比较；文档字段相同的正常覆盖与篡改修复在 SQLite 层不可区分。
- **B082 只覆盖两个最常用的 decode 入口**（token balance、NFT list）；其他
  token/NFT/voting 路由共用同一 `decodeKey`/分类表，由既有回归测试覆盖。
- **B085/B086/B088 是领域边界属性**；API 状态码映射由既有 handler 测试锁定，
  本属性不重复断言 HTTP 层。
- 工作区存在并行 agent 对 `formal/`、`bench/`、`justfile` 的未提交改动；本次验证
  未修改或清理这些文件。验证期间 `internal/repocheck` 曾因 `formal/README.md`
  指向尚未创建的 `docs/quality/phase7-formal.md` 失败，该文件补齐后已恢复；最终
  全量测试通过。

## 7. 变更文件

新增：

- `properties/import_property_test.go`
- `internal/infra/http/fetcher_number_property_test.go`
- `internal/domain/token/service_payload_property_test.go`
- `internal/domain/token/validation_property_test.go`
- `internal/domain/nft/service_payload_property_test.go`
- `internal/domain/nft/validation_property_test.go`
- `internal/infra/sqlite/lottery_ordering_property_test.go`
- `internal/api/handler/base64_property_test.go`
- `docs/quality/phase7-properties.md`

未修改：生产代码、既有测试、`phase1-bug-map.md`、`final-report.md`、`formal/`、
`bench/`、`justfile`。无 git commit/push。
