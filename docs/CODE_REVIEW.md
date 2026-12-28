# binance-trader 工作区复核

本轮以 `41ec5cc632934d533f08d05b3305bdcb59ee908f` 为基线。开始时 `git diff --merge-base HEAD` 涵盖 65 个已修改文件，`git ls-files --others --exclude-standard` 另列 27 个未跟踪文件。`git log HEAD..HEAD --oneline` 为空。范围包括 Go 服务、交易及存量退出、行情、持久化、React 终端、Qlib 数据助手、接口、脚本和文档。

未找到关联 Issue 或独立的贡献规范。两名审查者分别对照 [README](../README.md)、[架构](ARCHITECTURE.md)、[风控](RISK_REMODEL.md)、[账户](ACCOUNT_RISK.md)、[策略设计](STRATEGY_DESIGN.md)、[存量退出](PAIR_VENUE.md)、[OpenAPI](../api/openapi.yaml) 和 [Qlib 说明](../binance_qlib/README.md)。下文保留各自的顺序。引文与行号指复核开始时的工作区，链接指向修复后的文件。两个维度有重叠。

**验证范围**　Go 全量测试、静态检查和构建通过，9 个关键包随机顺序各跑 5 轮。前端 9 项测试、类型检查与生产构建通过，Qlib 57 项测试通过。[浏览器验收](../scripts/review_ui.py) 使用隔离的离线服务，覆盖设置页、停用策略草稿、周线限制、克隆、暂停与恢复、8 项故障演练和 3 种屏宽。没有运行生产服务或发送真实委托。当前 Windows 环境缺少 `gcc`，启用 CGO 后仍无法编译 `go test -race`。

**修复过程中补充的检查**　这几项由主审复现，单独记录，不改变原始审查计数。

- [执行定容](../internal/execution/manager.go) 在报价和余额请求结束后重读限额及步长，把定容和意图预留放在同一账本锁内。[测试](../internal/execution/review_test.go) 在报价期间将单笔上限调至 250、步长调至 1，单价 100 的订单从错误的 10 个单位收紧至 2 个。
- [会话恢复](../cmd/server/sessions.go) 同时比较冻结定义和当前定义。[测试](../cmd/server/runner_test.go) 证明删除后以相同 ID 和版本重建的不同策略无法继承原仓反手权限。
- [运行时端点](../internal/config/config.go) 在选择市场默认地址后，分别应用启动时指定的 REST 与 WebSocket 覆盖。[测试](../internal/config/config_test.go) 覆盖仅指定一端、两端及不指定的情况。临时地址不写回文件。
- [参数编辑](../frontend/src/components/SettingsEditor.tsx) 阻止把空白数值隐式保存成 0。后端拒绝负数的成交额上下限与标的数量上限。旧客户端需从 `GET /api/config` 取得完整表单，明确填写所有可写字段。新客户端与后端应配套更新。

## Standards

### 文档约定

