# 架构、运行边界与验证

先按任务选择入口。交易服务、离线风控审阅和历史数据助手分别拥有自己的数据目录和生命周期。[项目术语](../GLOSSARY.md)说明监控池、策略会话和委托意图等概念。

| 入口 | 组装内容 | 持久状态 |
| --- | --- | --- |
| [cmd/server](../cmd/server/main.go) | 真实公开行情、策略运行器、执行通道、账户监控与 Echo | `configs/` 和持写入锁的 `data/` |
| [cmd/review](../cmd/review/main.go) | 回环服务、禁用的执行通道、临时策略库、合成退出演练 | 操作系统临时目录，不加载生产配置 |
| [binance_qlib](../binance_qlib/README.md) | Python 命令行与 Tk 桌面助手，公开归档下载、转换、校验、增量更新 | 用户选定的缓存与数据集目录 |

## 策略定义到成交回报

| 边界 | 责任 |
| --- | --- |
| [策略草稿](../frontend/src/lib/strategyDraft.ts) | 保留编辑中的写法，按当前模式提交条件。试跑只访问校验和回测接口。 |
| [事件订阅](../internal/market/strategy_stream.go)与[账户路由](../cmd/server/events.go) | 多个账户共享公开行情连接，各账户独立消费。成交和持仓事件按发生账户分发。旧市场、旧版本或已停用账户的事件不能开启新仓。 |
| [事件判定](../internal/strategyx/events.go)与[滚动窗口](../internal/strategyx/event_window.go) | 主周期和同时确认的显式收盘一起交给 `StepWithEligibility`。独立收盘和盘中事件走 `StepEvent`。同一轮已确认的同刻收盘先统一评估，信号退出优先于反手，入场按优先级和定义顺序选择。实时、持仓后台和回放共用相同求值器。断线时清空连续观察的依据，保留已发信号的冷却与去重记录。 |
| [事件回放](../internal/strategyx/event_replay.go) | 合并事件文件与各周期收盘。同一毫秒不同标的的成交共享资金，同一标的按记录顺序逐笔推进。主周期与盘中撮合共用资金分配和费用计算。 |
| [仓位计划](../internal/strategyx/position_plan.go)与[加仓检查](../internal/execution/scale_in.go) | 预算先拆分，再按首笔成交额计算档位。两套交易账本复用原仓身份、版本、方向、浮盈和额度校验。加仓更新原仓均价和档位，沿用最初冻结的退出规则。 |
| [盘中价格保护](../cmd/server/price_protection.go) | 正常逐笔与收盘共用价格退出判断。行情不连续时重置公式窗口，保留价格极值和末价用于退出，禁止用积压的价格证据开仓或反手。 |
| [撮合和结算](../internal/strategyx/replay_execution.go) | 单币与组合共用可选历史深度、参与率、资金费与线性逐仓模拟。多个策略独立判定，同批共享资金、标的仓位和剩余深度。 |
| [模型授权](../internal/modelsignal/store.go)与[模型接口](../internal/api/model_signals.go) | 外部进程只读绑定行情、提交数值特征。先保存上报水位，再交由原账户策略评估。模型令牌不授予交易台操作权限。 |
| [编译器](../internal/strategyx/compile.go) | 将激活、入场、确认与退出交给同一条件编译器。条件树和[公式](../internal/strategyx/formula.go)复用[指标目录](../internal/strategyx/indicators.go)，公式依赖在编译期检查。 |
| [行情依赖](../internal/strategyx/market_plan.go) | 按实际使用的别名收集交易对、周期与历史窗口。进入后台后只保留退出和反手所需依赖。 |
| [行情对齐](../internal/strategyx/market_data.go)与[横截面排名](../internal/strategyx/market_rank.go) | 每批 `MarketData` 只属于一个市场。按预期收盘时间精确取值，将断档分成独立的指标窗口。同一时点的所有目标共享比较组、过滤结果和名次。 |
| [历史成分](../internal/universehistory/store.go)和[历史估算](../internal/universehistory/rebuild.go) | 行情引擎完成替换后记录实际名单，按市场与 UTC 日期归档。重建只接收显式候选、当前配置和当时已收盘的行情。两种来源都投影到[收盘时间线](../internal/strategyx/pool_history.go)。 |
| [组合请求](../internal/api/strategy_replay.go)与[行情规划](../internal/api/strategy_replay_history.go) | 钉住市场与最后可用收盘，合并各标的主图、排名、引用和成交额预热。只用成员并集规划数据，决策依赖当时的快照。 |
| [组合账户](../internal/strategyx/portfolio.go)与[资金分配](../internal/strategyx/allocation.go) | 每个标的持有独立策略状态。按统一时钟先处理退出，再对同一开盘的入场请求分配资金。单标的与组合共用[成交与费用计算](../internal/strategyx/backtest_fill.go)，不调用下单服务。 |
| [历史行情](../internal/api/strategy_history.go)、[实时行情](../cmd/server/strategy_market.go)与[后台行情](../internal/trading/background_market.go) | 先固定市场和截止时间，再加载所需行情。行情只用于评估。原市场后台从持仓恢复开仓时的比较组，使用原交易环境的公开行情。 |
| [逐根求值](../internal/strategyx/eval.go) | 每次评估使用独立数据和指标缓存。表达式只能请求截至当前下标的标量。缺失值保留未知状态，校验提示与运行期提示分别报告。 |
| [开仓限制](../internal/strategyx/eligibility.go)与[阶段推进](../internal/strategyx/stages.go) | 策略会话独立维护每条规则的进度。空仓开仓、持仓反手共用阶段判断。失去开仓资格时保留退出能力。 |
| [持仓事实](../internal/strategyx/fills.go) | 执行器将成交均价和已成交档位同步回会话。[回测](../internal/strategyx/backtest.go)、[前台](../cmd/server/sessions.go)和[后台](../internal/trading/background.go)统一以成交前最后一次收盘为计时起点。 |

