# 币安小盘币种实时监控与自动化交易系统

低延迟监控 + 信号触发 → 风控 → 自动执行的全栈系统：Go 后端负责行情接入、滑动窗口计算、策略引擎、风控与订单执行；React 前端是暗色交易终端（雷达看板、K 线、持仓、日志、策略配置中心）。

行情恒为 **真实币安行情**（无模拟源）：默认现货走官方公开数据镜像 `data-api.binance.vision` / `wss://data-stream.binance.vision`（主站 `api.binance.com` 超时不可达时可用），合约走 `fapi.binance.com` / `fstream.binance.com`，可用 `BT_UNIVERSE`、`BT_API_BASE`、`BT_WS_BASE` 切换；发现失败只会每 5 秒重试并在状态栏显示 reconnecting。执行通道恒为实盘：liveTrading=true 且密钥齐备时真实下单，否则只记录信号不下单。

## 架构

后端（[cmd/server](cmd/server/main.go) 装配，内部包按域拆分）：

| 包 | 职责 |
|---|---|
| [internal/market](internal/market) | exchangeInfo 动态发现与小盘过滤（24h 成交额区间、剔除稳定币/杠杆代币）；滑动窗口引擎（每币种近 70 分钟点位环形序列、1m/5m/15m 涨跌、量比、价差、波动率、1m K 线聚合）；币安 WS 按市场分流价格流（现货组合 @ticker / 币本位全市场 ticker 双连接热备 / U 本位与期权盘口中间价派生）+ 组合 bookTicker（指数退避重连、Ping/Pong、23h50m 轮换、断流 REST 补数）；监控池过滤逻辑见 [universe.go](internal/market/universe.go) |
| [internal/strategy](internal/strategy) | 纯规则判定：价格急涨（1m）、量价齐升（量比 + 上涨）、价格急跌（5m）、盘口异动（价差）；冷却/启停在主循环统一处理 |
| [internal/execution](internal/execution) | Broker 接口（真实币安签名下单；实盘未启用时为拒单通道，只记信号不下单）；风控：单笔上限、最大同时持仓、当日亏损熔断、TP/SL、移动止损；现货 SHORT 仅记信号；数量/价格步长与 MIN_NOTIONAL 校验 |
| [internal/api](internal/api) | Echo 路由/中间件 + WebSocket 广播；全局状态（健康/延迟/权重/余额/今日 PnL）；策略启停、熔断、紧急全平、手动下单/平仓、配置热更新 |
| [internal/store](internal/store) | JSONL 追加落盘（data/orders.jsonl、signals.jsonl、events.jsonl）；可选 Redis 快照发布（bt:latest / bt:snapshots）；Postgres 建表脚本见 [migrations/schema.sql](migrations/schema.sql) |
| [internal/config](internal/config) | configs/config.json + 环境变量覆盖；策略/风控/过滤阈值经 PUT /api/config 热更新并落盘新配置 |
| [internal/notify](internal/notify) | 飞书/通用 Webhook + Telegram 告警（信号、成交、熔断），未配置为空操作 |

权重防护：解析 X-MBX-USED-WEIGHT-1M，核心请求 95%、非核心 75% 预算内放行，429/418 显式报错退避。

前端（[frontend](frontend/src/App.tsx)）：Vite + React + TypeScript + Tailwind v4 + Zustand + TanStack Query + Lightweight Charts；UI 组件按 shadcn 风格手写于 [components/ui](frontend/src/components/ui)（Button/Card/Badge/Input/Switch）。WS 实时推送（500ms 快照）断线自动重连并以 REST 2s 轮询兜底。后端 slog 经旁路捕获 Handler 镜像为结构化条目（internal/api/logcapture.go），WS "log" 事件实时推送 + GET /api/logs 回填，与前端捕获日志一起由 Footer 的「系统日志」抽屉审查（stdout JSON 落盘行为不变）。页面布局为可定制 Dock 窗口系统（拖拽吸附/浮窗/预设/锁定），设计见 [docs/LAYOUT.md](docs/LAYOUT.md)。

## 快速启动

前置：Go ≥ 1.22、Node ≥ 18。

**一键启动（推荐）**：根目录 [Makefile](Makefile) —— 直接执行 `make` 即编译后端、安装前端依赖、启动全栈；`make backend` / `make frontend` 分开跑，`make stop` 停后端。

后端（端口 8080）：

    go build -o bin/binance-trader.exe ./cmd/server
    bin/binance-trader.exe -config configs/config.json

说明：行情源已删除模拟实现，只连真实币安；如本机主站超时，保持默认 spot + vision 镜像配置即可。

前端（端口 5173，/api 与 /ws 自动代理到 8080）：

    cd frontend
    npm install
    npm run dev

浏览器打开 http://127.0.0.1:5173 。本机 5173 被占时 Vite 会自动改用其他端口（以终端提示为准）。

