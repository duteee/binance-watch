# 异动雷达复核

基线为 `1759f7c`。只检查工作区中异动雷达及其依赖的行情输入、账户共用配置、快照与历史记录，包含新增文件。基线到 HEAD 没有新增提交。复核依据为本轮需求、[使用说明](../README.md#L69)、[架构约定](ARCHITECTURE.md#L67)和 [API](../api/openapi.yaml)。两个维度独立计数，相同问题可能出现在两处。

## Standards

### 文档约定

| 发现 | 修复与验证 |
| --- | --- |
| 高 · 首次回填仅检查最后一根 K 线，中间缺一分钟会压低量比的分母，违反「只用已收盘且连续的分钟总量核对」。 | [回补起点](../internal/market/option_recovery_worker.go)只跳过已连续核实的分钟，区分缺失和明确零成交。[缺分钟测试](../internal/market/option_recovery_test.go#L50) |
| 高 · 价格数据只有 1 分钟时，即使成交已覆盖 60 分钟也只除以 1，违反「数据不足时按已有时长计」。 | [量比计算](../internal/market/engine.go#L176)考虑独立恢复的成交历史。[首条盘口测试](../internal/market/radar_review_test.go#L72) |
| 中 · REST 页内时间有序，和实时成交衔接处仍可能时间倒置，违反「检查缺口两侧、重叠记录及成交时间」。 | [合并前](../internal/market/option_recovery.go)核对两侧相邻编号的时间，冲突时拒绝整批。见 `TestOptionRecoveryChecksTimesAtBothLiveBoundaries`。 |
| 中 · 期权断线后用最新成交价计算涨跌幅，事件却可能显示旧盘口中间价，违反「记录每个标签对应的周期、阈值、实测值」。 | [期权补价](../internal/market/options.go)保留持仓查询用途，不触发盘口异动，不作为后续中间价基准。[断流补价测试](../internal/market/radar_review_test.go#L47) |

### 维护性判断

5. **可能的多余转发**。原来的 `RunOptionTrades` 和 `activeFeed.onOptionTrade` 只由测试调用。已移除，测试直接使用线上订阅函数和行情源身份检查，另有[端到端断线测试](../cmd/server/option_radar_feed_test.go)覆盖实际入口。
6. **可能的重复分支**。前端原先分别为标签、悬停和汇总判断三种状态。已在[量比文案表](../frontend/src/lib/radar.ts#L31)集中维护，未知状态也不展示占位量比。

## Spec

| 需求与复现 | 修复与验证 |
| --- | --- |
| 1. 「不能重复触发异动」。交易所快 1 秒时，同一笔成交可能在盘口重算时短暂消失，再次达标。 | [窗口时钟](../internal/market/option_volume.go)统一已接受成交的统计截止时间。见 `TestOptionRecoveryClockSkewDoesNotRearm`。 |
| 2. 「影响交易执行」。较旧的 REST 价格 80 晚于实时价 100 到达，旧实现先写入价格与 K 线，再由雷达拒绝。 | [写入入口](../internal/market/engine.go#L474)按合约串行检查时序，REST 使用请求开始时间，较旧结果在写入前丢弃。[价格倒退测试](../internal/market/radar_review_test.go#L29) |
| 3. 「涨幅使用盘口中间价」。期权断线后 REST 既能重建已撤销盘口，也可能和旧的另一侧拼出虚假价差。 | 仅完整双边报价更新盘口，期权最新成交兜底与盘口分开。[补价与退出查询测试](../internal/market/radar_review_test.go#L47) |
| 4. 「盘口先于价格流到达也能提示」。旧价 100 会过滤掉真实的 U 本位 129/134 买卖价。 | [盘口入口](../internal/market/engine.go#L578)使用已校验的 U 本位报价，不受旧成交价上下 25% 的限制。检测、策略快照和价差风控读取同一报价。[宽价差测试](../internal/market/radar_review_test.go#L14) |
| 5. 「解除后再命中」。断线后已出现整分钟无量，恢复后的新达标成交仍被旧命中压制。 | [连续性判断](../internal/market/option_volume.go)检查回补能否证明存在空窗，持续命中不追发，已解除的条件允许新成交触发。见 `TestOptionRecoveryLongDisconnect`。 |
| 6. 「实时返回所有当前命中」。大单滑出窗口，剩余小单使旧标签继续显示，还吞掉下一轮提醒。 | [复核量价条件](../internal/market/radar.go#L313)在快照副本和新成交写入前分别执行，查询不修改冷却及历史。覆盖[有客户端和无客户端](../internal/market/radar_review_test.go#L90)两条路径。 |
| 7. 「按各自的窗口判断数据是否完整」。价格历史不足会低估量比，120 分钟的设置又可能读取已超出 70 分钟缓存的稀疏旧成交。 | 采用实际成交跨度，期权行情列与完整性检查共用 70 分钟上限，雷达仍按自身基准判断。旧配置保留，设置页说明生效范围。见 `TestOptionLongTableBaselineCannotReadRecycledBuckets`。 |

### 补充回归

- [迟到与回补](../internal/market/option_recovery_test.go)覆盖迟到超过 15 秒且没有下一笔的成交、核对范围在请求期间扩大、实时成交已过期后不追发历史。
- [实时行情](../internal/market/binance_ws_test.go)覆盖币本位主备切换、重复和过期帧、累计量断档、数量缺失仍保留价格。主连接健康时，备用拨号失败不会误报主连接中断。
- [窗口回归](../internal/market/radar_review_test.go)覆盖价格中断跨越短周期、普通行情累计量大单滑出后再次达标。雷达不调用执行管理器。交易链路的验证采用本地模拟数据，不发送真实委托。

### 数据边界

期权公开最近成交页不能向前无限翻页。缺失逐笔时仅使用已核实整分钟的总量，无法精确拆出的窗口会暂停。其他市场的累计量无法还原断流中的逐笔分布。相邻行情时间间隔达到一分钟时，首帧只重建差分基准。异常停机仍可能丢失异步历史记录中尚未刷盘的部分，服务重启会重新跟踪命中和冷却。