用法和迁移细节见[策略编写指南](STRATEGY_RULES.md)、[组合回测指南](PORTFOLIO_BACKTEST.md)和 [Python 模型接入](PYTHON_MODELS.md)。

同一账户的决策按序推进。交易请求由独立任务提交，先到的成交或在途委托期间的退出事件等待原委托返回后再核对。异步执行前复查账户、行情来源、策略版本和开关，退出须匹配原持仓。显式开仓在预留和发送前校验期限，已发委托仍按原编号核账。账本提交后，只有新增成交才发出内部 `settledFill` 事件，持仓数量取自同一次账本更新。后台仅为被开仓余单撤销步骤挡住、尚未尝试提交的显式全平信号保留重试，持仓身份改变时丢弃。策略信号、提交、拒绝、成交分别记录。后端持续运行才会接收新事件，服务重启恢复持仓和冻结规则，滚动窗口重新积累。

## 一笔委托经过哪些模块

服务按配置选用一个执行管理器。默认的 [trading.Desk](../internal/trading/desk.go) 负责本地模拟、官方模拟和多市场实盘。旧单市场实盘继续由 `execution.Manager` 管理。两者共用策略运行器、行情池、风控页面和终端快照。市场支持、权限和限制见[多市场交易](TRADING.md)。

[组合保证金](../internal/trading/portfolio.go)按账户配置选择全仓杠杆和两类合约的私有接口。[P2P](../internal/trading/p2p.go)单独管理模拟余额、冻结和订单，实盘通过[签名适配器](../internal/trading/c2c.go)查询及管理广告。[到期检查](../internal/trading/expiry.go)先于持仓盘口刷新，避免合约下架后因盘口消失而无法对账。