可选基础设施（Postgres + Redis）：

    docker compose -f deployments/docker-compose.yml up -d

Redis 启用后设置 REDIS_ADDR=127.0.0.1:6379，后端每 2s 发布快照。

## 配置说明

基线见 [configs/config.json](configs/config.json)，敏感项只走环境变量（[.env.example](.env.example)）。关键旋钮：

- market.feed: binance（恒真实）；market.universe: spot（默认，vision 镜像）| futures（fapi）；端点覆盖：BT_API_BASE / BT_WS_BASE
- 小盘过滤：maxQuoteVolume24h（默认 5,000,000）/ minQuoteVolume24h / maxSymbols / excludeStable
- strategy.*：1m 涨幅、5m 跌幅、量比倍数与窗口、价差阈值、冷却分钟、enabled
- risk.*：单笔上限、最大持仓数、每日亏损熔断、止盈/止损/移动止损 %、初始资金
- execution.mode: live（恒定）。真实下单还需 binance.liveTrading=true 且 BINANCE_API_KEY/BINANCE_API_SECRET 齐备（仅交易权限、禁用提现、绑定 IP 白名单）；未启用时信号照常记录展示、订单通道拒单，绝不下单。

前端右上角「策略配置」抽屉可视化修改策略/风控/过滤阈值并热更新；页头策略开关、熔断开关、紧急全平均为真实接口。

## API 一览

GET  /api/health | /api/status | /api/symbols | /api/symbols/{symbol}/candles?limit=90
GET  /api/config | /api/positions | /api/orders?limit= | /api/signals?limit=
PUT  /api/config（热更新，密钥字段不可经 HTTP 修改）
POST /api/strategy/toggle | /api/killswitch | /api/positions/{symbol}/close | /api/positions/close-all | /api/orders/manual
WS   /ws — snapshot / signal / order / positions / status 增量消息

## 安全与边界（MVP 已知取舍）

- 默认绝不下真实单：liveTrading=false 或密钥缺失时走拒单通道（只记信号）；双条件齐备才接真实下单。
- 真实通道已实现签名下单、现货 OCO 与合约 TP/SL 条件单，并始终保留本地 TP/SL/移动止损监控兜底；上线实盘前请用极小金额在测试网/小额真实盘逐项验证精度与回报处理。
- 持久化默认 JSONL（单机可审计、零依赖）；schema.sql 提供 Postgres 对齐结构，按 store.Store 接口可替换实现。周期 rediscovery 会重建监控池（保留在池币种的窗口序列）。
- 行情真实性：启动时 exchangeInfo 发现失败会持续重试（前端状态显示 reconnecting），WS 断流时先 REST 补数、90 秒无数据重启发现；启动时另用真实 1m K 线回填最近 65 分钟，5m/15m 与量比开箱可用。


