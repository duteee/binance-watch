# 灵活策略复核与资金风险

本轮基线为 `main` 的 `cf1b931f12a41a9f93ea6574c966cd0e3a7b92d7`。开始时有 67 个已修改文件和 45 个未跟踪文件，无暂存差异，`HEAD..HEAD` 没有新增提交。范围包括服务端、前端、Python、接口约定、示例、说明及生成的手册。PDF 仅核验文件可解析、标题及 32 页元数据，未逐页校对或重生成。

没有关联的工单或工单系统配置。本轮以[策略编写指南](STRATEGY_RULES.md)、[组合回测](PORTFOLIO_BACKTEST.md)、[模型接入](PYTHON_MODELS.md)、[架构说明](ARCHITECTURE.md)和[接口约定](../api/openapi.yaml)为依据。[上一轮审查](STRATEGY_EVENT_REVIEW.md)保留原样。下文引用修改前的代码片段，链接指向当前实现与测试。两条审查线各自计数，有交集。

## Standards

### 明文约定

| 级别 | 修改前的偏差与依据 | 处理及复核 |
|---|---|---|
| P1 | [账户回调](../cmd/server/account_runners.go)根据 `FilledQty > 0` 转发。撤掉部分成交后的余额仍携带累计成交量，重载水位后可能重复触发。违反[策略指南第 38 行](STRATEGY_RULES.md#L38)“同一委托相同累计数量不会重复触发”。 | 两套执行器在账本保存成功后才发布新增成交，事件价格取增量成交均价，数量仍为累计值。[部分成交与撤单](../internal/trading/guards_test.go)和[提前到达的回报](../cmd/server/event_delivery_test.go)覆盖该路径。 |
| P1 | [草稿解析](../internal/api/strategy_document.go)仅用 `DisallowUnknownFields()` 和 `id == "trigger" && name != "trigger"`，放过 `ReverseOnOpposite` 等错误大小写字段。界面显示与运行行为可能不同。违反[策略指南第 218 行](STRATEGY_RULES.md#L218)“检查拼错、重复和多余的配置字段”。 | 按 JSON 标签逐层核对，保留自定义键和历史冻结策略读取方式。[草稿接口用例](../internal/api/event_rule_ui_test.go)覆盖创建、校验、内联回测和仓库示例。 |
| P1 | [反手执行](../cmd/server/runner.go)在 `if r.executeExitSync(...)` 成功后直接 `r.executeEntry(...)`。慢平仓会让陈旧事件开新仓。违反[策略指南第 42 行](STRATEGY_RULES.md#L42)“过期时不会追开旧信号”。 | 运行器、预留和发送前复核期限。退出和已发送委托的核账不受该期限阻断。[边界测试](../cmd/server/event_execution_test.go)覆盖 5 秒与超出 1 毫秒。 |
| P1 | [同刻收盘](../cmd/server/event_evaluation.go)先调用 `r.evaluateSession(ctx, sess, data)`，上笔退出在途时主周期被跳过，缓冲中可只剩反手。违反[架构第 17 行](ARCHITECTURE.md#L17)“主周期和同时确认的显式收盘一起交给 StepWithEligibility”与[退出顺序](STRATEGY_RULES.md#L201)。 | 消费时合并同边界行情，延迟保护绑定原仓，先检查主周期止损。[TestDeferredPrimaryStopBeatsReversal](../cmd/server/event_delivery_test.go#L74)检查只有一笔退出。 |
| P1 | [事件求值](../internal/strategyx/events.go)和[阶段推进](../internal/strategyx/stages.go)的 `idx <= a.ArmedIdx` 短路跳过同一根内的反例。违反[策略指南第 56 行](STRATEGY_RULES.md#L56)“持续与曾经满足按匹配的事件采样”。 | 确认及各阶段的时间条件逐次观察，推进仍受主周期约束。[测试](../internal/strategyx/events_test.go#L29)包含命名公式、盘中跌破及恢复。 |
| P2 | [事件处理](../internal/strategyx/events.go)用 `in.TimeMS == opened` 跳过入场同毫秒的全部后续记录。违反[架构第 18 行](ARCHITECTURE.md#L18)“同一标的按记录顺序逐笔推进”。 | 只在文件顺序可以证明先后的回放中放行成交后的下一条，不用成交自身判断退出。[同毫秒回归](../internal/strategyx/event_replay_test.go#L63)。 |
| P2 | [后台行情](../cmd/server/background_inputs.go)统一调用 `config.UniverseBases`，官方模拟环境的 REST 与流式价格可能不同源。违反[架构第 26 行](ARCHITECTURE.md#L26)“使用原交易环境的公开行情”。 | 后台按原市场和环境分订阅、分发，保留本地模拟使用公开主市场价格的约定。[环境隔离测试](../cmd/server/event_delivery_test.go#L18)。 |
| P3 | [OpenAPI](../api/openapi.yaml)统一继承允许匿名的 `security`，与[管理接口](../internal/api/model_signals.go)的 `!s.access.Valid(bearer(r))` 及[模型授权约定](PYTHON_MODELS.md#L64)不一致。 | 管理接口始终要求控制令牌，仅多账户管理写操作需要前台版本。模型输入输出使用独立令牌。[授权隔离测试](../internal/api/model_signals_test.go#L84)。 |

### 可靠性建议

P2　[后台事件](../internal/trading/background_events.go)已更新 `s.lastClose[tf]` 或消费价格边沿，[撤开仓余单](../internal/trading/monitor.go)失败时全平尚未发出，后续可能再无同样信号。借鉴原有主图重试逻辑，仅保留确定未尝试提交的显式全平信号。下轮重核原持仓、剩余委托与账户路由。一旦进入退出提交路径，清除此重试记录。见 [TestBackgroundRetryOnlyUnsentExit](../internal/trading/background_events_test.go#L102)。状态仅保存在原仓后台会话内。

### 维护性判断

以下四项属于 Fowler 代码气味判断，均已整理，未计入明文违规。

1. **可能重复代码**。前后台分别维护 `Value: &o.FilledQty` 和 `marketQuantity`，现在[共用账本成交事件](../cmd/server/events.go#L176)。
2. **可能重复分支**。订阅与后台会话分别判断 `Position.ReverseOnOpposite`，现在由 [ExitTriggers](../internal/strategyx/clocks.go)选择退出所需来源。
3. **可能重复代码**。盘中与收盘分别计算成交额门槛、权重和 `p.Allocation == "equal" && p.MaxPositions > 0`，现共用 [entryWeight 与 weightDivisor](../internal/strategyx/portfolio.go)。查询同组标的时不推进它的观察状态。
4. **可能过度依赖基本类型**。`map[[3]string]MarketEvent` 与 `[4]string{k[0], k[1], k[2], e.ID}` 已替换为[有字段名的来源键与事件键](../internal/strategyx/event_replay.go)。

## Spec

### 覆盖不完整

| 级别 | 需求及原偏差 | 处理及边界 |
|---|---|---|
| P1 | [“过期时不会追开旧信号”](STRATEGY_RULES.md#L42)。原检查到异步平仓前为止。 | [反手及下单](../cmd/server/runner.go)延续事件的原始期限，慢平仓后跳过旧开仓。 |
| P1 | [“网络中断、事件积压或重启会让连续观察失效”](STRATEGY_RULES.md#L42)。定时行情缺失被静默跳过，恢复时误认持续满足。 | [前台](../cmd/server/events.go)与[后台](../internal/trading/background.go)在失去有效定时行情时中断观察。特定模型的过期事件只重置该模型。 |
| P1 | [“已确认的退出收盘行情如果迟到，运行器会尝试补齐”](STRATEGY_RULES.md#L42)。10:05 出现下穿，等到 10:10 一起到达时可能只看后者。 | [按时间依次取已确认 K 线](../internal/strategyx/clocks.go#L113)，旧边界只使用当时可见的数据，保留缺线告警。测试覆盖[前台](../cmd/server/event_delivery_test.go#L179)和[原市场后台](../internal/trading/background_events_test.go#L82)。 |
| P2 | [“时长从 1 秒到 24 小时”](STRATEGY_RULES.md#L56)。密集成交时固定缓存可能无法预热长窗口。 | **已缓解，容量上限仍在。** [编译器](../internal/strategyx/history.go)提示最长窗口和可容纳的平均采样密度。窗口不完整时返回未知，不降采样替代原条件。 |

### 实现与约定不符

| 级别 | 需求及原偏差 | 处理及复核 |
|---|---|---|
| P1 | [“按文件顺序逐笔推进”](PORTFOLIO_BACKTEST.md#L11)。入场后同毫秒的价格触发可能被跳过。 | [回放](../internal/strategyx/event_replay.go)保留标的内先后顺序，跨标的仍按批次共享资金。 |
| P1 | [“持续与曾经满足按匹配的事件采样”](STRATEGY_RULES.md#L56)。等待确认时忽略同根中间观察。 | [表达式求值](../internal/strategyx/expr.go)拆分采样与推进，覆盖二次确认、阶段、条件组和命名公式。 |
| P1 | [“缺失行情、无效运算结果、预热不足都不能当作有效数值”](STRATEGY_RULES.md#L198)。逐笔事件及时但主周期缺线，仍可能按旧 ATR 定仓。 | [新仓检查](../cmd/server/event_evaluation.go)核对最近应收的主周期，已有仓位仍可退出。[缺线与恢复测试](../cmd/server/event_execution_test.go#L100)。 |
| P2 | [“按主周期计根，每根最多推进一步，窗口包含末根”](STRATEGY_RULES.md#L200)。首根收盘误把初始下标 -1 当作断档。 | [状态机](../internal/strategyx/engine.go#L246)仅在有前一次主周期记录时判断断档。[首根收盘测试](../internal/strategyx/events_test.go#L64)。 |
| P2 | [“检查拼错、重复和多余的配置字段”](STRATEGY_RULES.md#L218)。关键字段大小写和空仓位配置校验不全。 | [严格草稿解析](../internal/api/strategy_document.go#L23)拒绝歧义输入，配置文件与冻结仓位读取路径保持兼容。 |
| P2 | [“单条字段公式切换到表达式会沿用当前内容”](STRATEGY_RULES.md#L21)。切回表单时 `pnlPct < -3` 可能变成默认 `> 0`。 | [编辑器](../frontend/src/components/ConditionEditor.tsx)还原比较符和负数阈值，[浏览器测试](../frontend/tests/event_rules_ui.cjs)核对提交的 JSON。 |
| P2 | [`volumeRatio("5m", 20) >= 2`](STRATEGY_RULES.md#L51)。窗口外的浮点累计误差能让相同量比跨过阈值。 | [十进制累计](../internal/strategyx/event_window.go#L103)按输入精度保存整数前缀，超范围只重置成交量。验证准确等于 2、略低于 2、溢出恢复和多页滚动。 |

未发现能由现有需求明确判定的额外越界功能。

## 量化复核

### 三个可以复现的偏差

均为合成数据、单标的、无费用场景，不能用来推断策略收益。测试见[回放与定仓回归](../internal/strategyx/event_replay_test.go)。

| 确定的输入 | 旧表现 | 当前结果 |
|---|---|---|
| 同毫秒依次为 101 触发，100 买入，90 跌破 95，89 卖出，末收 110 | 错过退出，期末结算显示 +10% | 按文件先后退出，收益 −11%，最大回撤 11% |
| 满仓 100 入场，125 → 75 → 110 | 只看收盘，最大回撤为 0 | 观察到峰谷回撤 40%，最终收益仍为 +10%。夏普继续按固定主周期计算 |
| 权益 1,000，预算 1%，止损 2%，100 买入，97 收盘触发，90 开盘成交 | 界面写“单笔最大风险”，未对比预算与实际亏损 | 仓位 500，预算 10，亏损 50。报告标出 5 倍预算，合并同一仓位的多次减仓，避免重复计算 |

此外，[反手](../cmd/server/event_execution_test.go#L39)保留信号时可见的行情，平仓后再读取权益。测试中权益从 1,000 变为 900，10% 仓位从 100 修正为 90。[部分开仓后的全平](../internal/trading/guards_test.go)只允许取消同一策略、同一开仓编号和时间的余单，确认后重新读取数量。交易所回报不明确时继续保留核账限制。

回放开仓等待下一笔价格超过 5 秒会提示次数，仍保留原模拟撮合约定。等待可用成交价的时间与真实订单发送耗时是两个不同指标。组合改用等额或指定权重时会提示定仓逻辑被覆盖。持仓占比改为按 K 线根数标示，未平仓浮动估值与期末模拟平仓分别显示。见[风险指标口径](PORTFOLIO_BACKTEST.md#风险指标怎样读)。

### 后续改造与剩余限制

新选项按策略启用。旧持仓按原版本退出，账户的授权、持仓数、总敞口和止损限制不因策略开关放宽。使用方法见[策略编写指南](STRATEGY_RULES.md)和[回测口径](PORTFOLIO_BACKTEST.md)。

| 检查项 | 已实现 | 仍需计入的风险 |
|---|---|---|
| [盘中保护](../internal/strategyx/events.go) | 最新成交价可触发止损、止盈和移动保护，保留收盘检查。积压时只保留有限价格证据用于退出 | 服务停机、交易所拒单、跨价跳空或行情缺失都可能让保护失效。没有交易所托管的离线保护 |
| [风险预算](../internal/strategyx/position_plan.go) | 以损定仓支持成本预留，启用新风控时按初始风险距离限制 ATR 放宽 | 锁定触发距离无法保证实际成交价。部分成交、额外费用和流动性不足仍可能超支 |
| [分批仓位](../internal/execution/scale_in.go) | 从总目标拆分首单和后续档位。原仓身份、实际成交、当前浮盈与剩余预算共同约束加仓，减仓后停止 | 同一标的仅一份仓位。多策略争用、集中持仓和相关性风险仍需评估。加仓按主周期推进 |
| [多阶段确认](../internal/strategyx/stages.go) | 可按后续匹配事件推进，单次只前进一步，过期按主周期计数 | 高频数据噪声和短时反复穿越可能增加换手。重启后须重新观察 |
| [事件历史](../internal/strategyx/event_window.go) | 最近一小时保留毫秒粒度，超出容量的更早数据按时间分段，支持 24 小时密集流 | 24 小时边界最多向过去偏移 479 毫秒。每个会话与来源仍占内存。单次文件上限仍为 250,000 条 |
| [历史模拟](../internal/strategyx/replay_execution.go) | 可选历史盘口、参与率、资金费结算、线性逐仓强平及多策略竞争 | 不模拟队列位置、全仓追保、真实拒单和分档维持保证金。缺失的逐笔路径不会补造。没有独立样本外收益证据 |
| [后台恢复](../internal/trading/background.go)依赖终端、原交易环境和可拿到的连续历史 | 已发送或未知状态的委托仍要核账。重启、切换前后台或行情缺口会丢失内存观察进度。辅助行情最多 1,500 根，后台主图最多请求 500 根 | 补算仅覆盖已确认可见的边界，不能撤销先前委托，也无法恢复缺失的逐笔顺序。历史补记不产生新交易信号 |

### 行情协议与验证范围

[订阅实现](../internal/market/strategy_stream.go)已对衍生品使用数值请求编号。协议依据见 Binance [U 本位订阅](https://developers.binance.com/en/docs/products/derivatives-trading-usds-futures/websocket-market-streams/Live-Subscribing-Unsubscribing-to-streams)与[币本位订阅](https://developers.binance.com/en/docs/products/derivatives-trading-coin-futures/websocket-market-streams/Live-Subscribing-Unsubscribing-to-streams)。后台官方模拟地址按[现货](https://developers.binance.com/en/docs/products/spot/demo-mode/general-info)、[U 本位](https://developers.binance.com/en/docs/products/derivatives-trading-usds-futures/general-info)、[币本位](https://developers.binance.com/en/docs/products/derivatives-trading-coin-futures/general-info)和[期权](https://developers.binance.com/en/docs/products/derivatives-trading-options/general-info)文档核对。前台扫描行情沿用原共享配置。

- Go 全量测试、全量竞态检测、静态检查和构建通过。重点订单、后台、模型与会话用例另以竞态检测随机顺序运行 5 轮通过。
- 前端 67 项和 Python 8 项测试、TypeScript 检查和生产构建通过。Playwright 覆盖桌面与窄屏、账户切换、策略编辑、事件文件和模型授权。另在竞态检测下验证 Python 示例、滚动模板、策略与账户页面，检查 152 个公式片段及默认值。
- OpenAPI 本地 393 个引用均能解析。示例、模拟账本和本地测试服务未使用真实资金。未连接个人交易账户，未向交易所发送委托，未改已保存策略、账户授权或风险限额。
- 本轮无工单连接。如需对照工单复核，可用 `/setup-matt-pocock-skills` 配置。

**Standards 共 13 项，最严重的是重复成交回报可能触发额外交易。Spec 共 11 项，最严重的是反手平仓完成后仍可用过期信号开仓。**
