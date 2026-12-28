# 消息通知代码审查

基线为 `5636215`，范围限于工作区的通知改动及新增文件。依据为用户的入场、开始卖出、按账户分流和回执需求、[通知说明](NOTIFICATIONS.md)及采风 `api/openapi.yaml`。两个独立审查分别计数，同一缺陷可能同时出现在两组中。以下均给出修复后的代码位置。

## Standards

### 6 项文档约定

| 级别 | 原有行为与约定 | 修复 |
| --- | --- | --- |
| P1 | [通知说明](NOTIFICATIONS.md)承诺可订阅卖出部分成交。委托首份回报同时带成交量及 `EXPIRED` 时，成交提醒丢失 | [两个执行通道共用的回报处理](../internal/execution/activity.go)按新增累计成交量发部分或全部成交，再报告撤销或过期。同量回报只报告新的状态变化 |
| P1 | [通知说明](NOTIFICATIONS.md)允许随时停用。如果两条订阅都选了 A、B，B 失效会导致另一条未修改的规则校验失败，用户无法逐条停发 | [订阅校验](../internal/notify/rules.go)允许原样保留以前的有效配置，新增、修改、重新启用仍检查渠道授权 |
| P1 | [后台运行约定](HEADLESS_OPERATIONS.md)和[交易说明](TRADING.md)要求切换市场后旧仓仍由原策略管理。旧市场执行退出时漏掉规则触发及失败提醒 | [后台执行器](../internal/trading/monitor.go)和[前台运行器](../cmd/server/activities.go)共用[策略退出事件](../internal/execution/strategy_activity.go)，覆盖分批止盈和退出前撤单失败 |
| P2 | [通知说明](NOTIFICATIONS.md)要求按市场筛选并报告首次异常。旧实现跨市场比较行情健康，可能误报恢复或漏掉首条警告 | [监控逻辑](../cmd/server/activities.go)在行情源或市场切换时重置行情比较基准，保留账户风控状态 |
| P2 | [通知说明](NOTIFICATIONS.md)包含旧单市场模式。旧执行器重置回撤基准成功后缺少事件 | [旧执行器](../internal/execution/account.go)仅在持久化成功并释放账本锁后通知 |
| P2 | [架构约定](ARCHITECTURE.md)要求实际 HTTP 操作与 OpenAPI 双向校验。原测试漏装三个通知操作 | 补齐[接口协议](../api/openapi.yaml)及[路由校验](../internal/api/openapi_test.go) |

### 2 项设计判断

- **可能的重复代码**　[状态接口](../internal/api/status.go)在 `monitoringStatus` 和 `statusAndPositions` 中重复填写 `Halted`、`ManuallyPaused`、`EmergencyHalted`。已保留统一的状态计算。
- **可能的重复代码**　正常和被拦截的信号分别拼接策略归属、规则和 K 线时间。已共用 [entrySignal](../cmd/server/runner.go)，被拦截的信号不占用委托或信号序号。

## Spec

[需求与操作说明](NOTIFICATIONS.md)中的关键行为按下表核对。独立需求审查发现 3 项缺失、7 项实现偏差，未发现无关的功能扩项。

