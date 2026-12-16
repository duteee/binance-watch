# 币安行情监控与自动化交易系统

Go 后端负责实时行情、策略、风控和订单管理，React 前端展示行情雷达、K 线、持仓和日志。[Qlib 数据助手](binance_qlib/README.md) 可独立下载、校验和转换公开历史行情。

## 本地启动

主程序需要 Go 1.24+、Node.js、npm 和 GNU Make。在仓库根目录运行 `make`，打开 [前端](http://127.0.0.1:5173)。前端将 `/api` 和 `/ws` 转发到后端的 8080 端口。

| 命令 | 用途 |
| --- | --- |
| `make backend` / `make frontend` | 单独启动后端或前端 |
| `make stop` | 停止前后端 |
| `make verify` | 运行 Go 静态检查和测试、构建前后端并检查 TypeScript 类型 |

启动和停止命令会清理对应端口的进程。首次运行前请确认端口占用情况。

**离线审阅**仅使用临时账本和合成仓位，不读取交易凭据。在仓库根目录执行以下命令后打开[本机风控中心](http://127.0.0.1:8181/#risk)。

```sh
npm --prefix frontend ci
npm --prefix frontend run build
go run ./cmd/review
```

## 配置

后端读取 [configs/config.json](configs/config.json)，同名配置以[环境变量](.env.example)为准。仓库当前配置选择 `futures`，成交额上下限和监控数量上限均为 `0`，实盘开关关闭。

| 配置项 | 含义 |
| --- | --- |
| `market.universe` / `BT_UNIVERSE` | 行情市场，可选 `spot`、`futures`、`coinm`、`options`、`margin` |
| `market.minQuoteVolume24h`、`market.maxQuoteVolume24h`、`market.maxSymbols` | 24 小时成交额下限、上限和监控数量上限，`0` 关闭对应限制 |
| `market.proxyUrl` / `BT_MARKET_PROXY` | 只读公开行情的 HTTP 代理，修改后重启后端 |
| `scanner` / `risk` | 雷达指标窗口、告警阈值和风险限制 |

### 公开行情代理

地址示例为 `http://127.0.0.1:7890`。代理须支持 HTTP CONNECT，地址不能包含账号或密码。未指定时沿用原网络设置，指定后连接失败会报错，不回退直连。

代理仅覆盖公开行情 REST 和 WebSocket，不影响账户、订单、通知或前端请求。实盘及存量实盘退出模式不支持该配置。前端配置接口不返回代理地址，也不接受修改。[数据助手的代理设置](binance_qlib/README.md#网络代理)独立保存。

## 项目结构

| 入口 | 职责 |
| --- | --- |
| [cmd/server](cmd/server) · [internal/config](internal/config) | 服务启动、配置加载与持久化 |
| [internal/market](internal/market) · [internal/strategyx](internal/strategyx) | 行情订阅、历史补数、指标与策略 |
| [internal/account](internal/account) · [internal/execution](internal/execution) | 账户状态、风控与订单管理 |
| [internal/api](internal/api) · [frontend](frontend) | [HTTP 接口](api/openapi.yaml)、WebSocket 推送与[界面布局](docs/LAYOUT.md) |
| [internal/store](internal/store) · [internal/notify](internal/notify) | JSONL 持久化、可选 Redis 快照和消息通知 |
| [binance_qlib](binance_qlib/README.md) | 跨平台桌面工具和 Python 命令行 |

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
│   └── review/main.go                  离线审阅入口
├── internal/
│   ├── model/model.go                  行情、信号与状态等共享类型
│   ├── config/config.go                配置加载、校验与持久化
│   ├── config/config_test.go           默认配置与热更新测试
│   ├── config/market_proxy.go          公开行情代理配置
│   ├── market/engine.go                行情滑动窗口与分钟 K 线聚合
│   ├── market/engine_test.go           窗口指标测试
│   ├── market/binance.go               公开行情 REST 接口与请求权重
│   ├── market/binance_ws.go            行情 WebSocket 订阅与重连
│   ├── market/seed.go                  启动和刷新时的历史行情回填
│   ├── market/universe.go              监控池过滤规则
│   ├── market/universe_test.go         过滤规则与名单优先级测试
│   ├── strategyx/engine.go             策略引擎
│   ├── strategyx/strategyx_test.go     策略模块测试
│   ├── account/                        账户状态与记录
│   ├── execution/broker.go             执行接口
│   ├── execution/ledger.go             账本
│   ├── execution/ledger_test.go        账本测试
│   ├── execution/manager.go            执行状态管理
│   ├── hedge/                          存量配对账本与离线演练
│   ├── venue/                          交易所接口适配
│   ├── api/api.go                      HTTP 路由与中间件
│   ├── api/handlers.go                 请求处理
│   ├── api/status.go                   服务状态汇总
│   ├── api/hub.go                      WebSocket 连接与事件广播
│   ├── api/logcapture.go               服务日志采集
│   ├── api/util.go                     响应与超时处理
│   ├── store/store.go                  存储接口与 JSONL 文件
│   ├── store/redis.go                  Redis 快照发布
│   ├── notify/notify.go                消息通知
│   └── util/                           通用工具
├── configs/
│   ├── config.json                     后端运行配置
│   └── strategies/                     策略配置文件
├── api/openapi.yaml                    HTTP API 定义
├── deployments/docker-compose.yml      PostgreSQL 与 Redis 服务
├── migrations/schema.sql               数据库表结构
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
│       │   ├── ws.ts                   WebSocket 客户端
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
│           ├── StrategyDrawer.tsx      设置抽屉
│           ├── StrategyLib.tsx         策略库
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
│   ├── ui_platform.py                  系统字体与文件管理器适配
│   ├── download.py                     下载与离线转换入口
│   ├── maintain.py                     完整性检查、增量和定时更新
│   ├── public_data.py                  公开行情与归档缓存
│   ├── transfers.py                    下载线程池、代理与重试
│   ├── quality.py                      分钟覆盖率与缺口报告
│   └── qlib_bin.py                     Qlib 二进制文件读写
├── data/                               本地运行数据，不入库
└── bin/                                构建产物，不入库
```

## 使用边界

- 凭据只从环境变量读取。请勿将本地开发服务暴露到公网。
- 订单、资金和保护状态尚未通过真实账户端到端验收。详见[风控说明](docs/RISK_REMODEL.md)。
- 配对功能仅用于[存量核查与退出](docs/PAIRS_OPERATIONS.md)，不支持新开仓。
