# 策略编排审查

以 `cf1b931` 为基线，范围为工作区中的策略编排及相关执行链路，包含新增文件。下表记录修复前的行为，链接指向修复方案或回归测试。两个维度独立计数，同一缺陷可能分别违反工程约定和使用要求。

## Standards

### 已修复的工程约定问题

| 级别 | 原有风险与依据 | 修复和核验 |
| --- | --- | --- |
| P1 | 同周期编辑后，采样 K 线可能参与永久激活。[收盘要求](STRATEGY_RULES.md#L32)规定使用已确认的主周期 K 线。 | [重建行情窗口](../cmd/server/sessions.go#L105)，保留已评估的时间边界。[测试](../cmd/server/strategy_memory_test.go#L18)使用采样价 100、确认价 120、最新价 110，让错误数据和正确数据产生相反判断。 |
| P2 | 状态恢复失败日志未注明账户，可能进入公共日志。[私有事件隔离](ARCHITECTURE.md#L86)要求仅向当前账户提供对应事件。 | [恢复入口](../cmd/server/strategy_memory.go#L132)记录来源账户，沿用账户日志过滤，恢复失败时暂停新开仓。 |
| P1 | 原警告笼统声称杠杆实盘不能开空，与[交易台权限](TRADING.md#L82)不符。 | [编译器](../internal/strategyx/workflow.go#L54)、[页面](../frontend/src/lib/strategyWorkflow.ts#L10)和手册区分多市场交易台与原单市场通道。获准自动开仓和借币后，多市场杠杆策略可能按全仓模式借币开空。未调整下单权限。 |
| P1 | 两次持仓快照间快速开平，或切走市场后全平，可能丢失首次成交与全平去向。[记忆约定](STRATEGY_RULES.md#L36)要求按实际持仓和原账户恢复。 | 账本提交并释放交易锁后，按账户传递[全平成交](../cmd/server/settled_memory.go#L34)，核对开仓标识、版本和启用轮次。覆盖[部分平仓、重复回报、新仓、跨账户和重启](../cmd/server/settled_memory_test.go#L24)。 |
| P1 | 仅凭策略 ID 绑定持仓，明确冲突的版本也可能接管旧仓。[冻结定义规则](STRATEGY_RULES.md#L245)要求身份不符时人工核查。 | 当前市场与后台市场共用[冻结身份核对](../internal/model/model.go#L272)。[冲突版本测试](../cmd/server/strategy_memory_test.go#L51)验证不绑定错误版本、不改账本。旧仓缺版本时保留兼容退出路径。 |

### 已采纳的维护建议

- **可能存在 Duplicated Code**。原先界面快照中的 `workflowState = def.Workflow.Initial` 和引擎中的 `return s.bound.Workflow.Initial` 分别处理回退。现在共用 [StateName](../internal/strategyx/workflow_memory.go#L42)。
- **可能存在 Primitive Obsession**。原先 `Action string` 与 `compileMoves(..., "close")` 等调用分散使用字符串。现在共用 [WorkflowAction](../internal/strategyx/workflow.go#L27) 及两个常量，保留原 JSON 值。

## Spec

### 已修复的执行与回测偏差

| 场景 | 要求 | 修复和核验 |
| --- | --- | --- |
| 全平后，迟到的行情可能从新状态开仓 | [“下一次匹配的事件才能从「准备」触发允许的入场规则”](STRATEGY_RULES.md#L26) | [确认全平生效时间](../internal/strategyx/engine.go#L91)，[重启后拒绝旧输入](../internal/strategyx/workflow_test.go#L246)。 |
| 更换同周期策略时继承旧采样，可能错误永久激活 | [“也不会用这些采样拼出的 K 线激活策略”](STRATEGY_RULES.md#L32) | [编辑后重新读取确认行情](../cmd/server/strategy_memory_test.go#L18)。 |
| 分钟近似回放在同一收盘既切换状态又开仓 | [“这次收盘不下单”“每次判断最多走一步”](STRATEGY_RULES.md#L26) | [合并同一时刻的判断](../internal/strategyx/event_replay.go#L450)，[核对事件与组合回测](../internal/strategyx/workflow_replay_test.go#L10)。 |
| 反手开仓被拒，同根后续独立开仓被画成反手 | [“反手的平仓和开仓按成交先后分别确认”](STRATEGY_RULES.md#L28) | [图表](../internal/strategyx/replay_chart.go#L57)只合并同一次反手的两笔成交，部分退出显示减仓。[反手标记测试](../internal/strategyx/workflow_replay_test.go#L76)。 |
| 单标的回测入口可使用区间外或采样 K 线 | [“每次回测从所选历史区间的初始状态开始”](STRATEGY_RULES.md#L38) | [按区间裁剪并检查主图来源](../internal/strategyx/backtest.go#L143)，[区间测试](../internal/strategyx/workflow_replay_test.go#L117)。 |
| 末根已确认收盘的激活与空仓切换未记录 | [“列出激活、空仓切换”“为了计价进行的平仓不算策略主动平仓”](STRATEGY_RULES.md#L34) | [单标的和组合末根测试](../internal/strategyx/workflow_replay_test.go#L140)验证保留状态变化，不虚构下一根成交。 |
| 同刻 1 分钟和 5 分钟收盘先后到达，可能改变开仓方向 | [“入场规则按优先级从高到低”](STRATEGY_RULES.md#L28) | [空仓等齐数据，持仓先保护](../cmd/server/event_evaluation.go#L84)。[交换到达顺序](../cmd/server/strategy_memory_test.go#L77)核对都只买一次。[缺数时的止损测试](../cmd/server/strategy_memory_test.go#L124)核对仍能平仓，迟到的信号不能反手。 |
| 重启或移出再入池后冷却可能提前结束 | [“持仓时间和冷却时间计入缺失的周期”](STRATEGY_RULES.md#L234) | [快照](../internal/strategyx/sqlite_memory.go#L19)保存每条规则的信号时间，覆盖[主周期、显式事件和公式冷却](../internal/strategyx/workflow_test.go#L274)以及[反手仅部分平仓时的回滚](../internal/strategyx/workflow_test.go#L356)。 |

### 已修复的编辑和保存偏差

| 场景 | 要求 | 修复和核验 |
| --- | --- | --- |
| 金叉与死叉切为表达式后都变为 `close > ma(20)` | [“金叉为 `crossUp(maS(5), maS(20))`，死叉为 `crossDown(maS(5), maS(20))`”](STRATEGY_RULES.md#L12) | [转换逻辑](../frontend/src/lib/strategyDraft.ts#L73)保留交叉方向与周期。不能等价转换的偏移条件需手动填写表达式。 |
| 暂停编排后删除规则，再建同 ID 规则可能继承旧连线 | [“每条入场规则只能有一个成交去向”](STRATEGY_RULES.md#L26) | [编辑器](../frontend/src/components/WorkflowEditor.tsx#L218)清理失效绑定，新增规则需明确起点。[编辑回归测试](../frontend/tests/strategyWorkflow.test.mjs)。 |
| 导入 `activation: null` 或空的 `firstSide` 可能静默移除限制 | [“首次入场方向选「仅开多 LONG」”](STRATEGY_RULES.md#L10)，用户要求所见即所得 | [前端](../frontend/src/lib/strategyWorkflow.ts#L84)与[后端](../internal/api/strategy_document.go#L72)均拒绝歧义输入。未使用的可选字段可以省略。 |
| 异步校验期间切换账户或市场，旧校验结果仍可用于保存 | [“后台按账户、市场、策略版本、本轮启用记录和标的分开记忆”](STRATEGY_RULES.md#L36) | [保存前](../frontend/src/components/StrategyLib.tsx#L135)再次核对界面收到的账户版本、账户、市场和模式。[预览](../frontend/src/components/StrategyPreview.tsx#L59)丢弃过期校验结果。 |

### 验证边界

[同输入对照](../cmd/server/strategy_memory_test.go#L354)比较模拟委托与回测的入场时间、方向及反手顺序，同时检查残仓和切换市场。验证使用本地行情和模拟经纪商，未向真实交易所发送委托。交易所延迟、部分成交、滑点和拒单仍会改变成交结果。

SQLite 异步保存状态。正常退出会限时尝试写完，突然断电或持续读写失败时仍可能丢失未写入的变更。旧快照未记录的历史冷却无法追溯。冻结策略与持仓身份明确冲突时需要人工核查。

**Standards 共 7 项，含 5 项约定问题和 2 项维护建议，最高风险为后台全平成交漏记。Spec 共 12 项，最高风险为多周期行情到达顺序改变开仓方向。**