## 项目结构

    binance-trader/
    ├── Makefile                       一键启动与构建测试入口（make / make backend / make test）
    ├── README.md                      本文档
    ├── .env.example                   环境变量模板（API 密钥只放运行环境，禁止入库）
    ├── .gitignore                     忽略规则（bin/、data/、node_modules、dist、.env、*.tsbuildinfo）
    ├── .gitattributes                 统一 LF 换行与二进制文件标记
    ├── go.mod / go.sum                Go 模块定义与依赖锁定（Echo、gorilla/websocket）
    │
    ├── cmd/server/main.go             组合根：装配全部依赖、行情启动与失败重试、策略/监控循环、优雅停机
    │
    ├── internal/
    │   ├── model/model.go             跨层契约：SymbolMeta / Tick / Snapshot / Signal / Order / Position / Status
    │   ├── config/config.go           配置模型：文件 + 环境变量加载、校验、热更新合并与回写
    │   ├── config/config_test.go      配置默认值、校验与旧 feed 值归一化测试
    │   ├── market/engine.go           内存行情引擎：滑动窗口与涨跌/量比/价差/波动率计算、1m K 线聚合
    │   ├── market/engine_test.go      窗口指标与冷启动量比、池外行情隔离测试
    │   ├── market/binance.go          币安 REST 适配：exchangeInfo/24h ticker 发现合并、请求权重追踪、K 线与价格补数
    │   ├── market/binance_ws.go       币安 WS 适配：完整 ticker 双连接热备、组合 bookTicker 盘口订阅、断线退避
    │   ├── market/seed.go             启动/刷新回填：用真实 1m K 线补齐最近 65 分钟窗口
    │   ├── market/universe.go         监控池过滤管线：状态/计价币/黑白名单/成交额区间/数量截断
    │   ├── market/universe_test.go    过滤管线与黑白名单优先级测试
    │   ├── strategy/strategy.go       策略规则链：急涨/量价齐升/急跌/盘口异动按优先级判定（可注册扩展）
    │   ├── strategy/strategy_test.go  各规则触发条件、优先级与自定义规则注册测试
    │   ├── execution/broker.go        Broker 接口；真实币安签名通道（下单/余额/OCO）；实盘未启用时拒单的空通道
    │   ├── execution/ledger.go        影子现金账本：开仓扣款、平仓结算、当日盈亏与跨日复位
    │   ├── execution/ledger_test.go   账本多/空双向往返与日切复位测试
    │   ├── execution/manager.go       交易编排：风控校验、开仓/平仓、止盈止损与移动止损监控、全局熔断
    │   ├── api/api.go                 Echo 装配：中间件、路由注册、500ms 快照广播循环；MarketReader/TradeManager 接口
    │   ├── api/handlers.go            REST 端点处理与 WS 升级处理（仅协议适配）
    │   ├── api/status.go              全局状态组装、实盘余额短周期缓存、行情权重函数注入
    │   ├── api/hub.go                 WebSocket 客户端注册表与事件广播
    │   ├── api/util.go                写错误响应与写超时辅助
    │   ├── store/store.go             Store 持久化接口与 JSONL 文件实现（订单/信号/事件流水）
    │   ├── store/redis.go             可选 Redis 快照发布（最小 RESP 客户端，断线自动重连）
    │   └── notify/notify.go           告警推送：飞书/通用 Webhook 与 Telegram（异步发送，不阻塞交易链路）
    │
    ├── configs/config.json            默认运行配置（热更新后回写此文件）
    ├── api/openapi.yaml               HTTP API 契约（路径、参数与请求体定义）
    ├── deployments/docker-compose.yml 可选基础设施：Postgres（自动建表）+ Redis
    ├── migrations/schema.sql          Postgres 表结构：orders / signals / strategy_config
    ├── docs/ARCHITECTURE.md           目录说明与 SOLID 符合性评估、并发约定、已知取舍
    │
    ├── frontend/
    │   ├── index.html                 Vite 入口 HTML 与页面标题
    │   ├── package.json               前端依赖与脚本（dev / build / typecheck）
    │   ├── package-lock.json          前端依赖锁定
    │   ├── vite.config.ts             Vite 配置：React/Tailwind 插件、/api 与 /ws 代理到后端
    │   ├── tsconfig.json              TypeScript 编译配置
    │   └── src/
    │       ├── main.tsx               应用入口：React Query 客户端与根组件挂载
    │       ├── App.tsx                页面布局装配、WS 连接生命周期、断线时 REST 兜底轮询
    │       ├── index.css              全局样式：配色变量、全站直角规则、滚动条、价格闪烁动画
    │       ├── lib/types.ts           与后端 JSON 对齐的类型定义（快照/信号/订单/持仓/配置等）
    │       ├── lib/api.ts             REST 客户端与数值/时间格式化工具
    │       ├── lib/store.ts           Zustand 全局状态：快照合并、闪烁标记、选中币种自动回退
    │       ├── lib/ws.ts              WebSocket 客户端：指数退避重连、按消息类型分发到 store
    │       ├── lib/utils.ts           cn 类名合并（clsx + tailwind-merge 冲突消解）
    │       ├── components/Header.tsx          顶部状态栏：连接与熔断状态、余额盈亏、策略启停与紧急操作
    │       ├── components/ScannerTable.tsx    异动雷达表：搜索、列排序、价格闪烁、冷却/持仓徽章、手动做多
    │       ├── components/ChartPanel.tsx      选中币种 1m K 线与成交量子图（Lightweight Charts）
    │       ├── components/PositionsPanel.tsx  持仓列表：浮盈、止盈止损位、持有时长、手动平仓
    │       ├── components/LogsPanel.tsx       信号流与订单日志页签
    │       ├── components/StrategyDrawer.tsx  策略与风控配置抽屉：阈值、黑白名单、热更新保存
    │       ├── lib/layoutStore.ts             Dock 布局：停靠树/浮窗/预设（持久化 localStorage bt-dock-v1）
    │       ├── components/DockWorkspace.tsx   停靠工作区：拖拽吸附、页签、浮窗、最小化托盘
    │       ├── components/Footer.tsx          全局状态栏：日志入口与计数、连接/行情/权重/Tick/持仓/今日盈亏/台北时钟
    │       ├── components/SystemLogDrawer.tsx 系统日志审查抽屉：级别/来源/关键字过滤、展开字段、导出、暂停实时尾随
    │       ├── lib/logStore.ts + lib/logger.ts 前后端统一日志缓冲（800 条环形）与前端捕获（window 错误、console.warn/error）
    │       ├── components/LayoutToolbar.tsx   布局工具栏：预设布局/面板下拉、锁定
    │       ├── components/WatchlistPanel.tsx  紧凑币种条：币种 + 最新价 + 走势缩略图
    │       └── components/ui/                 shadcn 风格基础组件（button/card/badge/input/switch，方形紧凑）
    │
    ├── data/                          运行时流水目录（JSONL，程序自动生成，不入库）
    └── bin/                           构建产物目录（make build 输出，不入库）
