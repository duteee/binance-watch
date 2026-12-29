// Optional desktop and narrow-screen smoke test. All network requests are intercepted.
const { chromium } = require("playwright");
const path = require("node:path");
const assert = require("node:assert/strict");

async function main() {
  const { templateStrategy } = await import("../src/lib/strategyTemplates.ts");
  const strategy = templateStrategy();
  strategy.id = "model";
  strategy.name = "测试模型";
  strategy.entryRules[0].trigger = { type: "external", model: "alpha" };
  strategy.entryRules[0].when = { expr: 'feature("score") >= 0.8' };
  const models = [];
  const strategies = [strategy, { ...templateStrategy(), id: "other", name: "同周期对照" }];
  const browser = await chromium.launch({ headless: true, executablePath: process.env.BT_HEADLESS_CHROME });
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  const errors = [];
  const root = process.env.BT_UI_DIST || path.resolve(__dirname, "../dist");
  const status = {
    accountId: "paper", accountName: "本地沙盒", execMode: "paper", running: true,
    universe: "spot", accountRevision: "rev-a", balanceUsdt: 1000, equityUsdt: 1000, dailyPnlUsdt: 0,
    dailyLossLimitUsdt: 10, openPositions: 0, weightLimitPerMin: 1200, weightPerMin: 0,
    feedMode: "offline", feedStatus: "connected", ts: new Date().toISOString(),
  };
  const frame = { status, symbols: [], positions: [] };
  let connection, validationGate;
  const switchMarket = universe => {
    Object.assign(status, { universe, ts: new Date().toISOString() });
    connection.send(JSON.stringify({ type: "status", data: status }));
  };
  const library = page.getByRole("dialog", { name: "策略库" });
  const picker = page.getByRole("dialog", { name: "新建策略", exact: true });
  const button = (name, scope = library) => scope.getByRole("button", { name, exact: true });
  const label = (name, scope = library) => scope.getByLabel(name, { exact: true });
  const capture = async file => {
    if (process.env.BT_UI_SHOTS === "1") await page.screenshot({ path: path.join(process.env.BT_UI_SHOT_DIR || root, file + ".png") });
  };
  const choose = async name => {
    await button("新建").click();
    await button(name, picker).click();
    await picker.waitFor({ state: "detached" });
  };
  const validate = async () => {
    const promise = page.waitForRequest("**/api/strategies/validate");
    await button("校验草稿").click();
    const req = await promise;
    await library.getByText("草稿校验通过").waitFor();
    return req.postDataJSON();
  };
  page.setDefaultTimeout(6000);
  page.on("dialog", popup => { errors.push("Unexpected native " + popup.type()); void popup.dismiss(); });
  page.on("pageerror", e => errors.push(e.message));
  try {
    await page.routeWebSocket("**/ws", ws => {
      connection = ws;
      ws.send(JSON.stringify({ type: "snapshot", data: frame }));
    });
    await page.route("**/*", route => {
      const req = route.request();
      const url = new URL(req.url());
      const p = url.pathname;
      const send = json => route.fulfill({ json, headers: { "X-Account-Revision": "rev-a" } });
      if (p === "/") return route.fulfill({ path: path.join(root, "index.html") });
      if (p.startsWith("/assets/")) return route.fulfill({ path: path.join(root, "assets", path.basename(p)) });
      if (p === "/api/snapshot") return send(frame);
      if (p === "/api/status") return send(status);
      if (p === "/api/config") return send({ market: { universe: "spot" }, risk: {}, scanner: {}, execution: {} });
      if (p === "/api/indicators") return send([
        { name: "close", label: "收盘价" },
        { name: "ma", label: "移动平均 MA", params: [{ name: "period", default: 5, label: "周期" }] },
      ]);
      if (p === "/api/strategies/validate") {
        if (validationGate) return validationGate.promise.then(() => send({ ok: true }));
        return send({ ok: true });
      }
      if (p === "/api/strategies" && req.method() === "POST") {
        strategies.unshift(req.postDataJSON());
        return send(strategies[0]);
      }
      if (p === "/api/strategies") return send(strategies);
      if (p === "/api/backtests" && req.postDataJSON().portfolio) return send({
        strategyIds: [req.postDataJSON().strategy.id, "other"], symbols: ["BTCUSDT"], bars: 100, totalFundingUsdt: -1,
        interval: "1m", initialCapital: 1000, finalEquity: 999, peakPositions: 1, totalFeesUsdt: 0, equityCurve: [],
        unclosedPositions: 0, unknownBars: 0, membershipMode: "fixed", portfolio: { allocation: "equal" },
        metrics: { totalReturnPct: -.1, totalPnlUsdt: -1, maxDrawdownPct: .1, winRatePct: 0, tradeCount: 1, exposurePct: 10 },
      });
      if (p === "/api/backtests") return send({
        workflowTrace: req.postDataJSON().strategy?.workflow ? [
          {timeMs:1767225600000, strategyId:"permanent-reversal", symbol:"BTCUSDT", action:"activate", from:"", to:"等待首多"},
          {timeMs:1767225600123, strategyId:"permanent-reversal", symbol:"BTCUSDT", action:"entry", side:"LONG", ruleId:"golden", from:"等待首多", to:"等待死叉"},
        ] : undefined,
        warnings: ["测试精度提示"], symbol: "BTCUSDT", bars: 100, interval: "1m", openAtEnd: true, unclosedPositions: 1,
        metrics: { totalReturnPct: 0, maxDrawdownPct: 1, winRatePct: 0, tradeCount: 1 },
        trades: [{ side: "LONG", entrySignalTimeMs: 1767225610123, entryTimeMs: 1767225610135,
          exitSignalTimeMs: 1767225900000, exitTimeMs: 1767225900000, exitReason: "signalExit" }],
      });
      if (p === "/api/models" && req.method() === "POST") {
        const grant = { ...req.postDataJSON(), id: "test-grant", expiresAt: 1800000000 };
        models.push(grant);
        return send({ grant, token: "offline-model-token" });
      }
      if (p === "/api/models") return send(models);
      if (p === "/api/models/test-grant" && req.method() === "DELETE") {
        models.pop();
        return send({ ok: true });
      }
      return send([]);
    });
    await page.goto("http://127.0.0.1/");
    await button("策略库", page.locator("header")).click();
    await library.getByText("测试模型", { exact: true }).waitFor();
    const templates = ["实时涨幅 · 均线平仓", "多阶段 · 突破回踩", "联动排名 · 强度选币", "永久激活 · 双向循环", "异动激活 · 均线反手"];
    for (const name of templates) assert.equal(await button(name).count(), 0);
    await capture("strategy-library");
    await button("新建").click();
    for (const name of templates) assert(await button(name, picker).isVisible());
    await capture("strategy-templates");
    await page.keyboard.press("Escape");
    await picker.waitFor({ state: "detached" });
    assert(await library.isVisible());
    assert.equal(await library.locator("#strategy-basic input").first().inputValue(), "测试模型");
    await choose("永久激活 · 双向循环");
    await label("当前状态名称").waitFor();
    const flow = page.locator("#strategy-workflow");
    const reference = require("../../docs/examples/permanent-reversal.json");
    assert.equal(await label("永久激活").getAttribute("aria-checked"), "true");
    assert.equal(await label("首次入场方向").inputValue(), "LONG");
    assert.equal(await button("规则 1 · 等待首多").getAttribute("aria-pressed"), "true");
    assert.equal(await button("规则 2 · 等待首多").getAttribute("aria-pressed"), "false");
    assert.equal(await label("规则 2 成交后").inputValue(), "等待金叉");
    assert(await button("当场开多 (LONG)").isDisabled());
    await capture("workflow");
    assert.deepEqual(await validate(), reference);
    switchMarket("margin");
    await flow.getByText(/全仓借币开空/).waitFor();
    await library.getByText(/结果已过期，请重新校验/).waitFor();
    assert.equal(await library.getByText("草稿校验通过").count(), 0);
    validationGate = Promise.withResolvers();
    const saveCheck = page.waitForRequest("**/api/strategies/validate");
    await button("创建策略").click();
    await saveCheck;
    switchMarket("spot");
    await flow.getByText(/现货实盘不支持开空/).waitFor();
    validationGate.resolve();
    validationGate = undefined;
    await library.getByText(/账户或市场已变更/).waitFor();
    assert.equal(strategies.length, 2);
    for (const [index, op] of ["crossUp", "crossDown"].entries()) {
      const rule = page.locator("#strategy-entry-" + index);
      const formula = op + "(maS(5), maS(20))";
      await button("表达式", rule).click();
      assert.equal(await label("入场规则表达式", rule).inputValue(), formula);
      await button("条件组", rule).click();
      await button("公式", rule).click();
      assert.equal(await label("条件公式", rule).inputValue(), formula);
      await button("单条件", rule).click();
    }
    assert.deepEqual(await validate(), reference);
    const file = library.locator('input[type=file][accept*="application/json"]').first();
    await file.setInputFiles({
      name: "invalid-gate.json", mimeType: "application/json",
      buffer: Buffer.from(JSON.stringify(reference).replace('"firstSide"', '"firstside"')),
    });
    await library.getByText(/导入失败.*activation.firstside.*firstSide/).waitFor();
    assert.equal(await label("首次入场方向").inputValue(), "LONG");
    const fileDialog = page.waitForEvent("filechooser");
    await choose("导入 JSON");
    await (await fileDialog).setFiles(path.resolve(__dirname, "../../docs/examples/permanent-reversal.json"));
    await library.getByText(/导入失败.*activation.firstside/).waitFor({ state: "detached" });
    assert.deepEqual(await validate(), reference);
    await button("草稿回测").click();
    const timeline = library.locator("summary").filter({ hasText: "编排执行记录" });
    await timeline.click();
    await library.getByText("开多成交", { exact:true }).waitFor();
    await library.getByText("permanent-reversal / golden", {exact:true}).waitFor();
    await label("规则 1 交易方向").selectOption("SHORT");
    await timeline.waitFor({state:"detached"});
    assert.equal(await label("入场规则 1 方向").inputValue(), "SHORT");
    await flow.getByText(/请添加与首次入场方向一致/).waitFor();
    await label("入场规则 1 方向").selectOption("LONG");
    assert.equal(await label("规则 1 交易方向").inputValue(), "LONG");
    await button("规则 1 · 等待首多").click();
    await flow.getByText(/从初始状态无法触发/).waitFor();
    await button("规则 1 · 等待首多").click();
    await label("规则 2 成交后").selectOption("等待首多");
    assert.equal((await validate()).workflow.routes[1].to, "等待首多");
    await label("规则 2 成交后").selectOption("等待金叉");
    await label("永久激活").click();
    assert.equal((await validate()).activation.holdBars, 48);
    await label("永久激活").click();
    await label("当前状态名称").fill("首次等待");
    await label("完全平仓后").selectOption("首次等待");
    await button("添加动作").click();
    await label("动作 1 条件表达式").fill("close > open");
    await button("添加动作").click();
    await label("动作 2 类型").selectOption("close");
    await label("动作 2 起点").selectOption("等待死叉");
    await label("动作 2 条件表达式").fill("pnlPct < -2");
    await button("上移动作 2").click();
    const modified = await validate();
    assert.deepEqual(modified.activation, reference.activation);
    assert.equal(modified.workflow.initial, "首次等待");
    assert.equal(modified.workflow.onExit, "首次等待");
    assert.equal(modified.workflow.routes[0].from[0], "首次等待");
    assert.deepEqual(modified.workflow.moves, [
      { from: "等待死叉", action: "close", whenExpr: "pnlPct < -2" },
      { from: "首次等待", action: "move", to: "等待死叉", whenExpr: "close > open" },
    ]);
    await label("启用策略编排").click();
    assert.equal((await validate()).workflow, undefined);
    await label("启用策略编排").click();
    assert.deepEqual((await validate()).workflow, modified.workflow);
    await page.setViewportSize({ width: 390, height: 844 });
    await button("编排").click();
    await capture("workflow-mobile");
    assert(await flow.evaluate(el => el.scrollWidth <= el.clientWidth + 1), "workflow overflow");
    await page.setViewportSize({ width: 1440, height: 900 });
    await choose("实时涨幅 · 均线平仓");
    await label("比较阈值").waitFor();
    assert.equal(await label("入场触发事件").inputValue(), "trade");
    assert.equal(await label("入场触发方式").inputValue(), "rising");
    assert.equal(await label("窗口单位").inputValue(), "h");
    assert.equal(await label("滚动窗口").inputValue(), "1");
    assert.equal(await label("比较阈值").inputValue(), "20");
    assert.equal(await label("离场收盘周期").inputValue(), "5m");
    assert.equal(await label("指标比较方式").inputValue(), "crossDown");
    assert.equal(await label("仅浮盈时平仓").getAttribute("aria-checked"), "false");
    await capture("rules");
    await label("仅浮盈时平仓").click();
    await library.getByText(/亏损时该信号无法平仓/).waitFor();
    const sizing = page.locator("#strategy-position select");
    await sizing.selectOption("riskPct");
    await library.getByText(/实际亏损超过预算/).waitFor();
    assert.equal(await label("定仓数值").inputValue(), "");
    await label("定仓数值").fill("1");
    await label("往返成本预留 %").fill("0.25");
    await label("止损").click();
    await label("盘中价格保护").click();
    await label("分批加仓").click();
    await button("追加阶段").click();
    await label("按事件推进确认").click();
    const plan = await validate();
    assert.equal(plan.position.sizing.riskBufferPct, 0.25);
    assert.deepEqual(plan.position.scaleIn, [{ atPct: 2, fraction: .5 }]);
    assert.equal(plan.exits.intrabar, true);
    assert.equal(plan.entryRules[0].confirmClock, "event");
    await library.getByTitle("删除阶段").click();
    await label("分批加仓").click();
    await label("止损").click();
    await sizing.selectOption("fixedUsdt");
    assert.equal(await label("定仓数值").inputValue(), "100");
    await label("比较阈值").fill("22.5");
    const rulePanel = page.locator("#strategy-entry-0");
    await button("表达式", rulePanel).click();
    assert.equal(await label("入场规则表达式").inputValue(), 'changePct("1h") >= 22.5');
    await label("入场规则表达式").fill('changePct("1h") >= 25');
    await button("条件组", rulePanel).click();
    assert.equal(await label("比较阈值").inputValue(), "25");
    await label("比较阈值").fill("22.5");
    const draft = await validate();
    assert.equal(draft.position.sizing.riskBufferPct, undefined);
    assert.equal(draft.position.scaleIn, undefined);
    assert.equal(draft.entryRules[0].confirmClock, undefined);
    assert.equal(draft.entryRules[0].when.expr, 'changePct("1h") >= 22.5');
    assert.equal(draft.exits.trigger.profitOnly, true);
    await label("信号离场").click();
    assert.deepEqual((await validate()).exits, {});
    await label("信号离场").click();
    assert.deepEqual((await validate()).exits, draft.exits);
    assert(await button("草稿回测").isDisabled());
    await button("1 分钟收盘价近似").click();
    await library.getByText(/成交与资金模拟 ·/).click();
    await label("参与率 %").fill("15");
    await label("模拟逐仓强平").click();
    const backtest = page.waitForRequest("**/api/backtests");
    await button("草稿回测").click();
    const sampleBody = (await backtest).postDataJSON();
    assert.deepEqual(sampleBody.eventReplay, { mode: "sampled" });
    assert.deepEqual(sampleBody.execution, { participationPct: 15, margin: { leverage: 1, maintenancePct: .5 } });
    await library.getByText("测试精度提示").waitFor();
    await library.getByText(/期末缺少行情，持仓按最近收盘价估值/).waitFor();
    await library.getByText("信号与模拟成交 · UTC+8").click();
    await library.getByText(/信号 .*08:00:10.123/).first().waitFor();
    await library.getByText(/模拟成交 .*08:00:10.135/).first().waitFor();
    const funding = [{ symbol: "BTCUSDT", timeMs: 1767225600000, ratePct: .01, markPrice: 90000 }];
    await label("盘口和资金费文件").setInputFiles({ name: "cost.json", mimeType: "application/json", buffer: Buffer.from(JSON.stringify({ funding })) });
    await library.getByText("盘口 0 条 · 资金费 1 条").waitFor();
    await button("组合回测").click();
    const portfolio = page.getByRole("dialog", { name: "组合回测" });
    await portfolio.getByText(/多策略共享资金/).click();
    await label("追加回测策略", portfolio).selectOption("other");
    const shared = page.waitForRequest("**/api/backtests");
    await button("运行组合回测", portfolio).click();
    const sharedBody = (await shared).postDataJSON();
    assert.deepEqual(sharedBody.additionalStrategies.map(s => s.id), ["other"]);
    assert.deepEqual(sharedBody.execution.funding, funding);
    await portfolio.getByText(/净资金费 -1.0000/).waitFor();
    await button("返回策略", portfolio).click();
    await button("清除模拟设置").click();
    await button("创建策略").click();
    await button("保存策略").waitFor();
    assert.deepEqual(strategies[0], draft);
    assert.equal(await label("比较阈值").inputValue(), "22.5");
    await choose("基础策略");
    await label("启用策略编排").click();
    assert.equal(await button("规则 1 · 运行中").getAttribute("aria-pressed"), "true");
    await label("启用策略编排").click();
    await library.getByTitle("删除入场规则").click();
    await button("加规则").click();
    await label("启用策略编排").click();
    assert.equal(await button("规则 1 · 运行中").getAttribute("aria-pressed"), "false");
    await flow.getByText(/选择可触发的状态/).waitFor();
    await choose("基础策略");
    assert.equal(await label("入场触发事件").inputValue(), "");
    await label("入场触发事件").selectOption("barClose");
    assert.equal(await label("入场收盘周期").inputValue(), "");
    assert.equal((await validate()).entryRules[0].trigger.type, "barClose");
    await label("入场触发事件").selectOption("");
    assert.equal((await validate()).entryRules[0].trigger, undefined);
    await label("入场触发事件").selectOption("external");
    assert.equal(await label("模型字段名").inputValue(), "score");
    await label("入场触发事件").selectOption("timer");
    assert.equal(await label("入场定时间隔").inputValue(), "60");
    await label("入场触发事件").selectOption("funding");
    await library.getByText(/当前市场不提供该事件/).waitFor();
    await label("入场触发事件").selectOption("trade");
    assert.equal(await label("比较阈值").inputValue(), "20");
    await button("表达式", page.locator("#strategy-entry-0")).click();
    await button("表达式速查").click();
    await label("搜索表达式速查").fill("滚动");
    await library.getByText("滚动 1 小时涨幅达到 20%").waitFor();
    await button("条件组", page.locator("#strategy-entry-0")).click();
    await label("信号离场").click();
    const exits = page.locator("#strategy-exits");
    await button("字段比较", exits).click();
    await label("比较方式", exits).selectOption("<");
    await label("比较阈值", exits).fill("-2");
    await button("公式", exits).click();
    await label("条件公式", exits).fill("pnlPct < -3");
    await button("字段比较", exits).click();
    assert.equal(await label("比较阈值", exits).inputValue(), "-3");
    assert.equal((await validate()).exits.onSignal.expr, "pnlPct < -3");
    await label("离场触发事件").selectOption("barClose");
    await label("离场收盘周期").selectOption("5m");
    await button("全部满足", page.locator("#strategy-entry-0")).click();
    await button("加字段比较").click();
    const entry = page.locator("#strategy-entry-0");
    await label("比较字段", entry).nth(1).selectOption("price");
    await label("比较阈值", entry).nth(1).fill("100");
    assert.deepEqual((await validate()).entryRules[0].when.all, [{ expr: 'changePct("1h") >= 20' }, { expr: "price >= 100" }]);
    await button("Python 模型").click();
    const panel = page.getByRole("dialog", { name: "Python 模型" });
    await panel.getByLabel("监控池标的").fill("btcusdt");
    await button("生成限权令牌", panel).click();
    assert.equal(await label("一次性显示的模型令牌", panel).inputValue(), "offline-model-token");
    assert.equal(models[0].symbol, "BTCUSDT");
    assert.equal(models[0].model, "alpha");
    await button("关闭Python 模型", panel).click();
    await button("Python 模型").click();
    assert.equal(await label("一次性显示的模型令牌", panel).count(), 0);
    const revoke = page.getByRole("dialog", { name: "撤销模型令牌", exact: true });
    await button("撤销", panel).click();
    await revoke.getByText(/alpha.*BTCUSDT/).waitFor();
    await button("取消", revoke).click();
    assert.equal(models.length, 1);
    await button("撤销", panel).click();
    await button("确认撤销", revoke).click();
    await panel.getByText("暂无授权").waitFor();
    await button("关闭Python 模型", panel).click();
    await page.setViewportSize({ width: 390, height: 844 });
    await button("列表").click();
    await button("新建").click();
    await capture("strategy-templates-mobile");
    assert(await picker.evaluate(el => el.scrollWidth <= el.clientWidth + 1));
    await button("实时涨幅 · 均线平仓", picker).click();
    await label("比较阈值").waitFor();
    await capture("rules-mobile");
    assert(await library.evaluate(el => el.scrollWidth <= el.clientWidth + 1));
    for (const id of ["strategy-entryRules", "strategy-exits"]) {
      assert(await page.locator("#" + id).evaluate(el => el.scrollWidth <= el.clientWidth + 1), id);
    }
    await label("入场触发事件").selectOption("mark");
    assert.equal(await button("1 分钟收盘价近似").count(), 0);
    const events = [{ timeMs: 1767225610000, symbol: "BTCUSDT", type: "mark", price: 90000 }];
    await label("回放事件文件").setInputFiles({ name: "marks.json", mimeType: "application/json", buffer: Buffer.from(JSON.stringify(events)) });
    await library.getByText(/按文件时间回放/).waitFor();
    await label("延长回放根数").fill("120");
    const fileRequest = page.waitForRequest("**/api/backtests");
    await button("草稿回测").click();
    const request = (await fileRequest).postDataJSON();
    assert.deepEqual(request.eventReplay, { mode: "events", events });
    assert.equal(request.endTime - request.startTime, 7200);
    assert.deepEqual(errors, []);
    console.log("Event editor desktop, mobile, replay and model controls passed.");
  } finally {
    await browser.close();
  }
}

main().catch(err => { console.error(err); process.exitCode = 1; });