| 要求 | 原有问题 | 修复与验证 |
| --- | --- | --- |
| 「卖出部分成交、全部成交」 | 最后一份撤销或过期回报可能同时包含新增成交，原来只发撤销 | [多市场成交测试](../internal/trading/activity_test.go)和[旧执行器恢复测试](../internal/execution/recovery_test.go)覆盖有新增成交、无新增成交两种情况 |
| 「退出未完成」 | 切换扫描市场后，原持仓的后台退出和提交前失败缺少通知 | [后台测试](../internal/trading/background_test.go)模拟盘口缺失、同一根重试和实际退出 |
| 「旧单市场模式使用 legacy」 | 旧通道重置回撤基准没有通知 | [回撤测试](../internal/execution/activity_test.go)验证只在成功时发布 |
| 「可随时停用」 | 部分渠道失效阻碍整份配置保存 | [失效渠道测试](../internal/notify/delivery_regression_test.go)验证可单独停用，且禁止重新启用未授权渠道 |
| 「保存后开始匹配后续事件」 | 退避期间停用并重新启用同名同内容订阅，旧待发任务会复活 | [通知中心](../internal/notify/center.go)保存每条规则连续启用的起始版本，提交前复核。未改动的旧格式规则仍可继续投递 |
| 「稳定的事件标识」 | 会话重建后，同一根 K 线的激活、观察或计算提醒使用新审计序号再次外发 | [策略运行器](../cmd/server/runner.go)使用定义版本、K 线、观察阶段和策略归属识别同一事实 |
| 「交易线程只提交轻量事件」 | 单连接 SQLite 上的全量清理、事务内渲染与委托入账竞争 | [投递队列](../internal/notify/outbox.go)在写库前选定规则并渲染，每批最多处理 128 条过期任务和 128 条历史记录，批次间释放连接 |
| 「规则 ID 填策略定义中的标识」 | 含空格的规则 ID 被拆分，保存后可能匹配错误规则 | [规则编辑器](../frontend/src/lib/notifications.ts)使用逗号和双引号保留原始 ID，[界面测试](../frontend/tests/notifications_ui.cjs)覆盖编辑往返 |
| 「接口沿用终端控制授权」 | 清除令牌后，浏览器可能短暂显示原授权缓存的正文 | [授权界面](../frontend/src/components/ControlWorkspace.tsx)清除缓存，[通知页](../frontend/src/components/Notifications.tsx)取消旧读取、按账户版本隔离数据 |
| 「按市场筛选」「首次观测到的异常」 | 新市场错误继承上个市场的健康历史 | [状态变化测试](../cmd/server/activities_test.go)覆盖两个市场均异常和切到健康市场 |

### 补充检查

- **重复上报与漏发**　占用 SQLite 唯一连接后，重复上报同一事实 3,000 次，并穿插无关信号和另一笔有效委托。修复前记录了 954 次入队失败，包含最后一笔新委托。现在先排除无关消息，同一账户、同一订阅版本下尚未完成写库的相同事实合并，落库后由唯一键去重。[压力测试](../internal/notify/delivery_regression_test.go)
- **账户隔离**　双账户共用渠道并使用相同委托编号，验证并发投递和重启后各自只发一次。另一组测试在停机时将渠道改授权给其他账户，确认旧任务不会发给新接收者。[队列测试](../internal/notify/delivery_regression_test.go) · [过期页面与账户切换测试](../internal/api/notifications_test.go) · [双账户后台运行](../cmd/server/account_runners_test.go)
- **执行事件归属**　补齐旧通道退出的市场、补记时间、人工委托核对的方向和策略。设置交易所保护单时只报告已取得的结果，不提前发开始卖出。闪兑和 P2P 按报价、请求或订单及其状态去重，排除支付信息、对手方和原始报错。[执行通道](../internal/execution/activity.go) · [交易台](../internal/trading/activity.go)
- **通知持久化复验**　[积压与故障注入](../internal/notify/reliability_test.go)同时占用两个数据库连接并发布 3,048 个不同事件，检查解锁后按序入库。另覆盖写入失败、重启、发件箱提交后暂存确认失败、冷却和进度写入重试。[恢复隔离](../internal/notify/replay_test.go)验证新订阅不能继承旧事件，坏记录不会堵住其他账户。
- **交易优先**　[账本容量测试](../internal/store/annotation_test.go)限制 SQLite 可用页数，确认附加通知信息写不下时原交易仍能入账且准入会重新检查。[进程强退测试](../cmd/server/notification_recovery_test.go)验证交易已提交、实时通知尚未发布时可从双账户流水补建。
- **边界**　测试使用临时 SQLite、模拟账户和本机 HTTPS，未发出真实交易或渠道消息。交易与通知仍共用磁盘和主库写连接。进程强退并不等同于实际断电。没有任何持久记录的瞬时事件仍有丢失窗口，详见[恢复与备份说明](NOTIFICATIONS.md)。未用真实账户测量交易延迟。

**独立审查汇总**　Standards 8 项，最高 P1 涉及成交漏报、后台退出和无法停发。Spec 10 项，最严重的是成交及后台退出漏发。两组存在重叠，不相加。
