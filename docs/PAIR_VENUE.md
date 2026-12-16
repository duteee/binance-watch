# 期现配对的交易所接口与核验边界

[internal/venue](../internal/venue/venue.go) 提供 `Inspect`、`Submit`、`Query`。配对策略已移除。存量退出服务只向适配器提交永续减多、现货回购和还款。下表还列出适配器用于历史指令查验的方向，旧借币、卖出与开多指令仅按原编号核查。适配器只处理指定的单步请求。构造函数 `NewBinance` 不读取环境变量，不触网，不下单。只有显式传入专用账户的 API Key 和 HMAC Secret 并调用方法，才会向交易所发起签名请求。

**测试范围是本机模拟交易所。** 未使用真实密钥，未借币、还款、下单或转账。生产端的账户权限、余额刷新延迟、利息结算、成交顺序和可用容量尚未实测。官方参数与测试通过均不能替代账户验收。

## 账户和单位

- 支持 USDT 计价、基础资产完全相同的可交易永续与经典全仓 `MARGIN_1` 交易对。合约账户要求单资产和单向持仓。拒绝自动把带倍率的合约换成同名现货。代码不修改杠杆、不切换模式、不转账，也不支持逐仓借币、全仓专业版或统一账户。资产代码只接受大写 ASCII 字母与数字。
- `PerpEquity` 使用 U 本位单资产账户的 `totalMarginBalance`。`AvailablePerp` 使用 `availableBalance`。`PerpQty` 为有符号基础币数量，正数表示多头。合约账户与持仓明细逐币比对。`LiquidationPrice` 取该合约持仓风险字段，空仓时为 0。见 [合约账户接口](https://developers.binance.com/en/docs/catalog/core-trading-derivatives-trading-usd-s-m-futures/api/rest-api/account) 和 [合约持仓查询](https://developers.binance.com/docs/derivatives/usds-margined-futures/trade/rest-api/Position-Information-V3)。
- `MarginEquity` 使用全仓 `totalNetAssetOfBtc` 按 BTCUSDT 现货买一估值，若为负数则用卖一。该值受汇率与交易所报告精度影响。`AvailableMargin` 只统计全仓 USDT 的 `free`，不把抵押品总价值或潜在借款算入。全仓 `MarginLevel` 沿用交易所口径，无负债时在适配器中设为 0。见 [全仓账户详情](https://developers.binance.com/en/docs/catalog/core-trading-margin-trading/api/rest-api/account)。
- `Borrowable` 为当前可借基础币数量，`FreeBase` 为该币可用量，`DebtPrincipal` 是本金，`Debt` 为本金加已记录利息。`OtherDebts` 按其他资产列出本息合计。`OtherPositions` 按交易对列出其他非零合约仓位。`OtherOrderCount` 统计其他标的的全仓、合约常规和条件挂单，当前标的分别列在 `MarginOpenOrders` 与 `PerpOpenOrders`。账户明细缺失、持仓冲突或挂单列表未知时，核账失败。
- `SpotMin` 和 `PerpMin` 表示最小名义额，单位 USDT。`SpotMinQty`、`PerpMinQty`、最大量、数量步长及借还额度均为基础币数量。`BorrowMin`、`RepayMin` 来自全仓资产信息。该接口没有给出独立的借还步长，系统保守限制还款精度为基础资产精度与 8 位小数之间的较低值，借入量还须对齐现货和永续的下单步长。尘额可能需要人工处理，不能视为已还清。参阅 [杠杆资产与交易对](https://developers.binance.com/en/docs/catalog/core-trading-margin-trading/api/rest-api/market-data)、[现货过滤器](https://developers.binance.com/docs/binance-spot-api-docs/filters)、[合约交易规则](https://developers.binance.com/docs/derivatives/usds-margined-futures/market-data/rest-api/Exchange-Information)。

## 单步执行

| 步骤 | 发送方式 | 确认依据 |
|---|---|---|
| 借币、还款 | 全仓 `POST /sapi/v1/margin/borrow-repay`，独立的 `BORROW` 或 `REPAY` | 取得 `tranId` 后用同一路径 GET 按 `txId` 查询，校验终态 |
| 全仓卖出、回购 | `POST /sapi/v1/margin/order`，`LIMIT IOC`，`NO_SIDE_EFFECT`，取消时不自动还款 | 客户端订单号、交易对、方向、原数量、价格、终态和实际成交量 |
| 永续开多、减多 | `POST /fapi/v1/order`，`LIMIT IOC`，`positionSide=BOTH`，卖出带 `reduceOnly=true` | 同上，另核对只减仓标记 |

全仓和合约委托均可按 `origClientOrderId` 查原单。收到 ACK、处于挂单中、网络中断、响应残缺、回报矛盾或未知错误时返回 `venue.ErrUnknown`。仅明确拒绝或终态零成交可以释放原操作。终态部分成交按已成数量返回，适配器绝不会自动补单。见 [全仓订单与成交记录](https://developers.binance.com/en/docs/catalog/core-trading-margin-trading/api/rest-api/trade) 和 [合约订单与成交记录](https://developers.binance.com/en/docs/catalog/core-trading-derivatives-trading-usd-s-m-futures/api/rest-api/trade)。

借还有单独的编号语义。`Request.ID` 是本地意图编号，`Request.TxID` 必须来自交易所。借还结果未知但已收到交易所编号时，`Result.ID` 保留该编号。未收到时须从账户明细人工核对流水号，再查原记录。适配器不会根据余额变化、最近一笔交易或金额相似性推断成交。只接受同资产、同金额、同交易类型查询、经典全仓手动流水、相同流水号和符合原请求时间范围的记录。校验窗口为本地意图前 5 秒至后 60 秒。异常时继续停开，不能凭未找到记录重复借还。参阅 [币安借还接口](https://developers.binance.com/en/docs/catalog/core-trading-margin-trading/api/rest-api/borrow-repay)。

## 成本、时间与请求预算

- `NextHourlyRate` 和 `PerpTakerRate` 都是小数。前者是下一小时借币利率预估，未知时拒绝新增借款。后者是合约账户费率参考，不代表实际成交手续费。参阅 [下一小时利率](https://developers.binance.com/en/docs/catalog/core-trading-margin-trading/api/rest-api/borrow-repay) 与 [合约手续费率](https://developers.binance.com/docs/derivatives/usds-margined-futures/account/rest-api/User-Commission-Rate)。
- 现货优先读取 `FULL` 的逐笔成交。缺失时按交易所订单号查询 `/sapi/v1/margin/myTrades` 或 `/fapi/v1/userTrades`，最多 1,000 条，限时 1.5 秒。只有成交量核对通过、明细完整时才按币种汇总到 `Fees`。单一计费资产同时返回 `Fee` 与 `FeeAsset`。两组字段不可重复相加。多币种费用不混加为 USDT。若均价和实际成交量已确认但费用仍缺失，保留成交，设置 `FeesKnown=false`。资金费不在订单手续费中。
- 快照要求盘口有效且数据采集不超过 3 秒，合约盘口另检查交易所时间。现货买卖一接口缺少逐笔时间，只能检查本地请求耗时。数量与价格未对齐或剩余买卖一深度不足时拒绝发送。限价和可见深度不能保证同时成交。
- 交易对规则和参考费率最多缓存 60 秒。为降低全账户挂单查询权重，连续读取不同币种时，500 毫秒内可共用同一批账户快照。时间按最早采集时点计算。同币重复核账、读失败、发送委托或查单都会使上次可用的核账凭证失效，每次 `Submit` 只消耗一次检查结果。
- 签名请求限制在 `api.binance.com` 与 `fapi.binance.com`，禁用跳转。错误只报告接口、状态和代码，隐藏请求签名及原始响应。收到 HTTP 429 或 418 后遵循 `Retry-After`，缺失时暂停至少 60 秒。此机制只覆盖本实例，不能替代多进程共享的交易所请求预算。无标的参数的合约挂单接口权重较高，参阅 [全部常规与条件挂单](https://developers.binance.com/en/docs/catalog/core-trading-derivatives-trading-usd-s-m-futures/api/rest-api/trade)。

## 本机复测

```powershell
go test -count=1 -cover ./internal/venue
go vet ./internal/venue
```

测试使用注入的本地 `httptest` 服务。包括 HMAC、交易域名、限价和只减仓、未知借还、精确流水号、部分成交、混合费用、异常持仓、过期盘口、限频、重定向、凭据脱敏和单次核账并发抢占。
