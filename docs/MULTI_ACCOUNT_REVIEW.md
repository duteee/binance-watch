# 多账户并行交易审查

审查基线为 `9e79cc20fe0a096a9c1ead66790ca9b4b26c9107`。`git log HEAD..HEAD --oneline` 为空。审查开始时 `git diff --merge-base HEAD` 涉及 87 个文件，`git ls-files --others --exclude-standard` 另列 147 个未跟踪文件。仅检查多账户、策略执行、交易、存储和相关界面路径。未找到关联工单及独立的贡献规范。以下保留两个审查维度的原始顺序和交叉项，行号指修复前的工作区。

**验证边界**　所有账本、凭据和私有接口回报均为测试替身。没有对接真实账户或重启原服务。已发往交易所的订单可能在撤单确认前成交，必须按原编号核对。账户绑定在同一 SQLite 数据库和同一交易环境内有效。

**后续修复**　每个账户和策略版本分别记录启停序号。停用后立即重启也不会放行旧信号。未发出的失效委托在本地取消，已发出的按原编号核对并尝试撤销未成交部分。见[委托时序测试](../internal/trading/strategy_stop_test.go)。签名账户在新增风险前核验币安 UID，阻止同一身份通过多个密钥占用不同账本。见[身份核验测试](../internal/trading/identity_test.go)及[并发绑定测试](../internal/profiles/registry_test.go)。