```mermaid
flowchart LR
  Source[公开行情] --> Feed[feedRunner]
  Feed --> Market[market.Engine]
  Market --> Radar[异动检测]
  Radar --> History[(分市场异动记录)]
  History --> API
  Market --> Session[策略会话]
  Session --> Rules[strategyx.Engine]
  Rules -->|信号与退出事件| Manager[交易管理器]
  App[React 终端] -->|确认市场与持仓| API[Echo]
  API --> Manager
  Manager -->|先保存意图| State[(独立交易账本)]
  Manager --> Broker[本地撮合或交易所接口]
  Broker -->|提交或原编号查单| Report[orderreport]
  Report --> Settle[结算]
  Settle --> State
  Settle --> Logs[(SQLite 交易流水)]
  Market --> API
  Manager --> API
  API -->|快照与事件| App
```

浏览器的 WebSocket 订阅数量不控制行情、持仓监控和策略会话的生命周期。[异动雷达](../internal/market/radar.go)随实时行情更新，按市场、标的和规则跟踪条件从未命中到命中的变化。盘口可独立触发价差异动。回填和查询不产生事件，异动也不会提交到执行管理器。

[雷达设置](../internal/config/radar.go)沿用四个旧阈值字段，开关、涨跌幅周期、量比基准及冷却统一由 `scanner.radar` 管理。老配置按非零正阈值开启对应规则，量比基准继承旧值并限制在 70 分钟缓存内。保存仅涉及雷达时直接替换规则，不刷新行情池或交易路由。正在发现的监控池在安装时读取最新规则。更改某一项不清空其余规则的命中状态。单改冷却保留当前轮次，冷却期间的新一轮命中仍实时展示，期满不补写。后端重启后重新跟踪。

实时快照和历史事件共用 `RadarHit`，按顺序记录每个标签对应的周期、阈值、实测值等。实时返回所有当前命中，历史只保存本次新命中且不受冷却限制的项。旧记录不根据新配置反推阈值。行情表的统计窗口独立，不能通过表格列重算标签。

规则按项跟踪版本，变更期间到达的旧行情仍可用于未改动的规则。标的移出或切换市场时，[冷却缓存](../internal/market/radar_cooldown.go)只保留分市场、标的和规则的最近记录时间，离池后至多保留 24 小时和 16,384 个标的。旧行情和活动标记不会带回新序列。

[U 本位和期权盘口](../internal/market/book_derivatives.go)按合约分片订阅 `/public` 的 `@bookTicker`，U 本位继续在 `/market` 独立接收 `@miniTicker`。分片检查来源、更新时间和序号，断线立即撤回盘口，超过 60 秒没有更新也不再使用。终端和策略通过 `hasSpread` 区分零价差和缺少报价。盘口先到时，雷达可用中间价解释价差，价格序列不写入虚构成交。

[订阅计划](../cmd/server/subscriptions.go)只调节 U 本位普通盘口。默认实时覆盖整个池。均衡和节流按所有运行账户的[保护需求](../cmd/server/subscription_protection.go)取并集，之后才加上每个页面临时选中的标的。策略编译时收集 `spreadPct` 依赖，连同作用域、冻结退出和事件计划一起发布。变更后非阻塞通知盘口分片，定时核对也覆盖持仓和委托变化。旧单市场通道依赖共享买卖一，计划未就绪或计划所属市场已变化时也保守全订。页面只能增加显示需求，不能撤销其他消费者的需求。

