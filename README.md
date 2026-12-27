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

后端读取 [configs/config.json](configs/config.json)，可通过[环境变量](.env.example)覆盖常规配置。代理优先使用手动指定的地址。仓库当前配置选择 `futures`，成交额上下限和监控数量上限均为 `0`，实盘开关关闭。

| 配置项 | 含义 |
| --- | --- |
| `market.universe` / `BT_UNIVERSE` | 行情市场，可选 `spot`、`futures`、`coinm`、`options`、`margin` |
| `market.minQuoteVolume24h`、`market.maxQuoteVolume24h`、`market.maxSymbols` | 24 小时成交额下限、上限和监控数量上限，`0` 关闭对应限制 |
| `market.proxyUrl` | 只读服务的外网代理，修改后重启后端 |
| `scanner` / `risk` | 雷达指标窗口、告警阈值和风险限制 |

### 外网代理

只读服务的公开行情 REST、WebSocket 和通知（Webhook、Telegram）按目标地址选择代理。连接失败不回退直连。前端访问后端、入站连接、Redis、私有账户和订单连接不使用这项配置。实盘和存量实盘退出模式不支持此配置。

- 在 `market.proxyUrl` 填写 `socks5://127.0.0.1:1080` 或 `http://127.0.0.1:7890`。支持 `socks5h://`，两种 SOCKS5 写法均由代理解析目标域名。地址不接受账号和密码。
- 地址为空时依次读取 `socks5_proxy`、`https_proxy`、`http_proxy`、`all_proxy`，取首个非空值，兼容大写。环境变量模式支持 `no_proxy` 排除指定域名、IP 和网段。
- 回环、私有和链路本地 IP、单段主机名及 `.local`、`.lan`、`.internal` 等内网名称直连。自定义内网域名请在环境变量模式下加入 `no_proxy`。判断依据是请求目标，代理本身可以位于本机。
- 前端配置接口不返回或修改代理地址。[数据助手](binance_qlib/README.md#网络代理)独立保存窗口设置，可复用上述环境变量。

## 项目结构

[架构与运行边界](docs/ARCHITECTURE.md)按一笔委托说明模块协作、配置更新、重启恢复与离线验证。[项目术语](GLOSSARY.md)列出监控池、仅跟踪标的和委托终态的区别。

| 入口 | 职责 |
| --- | --- |
| [cmd/server](cmd/server) · [internal/config](internal/config) | 服务启动、配置加载与持久化 |
| [internal/market](internal/market) · [internal/strategyx](internal/strategyx) | 行情订阅、历史补数、指标与策略 |
| [internal/account](internal/account) · [internal/execution](internal/execution) | 账户状态、风控与订单管理 |
| [internal/api](internal/api) · [frontend](frontend) | [HTTP 接口](api/openapi.yaml)、WebSocket 推送与[界面布局](docs/LAYOUT.md) |
| [internal/store](internal/store) · [internal/notify](internal/notify) | JSONL 持久化、可选 Redis 快照和消息通知 |
| [binance_qlib](binance_qlib/README.md) | 跨平台桌面工具和 Python 命令行，支持多年分钟行情、历史合约、断点续传和增量更新 |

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
│   ├── server/feeds.go                 行情源生命周期与监控池刷新
│   ├── server/sessions.go              策略会话、周期与持仓恢复
│   ├── server/runner.go                策略评估与事件执行
│   └── review/main.go                  离线审阅入口
├── internal/
│   ├── model/model.go                  行情、信号与状态等共享类型
│   ├── config/config.go                配置加载、校验与持久化
│   ├── config/config_test.go           默认配置与热更新测试
│   ├── config/market_proxy.go          只读服务外网代理与内网判断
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
│   ├── execution/exits.go              退出认领与紧急全平
│   ├── execution/settlement.go         委托意图与成交结算
│   ├── orderreport/                    委托终态和成交数量判断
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
│       │   ├── ws.ts                   连接、重试、快照轮询和流水补齐
│       │   ├── format.ts               价格精度与时间显示
│       │   ├── chartData.ts            行情分页、回测区间与图表标记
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
│   ├── dataset_builder.py              下载、续传和增量共用的构建流程
│   ├── dataset_files.py                数据集写入锁和发布回滚
│   ├── planning.py                     UTC 日期、归档计划和磁盘占用估算
│   ├── archive_index.py                官方归档目录、历史合约与文件范围
│   ├── checkpoints.py                  任务清单、断点续传和文件校验
│   ├── maintain.py                     完整性检查、增量和定时更新
│   ├── public_data.py                  公开行情与归档缓存
│   ├── transfers.py                    下载线程池与重试
│   ├── data_proxy.py                   HTTP 和 SOCKS5 代理与内网判断
│   ├── data_tls.py                     HTTPS 证书验证与可信 CA 配置
│   ├── quality.py                      分钟覆盖率与缺口报告
│   └── qlib_bin.py                     Qlib 二进制文件读写
├── data/                               本地运行数据，不入库
└── bin/                                构建产物，不入库
```

## 使用边界

- 新版[手动委托接口](api/openapi.yaml)要求开仓时传 `universe`，单仓平仓时原样传回 `entryTs`，有 `entryClientId` 时一并传回。前后端需同步更新。
- 凭据只从环境变量读取。请勿将本地开发服务暴露到公网。
- 订单、资金和保护状态尚未通过真实账户端到端验收。详见[风控说明](docs/RISK_REMODEL.md)。
- 配对功能仅用于[存量核查与退出](docs/PAIRS_OPERATIONS.md)，不支持新开仓。
