// Build frontend first and expose Playwright to Node. No request leaves this fixture.
const { chromium } = require("playwright");
const subscriptions = require("./subscriptions_ui.cjs");
const assert = require("node:assert/strict");
const path = require("node:path");
const root = path.resolve(__dirname, "../dist");
const revision = "practice-a";
const now = () => new Date().toISOString();
const initial = {
  risk: { capitalUsdt: 100, maxOrderUsdt: 25, maxOpenPositions: 3, dailyLossLimitUsdt: 5,
    dailyLossLimitPct: 6, maxGrossPct: 75, maxDrawdownPct: 12, maxSpreadPct: 0.3,
    takeProfitPct: 8, stopLossPct: 4, trailingStopPct: 3 },
  execution: { mode: "paper", orderType: "MARKET", maxSlippageBps: 15 },
  market: { universe: "spot", minQuoteVolume24h: 0, maxQuoteVolume24h: 0, maxSymbols: 0,
    includeSymbols: ["BTCUSDT", "ETHUSDT"], excludeSymbols: [], excludeStable: true },
  scanner: { changeWindowsSec: [60, 300, 900, 86400], showChange24h: false, volatilityWindowSec: 900,
    volumeSurgeWindowMin: 60, alertChange1mPct: 3, alertDrop5mPct: 4, alertVolumeRatio: 5, alertSpreadPct: 1.5,
    radar: { enabled: true, riseEnabled: true, dropEnabled: true, volumeEnabled: true, spreadEnabled: true,
      riseWindowSec: 60, dropWindowSec: 300, volumeWindowSec: 60, volumeBaselineMin: 60, volumeMinRisePct: 0,
      riseCooldownSec: 0, dropCooldownSec: 0, volumeCooldownSec: 0, spreadCooldownSec: 0 } },
};

function candles() {
  const price = i => 68000 + (i - 319) * 3 + 235 * Math.sin(i * .077) + 72 * Math.cos(i * .42) + 37 * Math.sin(i * 2.17);
  const end = Math.floor(Date.now() / 900000) * 900;
  return Array.from({ length: 320 }, (_, i) => {
    const open = price(i - 1), close = price(i);
    return { open, close, ts: end + (i - 319) * 900, high: Math.max(open, close) + 40,
      low: Math.min(open, close) - 32, volume: 400 + Math.sin(i * .7) * 300 + i % 7 * 50 };
  });
}