1. **高 · 矛盾的零成交回报释放待查意图，遗留问题。** [架构第 37 行](ARCHITECTURE.md) 要求“矛盾回报保留原意图”，[风控第 39 行](RISK_REMODEL.md) 和[存量退出第 23 行](PAIR_VENUE.md) 要求不完整回报待查。[orders.go](../internal/execution/orders.go) 第 62–68 行和 [order.go](../internal/venue/order.go) 第 42–49 行遇到 `qty == 0` 直接返回普通错误，[settlement.go](../internal/execution/settlement.go) 会执行 `delete(m.pending, sym)`。两种通道已共用 [ConsistentZero](../internal/orderreport/report.go)，矛盾回报继续按原编号查单。[提交和查单测试](../internal/execution/review_test.go)与[双腿回报测试](../internal/venue/safety_test.go)均通过。
2. **高 · 平仓确认可省略现有开仓编号。** [风控第 35 行](RISK_REMODEL.md) 和 [OpenAPI 第 355 行](../api/openapi.yaml) 约定“持仓有开仓编号时一并传入”。[exits.go](../internal/execution/exits.go) 第 51 行的 `exit.EntryClientID != "" && …` 允许绕过核对。手动仓部分成交后，时间不变而编号更新。现在在认领持仓的锁内核对，保留无编号旧仓和内部紧急全平。[模拟订单](../internal/execution/review_test.go)确认旧请求无法卖掉剩余 6 个单位。
3. **高 · 损坏尾行导致首次重放漏读历史。** [架构第 52 行](ARCHITECTURE.md) 要求“启动流式重放四类历史”。[store.go](../internal/store/store.go) 第 82–83、108–109 行在 `f.Write` 补换行后直接 `bufio.NewScanner(f)`，可能从末尾开始并复用旧编号。已在扫描前回到文件开头并处理失败。[截断测试](../internal/store/store_test.go)在首次打开时即检查编号 4，后续追加并重启再检查 4 和 5。
4. **高 · 时间止损超出缓冲后失效，遗留迁移。** [架构第 35 行](ARCHITECTURE.md) 约定实时与回测“共用决策逻辑”，[历史策略设计第 121 行](STRATEGY_DESIGN.md) 约定“持仓满N根bar强制离场”。[sessions.go](../cmd/server/sessions.go) 第 215–242 行将 `EntryIdx` 钳至 0，导致 [engine.go](../internal/strategyx/engine.go) 的 `idx-pos.EntryIdx` 最大只有 1,499。已区分恢复对齐和缓冲裁剪，允许负下标表示窗口之前的入场。重启时窗口之前的持仓时长按策略周期折算，历史缺线期间的实际完整 K 线数无法精确还原。[1,500 根止损测试](../cmd/server/lifecycle_test.go)覆盖连续运行与重启。
5. **中 · 不完整设置请求清空筛选条件，遗留问题。** [架构第 42 行](ARCHITECTURE.md) 和 [OpenAPI 第 69 行](../api/openapi.yaml) 约定“提交完整的风险、筛选、扫描和执行设置”。[handlers.go](../internal/api/handlers.go) 第 60–70 行将 `c.Bind(&patch)` 绑定到零值配置，`applyFilters` 会覆盖原名单。已在 [settings.go](../internal/api/settings.go) 强制四段及各可写项存在且非空值，空列表和显式零值仍有效。[配置测试](../internal/api/settings_test.go)验证失败后版本和文件不变，[OpenAPI 测试](../internal/api/openapi_test.go)核对必填字段。
6. **中 · 快照可能使用新市场和旧余额。** [架构第 61 行](ARCHITECTURE.md) 要求“采集跨越配置变更时丢弃该帧”。[main.go](../cmd/server/main.go) 第 163–166 行先发布配置再切换执行通道，[status.go](../internal/api/status.go) 第 48–71、96–111 行只在末尾 `TryLock`。已在采集前一起取得版本、配置和通道，锁外读取余额，返回前复核版本和缓存实例。[测试](../internal/api/settings_test.go)覆盖切换中启动及请求期间替换通道。
7. **中 · 现货最小名义额缺失，遗留问题。** [风控第 35 行](RISK_REMODEL.md) 要求检查“数量步长和最小名义额”。[binance.go](../internal/market/binance.go) 第 142–147、217–218 行只读 `MIN_NOTIONAL.notional`，漏掉 `NOTIONAL.minNotional`。已兼容两种过滤器与两个字段名，多个限制同时存在时保留较高下限。[市场发现测试](../internal/market/binance_ws_test.go)覆盖三种报文。
8. **中 · 重建丢失交割截止时间。** [Qlib 说明第 39 行](../binance_qlib/README.md) 要求“已确认交割的合约只保留交割前的分钟”。[download.py](../binance_qlib/download.py) 第 123–132、167–174 行只在离线时采用缓存，原有 `delivery_ms` 会被仅含 `last` 的记录覆盖。[交割边界解析](../binance_qlib/public_data.py)已优先采用最新官方时间，对未重新上市的非在市合约复用已确认时间。[历史数据测试](../binance_qlib/test_history.py)验证两次模拟联网下载和离线重建均只保留 2 行。

### 设计判断项

9. **可能的 Data Clumps。** [dataset_builder.py](../binance_qlib/dataset_builder.py) 第 18–19 行的 `start, end, symbols, selection, listings, downloads, sources, previous, catalog` 在下载、维护和估算之间成组传递。已用 [DatasetPlan](../binance_qlib/planning.py) 描述数据集，下载线程池与增量源单独传递。
10. **可能的 Duplicated Code。** [runner.go](../cmd/server/runner.go) 第 576–579、606–609 行重复 `pos.StrategyID != def.ID || pos.EntryClientID != entryID`。已统一为 `ownedPosition`，执行层仍在锁内执行最终核对。
11. **可能的 Repeated Switches。** [ConditionEditor.tsx](../frontend/src/components/ConditionEditor.tsx) 第 183、189、198、202–204 行重复 `kind === "all" ? { all: … } : { any: … }`。编辑、删除、新增条件和新增分组统一走 `updateChildren`。

## Spec

