# 币安行情监控与自动化交易系统

Go 后端负责实时行情、策略、风控和订单管理，React 前端展示行情雷达、K 线、持仓和日志。[Qlib 数据助手](binance_qlib/README.md) 可独立下载、校验和转换公开历史行情。

## 用户操作手册

第一次使用可先读 [PDF 图解手册](output/pdf/Binance-Trader-Guide-zh-CN.pdf)，或将 [网页版手册](docs/USER_GUIDE.html) 保存到本地，用浏览器打开。网页版支持离线搜索、放大截图、复制公式和下载策略示例。

| 想完成的操作 | 手册页码 |
| --- | --- |
| 认识界面、查币价、读 K 线、筛选异动 | 03–06 |
| 切换账户，用本地模拟练习下单、撤单和平仓 | 07–10 |
| 接入币安官方模拟、核对实盘授权和后台账户 | 11–14 |
| 导入[双均线练习](docs/examples/first-trend.json)、写策略和设置退出条件 | 15–21 |
| 做单标的与组合回测，复盘历史监控池 | 22–24 |
| 设置风控、暂停开仓、核对未知订单和备份 | 25–30 |
| 设置滚动涨幅入场、5 分钟均线下穿平仓，区分信号和成交 | [31](docs/USER_GUIDE.html#rolling) |
| 导入事件文件、回放盘中行情、授权自己的 [Python 模型](docs/PYTHON_MODELS.md) | [32](docs/USER_GUIDE.html#replay) |
| 单根 K 线上涨 20% 后永久激活，首次开多，之后按均线交叉[双向循环](docs/examples/permanent-reversal.json) | [33](docs/USER_GUIDE.html#workflow) |
| 自定义条件动作、检查反手成交顺序和重启后的状态 | [34](docs/USER_GUIDE.html#memory) |
| 用表达式速查搜索金叉、放量，区分单根涨幅和滚动涨幅 | [35](docs/USER_GUIDE.html#lookup) |
| 查看流量来源、切换盘口模式、确认实时保护范围 | [36](docs/USER_GUIDE.html#subscriptions) |

### 页头操作与设置范围

| 要做什么 | 从哪里进入 | 影响范围 |
| --- | --- | --- |
| 切换本地模拟、官方模拟或实盘，管理后台运行 | 点顶部账户名，打开「账户管理」 | 切换会刷新所有连接该服务的页面 |
| [订阅入场、卖出、成交与异常通知](docs/NOTIFICATIONS.md) | 「设置 → 消息通知 → 添加渠道」填写名称、采风渠道编号和发送令牌，再新建订阅 | 当前账户，后台继续运行 |
| 看停开原因、持仓保护和未决委托 | 「风控中心 → 风险概览」，也可用 `#risk` 直达 | 当前账户 |
| 改日亏、回撤、单笔或总敞口上限 | 「风控中心 → 风险限额」，也可点概览中的指标定位 | 当前账户 |
| 改手动仓止盈止损、自动下单方式或滑点 | 「风控中心 → 手动仓保护 / 委托执行」 | 当前账户。策略仓使用开仓时冻结的退出规则 |
| 设置控制口令、解锁本页、确认实盘准入 | 「设置 → 操作授权」 | 口令和实盘准入由终端共用，解锁仅当前页面生效 |
| 允许策略自动开仓、借币、调整杠杆、期权卖方或 P2P 操作 | 切换到目标账户，在「设置 → 操作授权 → 账户交易权限」确认 | 仅当前账户，保存即生效 |
| 切换扫描市场、修改监控池和提醒 | 页头第二行切市场，在「设置」中分别打开「监控池」「行情统计」「异动雷达」 | 所有运行账户，包括后台实盘 |
| 调整主题、涨跌配色和缩放 | 「设置 → 界面外观」 | 当前浏览器，即时生效 |

修改参数后点「核对并保存」，确认账户、影响范围和每项新旧值，再点「保存并热更新」。若版本冲突，保留草稿供比较，重新读取后再编辑。

**应急操作**　页头的「暂停开仓」和「紧急全平」仅针对当前交易账户。暂停其他账户请到「账户管理」对应行确认。全平后核对已平、剩余和未决数量，超时或保存失败时先查原委托。人工暂停与紧急退出锁都需在「风险概览」核对后恢复。旧配对实盘账本使用单独的「存量退出管理」。

## 本地启动

主程序需要 Go 1.25+、Node.js、npm 和 GNU Make。在仓库根目录运行 `make`，打开 [前端](http://127.0.0.1:5173)。前端将 `/api` 和 `/ws` 转发到后端的 8080 端口。

| 命令 | 用途 |
| --- | --- |
| `make backend` / `make frontend` | 单独启动后端或前端 |
| `make stop` | 停止前后端 |
| `make verify` | 运行 Go 静态检查、普通测试和竞态检测，构建前后端并检查 TypeScript 类型 |
| `make test-race` | 单独运行全量 Go 竞态检测，不复用测试结果缓存 |

开发验证需要支持 CGO 的 C 编译器。Windows x64 可在 PowerShell 运行 `winget install --id BrechtSanders.WinLibs.POSIX.UCRT -e --scope user --architecture x64` 安装 GCC，然后重新打开终端。运行 `gcc --print-file-name libsynchronization.a` 应得到库文件的完整路径，详见 [Go 竞态检测说明](https://go.dev/doc/articles/race_detector#Requirements)。`make test-race` 会自行启用 CGO，检查失败时 `make verify` 也会失败。运行已构建的程序无需安装 GCC。

启动和停止命令会清理对应端口的进程。首次运行前请确认端口占用情况。

**升级旧版本时，请先正常停止旧后端。** 新版首次启动会自动将旧账本、流水、策略、雷达和监控池历史导入 `data/trader.sqlite3`，保留原文件。可先运行 `go run ./cmd/server -migrate-only`，只做迁移和备份。后端内置 SQLite，本地运行无需额外安装数据库或 Redis。详见[账户、迁移与备份恢复](docs/SQLITE_ACCOUNTS.md)。

**离线审阅**仅使用临时账本和合成仓位，不读取交易凭据。在仓库根目录执行以下命令后打开[本机风控中心](http://127.0.0.1:8181/#risk)。

```sh
npm --prefix frontend ci
npm --prefix frontend run build
go run ./cmd/review
```

## 如何看行情流量

打开「设置 → 行情订阅」，先看**当前下载最多**，再展开「流量明细」。如果主要是实时买卖一，可以试用均衡模式。若主要来自策略成交，切换盘口模式的收益有限，按成交触发的策略仍会收取逐笔或聚合成交。无需手工选择订阅接口。

| U 本位盘口模式 | 普通标的买一卖一 | 普通标的价差异动 |
| --- | --- | --- |
| 实时（默认） | 全监控池持续订阅 | 按实时盘口检测 |
| 均衡 | 每 5、10 或 30 秒取一次快照，默认 5 秒 | 仅在快照时检测，短时异动可能漏掉 |
| 节流 | 暂停，价差显示为横线 | 暂停 |

所有运行账户共享该设置。策略依赖的实时价差、持仓、委托、风控需要的盘口由后台自动保留。默认也保留页面选中标的的实时盘口，关闭页面后只释放这部分临时需求。「查看订阅原因」可以查某个标的为何仍在订阅。刚启用价差策略时需等待第一笔有效实时报价，缺失的价差不会按零计算。

如果你在监控池外手动挂单或持仓，后台也会跟踪这个 U 本位合约。它不会因此进入策略的开仓范围。断线后，后台按各账户最新需求恢复订阅。补到的最新价无法还原断线期间的逐笔成交或短暂触价。

三种模式均保留价格、成交量、策略成交事件、标记价格与其他市场的原有订阅。快照只用于行情表和价差异动，超时或缺报价会显示不可用。面板统计后端公共行情连接的收发量，重启后重新累计，不包含交易、账户、网页或其他程序流量。

## 关闭网页后会发生什么

行情订阅、策略计算、持仓跟踪和自动退出都由 Go 服务驱动。关闭网页或浏览器休眠不停止后台策略。按**已收盘 K 线**判断退出的策略可能错过盘中短暂触价，选择成交或标记价格触发的策略仍按相应事件判断。多市场通道中，没有绑定策略的持仓由后台轮询盘口，按已配置的全局止盈止损规则处理。

在「设置 → 异动雷达」使用总开关或单独开关急涨、急跌、量价齐升和价差异动。关掉后保留参数，旧配置中阈值为 0 的项目继续关闭。点「活跃目标池 → 实时异动」或行情全表中的标签，可直接调整这条规则。雷达由后端检测，**全账户共享，只记录行情，不会下单**。只改雷达无需重建监控池，行情表的统计窗口在「行情统计」单独调整。

例如，展开「量价齐升」，将涨幅周期设为 120 秒、涨幅下限设为 1%、量比下限设为 5 倍、量比基准设为 60 分钟。最近 2 分钟涨幅达到 1%，且近 1 分钟成交量达到基准期每分钟均量的 5 倍，才会出现标签。涨幅下限填 0 时仍须上涨。基准期包含最近一分钟，数据不足时按已有时长计，最短按一分钟计。

切换市场保留开关。小于 1 分钟的涨跌幅周期刚启动时，若回填价没有精确落在窗口起点，雷达会等待实时行情覆盖该周期。

- **U 本位价差异动**用买一和卖一的差额除以中间价。盘口先于价格流到达也能提示。断线、单边撤空或连续 60 秒没有有效更新时，价差显示为「—」，收到新报价后恢复。
- **期权量价齐升**按合约分别计算，涨幅使用盘口中间价。首次订阅、断线重连、发现成交编号跳号或新成交迟到超过 15 秒时，后端自动核对最近成交，按合约和成交编号去重。盘口撤空、断开或中间价满 15 秒未更新时，等待新报价。断流兜底的最新成交价仍可供持仓查询使用，不作为实时盘口或涨跌幅提醒的基准。
- **量比显示为横线时**，可查看右侧原因。「回补中」表示等待订阅或核对成交，「重试中」表示上次核对未完成。若币安[最近成交接口](https://developers.binance.com/en/docs/catalog/core-trading-derivatives-trading-options/api/rest-api/market-data)无法覆盖整段缺口，后端会核对已收盘的 1 分钟成交量。滚动窗口切到只有总量的分钟内时会显示「等待窗口更新」，边界移过后自动恢复。无法核实的量比不用于触发提醒，其他合约与价差、涨跌幅检测继续运行。

行情表和「量价齐升」按各自的窗口判断数据是否完整。两者的窗口不同时，可能只有一边需要等待。期权量比最多使用最近 70 分钟的记录，其他市场的设置不受影响。两类行情随监控池自动订阅，使用公开接口，无需新增密钥。

回补只恢复当前标记，不逐笔补发历史异动。断线前已命中且恢复后仍持续满足的条件不会重复提醒。如果核对后能确认中间已有整分钟无成交，重连后的新成交再次满足条件时可重新提醒。现货、杠杆和合约的成交量使用行情累计量差分，行情中断达到一分钟时会从恢复后的首条推送重建基准，无法精确还原中断期间每分钟的成交量。

「历史」展示当前市场最近 200 条记录，包括网页关闭期间后端捕获的异动。新记录保留触发时的实测值和条件。持续命中只记一次，解除后再命中才可能再记。冷却设为 300 秒时，5 分钟内同一市场、币种和规则再次命中仍显示实时标记，历史不重复写入。填 0 取消冷却。服务重启后重新跟踪命中和冷却状态。

已受理的交易操作继续由服务端处理。断开网页不会撤单，也不会重发。没有收到结果时，重新连接后先核对持仓、委托和成交，再决定是否操作。即使没有任何网页连接，服务端也会检查行情延迟、接口权重、持仓数和资金风险，并在系统日志记录异常与恢复。

在「策略库」列表下方点「回测记录」，可以查看、取消或取回本账户的后台回测。已缓存的结果重启后仍可查看，运行中遇到服务中断的任务会标为失败。图表的临时预览只服务当前视图。更多边界和验证方法见[关闭界面后的运行检查](docs/HEADLESS_OPERATIONS.md)。

**运行后端的电脑休眠、服务退出、行情中断或交易接口不可用，都会影响本地自动退出。** 独立于本地服务的保护需要在交易所确认相应委托已生效。雷达历史只能回看已收到的行情，回看记录不会触发交易。

## 策略库

打开「策略库 → 新建」。在「新建策略」对话框顶部可选「基础策略」或「导入 JSON」，下方的模板按「单向做多」和「多空反手」分组。「Python 模型」和「回测记录」在策略列表下方。

**先等一根 K 线上涨 20%，再循环做多和做空**　在「多空反手」下选「永久激活 · 双向循环」。在「激活」选首笔方向，在「编排」选择每条规则的起点和成交后状态。在「草稿回测」展开「编排执行记录」逐笔核对。参见[编排操作指南](docs/STRATEGY_RULES.md#永久激活与多空循环)和[可导入的停用示例](docs/examples/permanent-reversal.json)。

如需限制激活时长，选同组的「异动激活 · 均线反手」。默认活跃期为 4 小时，到期后反向信号只平仓。

**想用一小时涨幅做多，在五分钟均线下穿时平仓？** 选择本地模拟账户，在「单向做多」下选「实时涨幅 · 均线平仓」。表单已填好监控池、实时涨幅首次达到 20% 开多、成交后 5 分钟 MA5 下穿 MA20 平仓。模板默认停用，单笔固定 100 USDT，无独立固定止损。平仓默认不要求盈利，可在「退出」中勾选「仅浮盈时平仓」。详见[逐项操作与可导入示例](docs/STRATEGY_RULES.md#先用表单试一次实时入场)。

实时报价需要先积累完整一小时，再观察到条件由假变真。网页可以关闭，后端和对应账户需要持续运行。单根 K 线的高低点无法还原盘中成交顺序。试跑时可导入按时间排列的事件，也可显式选择 1 分钟近似。回测分列信号时间与模拟成交时间。

编写公式可以从 `changePct("1h") >= 20` 和 `crossDown(maS(5), maS(20))` 开始。需要自己的模型时，参考 [Python 接入指南](docs/PYTHON_MODELS.md) 与[离线示例](python/model_example.py)。模型只上报特征，策略、仓位、权限和执行仍由后端控制。

在「单向做多」下选「多阶段 · 突破回踩」，可以体验放量突破、回踩确认和分批退出。用「校验草稿」检查公式与参数，用「草稿回测」直接试跑当前输入。试跑不会创建策略、修改已保存版本或下单。新建和导入的策略默认停用。

在「单向做多」下选「联动排名 · 强度选币」，以 ETHUSDT 做草稿回测。它在每根 5 分钟线收盘时检查 BTC 小时趋势、当前标的 15 分钟走势，以及 BTC、ETH、SOL 的小时涨幅排名。展开「联动快照」可以核对各自的收盘时间、得分和名次。也可直接导入 [linked-ranking.json](docs/examples/linked-ranking.json)。

点「组合回测」可以让多个交易对共用一份资金。支持等额分配、按策略定容和自定义权重，可设置现金预留、持仓数量与单标的上限。服务开始记录监控池以后，可按历史成员回放。更早的区间可导入成分快照，或指定候选按历史成交额估算。详见[组合回测与历史监控池](docs/PORTFOLIO_BACKTEST.md)。

[策略编写指南](docs/STRATEGY_RULES.md)包含多周期和跨币种引用、横截面排名、命名公式、混合条件、左右独立回看、持仓字段与时间窗口。旧策略升级前请留意缺失数据、反手确认和持有时间的行为变化。

## 多市场交易

仓库附带的配置默认用 **本地模拟**。启动后从顶部「交易」进入交易中心，选择市场、交易对和委托方式。也可从雷达选中标的进入。首次运行有 100 USDT 虚拟本金，现货可用 BTCUSDT 和 20 USDT 试单，需满足当时的最小委托额并留出手续费。成交后在「持仓」选择部分平仓、全部平仓或设置退出委托，在「当前委托」查单与撤单。

交易中心覆盖现货、全仓与逐仓杠杆、U 本位和币本位合约、期权、闪兑和 P2P。交割合约和期权到期后自动核对回报，在「交割记录」查看结果。切换雷达市场会改变新信号的扫描范围。其他市场的已持仓位与委托继续由后台管理。

本地模拟的 P2P 有独立的 CNY 和 USDT 钱包。实盘可查历史，经额外授权可搜索广告和管理商家广告。真实下单、付款、核实到账和放币在币安页面完成。组合保证金通过本地配置 `binance.portfolioMargin` 开启，默认关闭，实盘需已有账户权限。操作步骤见[组合保证金、P2P 与到期结算](docs/TRADING.md#组合保证金)。

| 交易环境 | 用途 |
| --- | --- |
| `off` | 只读行情与信号 |
| `paper` | 公开盘口、本地撮合与虚拟资产，无需交易密钥 |
| 官方模拟 `demo` | 先在「设置 → 操作授权」设置控制口令，再在「账户管理 → 添加账户 → 官方模拟」填入独立模拟密钥。无双边报价时拒单 |
| 实盘 `live` | 解锁后单独确认「实盘准入」，再在「账户管理 → 添加账户 → 实盘 LIVE」填入实盘密钥。启用准入不会自动切换或下单 |

从顶部**账户名称 → 账户管理**添加、检查、切换或归档账户，也可以备份数据库。要让两个账户同时交易，先在 A 启用策略，给 A 点「开启后台」，再切换到 B 并在 B 启用策略。当前账户始终运行，切走后只有开启后台的账户会继续。关闭网页不影响后端执行，正常重启恢复选择与后台名单。新增账户默认不启用策略，升级也不会给其他账户自动开启后台。

每个账户单独管理资金、仓位、委托、风控和策略开关。市场、监控池、雷达和策略定义共享。账户管理里的「暂停开仓」只影响指定账户，已有持仓继续检查退出条件。详见[多账户同时运行策略](docs/SQLITE_ACCOUNTS.md#多账户同时运行策略)。

签名通道的策略开仓、自动借币、修改杠杆和期权卖方开仓各自默认关闭。使用前请阅读[市场与订单支持表、账户配置和验收边界](docs/TRADING.md)。实盘默认关闭，尚未使用真实资金验证。

## 复盘台账

点击标的查看对应记录的开平仓位置。台账支持多选策略，并能与文本搜索叠加使用。导出 CSV 和台账汇总使用相同的筛选范围。统计页按已加载且符合文本搜索的记录汇总，分批平仓按每次平仓分别计数。

MFE 和 MAE 分别是持仓期间相对入场均价的最大有利和不利价格波动。空头按反向计算，加仓后以该次平仓对应的持仓均价为基准。采样包含平仓成交价，可能漏掉采样间隔内的瞬时波动。仅按开平价估计的值不计入平均波动。

旧版未采集的记录可在本机终端服务运行时执行 `go run ./cmd/backfill`。命令读取当前账户最近 1000 笔平仓记录，只用当前市场的完整持仓分钟补算本地模拟和实盘记录，跳过官方模拟。首尾未持满的分钟仅使用开平仓成交价。缺失或不连续的行情不会当成完整区间。命令将行情区间存入 `data/review-ranges.json`，服务下次启动时加载，原始流水保留。跨市场记录可在对应市场再次运行。

## 日常设置

仓库默认从本地模拟启动。查行情、添加账户、调整交易权限、接入采风都可以在界面完成。运行中修改这些设置无需重启后端。

1. **首次使用**　在运行后端的电脑上打开终端，进入「设置 → 操作授权」，设置至少 12 个字符的控制口令。仅使用本地模拟可以跳过。已配置过控制令牌的用户可直接用原令牌解锁。
2. **配置交易**　点顶部账户名添加或切换账户。切换后重新解锁，核对账户名和交易环境，再逐项确认交易权限。实盘准入与策略自动开仓分开确认。
3. **接收通知**　在「设置 → 消息通知 → 添加渠道」填写名称、采风渠道编号和发送令牌。需要时展开「连接设置」调整 HTTPS 地址或选择证书。保存后点击「新建订阅」，选择事件和接收渠道。详见[通知示例](docs/NOTIFICATIONS.md)。

## 部署配置（可选）

后端读取 [configs/config.json](configs/config.json)，可通过[环境变量](.env.example)覆盖常规配置。代理优先使用手动指定的地址。仓库当前配置选择 `futures`，成交额上下限和监控数量上限均为 `0`，实盘开关关闭。

| 配置项 | 含义 |
| --- | --- |
| `market.universe` / `BT_UNIVERSE` | 行情市场，可选 `spot`、`futures`、`coinm`、`options`、`margin` |
| `market.minQuoteVolume24h`、`market.maxQuoteVolume24h`、`market.maxSymbols` | 24 小时成交额下限、上限和监控数量上限，`0` 关闭对应限制 |
| `market.proxyUrl` / `market.noProxy` | 出站代理地址和直连规则列表，修改后重启后端 |
| `scanner` / `risk` | 雷达指标窗口、告警阈值和风险限制 |

### 外网代理

在 macOS 或 Linux 上，保持 `market.proxyUrl` 为空，在启动后端的终端执行以下命令。服务读取进程环境，不自动加载 `.env`。服务管理器启动时也需要传入这些变量。

```sh
export socks5_proxy='socks5://127.0.0.1:1080'
export no_proxy='localhost,127.0.0.1,::1,.corp.example,edge.example:8443,198.51.100.0/24'
go run ./cmd/server
```

行情 REST 和 WebSocket、Webhook、Telegram、官方模拟的账户查询及下单、后台连接和 Redis 快照使用同一套分流规则。代理连接失败不会自动直连。浏览器和其他进程不受后端设置影响。

- **地址** 手填 `market.proxyUrl` 优先，其次依次读取 `socks5_proxy`、`https_proxy`、`http_proxy`、`all_proxy`，兼容大写，取首个非空值。支持 `http://`、`socks5://` 和 `socks5h://`，需有端口且不含账号密码。两种 SOCKS5 写法都由代理解析目标域名。
- **直连** 手填地址也会合并 `market.noProxy` 数组和 `no_proxy`。支持域名及子域、主机加端口、IP、CIDR 和 `*`。回环、私有和链路本地 IP、单段主机名及 `.local`、`.lan`、`.internal` 等默认直连。CIDR 只匹配直接写出的 IP，自定义内网域名需单独列出。
- **实盘** 从界面开启实盘准入时需确认当前代理地址，授权仅对该地址生效。使用原文件配置在启动时开启实盘或存量配对退出的部署，仍按[原代理规则](docs/OUTBOUND_PROXY.md)确认。代理中断也会影响查单、撤单和自动退出。
- **Redis** 需要代理的公网 Redis 只支持 SOCKS5。若选中 HTTP 代理，整个后端会拒绝启动。内网和明确排除的 Redis 仍可直连。

代理和排除列表只能在服务端设置。详见[出站代理规则与验收](docs/OUTBOUND_PROXY.md)。[数据助手](binance_qlib/README.md#网络代理)独立保存窗口设置，可复用代理与直连环境变量。

## 项目结构

[架构与运行边界](docs/ARCHITECTURE.md)按一笔委托说明模块协作、配置更新、重启恢复与离线验证。[项目术语](GLOSSARY.md)列出监控池、仅跟踪标的和委托终态的区别。

| 入口 | 职责 |
| --- | --- |
| [cmd/server](cmd/server) · [internal/config](internal/config) | 服务启动、配置加载与持久化 |
| [internal/market](internal/market) · [internal/strategyx](internal/strategyx) | 行情订阅、历史补数、指标与策略 |
| [internal/trading](internal/trading) | 多市场交易、模拟撮合、签名请求、合并风控与对账 |
| [internal/account](internal/account) · [internal/execution](internal/execution) | 原单市场通道、账户监控与共用执行类型 |
| [internal/api](internal/api) · [frontend](frontend) | [HTTP 接口](api/openapi.yaml)、WebSocket 推送与[界面布局](docs/LAYOUT.md) |
| [internal/store](internal/store) · [internal/notify](internal/notify) | SQLite 账本与迁移、备份恢复、可选 Redis 快照和消息通知 |
| [internal/portfolios](internal/portfolios) · [internal/profiles](internal/profiles) | 后端账户切换、凭据保管与账本隔离 |
| [binance_qlib](binance_qlib/README.md) | 跨平台桌面工具和 Python 命令行，支持多年分钟行情、历史合约、断点续传和增量更新 |

### 文件树

```text
binance-trader/
├── Makefile                            构建、启动和测试
├── README.md                           项目说明
├── .env.example                        环境变量模板
├── .gitignore                          本地配置、数据和构建产物的忽略规则
├── .gitattributes                      文本换行和二进制文件规则
├── go.mod                              Go 模块与依赖
├── go.sum                              Go 依赖校验值
├── cmd/
│   ├── server/main.go                  后端服务入口
│   ├── server/feeds.go                 行情源生命周期与监控池刷新
│   ├── server/sessions.go              策略会话、周期与持仓恢复
│   ├── server/events.go                多账户行情、成交回报与模型事件路由
│   ├── server/runner.go                策略评估与事件执行
│   └── review/main.go                  离线审阅入口
├── internal/
│   ├── model/model.go                  行情、信号与状态等共享类型
│   ├── config/config.go                配置加载、校验与持久化
│   ├── config/config_test.go           默认配置与热更新测试
│   ├── config/market_proxy.go          读取启动时的出站代理配置
│   ├── network/                        目标分流、实盘保护与 HTTP、WS、TCP 连接
│   ├── market/engine.go                行情滑动窗口与分钟 K 线聚合
│   ├── market/engine_test.go           窗口指标测试
│   ├── market/binance.go               公开行情 REST 接口与请求权重
│   ├── market/binance_ws.go            行情 WebSocket 订阅与重连
│   ├── market/seed.go                  启动和刷新时的历史行情回填
│   ├── market/universe.go              监控池过滤规则
│   ├── market/universe_test.go         过滤规则与名单优先级测试
│   ├── universehistory/                监控池记录、历史回放与估算
│   ├── strategyx/engine.go             策略引擎
│   ├── strategyx/events.go             触发时机、滚动窗口与规则状态
│   ├── strategyx/event_replay.go       盘中事件回放与模拟撮合
│   ├── modelsignal/                    模型授权、撤销与上报去重
│   ├── strategyx/portfolio.go          组合账户与多标的撮合
│   ├── strategyx/allocation.go         资金分配和仓位上限
│   ├── strategyx/strategyx_test.go     策略模块测试
│   ├── account/                        账户状态与记录
│   ├── execution/broker.go             执行接口
│   ├── execution/ledger.go             账本
│   ├── execution/ledger_test.go        账本测试
│   ├── execution/manager.go            执行状态管理
│   ├── trading/                        多市场交易、撮合与组合账本
│   ├── execution/exits.go              退出认领与紧急全平
│   ├── execution/settlement.go         委托意图与成交结算
│   ├── orderreport/                    委托终态和成交数量判断
│   ├── hedge/                          存量配对账本与离线演练
│   ├── venue/                          交易所接口适配
│   ├── api/api.go                      HTTP 路由与中间件
│   ├── api/handlers.go                 请求处理
│   ├── api/status.go                   服务状态汇总
│   ├── api/hub.go                      WebSocket 连接与事件广播
│   ├── api/logcapture.go               服务日志采集
│   ├── api/util.go                     响应与超时处理
│   ├── portfolios/                     账户切换、策略与交易生命周期
│   ├── profiles/                       账户目录与凭据保管
│   ├── store/sqlite.go                 交易数据库与账户流水
│   ├── store/sqlite_schema.sql         SQLite 核心表与视图
│   ├── store/store.go                  存储接口与旧文件兼容
│   ├── store/redis.go                  Redis 快照发布
│   ├── notify/                         事件订阅、SQLite 投递队列、采风回执与原有通知
│   └── util/                           通用工具
├── configs/
│   ├── config.json                     后端运行配置
│   └── strategies/                     首次迁移的策略定义
├── api/openapi.yaml                    HTTP API 定义
├── deployments/docker-compose.yml      PostgreSQL 与 Redis 服务
├── migrations/schema.sql               备用 PostgreSQL 表结构
├── docs/
│   ├── ARCHITECTURE.md                 系统架构与并发约定
│   ├── LAYOUT.md                       前端布局
│   ├── RISK_REMODEL.md                 风控与审阅说明
│   └── PAIRS_OPERATIONS.md             存量配对说明
├── scripts/                            审阅版打包与界面检查
├── frontend/
│   ├── index.html                      前端页面入口
│   ├── package.json                    前端依赖与脚本
│   ├── package-lock.json               依赖版本锁定
│   ├── vite.config.ts                  开发服务器及 API 和 WebSocket 转发
│   ├── tsconfig.json                   TypeScript 编译选项
│   └── src/
│       ├── main.tsx                    React 应用入口
│       ├── App.tsx                     页面布局与数据连接
│       ├── index.css                   全局样式
│       ├── lib/
│       │   ├── types.ts                前后端共享的数据类型定义
│       │   ├── api.ts                  HTTP 客户端
│       │   ├── ws.ts                   连接、重试、快照轮询和流水补齐
│       │   ├── format.ts               价格精度与时间显示
│       │   ├── chartData.ts            行情分页、回测区间与图表标记
│       │   ├── store.ts                应用状态
│       │   ├── layoutStore.ts          工作区布局与持久化
│       │   ├── logStore.ts             日志缓冲区
│       │   ├── logger.ts               前端日志采集
│       │   └── utils.ts                样式工具
│       └── components/
│           ├── Header.tsx              顶部状态栏
│           ├── Footer.tsx              底部状态栏
│           ├── ScannerTable.tsx        行情雷达表格
│           ├── ChartPanel.tsx          K 线与成交量图表
│           ├── WatchlistPanel.tsx      自选列表
│           ├── PositionsPanel.tsx      持仓面板
│           ├── LogsPanel.tsx           业务日志面板
│           ├── SystemLogDrawer.tsx     系统日志抽屉
│           ├── ControlWorkspace.tsx    风控中心与设置弹窗
│           ├── SettingsEditor.tsx      参数编辑和保存前核对
│           ├── useControlCenter.ts     页面导航、分范围草稿和版本检查
│           ├── useRiskActions.ts       暂停、恢复和全平的确认与回执
│           ├── StrategyLib.tsx         策略库
│           ├── PortfolioPreview.tsx    组合回测、资金和成分设置
│           ├── PortfolioReport.tsx     权益曲线、贡献和历史成分
│           ├── RiskDesk.tsx            风控中心
│           ├── DockWorkspace.tsx       可停靠工作区
│           ├── LayoutToolbar.tsx       布局工具栏
│           └── ui/                     基础界面组件
├── binance_qlib/
│   ├── README.md                       数据助手使用说明
│   ├── 启动数据助手.cmd                Windows 启动器
│   ├── 启动数据助手.sh                 Linux 启动器
│   ├── 启动数据助手.command            macOS 启动器
│   ├── desktop.py                      Tk 桌面窗口
│   ├── ui_jobs.py                      界面设置与后台任务
│   ├── ui_worker.py                    独立数据任务、定时更新和进度恢复
│   ├── ui_platform.py                  系统字体与文件管理器适配
│   ├── download.py                     下载与离线转换入口
│   ├── dataset_builder.py              下载、续传和增量共用的构建流程
│   ├── dataset_files.py                数据集写入锁和发布回滚
│   ├── planning.py                     UTC 日期、归档计划和磁盘占用估算
│   ├── archive_index.py                官方归档目录、历史合约与文件范围
│   ├── checkpoints.py                  任务清单、断点续传和文件校验
│   ├── maintain.py                     完整性检查、增量和定时更新
│   ├── public_data.py                  公开行情与归档缓存
│   ├── transfers.py                    下载线程池与重试
│   ├── data_proxy.py                   HTTP 和 SOCKS5 代理与内网判断
│   ├── data_tls.py                     HTTPS 证书验证与可信 CA 配置
│   ├── quality.py                      分钟覆盖率与缺口报告
│   └── qlib_bin.py                     Qlib 二进制文件读写
├── data/                               本地运行数据，不入库
└── bin/                                构建产物，不入库
```

## 使用边界

- 多市场[交易接口](api/openapi.yaml)要求委托携带 `mode`、`universe` 和唯一的 `requestId`，平仓另传 `entryClientId` 和确认时的持仓总量 `expectedQty`。原指定持仓退出接口还需原样回传 `entryTs`。前后端需同步更新。
- 新增账户和渠道的密钥在后端加密保存。备份时请另行保管密钥文件，见[备份恢复](docs/SQLITE_ACCOUNTS.md)。请勿将本地开发服务暴露到公网。
- 订单、资金和保护状态尚未通过真实账户端到端验收。详见[风控说明](docs/RISK_REMODEL.md)。
- 配对功能仅用于[存量核查与退出](docs/PAIRS_OPERATIONS.md)，不支持新开仓。
