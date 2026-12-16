# USDⓈ-M 账户风险与成交核对

`internal/account` 负责监控 USDT 合约账户、核对逐笔成交及费用，并向执行层报告是否应停止新增风险。仅支持单向持仓、单资产保证金和 USDT 计价的活动仓位。账户禁用交易、双向持仓、联合保证金、活动仓位报价币不符或关键回报缺失，都会阻止开仓。

## 接入方式

`cmd/server/accounts.go` 在实盘路径创建监控。单市场与专用配对账户分别提供凭据、持仓范围、订单归属查询和独立流水目录。签名请求由调用方传入的凭据完成。包内不会读取环境变量、交易配置或密钥文件。唯一的远程写操作是建立和续期用户流，包内没有下单、撤单、划转或修改杠杆的接口。

| 方法 | 约定 |
| --- | --- |
| `account.New(cfg)` | 校验参数，创建或重放本地账户流水，初始停止开仓。返回错误时，调用方也应保持停开。 |
| `m.Run(ctx)` | 启动快照、流水补录和用户流，阻塞至取消且所有工作协程退出。替换同账户监控前先取消并等待返回。 |
| `m.Snapshot()` | 返回独立副本。每次读取都会重算快照及流水时效。每笔新增风险请求都应检查最新的 `Blocked`。 |
| `m.RequestRefresh()` | 异步请求完整账户快照，合并连续请求。该调用本身不保证完成查询。 |
| `m.Fills(symbol, orderID)` | 以交易对和交易所订单号查找已落账的逐笔成交，按成交时间和成交号升序返回副本。 |
| `m.Acknowledge()` | 仅在 `Ready=true` 时接受人工核对结果。不同复核原因会同时保留，一次 `ACK` 确认当前所有待复核项。 |

### 配置

- `Dir` 为必填流水目录。原生请求须提供 `APIKey`、`Secret`，仅支持 HMAC-SHA256。签名使用本机毫秒时间戳，`recvWindow=5000`，应校准系统时间。
- `APIBase` 和 `WSBase` 同时留空时，使用 `https://fapi.binance.com` 与 `wss://fstream.binance.com`。明确提供时必须是同一受支持环境。演示环境可用 `https://demo-fapi.binance.com` 或 `https://testnet.binancefuture.com` 配 `wss://fstream.binancefuture.com`。用户流自动拼接 `/private/ws/<listenKey>`。也支持仅用于测试的回环 IP 地址对 `http://127.0.0.1:端口` 与 `ws://127.0.0.1:端口`。拒绝跳转和混用域名。
- 内部测试或自有认证层可注入 `Config.Source` 和独立的 `AccountID`。`Source` 的快照、成交、收入和订阅方法可并发调用，须遵守上下文取消。`Stream.Close` 须解除阻塞的 `Read`。
- `Symbols()` 返回要逐个核对的交易对，例如本地持仓和待处理订单涉及的交易对。`Owns(symbol, clientID, orderID)` 必须核对本地委托记录。REST 补录可能没有 `clientID`，需按交易对和订单号查找。没有匹配或省略回调时视为外部成交。
- `OnChange()` 可用于通知上层刷新展示。回调在监控锁外同步调用，可能并发，须快速返回。时间自然推移导致的过期需主动读取 `Snapshot()` 检查。

### 风险门槛

`Limits` 中的百分比采用百分数，例如 `10` 代表 10%。零值使用下表默认值。具体阈值属于应用的风险偏好，未经策略实盘校准。

| JSON 字段 | 默认值 | 有效范围 | 停开条件 |
| --- | ---: | --- | --- |
| `maxMarginPct` | 80 | (0, 100] | 初始保证金占权益的比例达到或超过上限 |
| `minLiquidationPct` | 10 | (0, 100] | 任一持仓距强平线的百分比小于或等于下限 |
| `maxAgeSec` | 45 | 10 至 3600 | 本地当前时间距快照查询开始超过上限，或时间倒退 |

