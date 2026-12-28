# 交易资金安全审查

2026 年 12 月 28 日。以根提交 `2a7518a` 为起点，检查截至 `9e79cc2` 的现存实现、工作区改动和未跟踪源码。仓库共 10 个提交。审查开始时相对起点有 233 个已跟踪文件发生变化，另有 155 个未跟踪文件。重点沿下单、撤单、成交、账本恢复、策略启停、行情和控制界面的调用路径检查。未逐版复现已经删除的实现。未发现关联工单或独立贡献规范，以下按仓库文档和接口契约核对。

**部署影响**　源代码已修复。未改生产配置、账户、凭据或交易数据，未重启服务。旧单市场实盘自动开仓现在也要求 `BT_AUTO_TRADE=1`。该开关关闭时，手动交易和已有仓位退出保留。旧签名通道只接受与市场匹配的官方地址，地址不匹配时退出也会停用，详见[升级说明](RISK_REMODEL.md)。如有持仓，升级前先核对当前账户、委托编号、交易所保护单、剩余数量和已备份的账本。

两组初审结果保留各自的顺序和判断。P1 表示可能造成意外交易、错误核算或阻断退出，P2 表示其他可复现的功能问题。补查与先行修复单列。

## Standards

### 文档约束

1. **P1　矛盾回报可能放行下一笔对冲。** [交易所适配器](PAIR_VENUE.md)规定“回报矛盾或未知错误时返回 `venue.ErrUnknown`”。[配对订单结算](../internal/venue/order.go)曾按读取次序覆盖均价、累计成交额和逐笔成交。现有任意两项冲突或成交量不符时保留原编号待查。[异常回报回归](../internal/venue/safety_test.go)包括成交量 0.3、均价 100、累计金额 27 的情况。
2. **P1　价差可触发本地跟踪单。** [交易说明](TRADING.md)要求“条件单在后台按买卖价检查”。[挂单](../internal/trading/orders.go)从 `b.mid()` 初始化，随后[轮询](../internal/trading/monitor.go)改看买一或卖一，静止盘口也可能立即成交。现买单始终看卖一，卖单始终看买一。[测试](../internal/trading/funds_safety_test.go)覆盖开仓和退出。
3. **P1　单市场 IOC 可能超出预算。** [风险说明](RISK_REMODEL.md)要求总敞口“含即将提交的订单”。[定仓](../internal/execution/risk.go)按参考价 100 算一手，[提交](../internal/execution/broker.go)却能给出 110 的买入限价。现按较高价格核算现金、费用和敞口，并将限价写入预留。[测试](../internal/execution/funds_safety_test.go)中 100 的预算、0.01 的步长只能下 0.90，步长 1 时拒绝。
4. **P1　临时行情地址可成为签名请求目标。** [架构说明](ARCHITECTURE.md)要求“公共行情镜像拒绝签名账户请求”。[原单市场通道](../internal/execution/broker.go)只排除了一个精确地址。现只允许现货 `https://api.binance.com`、U 本位 `https://fapi.binance.com`，拒绝其他主机、端口变体、路径和用户名伪装。[地址与授权测试](../internal/execution/funds_safety_test.go)使用虚拟凭据。
5. **P2　手动任务抢占会漏掉当天的 Qlib 更新。** [助手说明](../binance_qlib/README.md)要求“定时到点时如有任务进行中会等待它结束”。[调度器](../binance_qlib/ui_worker.py)在查询后、启动前仍可能失去写锁。现仅在任务占用时保留本次到期时间并等待重试，其他磁盘错误正常报告。[调度测试](../binance_qlib/test_ui_worker.py)和[写锁测试](../binance_qlib/test_dataset_files.py)覆盖这两种情况。

### 审查判断

