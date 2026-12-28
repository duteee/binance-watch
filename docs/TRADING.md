# 多市场交易

## 从一笔模拟单开始

仓库的 [config.json](../configs/config.json) 选择 `paper`，`liveTrading` 关闭。按 [README](../README.md) 启动前后端，在「交易」打开交易中心。环境显示在标题与确认按钮中。选择「现货」，填入 `BTCUSDT` 和 20 USDT，核对买卖价与交易规则，确认模拟买入。成交后在「持仓」点「平仓 / 保护」，可改数量或选择退出委托。未成交的挂单可以在「当前委托」查单和撤单。闪兑先询价，再确认有时效的报价。

`risk.capitalUsdt` 只在第一次创建该环境账本时初始化本金。默认值 100 USDT。准备测试大面值合约时，先给模拟环境配置足够的本金，计入交易规则、杠杆和手续费。编辑已有账本的配置不会充值。风险面板与交易中心的可用额是本系统管理的现金扣除预留后的估算值。

## 网页断线与后台保护

关闭网页不会暂停已授权策略，也不会取消已受理的交易操作。若提交后没有收到响应，请先核对原委托编号、当前持仓和成交，尤其要逐项核对紧急全平后的残仓。服务端接到指令不代表交易所已成交。点击确认前的表单、未确认的报价和未送达服务端的请求都不会自动执行。

手动仓的全局移动止损按当前通道执行。多市场按持仓以来多仓最高价的跌幅或空仓最低价的反弹幅度触发，无需先盈利。原单市场通道还要求峰值浮盈先达到阈值。绑定策略的仓位由原策略退出规则管理。详情见[后台运行检查](HEADLESS_OPERATIONS.md)。

## 交易范围

| 市场 | 本地模拟 | 官方模拟 | 实盘代码 | 交易行为 |
| --- | --- | --- | --- | --- |
| 现货 `spot` | 支持 | 支持 | 已接入 | 买入、卖出本账本持仓。现货不允许卖空 |
| 杠杆 `margin` | 支持 | 关闭 | 已接入 | `cross` 全仓、`isolated` 逐仓，做空需显式允许借币。借币仓退出发送自动还款参数 |
| U 本位 `futures` | 支持 | 支持 | 已接入 | 线性合约，包括可交易的永续和交割合约 |
| 币本位 `coinm` | 支持 | 支持 | 已接入 | 按交易所合约面值和张数计量，按反向合约计算损益 |
| 期权 `options` | 支持 | 已接测试端点，需双边报价 | 已接入 | 在有效期内按合约单位提交限价委托。卖方开仓另需授权与标的许可 |
| 闪兑 `convert` | 支持 | 关闭 | 已接入 | 从 USDT 或本账本已兑换资产询价，确认后兑换到目标币种 |
| 组合保证金 | 简化共用抵押 | 关闭 | 已接 PAPI | 全仓杠杆、U 本位和币本位合约共用账户风险额度 |
| P2P `p2p` | 独立钱包 | 关闭 | 历史、授权查询和商家广告 | 用户在币安完成真实下单、付款、核实收款和放币 |
| 到期结算 | 读取公开记录 | 需账户回报 | 需账户回报 | U 本位和币本位交割、期权行权或到期归零 |

这里的「已接入」指实现了服务端 API 适配。真实账户权限、地区限制、成交和资金结算均未实盘验收。范围限于表中产品，不含机构大宗交易、跟单、理财、法币出入金、账户划转和提现。

### 组合保证金

在本地配置的 `binance` 中将 `portfolioMargin` 设为 `true`，重启后端。原通道有持仓或在途委托时禁止切换，切换后需重新确认杠杆。该配置默认关闭，程序不会替用户开通或变更币安账户模式。官方模拟不开放此通道。