模式切换不重新发现、不重置事件或行情时钟。[盘口分片](../internal/market/book_filter.go)按完整监控池保持分组，对仍有实时标的的连接只增减变化的合约。每个合约单独记录命令和确认状态。回执超时或反向命令被拒且先前结果未知时，先用 [LIST_SUBSCRIPTIONS](https://developers.binance.com/docs/derivatives/usds-margined-futures/websocket-market-streams/Live-Subscribing-Unsubscribing-to-streams) 核对，再补差异。查询也超时则退避，其他合约正常处理。U 本位盘口分片连续 60 秒没有有效报价时独立重连，心跳和订阅回执不延长时限。断线按最新需求重连，分片暂停期间保留在池标的的更新序号。新增实时需求要等有效首帧，期间按缺失处理。启用全池价差条件时可能没有可节省的盘口流量。

U 本位委托、成交和持仓变动只向后台投递合并通知。后台读取各运行账户的账本，核对行情源与账户身份，再增减池外的 `exitOnly` 标的。它们单独分片，不改变正常监控池的开仓范围。账本被替换或策略计划尚未就绪时，盘口先按全量保护处理。

U 本位的[价格分片](../internal/market/price_shards.go)各自记录有效推送。每 5 秒检查一次，超过 5 秒没有有效推送的分片共用一次 [价格 V2](https://developers.binance.com/docs/derivatives/usds-margined-futures/market-data/rest-api/Symbol-Price-Ticker-v2) 请求，仅接收仍断流且未被替换的分片数据。补价保留成交时间，拒绝过期、重复或时间异常的记录，不生成逐笔成交事件。连接连续 90 秒没有有效推送时只重连该分片。REST 响应和心跳均不延长此时限。

[均衡快照](../internal/market/book_snapshots.go)独立请求[币安 U 本位全市场买卖一](https://developers.binance.com/docs/derivatives/usds-margined-futures/market-data/rest-api/Symbol-Order-Book-Ticker)。每次权重 5，不采用该端点不可靠的已用权重响应头。接近预算上限时跳过，遇到限流遵守 Retry-After，进程内按端点保留截止时间，重连或切换市场也不会提前重试。每个合约用独立槽位撤销过期请求，报价满两个采样周期失效。仅终端全池展示和价差雷达读取快照，`BidAsk`、`Snapshot`、`EventSnapshot` 与 Redis 的 `LiveSnapshots` 仅用实时盘口。

[行情统计](../internal/market/traffic.go)在公共行情 TCP 连接上计数，包含握手、代理和加密开销，排除 IP/TCP 包头和重传。进程内各来源维护最近一小时的秒桶和后端当地自然日累计。多路复用的 REST 连接只分项列请求次数，多类策略共用连接单列混合行情。后台退出行情也纳入统计。按账户版本读取订阅原因，其他账户来源归入交易保护。

[期权逐笔](../internal/market/options_stream.go)与策略共用订阅协议，独立连接 `/public` 的 `@optionTrade`，按标的订阅并精确分发到合约。[期权量比](../internal/market/option_volume.go)按成交时间归入分钟桶。新成交迟到超过 15 秒时只触发历史核对。超前超过 2 秒的成交丢弃，允许范围内的时差由成交、盘口和快照共用同一窗口终点处理。中间价和成交分别更新量价条件，价格采样仍保留 900 毫秒间隔。成交和回补均不会推进主图价格、策略时钟或价格看门狗。

行情引擎先按合约核对价格时间，再写入报价、序列和分钟线。REST 补价使用请求开始时间，无法覆盖在途期间已恢复的 WebSocket 新价格。期权 REST 最新成交价单独标记，保留价格兜底用途，不生成实时盘口或雷达涨跌幅。U 本位盘口按流来源、更新时间和序号校验，不会被旧成交价的偏差过滤掉。币本位热备连接只有晋升后才分发。使用累计量差分的行情流跨越一分钟断档时，恢复首帧只重建基准。

期权量比统计最多使用 70 分钟。历史成交覆盖时间可以早于首条盘口价格，不能只用价格序列推算成交跨度。新成交进入前先检查大单滑出后的旧条件，快照在副本上复核，读取不会推进冷却或写入历史。

首次入池、断线和成交 ID 跳号都会暂停该合约的量价判断。[后台调度](../internal/market/option_recovery_worker.go)在订阅确认后启动回补，两个工作协程共享限速，使用非核心请求预算，失败退避重试。请求期间持续接收逐笔，HTTP 等待不占用行情锁。每次断线更新缺口标识，提交时检查行情源、序列和缺口，拒绝过期结果。

[最近成交](../internal/market/option_trade_history.go)使用 `/eapi/v1/trades` 公开接口，以合约和 `tradeId` 对应实时流的 `t`。逐笔按编号排序去重，检查缺口两侧、重叠记录及成交时间。[合并](../internal/market/option_recovery.go)在全部校验通过后一次提交，历史成交不逐条触发告警。最近页无法向前翻页时，只用已收盘且连续的分钟总量核对，整分钟成交量不会和重叠逐笔相加。滚动窗口边缘缺少精确时间时暂停对应量比，直到可以精确计算。只恢复历史或此前已命中的条件时同步当前标记，不补写旧告警。

[雷达历史](../internal/store/radar_sqlite.go)在 SQLite 分市场保存，内存每个市场最多保留最近 2,000 条。写入线程每秒批量追加，正常退出时刷盘。异常停机可能丢失尚未写入的记录。`GET /api/radar?universe=futures&limit=200` 最多请求 1,000 条，返回最近一次存储错误标记。浏览器重连后重新获取记录，断网期间未送达服务的行情无法还原。

1. [feeds.go](../cmd/server/feeds.go) 管理行情源的启动、发现、回填、订阅、看门狗与取消。每轮流都有独立身份，旧回调不能写入新流。行情发现保留完整交易规则，再由 [FilterSmallCaps](../internal/market/universe.go) 筛出可开仓范围。收紧过滤时先缩小范围，新增标的等交易所重新发现。成交量基准跟随实际订阅范围，重新入池时从首条推送重新累计。定期回填与断流检测独立运行，REST 补价不会重置 WebSocket 的断流计时。
2. 替换监控池时由 `WithTrackedSymbols` 保护在途委托和持仓的收集与本地更新。回调只访问内存行情，禁止回调执行管理器或访问网络。已被排除的存量标的以 `exitOnly` 保留，执行层会在发送开仓意图之前再检查一次。
3. [sessions.go](../cmd/server/sessions.go) 每 5 秒按已启用定义和持仓对账。切换市场丢弃旧会话，空仓策略切换周期重建 K 线和下标，持仓继续使用开仓时冻结的定义。[runner.go](../cmd/server/runner.go) 每秒检查新收盘线，与回测共用 [strategyx](../internal/strategyx/engine.go) 的决策逻辑。恢复持仓时跳过收盘时间不晚于开仓时间的 K 线。时间止损跨缓冲裁剪保留已持有根数，重启时缓冲之前的时长按策略周期折算。实时缓冲上限为 1,500 根分钟线，周线需要 10,080 根，只可停用保存或用于历史回测。
4. [多市场委托](../internal/trading/orders.go) 在账本锁外读取规则、盘口和账户，再在锁内检查风险、预留资金并保存意图。[结算](../internal/trading/settle.go) 只入账累计成交增加的部分。[后台监控](../internal/trading/monitor.go) 独立轮询各市场的未决委托、资产与存量仓位。原[单市场管理器](../internal/execution/manager.go) 使用 [exits.go](../internal/execution/exits.go) 管理退出，每 300 毫秒检查手动仓和旧无策略仓的全局退出规则。
5. [签名通道](../internal/trading/remote.go) 和[原单市场结算](../internal/execution/settlement.go) 都按原编号查单，共用 [orderreport](../internal/orderreport/report.go) 判断可确认的拒单与终态数量。成交量为零但包含成交明细或非零成交额等矛盾回报保留原意图。两套管理器各自恢复账本并对账。
6. 同一根 K 线触发多档止盈时，按声明顺序对剩余数量逐次减仓，遇到未确认的档位立即停止。实际成交后把档位与剩余数量一起保存，后续查单和重启均使用同一记录。旧账本缺少的档位不凭历史价格补猜。

## 配置和账户

- [操作授权](../internal/control/store.go)在恢复账户之前读取 SQLite。控制口令只保存随机盐和校验值，解锁凭据仅保存在内存。账户交易权限的发布顺序是先写库，再替换只读快照。各交易台持有绑定自身账户编号的读取函数，提交委托前复核，不依赖前台选择。
- [消息渠道](../internal/notify/channels.go)为每个账户的渠道生成独立本地编号。后端将凭据与账户、渠道绑定后加密入库。渠道配置在保存成功后发布，新建首个渠道会启动接收队列。编辑渠道保留投递协程和幂等身份，换目的地址需重新订阅。

- [config.Manager](../internal/config/config.go) 分开保留文件基线和生效配置。扫描设置、风险限制、监控池过滤和执行设置通过[完整表单](../internal/api/settings.go)更新。使用 `GET /api/config` 的当前值填充四段可写字段，显式提交零、布尔值与空数组。缺项和 `null` 会返回 400。多市场账户的风险参数、委托类型和最大滑点写入 SQLite，市场过滤和扫描参数写入共享配置文件。环境提供的通知地址、代理、监听地址、临时端点和未显式修改的模式不会随表单落盘。市场切换单独保存市场与对应默认端点。启动时提供的 `BT_API_BASE` 和 `BT_WS_BASE` 分别覆盖对应地址，切换市场后仍然生效。
- 公开行情支持五类市场。单市场执行只装配现货与 U 本位合约，且需要 `liveTrading`、`execution.mode=live`、控制令牌与交易凭据。公共行情镜像拒绝签名账户请求。未满足执行条件时信号可留痕，禁止下单。余额展示区分交易所可用余额、影子账本与未知值。
- [多账户管理器](../internal/portfolios/manager.go)维护当前账户与已开启后台的账户集合。每个账户独立运行[策略与交易监控](../cmd/server/account_runners.go)，持仓退出回调按来源账户分发。切到正在运行的账户复用原有任务。停止前等待已受理任务完成并复核风险。回测绑定提交账户。详见[账户与恢复](SQLITE_ACCOUNTS.md)。
- 公开行情按所有运行账户的持仓与待处理标的保留退出订阅。[跨币种行情请求](../cmd/server/shared_references.go)在同一行情源内合并，完整的已收盘结果只缓存到当分钟结束。市场切换按账户 ID 顺序锁定交易路由。终端仅接收当前账户的私有事件，切换后通过版本号丢弃迟到的旧事件。
- [hedge](../internal/hedge)、[venue](../internal/venue) 和 [account](../internal/account) 处理存量配对核查与退出，以及共用的账户观察能力。只有显式装载旧账本时才启动存量服务，旧配对开仓已退役。详见[存量退出](PAIRS_OPERATIONS.md)。

## 数据和故障处理

| 位置 | 负责的状态 | 失败处理 |
| --- | --- | --- |
| `data/trader.sqlite3` | 快照、现金流水、委托、成交、信号、平仓、审计及事件 | 保存意图后才发单。成交与对应账本变更在同一事务中提交。写入故障阻止新增风险 |
| `profiles`、`profile_selection` | 账户元数据、加密的自建签名凭据和当前选择 | 主密钥单独保管，无法解密时拒绝启用 |
| `strategies`、`strategy_versions`、`strategy_instances` | 共享定义、版本、各账户对指定版本的启用状态 | 旧版本冲突拒绝覆盖，已持仓退出继续使用冻结定义 |
| `radar_events`、`universe_history`、`backtest_runs` | 共享公开行情历史、按账户隔离的后台回测 | 无法确认的区间保留缺口。重启后将中断的回测标为失败 |
| Redis、通知 | 可选快照分发与告警 | Redis 校验命令回复。[通知](NOTIFICATIONS.md)使用有界内存队列、独立 SQLite 暂存和发件箱。交易流水随原写入保留补发信息，后台恢复只重建通知 |

单机单写者使用 [SQLite](../internal/store/sqlite.go) 的 WAL 模式与 FULL 同步。首次启动自动导入旧文件，按模块用事务和迁移标记控制重试。交易所受理与本机写入无法共享事务，未确认的委托需按原编号对账。每日自动备份与人工备份通过独立读取连接生成并校验，恢复时需停止后端。`migrations/` 和 `deployments/` 中的 PostgreSQL 示例不参与本地启动。

## 终端和接口

- [关闭界面后的运行检查](HEADLESS_OPERATIONS.md)列出各项检查的执行者、断线行为和离线验证。行情、策略、风控、交易账本和账户对账各自随服务运行。没有 WebSocket 订阅者时会跳过界面帧构造，新连接单独接收首帧。查询风控快照不会推进交易日、峰值或风控锁。
- [命令生命周期](../internal/api/commands.go)从处理器接管已解析的写请求开始，执行中仍校验交易环境、权限、持仓身份和限额。单笔操作总时限两分钟，紧急全平保留各次调用的超时。退出时禁止新任务，取消未完成任务并等待执行器归还账本。
- [后台回测](../internal/api/backtest_jobs.go)使用 `X-Backtest-Id` 区别于图表查询。客户端断开后，计算、取消和结果发布都在服务端完成。任务不修改策略文件，不产生委托。已配置控制令牌时，任务列表、结果和取消操作均需授权。

- [OpenAPI](../api/openapi.yaml) 覆盖实际注册的 HTTP 操作和 WebSocket 升级。测试 [TestOpenAPIRoutes](../internal/api/openapi_test.go) 双向核对方法与路径。接口鉴权见 [access.go](../internal/api/access.go)。
- `GET /api/snapshot` 和 WebSocket 的 `snapshot.data` 共用 `status`、`symbols`、`positions`。采集开始和结束时复核配置版本与执行通道，切换期间丢弃该帧。正常每 500 毫秒推送一次。每个客户端有独立写协程及 64 帧队列，慢连接可能漏掉单条增量。
- [ws.ts](../frontend/src/lib/ws.ts) 管理挂载、重连、补数与离线轮询。断开时每 2 秒轮询快照，每 10 秒补订单、信号、成交与审计记录，重连时立即补数。[store.ts](../frontend/src/lib/store.ts) 丢弃过期快照，按编号合并历史与增量。切换市场清空旧的选中项、价格轨迹和持仓。图表与回测查询按市场隔离，图表窗口按币种与周期隔离。
- 手动下单必须提供 `universe`，指定平仓必须原样回传 `entryTs`，有 `entryClientId` 时一并回传。历史 K 线和回测可传 `universe`，与当前市场不符时返回 409。旧客户端需同步更新。

## Qlib 数据助手

[ui_worker.py](../binance_qlib/ui_worker.py) 独立运行桌面助手提交的数据任务和每日调度。Tk 只负责提交、查看进度和发出停止请求。工作进程按任务编号和文件锁互斥，重开窗口读取最近进度。

[download.py](../binance_qlib/download.py) 负责选择数据范围，[maintain.py](../binance_qlib/maintain.py) 负责校验和调度。二者使用同一份 [DatasetPlan](../binance_qlib/planning.py) 描述区间、标的和有效期，由 [dataset_builder.py](../binance_qlib/dataset_builder.py) 转换数据。续传通过任务清单和逐交易对校验复用文件。[dataset_files.py](../binance_qlib/dataset_files.py) 统一写入互斥和增量发布，报告最后替换。异常时尝试逐文件回滚。强制终止进程会释放系统锁，但无法保证多文件发布的原子性。

## 离线验证

在仓库根目录使用已安装的依赖。前端单测使用能直接加载 TypeScript 的 Node.js，本轮使用 Node 24。证书测试需要本机 OpenSSL。

`make verify` 包含静态检查、普通 Go 测试、全量竞态检测、前后端构建与类型检查。竞态检测单独启用 CGO，需要[安装 C 编译器](../README.md)。检测只覆盖实际执行的代码路径。需要分别检查各模块时可使用以下命令。

```sh
go vet ./...
go test -count=1 -cover ./...
make test-race
go build ./...
make test-frontend
make test-models
make test-qlib
npm --prefix frontend run typecheck
npm --prefix frontend run build
```

Windows 的浏览器复核见[离线验收](RISK_REMODEL.md)。以上命令不启动正式交易服务。测试无法替代真实账户、交易所回报及跨主机恢复的验收。