6. **P1　现货按买入毛数量退出可能卖多。** [单市场回报](../internal/execution/orders.go)曾把成交数量直接交给[结算](../internal/execution/settlement.go)。现按成交明细扣基础币手续费，必要时按原单号补查。保护、卖出和对账只使用可交易数量，零头按成本计入权益，单列显示。[断线恢复测试](../internal/execution/funds_safety_test.go)买入 1、手续费 0.001、步长 0.01，重启后卖出 0.99，保留 0.009，未重复买入。接口依据见[币安现货成交记录](https://developers.binance.com/en/docs/catalog/core-trading-spot-trading/api/rest-api/account)。
7. **P1　杠杆余额缺项可能误用自有资产。** [账户检查](../internal/trading/account.go)曾将缺失的基础币库存或负债当成零，可能把自有币卖出。现在核对基础币可用、冻结、借款、利息以及开仓所需报价余额，缺项或重复时阻止提交。[组合保证金](../internal/trading/portfolio.go)复用检查。[回归](../internal/trading/funds_safety_test.go)验证异常回报未发单。字段依据见[币安杠杆账户](https://developers.binance.com/en/docs/catalog/core-trading-margin-trading/api/rest-api/account)与[组合保证金余额](https://developers.binance.com/en/docs/catalog/advanced-trading-derivatives-trading-portfolio-margin/api/rest-api/account)。
8. **P1　跳价后本地条件单可能放大名义金额。** [触发处理](../internal/trading/monitor.go)曾沿用挂单数量，买入金额 100、价格从 100 跳至 200 时可能仍发 1。现按最新价格与汇率重算，数量只减不增。[回归](../internal/trading/funds_safety_test.go)验证改为 0.5。真实市价单提交后仍有滑点。
9. **可能存在 Duplicated Code。** [配对](../internal/venue/order.go)中的 `px, _ := nonnegative(o.AvgPrice)`、[单市场](../internal/execution/orders.go)中的 `px := util.ParseFloat(r.AvgPrice)` 和[多市场](../internal/trading/remote.go)曾分别实现回报核对，冲突处理不同。已提取 [LinearPrice](../internal/orderreport/report.go)，保留反向合约和合约乘数的专用换算。这一项是维护性判断。

## Spec

1. **P1　主图跨缺口计算可能触发错误信号。** [策略规则](STRATEGY_RULES.md)要求“缺失行情、无效运算结果、预热不足都不能当作有效数值”。[实时会话](../cmd/server/sessions.go)与[单标的回测](../internal/strategyx/backtest.go)可能把缺口前的旧收盘价当成前一根。现从新片段重建指标和确认窗口，保留持仓及实际经过时间。[实时回归](../cmd/server/strategy_sessions_test.go)与[回测回归](../internal/strategyx/semantics_test.go)检查断档前后行为。
2. **P1　迁移时缺少快照可能将存量风险当成空仓。** [迁移说明](SQLITE_ACCOUNTS.md)要求“账本快照异常时不创建空账户替代”。[迁移事务](../internal/store/sqlite_migrate.go)和[启动检查](../internal/store/sqlite.go)现核对订单、成交和隔离的损坏记录。缺少对应快照时拒绝初始化。单市场另拒绝重复、无效持仓及与持仓冲突的未决委托。[回归](../internal/store/sqlite_test.go)验证失败回滚，补齐快照后可重试。
3. **P1　日初权益非正会阻断重启后的退出。** [账户说明](SQLITE_ACCOUNTS.md)要求“已有仓位仍执行退出检查”。[多市场恢复](../internal/trading/desk.go)现区分缺字段和真实的零值、负值，保留日亏限制和退出能力。[重启回归](../internal/trading/funds_safety_test.go)分别测 0 和 −1。旧单市场也保留已记录的负日初权益。
4. **P2　普通零头可能永久阻止回撤重置。** [交易说明](TRADING.md)规定零头“不计入可平仓数量”，回撤重置前须“人工暂停、结清持仓与委托”。[重置逻辑](../internal/trading/desk.go)现允许保留普通零头并继续计价，仍阻止有借币零头、未结闪兑或委托的账户重置。[回归](../internal/trading/funds_safety_test.go)同时检查重置后保持暂停。
5. **P2　单标的回测接受负滑点。** [接口契约](../api/openapi.yaml)定义“每次成交的不利滑点基点”。[回测入口](../internal/api/strategies.go)现在与组合回测共用校验，要求滑点不小于 0 且小于 10000，并检查本金和费率。[测试](../internal/api/strategies_test.go)在取行情前拒绝错误参数。

本次规格审查未发现额外的无关功能。

## 先行修复与补查

- **保护与退出**　[退出前核验](../internal/execution/protection.go)只撤本持仓仍存在的保护单。部分保护腿未挂成、已撤单后 IOC 到期等情况可以核对后再次退出。撤单结果不明、持仓改变或仍有保护单时禁止继续。外部退出补记也要求关联保护已消失，并避免将补记中间状态保存为本地未决委托。[保护回归](../internal/execution/protection_test.go)与[补记回归](../internal/execution/account_test.go)覆盖对应场景。接口依据见[币安合约条件单](https://developers.binance.com/en/docs/catalog/core-trading-derivatives-trading-usd-s-m-futures/api/rest-api/trade)、[现货订单列表](https://developers.binance.com/en/docs/catalog/core-trading-spot-trading/api/rest-api/account)与[撤单](https://developers.binance.com/en/docs/catalog/core-trading-spot-trading/api/rest-api/trade)。
- **自动开仓**　[账户规范](SQLITE_ACCOUNTS.md)规定“发往交易所前再检查一次”。[旧通道](../internal/execution/settlement.go)现在检查自动开仓授权，在 SQLite 预留和发单前复核账户、策略版本和启停序号。停用后立即重启也不会重新放行先前信号。[时序测试](../internal/execution/funds_safety_test.go)同时保留正常开仓对照。
- **暂停与紧急操作**　[接口契约](../api/openapi.yaml)规定存储异常时返回 409。[后端](../internal/api/handlers.go)保留停开状态并返回平仓结果和风险快照。[界面](../frontend/src/components/Header.tsx)展示当前账户的残仓与待查数量。恢复或重置写入失败时保留原限制。[接口测试](../internal/api/account_safety_test.go)与[前端测试](../frontend/tests/terminal.test.mjs)覆盖写入故障和过期账户响应。
- **价格和撮合**　[多市场回报](../internal/trading/remote.go)不再把越过限价的异常成交及其订单号绑定到原委托。逐笔、累计和增量价格都需符合限价。两种最小名义额过滤同时存在时按更严格者判断。[本地模拟撮合](../internal/trading/settle.go)按档位扣减金额，300 USDT 的测试单在 100 和 101 两档只能成交 2.99，原行为花费 301。[回归测试](../internal/trading/funds_safety_test.go)。

## 验证结果

| 范围 | 结果 |
| --- | --- |
| Go | `go vet ./...`、`go build ./...`、全量随机顺序测试和全量 `-race` 通过。九个关键包另以随机顺序跑三轮通过 |
| 前端 | 56 项测试、TypeScript 类型检查和独立目录生产构建通过 |
| Qlib | 64 项测试全部通过，含本地临时证书、任务抢占和锁文件 I/O 故障 |
| 接口与文档 | OpenAPI 3.0.3 文件解析和滑点边界检查通过。文内本地链接可解析，`git diff --check` 通过 |

Windows 竞态测试使用本机 Zig 0.13.0 和 Windows SDK 同步库。一次并行验证中，配置包替换临时文件时遇到访问被拒绝，另一个检查扫描到了尚未清理的 CGO 临时源码。将临时目录移出仓库后，按相同种子 `1798429992502473000` 重跑配置包 20 次通过，分开执行全量竞态检测、静态检查与构建也通过。未能复现该文件访问错误。

**范围限制**　测试使用临时数据、合成行情和本地接口替身。没有向币安实盘或模拟环境提交操作，无法验证账户当前余额、真实保护单或网络异常下的实际成交。已发出的订单仍可能成交。遇到结果不明，应先按原编号核账。

Standards 共 9 项，最高 P1，矛盾回报可能放行下一笔对冲。Spec 共 5 项，最高 P1，缺少快照可能掩盖存量风险。
