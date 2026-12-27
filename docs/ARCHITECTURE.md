# 架构、运行边界与验证

先按任务选择入口。交易服务、离线风控审阅和历史数据助手分别拥有自己的数据目录和生命周期。[项目术语](../GLOSSARY.md)说明监控池、策略会话和委托意图等概念。

| 入口 | 组装内容 | 持久状态 |
| --- | --- | --- |
| [cmd/server](../cmd/server/main.go) | 真实公开行情、策略运行器、执行通道、账户监控与 Echo | `configs/` 和持写入锁的 `data/` |
| [cmd/review](../cmd/review/main.go) | 回环服务、禁用的执行通道、临时策略库、合成退出演练 | 操作系统临时目录，不加载生产配置 |
| [binance_qlib](../binance_qlib/README.md) | Python 命令行与 Tk 桌面助手，公开归档下载、转换、校验、增量更新 | 用户选定的缓存与数据集目录 |

## 一笔委托经过哪些模块

```mermaid
flowchart LR
  Source[公开行情] --> Feed[feedRunner]
  Feed --> Market[market.Engine]
  Market --> Session[策略会话]
  Session --> Rules[strategyx.Engine]
  Rules -->|信号与退出事件| Manager[execution.Manager]
  App[React 终端] -->|确认市场与持仓| API[Echo]
  API --> Manager
  Manager -->|先保存意图| State[(state.json)]
  Manager --> Broker[Broker]
  Broker -->|提交或原编号查单| Report[orderreport]
  Report --> Settle[结算]
  Settle --> State
  Settle --> Logs[(JSONL)]
  Market --> API
  Manager --> API
  API -->|快照与事件| App
```

1. [feeds.go](../cmd/server/feeds.go) 管理行情源的启动、发现、回填、订阅、看门狗与取消。每轮流都有独立身份，旧回调不能写入新流。行情发现保留完整交易规则，再由 [FilterSmallCaps](../internal/market/universe.go) 筛出可开仓范围。收紧过滤时先缩小范围，新增标的等交易所重新发现。成交量基准跟随实际订阅范围，重新入池时从首条推送重新累计。定期回填与断流检测独立运行，REST 补价不会重置 WebSocket 的断流计时。
2. 替换监控池时由 `WithTrackedSymbols` 保护在途委托和持仓的收集与本地更新。回调只访问内存行情，禁止回调执行管理器或访问网络。已被排除的存量标的以 `exitOnly` 保留，执行层会在发送开仓意图之前再检查一次。
3. [sessions.go](../cmd/server/sessions.go) 每 5 秒按已启用定义和持仓对账。切换市场丢弃旧会话，空仓策略切换周期重建 K 线和下标，持仓继续使用开仓时冻结的定义。[runner.go](../cmd/server/runner.go) 每秒检查新收盘线，与回测共用 [strategyx](../internal/strategyx/engine.go) 的决策逻辑。恢复持仓时跳过收盘时间不晚于开仓时间的 K 线。时间止损跨缓冲裁剪保留已持有根数，重启时缓冲之前的时长按策略周期折算。实时缓冲上限为 1,500 根分钟线，周线需要 10,080 根，只可停用保存或用于历史回测。
4. [执行管理器](../internal/execution/manager.go) 统一处理手动单与策略信号的风险检查。询价和余额请求在账本锁外执行，返回后按当前风控限额和交易规则定容并预留意图。退出请求由 [exits.go](../internal/execution/exits.go) 核对持仓身份并认领。手动仓和旧无策略仓每 300 毫秒检查全局退出规则。策略仓按自己的规则管理。反手需先确认原仓全平。
5. [settlement.go](../internal/execution/settlement.go) 在发单前把意图和客户端编号写入账本。发送结果与按原编号查单共用结算逻辑。[orderreport](../internal/orderreport/report.go) 统一判断可确认的拒单与终态数量。成交量为零但包含成交明细或非零成交额等矛盾回报保留原意图，启动及每 30 秒对账。交易产品各自的身份、价格、费用和负债检查由对应适配器处理。
6. 同一根 K 线触发多档止盈时，按声明顺序对剩余数量逐次减仓，遇到未确认的档位立即停止。实际成交后把档位与剩余数量一起保存，后续查单和重启均使用同一记录。旧账本缺少的档位不凭历史价格补猜。

## 配置和账户

