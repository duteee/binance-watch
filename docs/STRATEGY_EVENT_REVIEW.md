# 灵活策略与 Python 接入审查

以 `cf1b931` 为基线，检查工作区策略、回放、后台执行、模型授权、Python 示例及相关新增文件。下表记录修复前的表现，链接指向修复后的实现或回归测试。两条审查线独立计数，同一问题可能在两边出现。

## Standards

### 仓库已有约定

| 级别 | 问题与依据 | 修复与验证 |
| --- | --- | --- |
| P1 | 默认主周期先行提交反手，显式收盘离场来不及阻止开空。[策略编写指南](STRATEGY_RULES.md#L200)要求“同时完成时按优先级降序、再按定义顺序选择”和“信号退出优先”。 | [决策引擎](../internal/strategyx/engine.go#L246)先收集同轮已确认的同刻收盘。核对[后台模拟委托](../cmd/server/event_delivery_test.go#L17)及[回放](../internal/strategyx/event_replay_test.go#L13)，落选规则不消耗冷却。 |
| P1 | 显式收盘仅按静态窗口取数，`idx` 可能始终为 1，EMA 每次只剩初始种子。[架构约定](ARCHITECTURE.md#L17)要求“实时、持仓后台和回放共用相同求值器”。 | [历史需求](../internal/strategyx/history.go#L45)按周期合并递推、相对下标、命名公式与左右指标需求。[连续历史测试](../internal/strategyx/clock_history_test.go#L80)核对断档、未来数据和触发时间。 |
| P2 | 关闭反手后，后台仍请求入场专用的 K 线，占用退出请求的时间预算。[行情依赖约定](ARCHITECTURE.md#L21)要求“进入后台后只保留退出和反手所需依赖”。 | [退出依赖](../internal/strategyx/market_plan.go#L289)同时过滤行情引用与事件窗口。[回归测试](../internal/strategyx/clock_history_test.go#L122)检查关闭和启用反手两种情况。 |

### 维护性判断

以下三项为代码气味判断，不计作仓库硬性规范违反。

| 判断 | 原代码线索 | 调整 |
| --- | --- | --- |
| 可能重复代码 | 前后台都执行 `e.Value = &q.Volume` 并拆分标记价与资金费率。 | 共用 [routeQuote](../cmd/server/events.go#L136)。 |
| 可能存在重复参数组 | 两条执行路径传递 `entryID, snap, hasSnap, metrics, now, exitOnly, inFlight, policyMarket, prevLastEntry, prevRuleLast`。 | 用 [strategyDecision](../cmd/server/runner.go#L539)保存一次决策所需的信息。 |
| 可能重复代码 | 历史和实时示例各自选择传给 `predict` 的切片。 | 共用 [prediction_at](../python/model_example.py#L33)，统一窗口与特征检查。 |

## Spec

### 交易行为

| 项 | 需求与修复前的偏差 | 修复与验证 |
| --- | --- | --- |
| 1 | [“信号退出优先”](STRATEGY_RULES.md#L201)。同刻默认反手和显式退出会先反手，优先级更高的显式开仓也可能输给默认规则。 | [同刻回放](../internal/strategyx/event_replay_test.go#L45)覆盖仅平仓、优先级并列和多个短周期同时收盘。[后台测试](../cmd/server/event_delivery_test.go#L17)核对订单序列。 |
| 2 | [“price 读本次事件价格”](STRATEGY_RULES.md#L34)。同名公式或行情引用可能让选择器实际读取旧收盘价。 | [编译器](../internal/strategyx/expr.go#L102)及界面拒绝事件策略用 `price`、`eventValue` 作为别名。[原有非事件策略及 $ 参数](../internal/strategyx/event_contract_test.go#L12)仍可使用。 |
| 3 | [“递推指标额外预热”](STRATEGY_RULES.md#L212)。独立 5 分钟线的 `idx >= 5` 在运行时可能永远达不到，长回测却能达到。 | [按周期规划](../internal/strategyx/clock_history_test.go#L10)覆盖 EMA、OBV、相对下标及命名公式。MA5 下穿 MA20 需 21 根连续收盘线。 |
| 4 | [“资金费率须搭配永续合约”](STRATEGY_RULES.md#L40)。只校验市场大类会放行依赖资金费率退出的交割合约。 | [标的资格](../internal/strategyx/eligibility.go#L43)取自交易所合约类型。动态池及指定标的对未知或非永续类型都不新增这类风险。[会话测试](../cmd/server/strategy_sessions_test.go#L57)也覆盖仅退出标的。 |
| 5 | [“1 至 32 个有限数值”](PYTHON_MODELS.md#L72)。回放会把 `score: null` 当成 0，可能命中低分离场。 | [回放解码](../internal/strategyx/event_json.go#L50)与实时共用数值校验。[回归](../internal/strategyx/event_contract_test.go#L38)拒绝空值和重复键，保留真实零值。 |

### Python 模型

| 项 | 需求与修复前的偏差 | 修复与验证 |
| --- | --- | --- |
| 6 | [“实时上报只能包含 timestamp 和 values”](PYTHON_MODELS.md#L60)。重复键和不同大小写的字段会被 JSON 解码器合并。 | [严格对象读取](../internal/modelsignal/values.go#L12)检查键名、重复、类型和多余内容。[接口回归](../internal/api/model_signals_test.go#L156)确认请求被拒绝。 |
| 7 | [“核对关注标的在当前市场监控池内”](PYTHON_MODELS.md#L34)。只保留给原持仓退出的标的仍可获得新授权。 | [授权检查](../internal/api/model_signals.go#L153)过滤仅退出标的。已有令牌仅保留[匹配原持仓的退出能力](../internal/api/model_signals_test.go#L178)，不能借此反手。 |
| 8 | [“每个观察只使用当时已经可见的数据”](PYTHON_MODELS.md#L18)。离线传 6 根、在线最多 300 根，替换模型后输入不同。 | 两端取截至决策时刻最近至多 300 根。[测试](../python/test_model_client.py#L99)使用依赖窗口长度的预测函数验证。 |
| 9 | [“尚未凑齐六根连续收盘线时会等待”](PYTHON_MODELS.md#L40)。成功响应里的历史不足或缺根会使持续观察退出。 | [观察循环](../python/model_example.py#L79)等待新行情，离线跳过缺口。提交失败仍停止，避免误重发。[回归测试](../python/test_model_client.py#L120)。 |
| 10 | [“有限数值，请求体最多 8192 字节”](PYTHON_MODELS.md#L72)。极大整数可能引发未处理的溢出，越界时间和过长请求未在发送前拦截。 | [客户端](../python/model_client.py#L22)提交前检查数值、时间和编码长度。[边界测试](../python/test_model_client.py#L15)。 |

### 界面、语法与计算

| 项 | 需求与修复前的偏差 | 修复与验证 |
| --- | --- | --- |
| 11 | [“省略时沿用主周期收盘”](STRATEGY_RULES.md#L19)。默认收盘和指定收盘显示相同，改动后无法恢复省略状态。 | [触发器选择器](../frontend/src/components/RuleTriggerEditor.tsx#L44)区分默认与交易所确认收盘，允许切回。浏览器检查[提交的 JSON](../frontend/tests/event_rules_ui.cjs#L124)。 |
| 12 | 用户要求“所见即所得”。单条公式和字段模式来回切换时，旧草稿会覆盖刚编辑的阈值。 | [模式切换](../frontend/src/lib/strategyDraft.ts#L63)保留最新单条公式。复杂条件树独立保留。[浏览器测试](../frontend/tests/event_rules_ui.cjs#L96)双向修改阈值。 |
| 13 | 用户要求“不得出现任何语法不一致”。拼错或重复的触发字段可能被忽略，缺失的参数可能被读成零。 | [草稿接收](../internal/api/strategy_document.go#L22)校验创建、更新、验证和内联回测，保留原持仓读取路径。[接口测试](../internal/api/event_rule_ui_test.go#L19)覆盖错误输入与项目示例。 |
| 14 | [“订单成交使用委托累计成交量”](STRATEGY_RULES.md#L38)。零数量被当成成交，缺失逐笔成交量也会被当成零。 | [回放和运行时](../internal/strategyx/event_contract_test.go#L65)要求成交数量大于零。读取成交量时要求明确提供 `volume`，持仓余量仍可为零。 |
| 15 | [“核对当前账户和市场”](PYTHON_MODELS.md#L35)。授权面板的本地令牌和模型选择缺少账户、市场及模型列表变化时的独立保护。 | [授权面板](../frontend/src/components/ModelAccess.tsx#L23)按账户与市场重建状态，使用实际选中的模型，显示签发时的绑定范围。这是防御性修复，未观察到实际串户。 |
| 16 | [“缺失行情、无效运算结果、预热不足都不能当作有效数值”](STRATEGY_RULES.md#L198)。小数成交量移出窗口时的残差会产生 VWAP 0、MFI 50。 | [指标实现](../internal/strategyx/volume_indicators.go#L35)跟踪窗口内非零成交。[回归](../internal/strategyx/volume_indicators_test.go#L73)覆盖 0.1、0.2 全部移出和随后恢复。 |

未发现有明确证据的额外功能扩张。策略默认值仍为由假变真才触发，MA 下穿默认平仓，只有打开浮盈限制才检查方向和开仓均价。

### 验证边界

- [示例事件回放](../internal/strategyx/event_replay_test.go#L105)用 100 作基准，119 时不满足，120 时触发，12 毫秒后下一笔 121 模拟成交。后续下穿时出现亏损，默认退出，打开浮盈限制则不退出。[后台模拟经纪商](../cmd/server/event_execution_test.go#L29)也核对了成交回报及冻结退出。
- [公式契约测试](../internal/strategyx/event_contract_test.go#L103)由前端读取 Go 指标目录生成样例，交回后端编译。它覆盖选择器、快捷片段和典型小数输入，无法穷举任意自定义公式。
- 同轮已确认的收盘共同判定，迟到行情不撤回已发送的委托。实时独立收盘最多保留 1,500 根，长回测的累计指标、递推指标和绝对下标仍受历史起点影响。分钟近似无法还原完整盘中路径。
- 使用本地模拟数据和测试服务，未访问真实账户或下单。安装 WinLibs GCC 16.2.0 后，已在 Windows x64 上通过 `make test-race`，覆盖 20 个含测试的 Go 包。账户与策略浏览器用例、Python 示例联调也在 `-race` 下通过。

### 后续并发复核

旧平仓通知只带标的名称。如果同一账户、同一市场和策略已对该标的重新开仓，迟到的旧通知可能清除新仓的策略保护状态。这种先后顺序错误可以发生在所有内存访问都加锁的情况下。[平仓回调](../cmd/server/runner.go#L355)现在会在会话锁内核对账本中的开仓编号。[回归测试](../cmd/server/runner_test.go#L273)重现旧通知延迟送达，同时验证新仓真正平掉后会清理状态。修复后该用例与多账户、事件、模型等重点用例在竞态检测下随机排序运行 10 轮通过。

Standards 共 6 项，其中 3 项为维护性判断，最严重的是同刻退出和反手未统一判定。Spec 共 16 项，最严重的是预期只平仓却可能反手新开仓。