1. **P1 · 恢复会话用开仓前已收盘的行情退出。** [架构第 35 行](ARCHITECTURE.md) 要求“每秒检查新收盘线”。[sessions.go](../cmd/server/sessions.go) 第 127–134、220–233 行与 [runner.go](../cmd/server/runner.go) 第 297–309、328–360 行原先只阻止旧线开仓，持仓仍能进入 `engine.Step`。现按账本开仓时间跳过已收盘的历史线。[回归](../cmd/server/lifecycle_test.go)把同一根盈利 K 线放在开仓前与开仓后，前者持仓保持 10，后者按两档减至 2.5。
2. **P1 · 矛盾回报释放原委托。** [架构第 37 行](ARCHITECTURE.md) 要求“矛盾回报保留原意图”。[orders.go](../internal/execution/orders.go) 第 58–68 行及 [order.go](../internal/venue/order.go) 第 42–48 行对 `CANCELED` 配 `executedQty=0` 直接按终态无成交处理，即使存在正累计额或逐笔明细。已校验零成交证据，单市场进一步检查客户端编号、方向与返回的原始委托量。[回归](../internal/execution/review_test.go)验证提交和查单始终保留同一编号，明确取消后才释放。
3. **P1 · 指定平仓可遗漏编号。** [风控第 35 行](RISK_REMODEL.md) 要求“有开仓编号时一并回传 `entryClientId`”。[handlers.go](../internal/api/handlers.go) 第 134–143 行仅校验时间，[exits.go](../internal/execution/exits.go) 第 51 行跳过缺失编号。部分平仓后会保留时间并改变编号。已在持仓锁内核对。[测试](../internal/execution/review_test.go)覆盖省略、过期、当前编号及旧无编号仓位。
4. **P1 · 不完整表单清空保护。** [OpenAPI 第 69 行](../api/openapi.yaml) 约定“提交完整的风险、筛选、扫描和执行设置”。[handlers.go](../internal/api/handlers.go) 第 60–70 行与 [config.go](../internal/config/config.go) 第 331–343 行的 `next.Risk = patch.Risk` 原先允许遗漏限制直接归零。已拒绝缺失段与字段，[接口测试](../internal/api/settings_test.go)验证原样读写和明确零值均可接受。
5. **P1 · 重新入池产生虚假放量。** [架构第 33 行](ARCHITECTURE.md) 规定“行情发现保留完整交易规则，再由 FilterSmallCaps 筛出可开仓范围”。[binance.go](../internal/market/binance.go) 第 228–238 行清理 `cumVol` 时使用全部标的，导致 [binance_ws.go](../internal/market/binance_ws.go) 第 346–355 行的 `cum - prev` 把离池期间的量计入首分钟。现按实际监控池保留连续基准，忽略已离池标的的迟到消息。[测试](../internal/market/binance_ws_test.go)同时检查连续跟踪的只退出标的。
6. **P2 · 定期刷新阻塞看门狗。** [架构第 33 行](ARCHITECTURE.md) 要求管理“发现、回填、订阅、看门狗与取消”。[feeds.go](../cmd/server/feeds.go) 第 110–133、172–186 行把 `r.discover` 与断流检查放进同一循环。已独立运行串行刷新任务，在断流时用有超时的 REST 请求补价，并按最后一次 WebSocket 数据计时。[测试](../cmd/server/lifecycle_test.go)覆盖补价、重启和取消。
7. **P2 · WebSocket 长期断线时业务流水停止。** [架构第 62 行](ARCHITECTURE.md) 要求“管理挂载、重连、补数与离线轮询”。[ws.ts](../frontend/src/lib/ws.ts) 第 18–45、52–68、88–95 行只能在首次兜底或 `onopen` 时补流水。已增加断线期间每 10 秒补数、分离快照轮询、限制请求等待时间，并在卸载时清理。[终端测试](../frontend/tests/terminal.test.mjs)验证四类记录、重连及迟到响应。
8. **P2 · Qlib 重建丢失交割边界。** [Qlib 说明第 39 行](../binance_qlib/README.md) 要求“已确认交割的合约只保留交割前的分钟”。[download.py](../binance_qlib/download.py) 第 122–132、167–174 行只在离线读取 `cached_ends`，[dataset_builder.py](../binance_qlib/dataset_builder.py) 第 64–71 行会覆盖原时间。已将有效交割时间带入计划与续传清单。[回归](../binance_qlib/test_history.py)同时核对新官方交割时间优先和重新上市时忽略旧边界。

未发现可单独认定为超出本轮架构优化范围的行为。

**Standards 共 11 项，最严重的是矛盾零成交回报释放待查意图。Spec 共 8 项，最严重的是开仓前的 K 线可能触发平仓或反手。**