- [config.Manager](../internal/config/config.go) 分开保留文件基线和生效配置。扫描设置、风险限制、监控池过滤和执行设置通过[完整表单](../internal/api/settings.go)更新。使用 `GET /api/config` 的当前值填充四段可写字段，显式提交零、布尔值与空数组。缺项和 `null` 会返回 400。校验与文件替换成功后才发布新版本。环境提供的通知地址、代理、监听地址、临时端点和未显式修改的模式不会随表单落盘。市场切换单独保存市场与对应默认端点。启动时提供的 `BT_API_BASE` 和 `BT_WS_BASE` 分别覆盖对应地址，切换市场后仍然生效。
- 公开行情支持五类市场。单市场执行只装配现货与 U 本位合约，且需要 `liveTrading`、`execution.mode=live`、控制令牌与交易凭据。公共行情镜像拒绝签名账户请求。未满足执行条件时信号可留痕，禁止下单。余额展示区分交易所可用余额、影子账本与未知值。
- 执行通道读锁覆盖提交至结算。切换通道需要写锁，有持仓、未决单或账户差异等阻断条件时拒绝。行情、余额缓存与账户监控跟随通道更新。详见[风控中心](RISK_REMODEL.md)和[账户风险](ACCOUNT_RISK.md)。
- [hedge](../internal/hedge)、[venue](../internal/venue) 和 [account](../internal/account) 处理存量配对核查与退出，以及共用的账户观察能力。只有显式装载旧账本时才启动存量服务，旧配对开仓已退役。详见[存量退出](PAIRS_OPERATIONS.md)。

## 数据和故障处理

| 位置 | 负责的状态 | 失败处理 |
| --- | --- | --- |
| `data/state.json` | 持仓、账本、风控锁、待查意图 | 临时文件写入并同步后替换。不可读时保留原文件，阻止新增风险 |
| `data/*.jsonl` | 订单、信号、平仓、审计与事件 | 追加成功后更新最近记录。启动流式重放四类历史，各保留 2,000 条。损坏行计数告警，读错误或单行超限会中止加载 |
| `configs/strategies/*.json` | 版本化策略定义 | 创建时在锁内检查重名。坏文件不会被当成新定义覆盖，其他可读定义仍可被运行器加载 |
| Redis、通知 | 可选快照分发与告警 | 独立任务，Redis 校验命令回复，通知使用有界队列。失败不改变交易账本 |

状态快照与 JSONL 分开写入，进程崩溃或磁盘故障可能造成流水缺口。成交事件仍反映已知交易事实。写入故障会阻止新增风险，退出仍需满足意图可持久化等条件。当前按单机单写者运行，`migrations/` 与 `deployments/` 提供数据库材料，生产入口用文件存储。

## 终端和接口

- [OpenAPI](../api/openapi.yaml) 覆盖实际注册的 HTTP 操作和 WebSocket 升级。测试 [TestOpenAPIRoutes](../internal/api/openapi_test.go) 双向核对方法与路径。接口鉴权见 [access.go](../internal/api/access.go)。
- `GET /api/snapshot` 和 WebSocket 的 `snapshot.data` 共用 `status`、`symbols`、`positions`。采集开始和结束时复核配置版本与执行通道，切换期间丢弃该帧。正常每 500 毫秒推送一次。每个客户端有独立写协程及 64 帧队列，慢连接可能漏掉单条增量。
- [ws.ts](../frontend/src/lib/ws.ts) 管理挂载、重连、补数与离线轮询。断开时每 2 秒轮询快照，每 10 秒补订单、信号、成交与审计记录，重连时立即补数。[store.ts](../frontend/src/lib/store.ts) 丢弃过期快照，按编号合并历史与增量。切换市场清空旧的选中项、价格轨迹和持仓。图表与回测查询按市场隔离，图表窗口按币种与周期隔离。
- 手动下单必须提供 `universe`，指定平仓必须原样回传 `entryTs`，有 `entryClientId` 时一并回传。历史 K 线和回测可传 `universe`，与当前市场不符时返回 409。旧客户端需同步更新。

## Qlib 数据助手

[download.py](../binance_qlib/download.py) 负责选择数据范围，[maintain.py](../binance_qlib/maintain.py) 负责校验和调度。二者使用同一份 [DatasetPlan](../binance_qlib/planning.py) 描述区间、标的和有效期，由 [dataset_builder.py](../binance_qlib/dataset_builder.py) 转换数据。续传通过任务清单和逐交易对校验复用文件。[dataset_files.py](../binance_qlib/dataset_files.py) 统一写入互斥和增量发布，报告最后替换。异常时尝试逐文件回滚。强制终止进程会释放系统锁，但无法保证多文件发布的原子性。

## 离线验证

在仓库根目录使用已安装的依赖。前端单测使用能直接加载 TypeScript 的 Node.js，本轮使用 Node 24。证书测试需要本机 OpenSSL。

```sh
go vet ./...
go test -count=1 -cover ./...
go build ./...
make test-frontend
make test-qlib
npm --prefix frontend run typecheck
npm --prefix frontend run build
```

Windows 的浏览器复核见[离线验收](RISK_REMODEL.md)。以上命令不启动正式交易服务。测试无法替代真实账户、交易所回报及跨主机恢复的验收。
