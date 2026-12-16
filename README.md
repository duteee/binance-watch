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

## 使用边界

- 凭据只从环境变量读取。请勿将本地开发服务暴露到公网。
- 订单、资金和保护状态尚未通过真实账户端到端验收。详见[风控说明](docs/RISK_REMODEL.md)。
- 配对功能仅用于[存量核查与退出](docs/PAIRS_OPERATIONS.md)，不支持新开仓。