- 本地模拟按账本共用抵押。可用额扣除挂单预留和组合仓位浮亏，不使用浮盈追加开仓。界面显示模拟权益、可用额和初始保证金。未模拟分档维持保证金、抵押品折扣、跨品种抵消优惠和强平流程。
- 实盘需已开通相应账户与 API 权限。全仓杠杆、U 本位及币本位的私有交易走 [PAPI](https://developers.binance.com/en/docs/catalog/advanced-trading-derivatives-trading-portfolio-margin/api/rest-api/trade)。该模式禁止逐仓。现货、期权和闪兑沿用各自的接口。提交合约或全仓杠杆委托、调整合约杠杆时，客户端需带 `portfolio=true`。
- 服务启动后及运行中定期读取[账户风险](https://developers.binance.com/en/docs/catalog/advanced-trading-derivatives-trading-portfolio-margin/api/rest-api/account)。新增组合仓位前再次检查账户状态、保证金和目标持仓。可用余额返回空值时，按权益减初始保证金与挂单损失估算，返回零时按零处理。账户状态异常或数据过期时停开，仍允许核对并尝试平仓。

### P2P

在交易中心打开「P2P」。本地模拟初始化独立的 10,000 CNY 和 100 USDT，固定模拟买价 7.02、卖价 6.98，每笔以 USDT 计量。买入冻结虚拟法币，卖出冻结 USDT。未付款可取消，15 分钟后自动解冻。模拟付款后需确认收款并放币才能完成。挂起订单重启后保留。此钱包不参与策略权益、组合抵押或紧急全平。

实盘可用[历史订单接口](https://developers.binance.com/docs/c2c/rest-api/Get-C2C-Trade-History)，指定起止时间时每次最多查 30 天。有 [P2P Agent 权限](https://github.com/binance/binance-skills-hub/blob/main/skills/binance/p2p/references/agent-sapi-api.md)可额外查询广告、进行中订单、详情及支付方式标识。点击广告进入[币安官方交易页面](https://www.binance.com/en/skills/detail/binance/p2p)，在币安完成下单、支付、核实到账、放币或申诉。交易中心会切换到「进行中」，返回页面时重新查询订单。本系统不代付，不会根据付款通知自动放币。

商家可另行授权创建固定价广告、改价、上线、下线和关闭广告。创建时请求保持下线。仅允许给已下线的固定价广告改价，改价和上线前重新核对原广告、数量、价格、付款方式和限额。付款方式须有稳定标识，只有名称或标识变化时禁止上线和改价。创建、改价和上线受本地单笔名义金额上限约束。交易所已上线的广告可能继续成交，暂停策略或停止服务不会下线广告。回报不明确时禁止重发并暂停新增风险。保留原授权，先在「我的广告」和币安核对结果，再明确确认人工复核。

### 自动交割和行权

后台按交易规则中的到期时间处理受管合约，永续合约不参与。到期后本地待触发委托和模拟挂单失效，远程订单先查清最终状态。后台无需到期合约仍有盘口，也不会补发市价平仓单。

- 模拟交割只接受对应合约对、到期时间一致的公开交割价。期权匹配[公开行权记录](https://developers.binance.com/en/docs/catalog/core-trading-derivatives-trading-options/api/rest-api/market-data)的合约代码、到期时间、行权价和行权结果，按认购或认沽的内在价值结算。结算费用按模拟结算名义额的 0.1% 估算。
- 签名环境的交割合约需同时核对交易所自动交割订单、各笔成交的加权均价、数量、方向与费用。回报提供已实现盈亏时也会对照开仓成本核算。期权需匹配[账户行权记录](https://developers.binance.com/en/docs/catalog/core-trading-derivatives-trading-options/api/rest-api/trade)中的数量、币种、金额与费用。缺少记录或回报矛盾时保留仓位并暂停新开仓，约每 30 秒重试。若交易所未提供完整记录，请在币安核查，程序不会凭仓位消失推断结算。
- 同一个快照保存资金变动、移除仓位和结算记录，避免重启后重复入账。在「交割记录」查看最近 500 条的数量、结算价、费用、净损益和回报编号。账本金额以 USDT 估算，实际资金变动以交易所账单为准。

### 委托方式

- 本地跟踪止损从挂单起就按同一侧报价更新极值，买单看卖一，卖单看买一。按金额开仓的本地条件单触发时，按当时价格和汇率重算数量，最多取原委托数量。本地模拟逐档检查剩余金额。签名市价单按数量提交，行情跳动和深度不足仍会造成滑点，最终花费可能超过估算。
- 杠杆借币前必须确认基础币可用、冻结、借款及利息，以及报价币可用余额。回报缺字段时先核对账户。相关字段见[全仓与逐仓账户](https://developers.binance.com/en/docs/catalog/core-trading-margin-trading/api/rest-api/account)和[组合保证金账户](https://developers.binance.com/en/docs/catalog/advanced-trading-derivatives-trading-portfolio-margin/api/rest-api/account)。
- 现货、杠杆、两类合约支持 `MARKET`、`LIMIT`、`STOP`、`STOP_LIMIT`、`TAKE_PROFIT`、`TAKE_PROFIT_LIMIT`、`TRAILING_STOP` 和平仓 `OCO`。限价有效期可选 `GTC`、`IOC`、`FOK`，仍需市场和标的支持。期权仅限 `LIMIT`。策略自动提交期权或请求快速平仓时用带价格边界的 IOC，滑点未设置时按 50 个基点计算。
- 签名通道中，现货和杠杆 OCO 使用原生订单列表，按两张子单的累计成交核算。合约单个条件单使用 `algoOrder`，触发后跟踪实际子订单。合约双向止盈止损、现货与杠杆跟踪止损由服务端本地监控，触发后提交市价单。合约读取账户持仓模式，单向退出指定只减仓，双向退出绑定多空方向。
- 本地模拟用公开盘口前十档撮合，GTC 保留剩余数量，IOC 取消未成交部分，FOK 要求全部成交。条件单在后台按买卖价检查。模拟不复刻队列优先级、网络时延、强平、借贷利息、资金费和真实手续费等级。闪兑按公开 USDT 价格换算并估算费用。
- 交易规则来自各市场的 `exchangeInfo`。按金额开仓会向下取整到交易步长，显式数量和价格须满足交易规则。签名买入现货或杠杆时，按成交明细扣除基础币手续费，可退出数量向下取整，不足一手的零头按成本计入权益，在交易中心单独显示，不计入可平仓数量或可动用现金。受管的基础币、零头、待成交预留和闪兑资产不能重复用作其他交易对的报价资金。杠杆自动还款后要在交易所复核利息和剩余负债。非 USDT 报价需要相应的 USDT 换算行情。无双边盘口、无法估值或账户不符会拒绝提交。
- 一个市场、账户类型、标的和方向只能有一笔受管持仓，同一持仓一次只接受一笔在途委托。已有退出委托期间，先撤该单再改用另一种退出。未成交挂单可能使该仓位的本地自动退出延后。**本地保护依赖服务运行和网络连通**，监控间隔与市价执行均无法保证退出价格。

## 环境、凭据和权限

在后端启动环境中设置变量，见 [.env.example](../.env.example)。Go 服务读取进程环境，不自动加载文件。`BT_EXEC_MODE` 优先于 `execution.mode`。下表列出默认账户的启动方式。多市场通道可在顶部「账户管理」切换已授权账户。给账户「开启后台」后，切走仍会执行该账户已启用的策略和退出规则。自建签名账户仅通过本机或 HTTPS 向后端提交凭据。请勿把密钥写进仓库。详见[账户与备份恢复](SQLITE_ACCOUNTS.md)。

| 模式 | 启动配置 |
| --- | --- |
| `off` | 禁用交易 |
| `paper` | `binance.liveTrading=false`，不装载签名密钥 |
| `demo` | `binance.liveTrading=false`，配置 `BINANCE_DEMO_API_KEY`、`BINANCE_DEMO_API_SECRET`、`BT_CONTROL_TOKEN` |
| `live` | 单独的本地配置开启 `binance.multiMarket=true`、`binance.liveTrading=true`，配置 `BINANCE_API_KEY`、`BINANCE_API_SECRET`、`BT_CONTROL_TOKEN`。实盘禁止行情代理 |

使用 HMAC 类型的密钥。服务不对缺失的模拟接口回退到实盘。雷达和策略仍读取主站公开行情，官方模拟下单会重新读取模拟市场的交易规则、盘口和账户，报价和可选合约可能不同。模拟和实盘密钥不能相同。实盘密钥变量名可用 `binance.apiKeyEnv` 与 `binance.apiSecretEnv` 指定。多市场签名请求使用固定交易所域名，不跟随重定向或行情地址覆盖。控制令牌在「风控中心」输入，仅在当前页面内存中使用。只在本机使用开发服务。

签名环境下以下开关分别默认关闭。配置值为 `1` 时启用。

| 开关 | 作用 |
| --- | --- |
| `BT_AUTO_TRADE` | 允许已启用策略从当前雷达市场开仓。已持有策略仓位的退出规则仍会运行 |
| `BT_ALLOW_BORROW` | 允许明确选择自动借币的杠杆订单。策略杠杆空单使用全仓 |
| `BT_ALLOW_LEVERAGE` | 允许合约杠杆修改，要求受管仓位与委托已清空并核实目标合约。修改交易所设置可能影响同一账户内其他交易 |
| `BT_ALLOW_OPTION_SHORT` | 允许期权卖方开仓。风险预算参考标的价值，无法覆盖全部潜在损失 |
| `BT_P2P_AGENT` | 启用实盘 P2P Agent 查询，需账户具备对应权限 |
| `BT_P2P_MERCHANT` | 需同时开启 `BT_P2P_AGENT` 且具备商家权限，允许逐笔确认广告操作 |

旧配置 `multiMarket=false` 保留原单市场通道。该通道也需要 `BT_AUTO_TRADE=1` 才能自动开仓，实盘授权和账户监控见[原风控说明](RISK_REMODEL.md)。原通道的私有流、补记外部退出等功能没有自动迁移到多市场通道。切换前须先在原环境核实旧持仓和未决委托。

## 对账与异常

账本、订单、策略信号和审计在 `data/trader.sqlite3` 中按账户 ID 隔离。旧 `data/trading/<mode>/portfolio.json` 首次导入对应默认账户。默认账户密钥变更会触发指纹校验，请先核对原账本。不要通过删除快照或数据库解除风控。

1. 同一账户内，交易中心手动开仓与策略新仓共享单笔限额、仓位数、现金预留、总敞口、价差、日亏和回撤检查。策略仅对当前雷达池内标的开仓。手动订单可指定池外有效标的，黑名单仍生效。本地条件单触发时按最新盘口、账户和风险限制重新校验并替换原预留。切换市场后，旧策略持仓保留开仓时的退出规则，后台使用原市场的盘口、K 线及规则所需的 24 小时行情。每个分批止盈步骤只执行一次。
2. 发单前先写入意图，只有确认的成交增量才入账。超时、矛盾回报或未知结果保留原编号并阻止新增风险。先查原订单和交易所成交记录，不要换编号重发。闪兑只接受一次，同样等待原报价状态确认。
3. 后台约每 3 秒轮询未决委托和持仓行情，约每 20 秒核对签名账户受管持仓、刷新闪兑估值。请求耗时、限流会延长间隔。账本对单边交易费用按 0.1% 估算。外部交易、未受管资产、资金费、借款及交割可能使账户与账本不同，需在交易所独立核实。
4. 暂停和紧急全平只针对指定账户，其他后台账户继续运行。暂停会阻止新开仓，后台尝试撤销策略开仓余单。手动挂单仍保留，已发出的交易请求可能在撤单确认前成交。紧急全平会停开、等待在途提交、尝试撤单并退出受管持仓。闪兑余额、借款和外部仓位需另行处理。暂停时仍可将本账本的闪兑余额换回 USDT，需先确认之前的闪兑已经结清。核对剩余仓位和未决单后再恢复。回撤锁需先人工暂停、结清持仓与委托、复核后单独重置。
5. 多账户官方模拟和实盘开始运行时，密钥必须能读取现货账户 UID。身份未确认或与其他账本冲突时禁止新增风险，保留退出与核账。见[币安账户身份核验](SQLITE_ACCOUNTS.md#币安账户身份核验)。
6. 重置回撤仍须人工暂停。普通现货零头保留在账本并按成本计入权益。借币产生的零头、未核对的闪兑和未结清的闪兑资产会阻止重置。暂停或紧急退出返回保存失败时，当前进程保持停开，重启前须核实持久化状态、残仓和未决单。

### 重启后查不到原订单

发单意图落盘后、请求送出前发生中断时，交易中心可能留下 `SUBMITTING` 或 `UNKNOWN`。服务重启只查原编号，不会自动重发。先在币安核实对应账户、市场和时间段内的挂单、订单历史、成交及资金变动。有成交、借款、冻结或其他疑点时保留原单继续核对。

确认未送达后，在「当前委托」选择「核对未送达」并核实完整编号。此入口只对提交满 1 分钟且未满 7 天、没有受理证据和成交的签名委托开放。后台用原编号查询两次，其间读取该标的提交前 10 秒至提交后 30 秒的订单和成交历史。OCO 核对两张子单，合约条件单额外核对条件单历史。只有两次都明确返回 `-2013`、历史均为空时才把本地记录标为 `EXPIRED` 并释放预留。接口异常、时段内有交易或其他证据不足时保留风控锁。

核对成功会写入审计记录并保留人工暂停。再次核对余额和持仓后再手动恢复。`POST /api/trading/reconcile` 需要控制授权、当前环境、原客户端编号和与二者绑定的确认值。该操作不会向币安发起下单或撤单请求。

## 本地接口与验证

完整字段见 [OpenAPI](../api/openapi.yaml)。`GET /api/trading` 返回环境、权限、持仓、委托、闪兑记录、组合风险、到期时间和结算记录。`POST /api/trading/p2p` 按 `mode` 和 `action` 查询或操作 P2P。`GET /api/trading/book?universe=spot&symbol=BTCUSDT` 返回盘口和数量规则。以下例子只用于本地模拟，配置控制令牌时需要额外发送 Bearer 授权头。

```powershell
$base = "http://127.0.0.1:8080/api/trading"
$ticket = @{
    mode = "paper"
    requestId = [guid]::NewGuid().ToString("N").Substring(0,24)
    universe = "spot"
    symbol = "BTCUSDT"
    action = "OPEN"
    side = "LONG"
    type = "MARKET"
    usdt = 20
}
Invoke-RestMethod -Method Post -Uri "$base/orders" -ContentType "application/json" -Body ($ticket | ConvertTo-Json)
```

`go test ./...` 用合成回报验证签名路由、部分成交、撤单、组合保证金、到期结算、P2P 钱包和商家广告等功能。以下公开接口检查不发送密钥。期权模拟环境若返回正常合约信息但抽样盘口均为空，测试标记跳过。浏览器脚本需安装 Playwright 1.48 或更新版本和 Chromium，可用 `BT_HEADLESS_CHROME` 指定已有浏览器。脚本用临时目录启动本地模拟，零散余额、核对未送达、交割明细与商家改价在浏览器内使用拦截的测试数据。

```powershell
$env:BT_PUBLIC_SMOKE = "1"
go test -count=1 -v ./internal/trading -run '^TestPublic((Demo)?Books|SettlementHistory)$'
npm --prefix frontend run build
go build -o bin/trading-smoke-server.exe ./cmd/server
node scripts/trading_ui.cjs
```

官方接口参考可查阅[现货模拟](https://developers.binance.com/en/docs/products/spot/demo-mode/general-info)、[杠杆](https://developers.binance.com/en/docs/catalog/core-trading-margin-trading/api/rest-api/trade)、[U 本位](https://developers.binance.com/en/docs/products/derivatives-trading-usds-futures/general-info)、[币本位](https://developers.binance.com/en/docs/products/derivatives-trading-coin-futures/general-info)、[期权](https://developers.binance.com/en/docs/products/derivatives-trading-options/general-info)和[闪兑](https://developers.binance.com/en/docs/catalog/core-trading-convert/api/rest-api/trade)。
