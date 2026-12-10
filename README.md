# 币安小盘币种实时监控与自动化交易系统

低延迟监控 + 信号触发 → 风控 → 自动执行的全栈系统：Go 后端负责行情接入、滑动窗口计算、策略引擎、风控与订单执行；React 前端是暗色交易终端（雷达看板、K 线、持仓、日志、策略配置中心）。

行情恒为 **真实币安行情**（无模拟源）：默认现货走官方公开数据镜像 `data-api.binance.vision` / `wss://data-stream.binance.vision`（主站 `api.binance.com` 超时不可达时可用），合约走 `fapi.binance.com` / `fstream.binance.com`，可用 `BT_UNIVERSE`、`BT_API_BASE`、`BT_WS_BASE` 切换；发现失败只会每 5 秒重试并在状态栏显示 reconnecting。执行通道恒为实盘：liveTrading=true 且密钥齐备时真实下单，否则只记录信号不下单。

## 架构

后端（[cmd/server](cmd/server/main.go) 装配，内部包按域拆分）：

| 包 | 职责 |
|---|---|
| [internal/market](internal/market) | exchangeInfo 动态发现与小盘过滤（24h 成交额区间、剔除稳定币/杠杆代币）；滑动窗口引擎（每币种近 70 分钟点位环形序列、1m/5m/15m 涨跌、量比、价差、波动率、1m K 线聚合）；币安 WS 全市场 miniTicker + bookTicker 双连接热备（指数退避重连、Ping/Pong、23h50m 轮换、断流 REST 补数）；监控池过滤逻辑见 [universe.go](internal/market/universe.go) |
| [internal/strategy](internal/strategy) | 纯规则判定：价格急涨（1m）、量价齐升（量比 + 上涨）、价格急跌（5m）、盘口异动（价差）；冷却/启停在主循环统一处理 |
| [internal/execution](internal/execution) | Broker 接口（真实币安签名下单；实盘未启用时为拒单通道，只记信号不下单）；风控：单笔上限、最大同时持仓、当日亏损熔断、TP/SL、移动止损；现货 SHORT 仅记信号；数量/价格步长与 MIN_NOTIONAL 校验 |
| [internal/api](internal/api) | Echo 路由/中间件 + WebSocket 广播；全局状态（健康/延迟/权重/余额/今日 PnL）；策略启停、熔断、紧急全平、手动下单/平仓、配置热更新 |
| [internal/store](internal/store) | JSONL 追加落盘（data/orders.jsonl、signals.jsonl、events.jsonl）；可选 Redis 快照发布（bt:latest / bt:snapshots）；Postgres 建表脚本见 [migrations/schema.sql](migrations/schema.sql) |
| [internal/config](internal/config) | configs/config.json + 环境变量覆盖；策略/风控/过滤阈值经 PUT /api/config 热更新并落盘新配置 |
| [internal/notify](internal/notify) | 飞书/通用 Webhook + Telegram 告警（信号、成交、熔断），未配置为空操作 |

权重防护：解析 X-MBX-USED-WEIGHT-1M，核心请求 95%、非核心 75% 预算内放行，429/418 显式报错退避。

前端（[frontend](frontend/src/App.tsx)）：Vite + React + TypeScript + Tailwind v4 + Zustand + TanStack Query + Lightweight Charts；UI 组件按 shadcn 风格手写于 [components/ui](frontend/src/components/ui)（Button/Card/Badge/Input/Switch）。WS 实时推送（500ms 快照）断线自动重连并以 REST 2s 轮询兜底。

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

## 目录

    cmd/server            后端入口（组合根：装配依赖与主循环）
    internal/{config,model,market,strategy,execution,api,store,notify}
    configs/config.json   运行基线配置（热更新会回写此文件）
    api/openapi.yaml      HTTP API 契约文档
    deployments/          docker-compose（postgres + redis，可选）
    docs/ARCHITECTURE.md  架构与 SOLID 符合性评估
    migrations/schema.sql Postgres 建表（orders/signals/strategy_config）
    frontend/src          React 终端（components / lib）
    data/                 运行时 JSONL 流水（自动生成）
