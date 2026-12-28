# 风控中心与存量退出

风控中心集中管理当前账户。打开「风险概览」查看停开原因、账户资金与持仓，点击日亏、回撤或总名义敞口可以直接编辑对应限额。「手动仓保护」管理止盈止损，「委托执行」管理委托方式和滑点。「更多工具」用于载入控制令牌，「故障演练」使用独立的合成数据。只有明确装载旧实盘账本时才会显示「存量退出」。详见 [存量退出](PAIRS_OPERATIONS.md)、[账户风险](ACCOUNT_RISK.md) 和 [交易所适配器](PAIR_VENUE.md)。

常规「设置」只包含共用的监控池、扫描与提醒，以及当前浏览器外观。保存前会列出修改项和影响范围。账户风控与共享行情使用不同的编辑范围，均携带原始配置版本提交。版本过期时，先比较当前值与草稿，放弃旧稿并读取新版本后再编辑。

## 本地复核

Windows 已构建版本可运行 `bin\binance-review.exe`，浏览器打开 [本机风控中心](http://127.0.0.1:8181/#risk)。默认只监听 127.0.0.1。端口被占用时可附加 `-port 8282` 并相应更改网址。按 Ctrl+C 退出。

离线入口 [cmd/review](../cmd/review/main.go) 不读取生产配置或交易凭据，不加载生产策略。仅连接本机临时账本。故障演练的持仓、负债与盘口都是合成数据，不会读取旧交易账本或写入交易账户。

在仓库根目录重新构建单文件版本，首次缺少依赖时先运行 `npm.cmd --prefix frontend ci`。

```powershell
npm.cmd --prefix frontend run build
go build -trimpath -tags review_bundle -o bin/binance-review.exe ./cmd/review
.\bin\binance-review.exe
```

开发时可在构建前端后运行 `go run ./cmd/review`。这个入口从当前项目读取 `frontend/dist`。正式行情服务仍由 `cmd/server` 提供，启动时可能使用已有账户配置，复核时请选 `review`。

### 五分钟内可以复核的场景

| 操作 | 预期结果 |
|---|---|
| 风险概览 → 当日亏损 → 风险限额 | 自动定位输入框。清空数值时不能保存，明确填 0 可关闭固定额限制 |
| 页头「暂停开仓」→ 确认暂停开仓 | 显示人工锁。无其他限制时在风险概览「核对后恢复」 |
| 故障演练 → 永续减仓成交 40% | 先确认实际减仓数量 4 币，核账后再减剩余 6 币，检验归还本息 |
| 故障演练 → 薄盘口分批退出 | 分三轮减仓与回购，最后归还本息 |
| 故障演练 → 回购回报丢失 | 查原订单终态，按实际回报核减欠款和库存 |
| 故障演练 → 还币回报丢失 | 只查原还款编号，不重复提交 |

演练起点固定为已经持有的合成双腿各 10 币，演练结果只用于检查退出与核账逻辑。

## 账户和委托

当前默认通道使用[多市场独立账本](TRADING.md)。下文涉及 `execution.Manager`、单市场私有流、补记退出与 `state.json` 的行为只适用于原单市场通道。

**升级前请核对原单市场配置。** 现货签名地址只接受 `https://api.binance.com`，U 本位合约只接受 `https://fapi.binance.com`。自定义 `BT_API_BASE`、公共行情镜像或市场与地址不匹配会停用整个单市场签名通道，包括退出。程序不会转向其他地址下单。策略还需 `BT_AUTO_TRADE=1` 才能自动开仓。未开启此权限时，已授权的手动交易及原有仓位退出仍可执行。

- IOC 开仓按参考价与委托限价中的较高值核算预算和敞口。委托限价写入预留记录。即时回报和恢复查单均核验成交均价、累计金额、逐笔成交与限价，数值冲突时保留原编号待查。
- 现货买入先按逐笔成交扣除基础币手续费，再按数量步长计算可卖量。原单查不到手续费时补查该订单的成交明细。零头按成本计入权益和敞口，单列在风控中心。详见[现货订单与成交记录](https://developers.binance.com/en/docs/catalog/core-trading-spot-trading/api/rest-api/account)。
- 退出前只撤销本次持仓仍在挂单中的保护单，并核实其已撤和仓位未变。无法核实时保持停开。补记外部退出要求已无关联保护单。相关接口见[合约条件单](https://developers.binance.com/en/docs/catalog/core-trading-derivatives-trading-usd-s-m-futures/api/rest-api/trade)、[现货订单列表](https://developers.binance.com/en/docs/catalog/core-trading-spot-trading/api/rest-api/account)与[现货撤单](https://developers.binance.com/en/docs/catalog/core-trading-spot-trading/api/rest-api/trade)。

[执行管理](../internal/execution/manager.go) 在提交前检查通道、同币持仓、持仓数、可用现金、日亏限制、数量步长和最小名义额。手动下单须明确提供正金额和确认时的 `universe`。指定平仓需回传原始 `entryTs`，有开仓编号时一并回传 `entryClientId`。手动仓部分成交后可能保留原时间并更换编号，遗漏或错用当前编号会被拒绝。旧账本中的无编号仓位仍可按时间确认。策略返回零、无效金额或无法计算 ATR 时拒绝开仓。单市场实盘开仓另查账户可用余额、买卖一价格和数量。账户余额未知与真实零余额分开显示。单向 USDT 合约另行监视私有流、实际保证金、资金费及强平距离。原单市场现货通道没有合约监控。

- **日亏**按 UTC 日初影子权益计算，计入浮动盈亏。金额和比例都设置时取更严格的一项。UTC 换日只清除日亏锁。若程序在零点停机，基准依赖恢复时保存的估值。可配置 `risk.maxGrossPct` 与 `risk.maxDrawdownPct`，0 表示关闭该项。已接入的合约账户与影子账本分别检查日亏和回撤，任一触线即停开。总敞口按较大持仓和较小权益控制，含即将提交的订单。资金转入转出也会改变权益基准。
- **暂停与紧急退出**均会阻止新仓。暂停保留已有仓位的管理。紧急退出先停开，再等待已在提交的开仓并尝试关闭本地持仓，结束后保持停开。完整平仓、残仓和未决单分别计数。交易所独有持仓不会被自动平掉。此操作不保证账户已清空。
- **委托确认**先把客户端编号和请求写入 `state.json`，同步临时文件后替换。已接单、非终态部分成交、超时或不完整回报保留待查记录，禁止盲目重发。启动和每 30 秒核账按客户端编号查单，终态按实际成交数量和均价入账。单市场回报需匹配标的、方向与客户端编号。若报零成交却存在成交明细或非零累计成交额，保留原编号继续核查。部分全平留下残仓锁。现货使用累计成交额或逐笔成交计算均价，参见 [币安现货委托与查询接口](https://developers.binance.com/docs/binance-spot-api-docs/rest-api/trading-endpoints)。
- **保护与退出**手动仓支持本地退出规则、现货双边 OCO 和 U 本位单向持仓的只减仓条件单。撤单限定于本持仓关联编号。单市场持仓对账每 30 秒按原编号复核合约条件单和现货 OCO 两张子单的方向、数量、触发价和状态，异常即停开。界面“对账时有效”只适用于上次检查时点。核查依据 [合约条件单查询](https://developers.binance.com/docs/derivatives/usds-margined-futures/trade/rest-api/Query-Algo-Order) 和 [现货订单列表及挂单](https://developers.binance.com/docs/binance-spot-api-docs/rest-api/account-endpoints)。策略仓由本地进程运行开仓时保存的退出规则。禁用策略、移出筛选池或删除策略不会移除新建仓位的退出规则。接口字段参考 [币安 U 本位条件委托](https://developers.binance.com/docs/derivatives/usds-margined-futures/trade/rest-api/New-Algo-Order)。
- **仅跟踪标的**移出可开仓范围后，持仓和待查委托继续订阅行情。筛选条件不能阻断退出，也不能允许原仓退出后反手新开。
- **分批止盈**同一根 K 线触发多个档位时，依次按剩余仓位计算。档位随委托意图保存，确认有成交后记入持仓的 `scaleOutSteps`。查单与即时回报共用结算流程。
- **市场切换**持仓、在途委托、紧急退出或未解决的持仓差异会阻止通道切换。切换时旧行情源失效，清空跨市场缓存。启动市场与原账户风险不符时保留原文件并锁定。
- **授权**浏览器按来源主机和端口校验。本机非实盘且未设置令牌时可使用开发控制。单市场正式服务只在配置 `execution.mode=live`、`binance.liveTrading=true`、受支持市场、交易凭据与 `BT_CONTROL_TOKEN` 时才装配真实通道。设置令牌或启用实盘配置后，写操作需 `Authorization: Bearer …`。可在风控中心输入，刷新页面即失效。非本机请求除健康检查外需要令牌，远程浏览器的 WebSocket 暂无独立授权流程。使用本机界面，不要将开发代理公开部署。现货默认行情镜像不支持签名账户请求。

### 遇到异常时

| 风控状态 | 行为与处理 |
|---|---|
| `manual`、`review`、`emergency` | 核对持仓、成交、保护和未决单后可人工恢复。紧急退出残仓未清时拒绝恢复 |
| `account` | 核对用户流、历史补录、保证金、强平距离与外部成交，使用「确认账户流水」后另行恢复 |
| `drawdown` | 人工暂停，核对空仓、账户和未决指令后重置峰值，仍保持暂停，日亏锁不受影响 |
| `daily`、`accountDaily` | 等待 UTC 换日，人工恢复不能覆盖 |
| 在途订单或 `reconcile` | 保留提交编号和额度，等待查单与持仓拉取。长期未知时依据原编号人工核对，切勿重复发单 |
| `discrepancy:*` 或 `market` | 交易所独有、本地独有、方向或数量不同都停开。核实账户、原市场与成交明细。差异消失后仍需人工确认 |
| `residual:*`、`protection:*` | 核对未平数量与保护单，成交、撤单或挂单缺少确认时不要假定已平或已受保护 |
| `storage` | 保留原文件和订单日志，核对写入失败前后的成交。需离线修复并核账，界面不提供强制解锁 |

单市场 USDT 合约如有交易所已完整平仓而本地仍在仓的差异，可选择「补记完整退出」，填入交易所订单号。服务要求本地逐笔成交记录、原单终态、持仓方向和数量以及最新空仓回报一致。该操作不发送订单，同一笔不得重复。下次对账消除差异后仍需确认流水和人工恢复。不自动处理多笔外部退出、混合手动干预或残存保护单。

状态快照和 JSONL 审计分开持久化。旧仓可能缺少退出快照或关联编号。旧账本未记录的分批成交档位无法自动还原。跨主机容灾及外部交易自动接管仍有限制。影子账本按单边 0.1% 估算，真实费用按资产列在账户流水。**尚未用真实账户或交易所测试网验收。**

## 本地验收

在项目根目录运行下列命令。浏览器脚本使用本机独立的 Chrome headless shell、临时浏览器资料目录及独立账本，只访问本地审阅进程。可用环境变量 `BT_HEADLESS_CHROME` 指向本机可执行文件。安装支持 CGO 的工具链后可另行运行 `go test -race -count=1 ./...`。

```powershell
go test -count=1 ./...
go vet ./...
npm.cmd --prefix frontend run typecheck
npm.cmd --prefix frontend run build
go build -trimpath -tags review_bundle -o bin/binance-review.exe ./cmd/review
& "C:\Users\li\.conda\envs\quant\python.exe" scripts/review_ui.py
```

后端测试覆盖旧接口移除、旧模拟配置拒绝、空账本与错账户拒绝、入口指令阻断、待查历史回报、按原退出规则清仓、重复写入保护和本地故障演练。浏览器脚本覆盖策略草稿、周线启用限制、暂停与恢复、旧策略页移除、八个退出场景及桌面、窄屏布局。

前端构建后，安装了 Playwright 和 Chromium 的开发环境还可以运行 `node frontend/tests/risk_ui.cjs` 和 `node frontend/tests/accounts_ui.cjs`。两个脚本都拦截网络请求，仅使用演示数据。覆盖账户级和共享设置保存、版本冲突、补充授权、过期快照、全平回执、后台暂停与账户切换。设置 `BT_HEADLESS_CHROME` 可指定已有的无界面浏览器。
