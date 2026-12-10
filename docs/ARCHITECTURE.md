# 架构与 SOLID 符合性评估

## 目录结构（对齐主流 Go 工程实践）

    cmd/server/                 组合根：依赖装配、主循环、信号优雅停机
    internal/                   应用私有代码（不对外暴露为库）
      config/                   配置模型、加载、热更新、校验
      model/                    跨层数据契约（Snapshot/Signal/Order/Position/Status）
      market/                   行情域：滑动窗口引擎、币安适配器（发现/WS/回填）、池过滤
      strategy/                 策略规则链（可注册扩展）
      execution/                执行与风控：账本、持仓编排、TP/SL 监控、熔断
      api/                      Echo HTTP 路由/中间件、WS 广播中枢、状态组装
      store/                    持久化端口与 JSONL 实现（Redis 发布可选）
      notify/                   Webhook/Telegram 告警实现
    configs/config.json         运行基线配置（热更新回写，见 .env.example 覆盖项）
    api/openapi.yaml            HTTP API 契约
    deployments/                docker-compose（Postgres + Redis，可选）
    migrations/schema.sql       Postgres 建表脚本（与 Store 接口字段对齐）
    docs/ARCHITECTURE.md        本文档
    frontend/src                React 终端（components/ui 为 shadcn 风格组件）
    Makefile                    一键启动与构建测试入口

未使用 `pkg/`：本工程是应用而非类库，对外可复用代码没有独立发布需求，全部收敛在
`internal/`，符合 Go 社区共识（避免过早公共 API）。

## SOLID 符合情况

### S — 单一职责
- `execution.Ledger` 只管钱（现金/手续费累计/当日盈亏/日切），`Manager` 只做编排
  （信号→下单→TP/SL→平仓），账本有独立单测（长短双向往返、日切）。
- `strategy` 每条规则一个类型，只判自己的条件；`api` 的 handlers 只做协议适配，
  状态组装与余额缓存拆到 `status.go`；`market` 内部按文件分工（engine 纯计算、
  binance 发现与 REST、binance_ws 流与重连、seed 历史回填、universe 纯过滤函数）。
- 未完全拆分处：`Manager` 仍兼持仓簿与熔断状态（与 TP/SL 监控循环同属交易编排，
  内聚可接受）；`BinanceFeed` 是单一适配器但包含发现/订阅/回填三段生命周期
  （同一外部系统的三面，接口对外仍收敛为 Discover/RunWS/SeedHistory）。

### O — 开闭原则
- 策略规则注册表：新增触发条件 = 新实现 `strategy.Rule` 并加入 `DefaultRules`，
  `Evaluate` 不改；单测用自定义规则验证过（`TestCustomRuleRegistrationOCP`）。
- 订单通道 `Broker` 接口：新增通道实现接口即可替换（现有真实通道与拒单通道）。
- 持久化 `store.Store` 接口：换 Postgres 实现不改调用方；过滤规则在 `universe.go`
  为纯函数，改门槛只改配置。

### L — 里氏替换
- `DisabledBroker`（实盘未启用）与真实通道同契约：要么返回成交价/量，要么返回
  明确错误，调用方按错误路径处理（信号记为 rejected），不存在"假装成交"的子类行为。
- 消费方对通道模式的判断只依赖 `Mode()` 返回值契约（live/off），api 余额逻辑对非
  live 通道统一走影子账本兜底。

### I — 接口隔离
- `execution.MarketView`（Price/BidAsk/Metas）、`execution.Notifier`（单方法）、
  `api.MarketReader`、`api.TradeManager` 均为消费方定义的窄接口，
  实现方未被迫实现无关方法。
- `store.Store` 六个方法是持久化端口的完整面（写订单/信号/事件 + 读最近记录），
  调用方按需使用，未发现可再拆分的自然断点。

### D — 依赖倒置
- `api` 依赖 `MarketReader`/`TradeManager` 接口而非具体引擎与管理器；
  `execution` 依赖 `Broker`/`Store`/`MarketView`/`Notifier` 接口与配置提供函数。
- `cmd/server` 作为组合根持有全部具体类型并完成装配，是正确的依赖方向。
- 残留耦合：`api.Server` 对 `*config.Manager`、`market.BinanceFeed.SeedHistory`
  对 `*market.Engine` 仍是具体类型（同属基础设施层，可接受）；后续若引入第二种
  行情源，可把 SeedHistory 入参收敛为 `MarketSeeder` 接口。

## 并发与可靠性要点（静态审计结论）

- 引擎：所有共享状态在单一 RWMutex 下；快照计算全程持读锁（曾有锁外读竞态，已修）。
- 账本：由 `Manager.mu` 守护，`openMu` 串行化开仓防绕过上限，平仓用原子认领防重复结算。
- 行情源配置：`cfgMu` 读写锁；权重函数注入改原子值。
- WS 双连接热备按连接身份判活（主动轮换关闭的旧连接迟到事件会被忽略）。
- 本地复核方式：`go vet ./... && go test ./...`（本机无 CGO 工具链，未跑 -race 实测）。

## 已知取舍

- 持久化默认 JSONL 单机文件（接口已备好换 Postgres；schema 在 migrations/）。
- Hub 广播逐连接串行写（慢客户端可拖至写入超时，规模小可接受）。
- 内存窗口重启即丢，靠启动回填 65 分钟真实 K 线补齐。
- 文件流水无自动轮转，长期运行需外部 logrotate/归档。