`GET /fapi/v1/accountConfig` 核对账户模式，`GET /fapi/v3/account` 读取余额及持仓数量，`GET /fapi/v3/positionRisk` 读取方向、标记价格、强平价和浮动盈亏。两个持仓响应中的非零数量必须逐一一致。参见 Binance 的[账户接口及收支历史](https://developers.binance.com/en/docs/catalog/core-trading-derivatives-trading-usd-s-m-futures/api/rest-api/account)和[持仓风险与账户成交接口](https://developers.binance.com/en/docs/catalog/core-trading-derivatives-trading-usd-s-m-futures/api/rest-api/trade)。

| 快照 JSON 字段 | 含义 |
| --- | --- |
| `asOf`、`wallet`、`equity`、`available` | 查询开始时间、钱包余额、保证金余额和可用余额。优先使用 `assets` 中的 USDT 行。权益或可用余额非正即停开。 |
| `initialMargin`、`maintenanceMargin`、`marginPct` | 初始保证金、维持保证金和 `100 × initialMargin / equity`。当权益非正时比例占位为零。维持保证金达到权益也会停开。 |
| `positions`、`gross` | 仅含非零仓位。`side` 为 LONG 或 SHORT，`qty` 为正数。总名义敞口为各仓 `qty × markPrice` 之和。 |
| `minLiquidationPct` | 持仓中最小的强平距离。多仓为 `100 × (标记价 − 强平价) / 标记价`，空仓反向计算。越过强平线时距离为负。没有仓位时返回零，持仓强平价为零时视为未知并停开。 |
| `blocked`、`ready`、`review`、`reasons` | `blocked` 是新增风险的最终拦截结果。`ready` 表示当前数据和门槛均已通过，此时可能仍有 `review` 待核对。`reasons` 列出拦截原因。 |
| `connected`、`lastEvent`、`lastHistory`、`since` | 用户流连接状态、本次运行最后一条新增有效推送的时间、最后成功补录区间的截止时间和累计流水起点。时间用 UTC，尚无记录时为 Go 零时间。 |
| `fees`、`funding`、`recent` | 按原币种累计实际手续费和资金费，最近 40 条流水按入账顺序展示。不会默认将 BNB 等资产折算成 USDT。 |

账户快照默认每 15 秒查询，时效阈值较紧时取 `maxAgeSec / 3` 和 15 秒的较小值。私有流更新会提前触发查询，连续请求间保留两秒间隔。核对成交归属、查询失败、发现新增事件后仍未获得对应完整快照、当前连接未完成补录、补录游标超过五分钟或出现本地存储错误，都会阻止新增风险。执行层应独立处理减仓、退出和保护单。

## 断线与补录

1. 通过 `POST /fapi/v1/listenKey` 取得用户流凭据，每 30 分钟用 `PUT` 续期。主动关闭本地连接时不删除可能被同账户其他进程复用的租约。参见[用户流租约 API](https://developers.binance.com/en/docs/catalog/core-trading-derivatives-trading-usd-s-m-futures/api/rest-api/user-data-streams)和[用户流事件规范](https://developers.binance.com/en/docs/products/derivatives-trading-usds-futures/user-data-streams)。
2. 每 15 秒发送一次 WebSocket Ping，接收超时为 40 秒。检测到断线、租约到期、续期失败或关键事件解析失败时停止开仓。曾建立的连接意外中断会留下人工复核记录。重试等待从两秒递增至最多 30 秒。
3. 断线期间 REST 仍会工作。首次启用从过去 15 分钟开始，之后从上次游标向前重叠五分钟。每两分钟补录一次，失败后 30 秒重试。断线、重连和资金费通知可提前触发。开始新连接后，须先获取完整持仓，再用本次连接所覆盖的交易对完成补录，才可解除数据等待状态。
4. 先读取 `GET /fapi/v1/income`，再对 `Symbols()`、交易所仓位、近期流水及佣金和已实现盈亏记录中出现的交易对取并集，逐个请求 `GET /fapi/v1/userTrades`。每页上限 1000 条，满页时按毫秒区间递归拆分。单毫秒也达到上限时保持停开，避免以不完整的页推进游标。
5. 未识别的成交、追加保证金警报、账户配置变更和条件委托触发失败都会要求复核。重连本身不清除复核记录。核对交易所持仓、委托终态、逐笔成交、费用、本地仓位及保护单以后，才能由操作方确认恢复。

## 逐笔成交与费用口径

- `ORDER_TRADE_UPDATE` 中仅 `x=TRADE` 产生 `FILL`。使用 `l` 和 `L` 作为该笔数量和价格，避免把累计成交量多次入账。`side` 为 BUY 或 SELL，`ts` 为成交时间，`realized` 为不含手续费的实现盈亏。订单号、成交号和收支流水号在 Go 中为 `int64`，JSON 中编码为字符串，避免前端整数精度损失。
- WS 与 REST 以 `symbol + tradeId` 合并同一笔成交。`fee` 正数表示成本，负数表示返还，`asset` 是手续费币种。`income` 中的 `COMMISSION` 和 `REALIZED_PNL` 只做成交核对，缺失匹配或金额差异超过 `1e-8` 时停止推进游标。
- `ACCOUNT_UPDATE` 中的 `FUNDING_FEE` 只是到账提示。累计资金费读取 `income` 中同类记录的 `amount`，按 `tranId` 去重，正数为收入，负数为支出。手续费、资金费已经反映在交易所余额中，计算可用资金时勿再扣一次。
- `Fills` 可能仅包含某笔订单的部分成交。补记前必须核对交易所订单终态、方向、累计成交量与逐笔合计，确认同一成交未被其他流程使用。监控不会自动推断仓位归属或修改策略账本。外部交易即使在两次快照之间已平仓，只要能从流水发现，也会要求核对。

## 持久化与边界

- 流水文件为 `Dir/usdm-<账户标识摘要>.jsonl`。原生账户摘要来自 REST 地址和 API Key，切换环境或更换密钥会生成新文件。文件不保存凭据和签名，包含敏感财务数据，应限制读取权限并备份。每条记录先落盘同步，再更新内存。异常截断、冲突或写入失败会阻止开仓，需离线核实后恢复。
- 每个目录和账户只允许一个写入进程。没有跨进程文件锁、自动归档和无限历史查询，重复检查索引驻留内存。重启会完整重放流水。长时间高成交量运行前应评估磁盘与内存占用。
- 自动回补最长六天。缺口更长会留下复核要求，更早区间须另行核账。没有配置或持有、且未在近期推送和收支中出现的交易对，可能遗漏断线期间无手续费且无实现盈亏的成交。超过重叠窗口才出现的迟到记录也可能遗漏。单次补录有 60 秒超时，交易对过多、限流或收入无法关联成交都会使监控停开。
- 快照来自多次 REST 请求，无法保证交易所级原子性。标记价格和强平价在两次查询之间可能变化。该包提供风险拦截信号，不保证成交、止损或资金安全。其他策略账户、现货资产、组合保证金和对冲腿仍需相应的独立风险约束。

## 本地验证

`go test -count=1 -cover ./internal/account` 运行回环 HTTP/WS 和内存替身测试，`go vet ./internal/account` 做静态检查。支持 cgo 的工具链可再运行 `go test -race ./internal/account`。测试使用临时目录和虚拟凭据，覆盖签名、快照交叉校验、时效、门槛、断线与续租、离线补录、外部成交、重复和冲突流水、回放及关闭流程。未连接真实账户或交易所演示账户，因此不构成实盘验证。