**补充复核与修复**　配置编辑器以 `ETag` 和 `If-Match` 防止旧表单覆盖风控，过期写入返回 412。终端丢弃跨账户迟到的历史和回测响应，禁止交易操作离线重放。离线迁移不再覆盖正式启动记录。紧急退出遇到落盘故障仍尝试退出，并在 409 响应中保留结果和风险状态。详见[账户并发操作](SQLITE_ACCOUNTS.md#并发操作)、[接口回归](../internal/api/account_safety_test.go)和[前端回归](../frontend/tests/terminal.test.mjs)。上述补查单列，不计入两组初审数字。

**结果**　`go vet ./...`、`go test -shuffle=on -count=1 ./...`、`go build ./...` 均通过。借助临时 Zig 0.13.0 编译器和 Windows 同步库运行全量 Go 竞态检测，最终版本随机顺序两轮通过。前端 55 项测试、类型检查、生产构建和离线浏览器回归通过。测试包括独立限额下的双账户开仓、切换后的后台策略止损、暂停失败、旧指令、慢连接及跨账户显示。

## Standards

### 文档约定

1. **P1 · 暂停未保存也报告成功。** [账户说明](SQLITE_ACCOUNTS.md)第 53、62 行和[交易说明](TRADING.md)第 96 行要求保留人工停开。[处理器](../internal/api/handlers.go)第 99–111 行调用 `SetHalted`，[交易台](../internal/trading/desk.go)第 545–565 行的 `_ = d.PauseEntries(reason)` 忽略写入错误。已改为报告失败，保留内存暂停，恢复失败也保留原锁。
2. **P1 · 临时风控影响人工停开。** 同一规则下，[账户面板](../frontend/src/components/AccountManager.tsx)第 122、189–193 行以 `profile.halted` 禁用按钮。[风控快照](../internal/trading/desk.go)包含待查委托和日亏等可自行解除的锁。已单列 `manuallyPaused`，临时锁存在时仍能主动暂停。
3. **P2 · 行情叠加了其他账户的信号。** [架构](ARCHITECTURE.md)第 74 行及[账户说明](SQLITE_ACCOUNTS.md)第 62 行要求隔离信号。[运行器](../cmd/server/runner.go)第 582 行的 `r.eng.MarkTriggered` 写入共享行情引擎。已改成[每账户标记](../internal/portfolios/signals.go)，REST 与 WebSocket 按选择叠加，多账户 Redis 只发布公共数据。
4. **P2 · 日志转发绕过私有事件隔离。** 同一规则下，[运行器](../cmd/server/runner.go)第 506、540 行的 `slog.Info("strategy signal", …)` 经[日志捕获](../internal/api/logcapture.go)转发至所有终端。已在共享缓存和广播之前过滤账户详情。原始服务日志保留记录。[回归测试](../internal/api/logcapture_test.go)同时检查列表与推送。
5. **P3 · 命令格式宽于协议。** [OpenAPI](../api/openapi.yaml)第 54、118–133 行和 `EmptyAccountCommand` 要求单一对象，限制额外字段。[账户 API](../internal/api/accounts.go)第 169–175 行统一解码 `profileAction`，会接受 `null` 或其他命令的字段。已拆分载荷，拒绝空值、未知字段与多份 JSON。

### 审查判断

6. **旧草稿可能重新开启实盘策略。** [编辑器](../frontend/src/components/StrategyLib.tsx)第 112–115 行全量提交 `enabled`，而[策略存储](../internal/strategyx/sqlite_store.go)第 335–365、373–402 行只检查定义版本。已在同一事务内比较草稿初始开关 `expectedEnabled`。过期请求返回 409。
7. **策略开关检查早于网络等待。** [运行器](../cmd/server/runner.go)第 649–656 行读取开关后，[委托](../internal/trading/orders.go)第 109–178 行还会等待行情和账户查询。现已将账户、策略 ID、版本和启用状态的最终校验与委托预留合并到同一事务。[测试](../internal/trading/strategy_admission_test.go)覆盖停用、换版和删除。
8. **慢请求占用全局账户锁。** [账户 API](../internal/api/accounts.go)第 103–115、170–181 行先 `accountGate.Lock()` 后读请求体。已在加锁前限量读取、加锁后复查版本，发送响应前释放锁。覆盖慢上传和慢下载。
9. **后台实盘提示可能被覆盖。** [页头](../frontend/src/components/Header.tsx)第 54–56 行的 `summary.failed ? … : summary.paused ? …` 隐藏其他仍在交易的实盘账户。已同时展示实盘、暂停与异常数量。[浏览器脚本](../frontend/tests/accounts_ui.cjs)覆盖并存状态。
10. **可能的 Duplicated Code。** [管理器](../internal/portfolios/manager.go)第 211–218 行和[限额配置](../internal/portfolios/limits.go)第 67–72 行重复设置 `Execution.Mode`、`Risk.CapitalUSDT`，对实盘授权的投影不同。已收敛到 `scoped`，非实盘账户不继承实盘执行许可。
11. **可能的 Data Clumps / Primitive Obsession。** [账户 API](../internal/api/accounts.go)第 119–129 行的 `profileAction{KeepLive, Enabled, Name, Mode, Capital, Key, Secret, Confirm, Revision}` 用一个结构承载不同命令。已按操作限定字段，仅复用共同确认参数。

## Spec

### 缺失或部分满足

1. **P1 · 中间启动模式丢失。** [账户说明](SQLITE_ACCOUNTS.md)第 70 行要求“启动模式设置发生变化时，按设置选择相应环境”。原[服务启动](../cmd/server/main.go)第 85–95、122–145 行没有记录 `off` 和单市场启动。若在 `paper` 设置下手动选中未开启后台的实盘 A，再经 `off` 回到 `paper`，可能意外恢复 A。现已记录中间模式，缺失历史的跨环境选择按首次启动处理。保留明确授权的后台名单，拒绝遗留风险。[重启回归](../internal/portfolios/manager_test.go)覆盖默认及自建账户。
2. **P1 · 旧指令可进入不同交易通道。** [OpenAPI](../api/openapi.yaml)第 15–18 行要求“账户切换或服务重启都会更换版本”。原[账户注册](../internal/api/accounts.go)第 49–50 行只在多账户服务安装版本防护。现已拦截带旧账户版本的单市场写操作，包括手动委托、全平和回测，保留原生单市场请求。

### 范围

用户要求“多账户同时运行策略”。没有发现需要移除的无关扩展。工作区已有的 Qlib、P2P 和组合回测变更不归入此次范围。

### 已实现但行为有误

3. **P1 · 人工停开不可靠。** [账户说明](SQLITE_ACCOUNTS.md)第 53 行要求“暂停开仓”后“恢复时切到该账户”。[账户目录](../internal/portfolios/manager.go)第 358–361 行混淆人工和临时限制，[暂停接口](../internal/api/handlers.go)第 99–100 行忽略持久化错误。已区分锁类型并显示保存故障。
4. **P1 · 已停用策略仍可预留新单。** [账户说明](SQLITE_ACCOUNTS.md)第 63、72 行要求“同一策略可以在多个账户独立启停”且只允许“已启用策略在签名环境自动开仓”。[委托路径](../internal/trading/orders.go)第 109–125、296–309、368–378 行没有在预留时重新校验。已修复。原有仓位的冻结退出规则不受开关影响。
5. **P2 · 同一版本的开关可能被旧页面覆盖。** [OpenAPI](../api/openapi.yaml)第 799–801 行指出“切换开关或提交相同定义不会提升版本”。[策略存储](../internal/strategyx/sqlite_store.go)第 335–365 行无法识别编辑期间的停用操作。已补独立开关校验及冲突提示。
6. **P2 · 行情展示泄露后台策略。** [账户说明](SQLITE_ACCOUNTS.md)第 48、62 行规定“当前账户”决定页面显示并独立保存“信号”。[行情引擎](../internal/market/engine.go)第 563–568、599–600、668–670 行共用币种标记。已隔离显示，未发现该字段参与其他账户的开仓判断。

Standards 共 11 项，最高风险为暂停失败仍返回成功及旧草稿重启策略。Spec 共 6 项，最高风险为回到模拟环境后意外恢复实盘及旧指令进入不同交易通道。