async function main() {
  const browser = await chromium.launch({ executablePath: process.env.BT_HEADLESS_CHROME, headless: true });
  const page = await browser.newPage({ viewport: { width: 1440, height: 960 }, locale: "zh-CN", serviceWorkers: "block" });
  page.setDefaultTimeout(5500);
  const errors = [], writes = [];
  page.on("pageerror", e => { errors.push(e.message); console.error(e.message); });
  let cfg = structuredClone(initial), version = 1, conflict = false, manual = false, emergency = false, offline = false, pairMode = "";
  let needsToken = false, delayed = false;
  let name = "本地练习", background = false, exit = "partial", remaining = 1, pending = [], storage = false;
  const position = { symbol: "BTCUSDT", side: "LONG", universe: "spot", qty: 0.00029, entryPrice: 68000,
    currentPrice: 67000, unrealizedPnlPct: -1.47, unrealizedPnlUsdt: -0.29, entryTs: now(), protection: "local" };
  const positions = () => remaining ? [position] : [];
  const symbols = ["BTC", "ETH", "SOL", "BNB", "AVAX", "DOGE", "LINK", "XRP", "SUI", "LTC"].map((code, i) => ({
    symbol: code + "USDT", price: [67000, 3080, 162.17, 614, 29.78, 0.152, 16.4, 0.72, 2.05, 73.32][i],
    tickSize: i < 5 ? 0.01 : 0.001, change1mPct: (i % 3 - .75) * .25, change5mPct: .8 - i * .14,
    change15mPct: (i % 4 - 1) * 1.3, change24hPct: (i % 7 - 3) * 1.4, volume1m: 5500,
    volumeRatio: .85 + i * .31, spreadPct: .01 + .012 * i, quoteVolume24h: 16420000 / (1 + i),
    volatilityPct: 2.57, hasPosition: !i, ts: now(), inCooldown: false, cooldownRemainSec: 0,
  }));
  const reading = { tags: ["1m急涨", "量价齐升"], change1mPct: 3.8, change5mPct: 4, volumeRatio: 6.2, spreadPct: 0.03, ts: now(),
    hits: [{ rule: "rise", windowSec: 60, threshold: 3, value: 3.8, cooldownSec: 0 },
      { rule: "volume", windowSec: 60, baselineMin: 60, risePct: 3.8, threshold: 5, value: 6.2, cooldownSec: 0 }] };
  Object.assign(symbols[1], { radar: reading, volumeRatio: 6.2, change1mPct: 3.8, volumeAlert: true });
  symbols[0].signalType = "测试策略";
  const active = [{ strategyId: "demo", strategyName: "等待均线确认", symbol: "ETHUSDT", timeframe: "5m",
    phase: "ARMED", currentPrice: 3080, triggerPrice: 3075, changeFromActPct: 0.16, reason: "等待收盘确认" }];
  function status() {
    return { accountId: "paper", accountName: name, accountRevision: revision, execMode: "paper", multiMarket: true,
      running: true, feedMode: "fixture", feedStatus: "connected", weightLimitPerMin: 1200, weightPerMin: 0,
      balanceUsdt: 80.26, equityUsdt: 99.69, dailyPnlUsdt: -.31, dailyLossLimitUsdt: cfg.risk.dailyLossLimitUsdt,
      openPositions: remaining, activeStrategies: 2, monitoredSymbols: symbols.length, lastTickAgeMs: 40,
      configVersion: version, universe: cfg.market.universe, ts: now(), halted: manual || emergency, manuallyPaused: manual, emergencyHalted: emergency, pairMode };
  }
  function risk() {
    return { asOf: delayed ? new Date(Date.now() - 60000).toISOString() : now(), lastReconcile: now(),
      mode: "paper", universe: "spot", halted: manual || emergency,
      locks: { ...(manual && { manual: "人工暂停开仓" }), ...(emergency && { emergency: "紧急全平" }), ...(storage && { storage: "保存失败，等待核对" }) },
      canResume: (manual || emergency) && !storage && !pending.length, pending, positions: positions(), dayStart: 100, dailyPnL: -.31,
      dailyLimit: cfg.risk.dailyLossLimitUsdt, cash: 80.26, equity: 99.69, gross: 19.43, net: 19.43, reserved: 0,
      peak: 100, drawdownPct: .31 };
  }
  const frame = () => ({ status: status(), symbols, positions: positions() });
  let connection;
  await page.routeWebSocket("**/*", ws => {
    connection = ws;
    ws.send(JSON.stringify({ type: "snapshot", data: frame() }));
    ws.send(JSON.stringify({ type: "activeTargets", accountRevision: revision, data: active }));
  });
  await page.route("**/*", route => {
    const req = route.request(), p = new URL(req.url()).pathname;
    const send = (json, code = 200) => route.fulfill({ json, status: code, headers: {
      "X-Account-Revision": revision, ETag: '"view-' + version + '"',
    } });
    if (p === "/") return route.fulfill({ path: path.join(root, "index.html") });
    if (p.startsWith("/assets/")) return route.fulfill({ path: path.join(root, "assets", path.basename(p)) });
    if (req.method() !== "GET") {
      const body = req.postDataJSON();
      writes.push({ p, body, headers: req.headers() });
      if (p === "/api/config") {
        if (needsToken && req.headers().authorization !== "Bearer fixture-only") return send({ error: "需要授权" }, 403);
        version++;
        if (conflict) {
          cfg.risk.dailyLossLimitUsdt = 9;
          return send({ error: "版本冲突" }, 412);
        }
        cfg = body;
        return send(cfg);
      }
      if (p === "/api/killswitch") { manual = body.halted; return send(status()); }
      if (p === "/api/positions/close-all") {
        if (exit === "timeout") return route.abort();
        emergency = true;
        storage = exit === "storage";
        remaining = exit === "full" ? 0 : 1;
        pending = remaining ? [{ clientOrderId: "check-715", universe: "spot", symbol: "BTCUSDT", side: "SELL", qty: .00029, ts: now() }] : [];
        connection.send(JSON.stringify({ type: "status", data: status() }));
        return send({ closed: 1 - remaining, risk: risk(), ...(storage && { error: "账本保存失败" }) }, storage ? 409 : 200);
      }
      errors.push("unexpected write " + p);
      return send({}, 403);
    }
    if (p === "/api/snapshot") return send(frame());
    if (p === "/api/status") return send(status());
    if (p === "/api/config") return send(cfg);
    if (p === "/api/market/subscriptions") return send(subscriptions.fixture(cfg, symbols));
    if (p === "/api/strategies/active") return send(active);
    if (p === "/api/radar") return send({ universe: "spot", storageError: false, events: [
      { ...reading, symbol: "ETHUSDT", price: 3090, tags: ["量价齐升"], hits: [{ ...reading.hits[1], threshold: 4 }] },
      { ...reading, symbol: "OLDUSDT", price: 2, tags: ["1m急涨"], hits: undefined },
      { ...reading, symbol: "SAMPLEUSDT", price: 2, tags: ["价差异动"], bookSource: "snapshot",
        hits: [{ rule: "spread", value: 1.7, threshold: 1.5, cooldownSec: 0 }] },
    ] });
    if (p === "/api/risk") return offline ? send({ error: "读取失败" }, 503) : send(risk());
    if (p === "/api/trading") return send({ mode: "paper", markets: ["spot", "futures"], risk: risk(),
      pending: [], recent: [], settlements: [], quotes: [], exposure: {}, expiries: {} });
    if (p === "/api/pairs/worker") return send({});
    if (p === "/api/accounts") return send({ activeId: "paper", revision,
      accounts: [{ id: "paper", name, mode: "paper", running: true, available: true }, ...(background ? [
        { id: "second", name: "演示实盘", mode: "live", background: true, running: true, manuallyPaused: true, available: true },
        { id: "third", name: "演示模拟", mode: "demo", background: true, running: false, available: false },
      ] : [])] });
    if (p.endsWith("/klines")) return send(req.url().includes("endTime") ? [] : candles());
    return send([]);
  });
  const btn = name => page.getByRole("button", { name, exact: true });
  const click = name => btn(name).click();
  const wait = text => page.getByText(text, { exact: false }).first().waitFor();
  const shots = process.env.BT_RISK_SHOTS;
  async function checkSquareCorners() {
    const rounded = await page.locator("body *").evaluateAll(elements =>
      elements.filter(el => getComputedStyle(el).borderRadius !== "0px")
        .slice(0, 8).map(el => [el.tagName, el.getAttribute("class"), getComputedStyle(el).borderRadius]));
    assert.deepEqual(rounded, [], "Terminal surfaces must have square corners");
  }
  async function checkTerminalStyle() {
    const style = await page.evaluate(() => {
      const css = selector => getComputedStyle(document.querySelector(selector));
      const market = css('[aria-label="市场切换"] [aria-pressed="true"]');
      return {
        font: css(".terminal-top").fontFamily.split(",")[0],
        brand: css(".terminal-brand b").fontSize,
        nav: css(".terminal-nav button").fontSize,
        market: [market.fontSize, market.fontWeight, market.backgroundColor, market.color],
        heading: [css(".cc-title h1").fontSize, css(".cc-title h1").fontWeight],
        surface: [css(".cc-hero").backgroundImage, css(".cc-headline").backgroundColor],
        selected: css(".cc-nav [aria-pressed=true]").borderTopColor,
      };
    });
    assert.deepEqual(style, {
      font: "Inter", brand: "13px", nav: "11px",
      market: ["11px", "700", "rgb(240, 185, 11)", "rgb(0, 0, 0)"],
      heading: ["17px", "600"], surface: ["none", "rgb(26, 30, 36)"],
      selected: "rgb(240, 185, 11)",
    });
  }
  async function capture(id, selector) {
    if (!shots) return;
    await page.mouse.move(0, 0);
    await page.evaluate(() => document.fonts.ready);
    const target = selector ? page.locator(selector) : page;
    await target.screenshot({ path: path.join(shots, id + ".jpg"), quality: 94, animations: "disabled" });
  }
  const limit = page.locator("#setting-dailyLossLimitUsdt");
  async function review() {
    await click("核对并保存");
    await page.getByRole("dialog", { name: "核对变更" }).waitFor();
  }
  async function checkModal() {
    const dialog = page.locator("dialog:modal:not(.control-workspace)");
    await dialog.waitFor();
    await checkSquareCorners();
    const box = await dialog.boundingBox();
    assert(box.x >= -1 && box.x + box.width <= 321 && box.y >= -1 && box.y + box.height <= 901, JSON.stringify(box));
    assert(await dialog.evaluate(el => el.scrollWidth <= el.clientWidth + 1));
  }
  async function createBasicStrategy(library) {
    await library.getByRole("button", { name: "新建", exact: true }).click();
    const picker = page.getByRole("dialog", { name: "新建策略", exact: true });
    assert(await picker.evaluate(el => el.scrollWidth <= el.clientWidth + 1));
    await picker.getByRole("button", { name: "基础策略", exact: true }).click();
    await picker.waitFor({ state: "hidden" });
    await library.getByRole("button", { name: "创建策略", exact: true }).waitFor();
  }
  async function checkHeaderWindows() {
    const nav = page.locator(".terminal-nav");
    assert.equal(await nav.locator('button[aria-haspopup="dialog"]').count(), 4);
    const canvas = await page.locator("main canvas").first().elementHandle();
    const chart = await canvas.boundingBox();
    const main = page.locator("main");
    const home = page.url();
    const tf = () => page.evaluate(() => localStorage.getItem("bt-chart-tf"));
    const originalTf = await tf();
    for (const label of ["交易", "策略库", "风控中心", "设置"]) {
      const trigger = nav.getByRole("button", { name: label, exact: true });
      await trigger.click();
      const modal = page.getByRole("dialog", { name: label === "交易" ? /^交易中心/ : label, exact: label !== "交易" });
      await modal.waitFor();
      assert.equal(await nav.locator('button[aria-expanded="true"]').count(), 1);
      assert(await modal.evaluate(el => el.matches("dialog:modal") && el.contains(document.activeElement)));
      const box = await modal.boundingBox();
      const { width, height } = page.viewportSize();
      assert(box.x > 0 && box.y > 0 && Math.abs(box.x * 2 + box.width - width) < 3 &&
        Math.abs(box.y * 2 + box.height - height) < 3, JSON.stringify({ label, box }));
      assert.equal(page.url(), home);
      assert(await main.isVisible());
      assert.deepEqual(await canvas.boundingBox(), chart);
      await page.keyboard.press("1");
      assert.equal(await tf(), originalTf, "modal keystroke changed the chart timeframe");
      if (label === "策略库") {
        await modal.getByRole("button", { name: "回测记录" }).click();
        await page.getByRole("dialog", { name: "回测记录" }).waitFor();
        await page.keyboard.press("Escape");
        await page.getByRole("dialog", { name: "回测记录" }).waitFor({ state: "hidden" });
        await createBasicStrategy(modal);
        await page.mouse.click(3, 3);
        assert(await modal.isVisible(), "clicking outside must not discard a strategy draft");
        await capture("library-window");
        await modal.getByRole("button", { name: "关闭策略库" }).click();
      } else if (label === "设置") {
        await page.locator("#setting-maxSymbols").waitFor();
        await capture("settings-window");
        await page.mouse.click(3, 3);
      } else {
        if (label === "交易") {
          await modal.getByLabel("刷新账本").waitFor();
          await capture("trade-window");
        }
        await page.keyboard.press("Escape");
      }
      await modal.waitFor({ state: "hidden" });
      assert.equal(await nav.locator('button[aria-expanded="true"]').count(), 0);
      assert(await trigger.evaluate(el => el === document.activeElement), "focus did not return to " + label);
      assert(await canvas.evaluate(el => el.isConnected));
    }
  }
  async function dimensions(width) {
    await page.setViewportSize({ width, height: 900 });
    const issues = await page.evaluate(() => {
      const elements = document.querySelectorAll("header.terminal-header, .terminal-top, .terminal-tools, .terminal-layout, .cc-title, .cc-body, .control-workspace");
      const bad = [...elements].filter(el => el.scrollWidth > el.clientWidth + 1)
        .map(el => [el.className, el.scrollWidth, el.clientWidth]);
      for (const el of document.querySelectorAll(".terminal-emergency button, .terminal-nav button, .terminal-name .terminal-mode, footer")) {
        const r = el.getBoundingClientRect();
        if (r.left < -1 || r.right > innerWidth + 1 || r.bottom > innerHeight + 1 || !r.height) bad.push([el.innerText, r.toJSON()]);
      }
      return bad;
    });
    assert.deepEqual(issues, [], "overflow at " + width + ": " + JSON.stringify(issues));
  }
  try {
    await page.goto("http://127.0.0.1/");
    await wait("BTC/USDT");
    await page.locator("main canvas").first().waitFor();
    await page.waitForFunction(() => document.querySelectorAll("main canvas").length > 3);
    await checkSquareCorners();
    await capture("home-real");
    await wait("等待均线确认");
    await wait("量比 6.2 ≥ 5 倍");
    await click("实时异动 (1)");
    await capture("radar-active", "[data-radar-panel]");
    await click("调整量价齐升");
    const radarRatio = page.locator("#setting-alertVolumeRatio");
    await radarRatio.waitFor();
    assert.equal(await radarRatio.inputValue(), "5");
    await capture("radar-settings", ".cc-layout");
    await dimensions(320);
    await capture("radar-narrow");
    await dimensions(1440);
    await click("关闭设置");
    await click("历史");
    await wait("量比 6.2 ≥ 4 倍");
    await wait("旧记录未保存触发阈值");
    await wait("价差异动 · 快照");
    await click("调整1 分钟急涨");
    assert.equal(await page.locator("#setting-riseWindowSec").inputValue(), "60");
    await click("关闭设置");
    await click("实时异动 (1)");
    await click("全表");
    await wait("上次信号 · 测试策略");
    await page.locator("table").getByRole("button", { name: "调整1 分钟急涨" }).click();
    await page.locator("#setting-riseWindowSec").waitFor();
    await click("关闭设置");
    await click("紧凑");
    assert.equal(writes.length, 0);
    await click("U本位");
    await wait("所有运行账户的策略扫描");
    await click("取消");
    await checkHeaderWindows();
    await click("风控中心");
    await wait("当前未限制开仓");
    await btn("调整距峰值回撤").waitFor();
    await checkSquareCorners();
    await checkTerminalStyle();
    await capture("overview-real");
    await click("关闭风控中心");
    await require("./control_ui.cjs")({ page, click, btn, wait, capture, checkSquareCorners, dimensions, revision });
    await require("./notifications_ui.cjs")({ page, click, btn, wait, capture, checkSquareCorners, dimensions, revision });
    await click("设置");
    await click("操作授权");
    await btn("解锁本页").waitFor();
    await capture("token-real", ".cc-box");
    await click("关闭设置");
    await click("风控中心");
    await click("调整当日亏损");
    await limit.waitFor();
    assert(await limit.evaluate(el => el === document.activeElement));
    await capture("limits-real", ".cc-layout");
    await limit.fill("");
    assert(await btn("核对并保存").isDisabled());
    await limit.fill("4");
    assert(await page.locator(".market-switch button[disabled]").count() > 0);
    await click("手动仓保护");
    await page.locator("#setting-stopLossPct").fill("3");
    await page.keyboard.press("Escape");
    await page.getByRole("dialog", { name: "还有未保存的修改" }).waitFor();
    await click("取消");
    await review();
    await wait("5 → 4");
    await wait("4 → 3");
    await capture("review-real");
    assert.equal(writes.length, 0);
    await click("保存并热更新");
    await wait("当前账户风控与执行设置已保存");
    await click("委托执行");
    await page.locator("#setting-orderType").selectOption("LIMIT_IOC");
    await page.locator("#setting-maxSlippageBps").fill("0");
    assert(await btn("核对并保存").isDisabled());
    await click("放弃修改");
    assert.equal(writes[0].headers["if-match"], '"view-1"');
    assert.deepEqual(cfg, { ...initial, risk: { ...initial.risk, dailyLossLimitUsdt: 4, stopLossPct: 3 } });
    await click("关闭风控中心");
    await click("设置");
    assert.equal(await btn("风险限额").count(), 0);
    await checkSquareCorners();
    await capture("market-real", ".cc-body");
    await page.locator("#setting-maxSymbols").fill("30");
    await review();
    await wait("所有账户共用");
    await click("保存并热更新");
    await wait("共享行情设置已保存");
    assert.equal(writes[1].headers["if-match"], '"view-2"');
    assert.deepEqual(cfg.risk, writes[0].body.risk);
    assert.deepEqual(cfg.market, { ...initial.market, maxSymbols: 30 });
    await click("关闭设置");
    await click("风控中心");
    await click("风险限额");
    await limit.fill("3");
    conflict = true;
    await review();
    await click("保存并热更新");
    await wait("当前草稿已保留");
    await wait("版本冲突");
    await wait("当前值 9");
    assert.equal(await limit.inputValue(), "3");
    assert(await btn("核对并保存").isDisabled());
    await click("放弃草稿并重读");
    await page.waitForFunction(() => document.querySelector("#setting-dailyLossLimitUsdt")?.value === "9");
    assert.equal(writes.length, 3);
    conflict = false;
    needsToken = true;
    await click("关闭风控中心");
    await click("设置");
    await click("异动雷达");
    await click("量价齐升");
    const spike = page.locator("#setting-alertVolumeRatio");
    await spike.fill("61");
    await wait("量比最高为 60 倍");
    await spike.fill("7");
    await page.locator("#setting-volumeMinRisePct").fill("1.2");
    await page.locator("#setting-volumeCooldownSec").fill("300");
    await page.getByRole("switch", {name:"价格急涨", exact:true}).click();
    const master = page.getByRole("switch", { name: "异动雷达总开关" });
    await master.click();
    await master.click();
    assert.equal(await page.getByRole("switch", {name:"价格急涨", exact:true}).getAttribute("aria-checked"), "false");
    await review();
    await click("保存并热更新");
    await click("前往操作授权");
    await page.getByLabel("控制口令").fill("fixture-only");
    await click("解锁本页");
    await btn("锁定本页").waitFor();
    await click("返回草稿");
    assert.equal(await spike.inputValue(), "7");
    assert.equal(writes.length, 4);
    await review();
    await click("保存并热更新");
    await wait("共享行情设置已保存");
    assert.equal(cfg.scanner.alertVolumeRatio, 7);
    assert.equal(cfg.scanner.alertChange1mPct, 3);
    assert.deepEqual(cfg.scanner.radar, { ...initial.scanner.radar, riseEnabled: false, volumeMinRisePct: 1.2, volumeCooldownSec: 300 });
    assert.equal(cfg.risk.dailyLossLimitUsdt, 9);
    assert.equal(writes.length, 5);
    await click("关闭设置");
    await click("暂停开仓");
    await click("确认暂停开仓");
    await wait("禁止新增风险");
    await capture("pause-real", ".cc-hero");
    assert.deepEqual(writes.at(-1).body, { halted: true, mode: "paper" });
    await click("核对后恢复");
    offline = true;
    await wait("数据已过期");
    assert(await btn("确认恢复开仓").isDisabled());
    await click("取消");
    delayed = true;
    offline = false;
    await page.getByText(/读取失败/).first().waitFor({ state: "hidden" });
    assert(await btn("核对后恢复").isDisabled());
    delayed = false;
    await click("核对后恢复");
    await click("确认恢复开仓");
    await wait("已解除人工暂停");
    assert.deepEqual(writes.at(-1).body, { halted: false, mode: "paper" });
    for (exit of ["partial", "storage", "timeout", "full"]) {
      const count = writes.length;
      await page.locator(".cc-shortcuts").getByRole("button", { name: "紧急全平" }).click();
      await page.getByRole("dialog", { name: "紧急全平" }).getByText(/本地练习/).waitFor();
      await click("确认紧急全平");
      await wait({ partial: "剩余 1 仓，未决 1 单", storage: "账本保存失败", timeout: "不要重复提交", full: "完整平仓 1 笔，剩余 0 仓" }[exit]);
      if (exit === "storage") {
        await wait("完整平仓 0 笔，剩余 1 仓，未决 1 单");
        await wait("紧急退出停开 · 需核对后恢复");
        await btn("核对原委托 ↗").waitFor();
        assert(await btn("核对后恢复").isDisabled());
        await capture("partial-real");
      }
      assert.equal(writes.length, count + 1);
      assert.deepEqual(writes.at(-1).body, { mode: "paper" });
      await click("关闭回执");
    }
    for (const w of writes) assert.equal(w.headers["x-account-revision"], revision);
    await click("关闭风控中心");
    needsToken = false;
    await subscriptions.check({ page, click, wait, capture, checkSquareCorners, dimensions, review, getConfig: () => cfg, writes });
    await click("设置");
    await click("界面外观");
    for (const [theme, background] of [["Midnight 蓝灰", "rgb(16, 22, 38)"], ["Graphite 暖灰", "rgb(23, 20, 18)"]]) {
      await click(theme);
      for (const el of [".terminal-header", ".cc-shell"]) {
        assert.equal(await page.locator(el).evaluate(e => getComputedStyle(e).backgroundColor), background);
      }
    }
    await click("Light 浅色");
    await click("强调色 蓝");
    await checkSquareCorners();
    // Changing the accent can cancel the preceding theme transition. Check
    // the final colors on both controls even if that animation was replaced.
    await page.waitForFunction(() => {
      const active = document.querySelectorAll('[aria-label="市场切换"] [aria-pressed=true], [aria-label="界面缩放"] [aria-pressed=true]');
      return active.length === 2 && [...active].every(el => getComputedStyle(el).backgroundColor === "rgb(77, 163, 255)");
    });
    await capture("appearance-light");
    await click("Obsidian 黑金");
    await click("强调色 金");
    await page.getByText("110%", { exact: true }).click();
    assert.equal(await page.evaluate(() => localStorage.getItem("bt-ui-scale")), "110");
    name = "测试超长账户名称".repeat(7);
    background = true;
    await page.reload();
    await click("风控中心");
    await wait("后台异常 1");
    await page.getByRole("heading", { name: "紧急退出停开", exact: true }).waitFor();
    await checkSquareCorners();
    for (const width of [1680, 1440, 1366, 1280, 1120, 1024, 910, 820, 768, 650, 480, 390, 360, 320]) {
      await dimensions(width);
      if (width === 390 || width === 320) await capture("mobile-real-" + width);
    }
    await click("风险限额");
    await limit.waitFor();
    await dimensions(320);
    await limit.fill("2");
    await review();
    await checkModal();
    await page.keyboard.press("Escape");
    assert.equal(await limit.inputValue(), "2");
    await page.locator(".cc-shortcuts").getByRole("button", { name: "紧急全平" }).click();
    await checkModal();
    await click("取消");
    await page.locator(".cc-title").getByRole("button", { name: "账户管理" }).click();
    await wait("请先保存或放弃设置草稿");
    await checkModal();
    await page.keyboard.press("Escape");
    assert.equal(await limit.inputValue(), "2");
    await click("放弃修改");
    await click("关闭风控中心");
    await click("设置");
    await wait("后台实盘 1");
    await page.locator("#setting-maxSymbols").waitFor();
    await dimensions(320);
    await click("关闭设置");
    for (const label of ["交易", "策略库"]) {
      await page.locator(".terminal-nav").getByRole("button", { name: label, exact: true }).click();
      const modal = page.locator("dialog:modal");
      await modal.waitFor();
      if (label === "交易") await modal.getByLabel("刷新账本").waitFor();
      else await createBasicStrategy(modal);
      await capture(label === "交易" ? "trade-mobile" : "library-mobile");
      await checkModal();
      const close = modal.getByRole("button", { name: label === "交易" ? /^关闭交易中心/ : "关闭策略库" });
      const bounds = await close.boundingBox();
      assert(bounds.width > 18 && bounds.x + bounds.width <= 320, JSON.stringify({ label, bounds }));
      await close.click();
    }
    pairMode = "live";
    await page.goto("http://127.0.0.1/?pair#risk");
    await wait("未载入存量退出账本");
    await page.locator(".cc-shortcuts").getByRole("button", { name: "存量退出管理" }).waitFor();
    assert.equal(await btn("紧急全平").count(), 0);
    assert.deepEqual(errors, []);
    console.log("Risk and shared settings, conflicts, emergency receipts, stale snapshots, exit-only routing and 110% layout passed.");
  } catch (err) {
    await capture("failure-real");
    console.error((await page.locator("body").innerText()).slice(0, 490));
    throw err;
  } finally {
    await browser.close();
  }
}
main().catch(e => { console.error(e); process.exitCode = 1; });
