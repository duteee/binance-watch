// Run against frontend/dist with Playwright. HTTP and WebSocket traffic stays in this fixture.
const { chromium } = require("playwright");
const assert = require("node:assert/strict");
const path = require("node:path");
const dist = path.resolve(__dirname, "../dist");
const revision = "ledger-paper";
const now = () => new Date().toISOString();
const epoch = Math.floor(Date.now() / 900000) * 900;
const prices = { BTC: 67492.53, ETH: 3140.45, BNB: 616.02, LINK: 14.27, XRP: .62, SUI: 2.07, DOGE: .154, LTC: 75.31, SOL: 161.32, AVAX: 29.74 };

function price(code, ts) {
  const t = ts - epoch;
  return prices[code] * (1 + .018 * Math.sin(t * .66 / 3600) + .006 * Math.sin(t * .87 / 1050)
    + .002 * Math.sin(t / 135) + .0007 * Math.sin(t / 40));
}

function candles(code, params) {
  if (code === "AVAX") return [];
  const [, count, unit] = /^(\d+)([mhdw])$/.exec(params.get("interval"));
  const step = Number(count) * { m: 60, h: 3600, d: 86400, w: 604800 }[unit];
  const end = Math.min(Date.now(), Number(params.get("endTime")) || Date.now());
  const last = Math.floor(end / 1000 / step) * step;
  const length = Number(params.get("limit"));
  return Array.from({ length }, (_, i) => {
    const ts = last + (i + 1 - length) * step;
    const open = price(code, ts), close = price(code, ts + step);
    return { ts, open, close, high: Math.max(open, close) * 1.002, low: Math.min(open, close) * .998,
      volume: 450 + 275 * Math.sin(ts / 1250) + (ts / step % 7) * 45 };
  });
}

function trade(id, code, side, minutesAgo, duration, strategyName) {
  const exit = epoch - minutesAgo * 60, entry = exit - duration * 60;
  const entryPrice = price(code, entry), exitPrice = price(code, exit);
  const qty = Number((870 / entryPrice).toPrecision(4)), entryNotionalUsdt = entryPrice * qty;
  const grossPnlUsdt = (exitPrice - entryPrice) * qty * (side === "LONG" ? 1 : -1);
  const feesUsdt = (exitPrice + entryPrice) * qty * .0004, netPnlUsdt = grossPnlUsdt - feesUsdt;
  const pnlPct = netPnlUsdt / entryNotionalUsdt * 100;
  const metrics = (close, rsi14, volumeRatio) => ({ close, ma5: close * .999, ma10: close * .996, ma20: close * .993,
    rsi14, atr14: close * .006, change1mPct: .15, change5mPct: .38, volumeRatio, spreadPct: .013, volatilityPct: 1.75, barVol12Pct: 2.6 });
  return { id, symbol: code + "USDT", side, mode: "paper", universe: "futures", strategyName, strategyVersion: 3,
    qty, entryNotionalUsdt, entryPrice, exitPrice, holdSec: duration * 60,
    entryTs: new Date(entry * 1000).toISOString(), exitTs: new Date(exit * 1000).toISOString(),
    grossPnlUsdt, feesUsdt, netPnlUsdt, pnlPct, mfePct: Math.max(0, pnlPct) + .52, maePct: Math.min(0, pnlPct) - .34,
    entryReason: side === "LONG" ? "放量突破前高，均线趋势确认" : "冲高回落，跌破短期均线", exitReason: pnlPct > 0 ? "trailing" : "stopLoss",
    entryMetrics: metrics(entryPrice, 56.2, 2.86), exitMetrics: metrics(exitPrice, 71.4, 1.36) };
}

const trades = [
  { ...trade(108, "ETH", "LONG", 22, 135, "量价突破 · 趋势跟随"), strategyId: "trend-perp", excursionSource: "klines" },
  trade(107, "BTC", "SHORT", 191, 109, "高位回落"),
  { ...trade(106, "BNB", "LONG", 310, 72, "均线交叉"), mfePct: 0, maePct: 0, excursionSource: "tracked" },
  trade(105, "ETH", "SHORT", 30 * 1440, 159, "高位回落"),
  trade(104, "SOL", "LONG", 90 * 1440, 272, "回踩确认 · 二次放量"),
  trade(103, "AVAX", "SHORT", 130000, 223, "高位回落"),
  { ...trade(102, "LINK", "LONG", 131000, 228, "均线交叉"), universe: undefined },
  { ...trade(101, "LTC", "LONG", 131280, 194, "放量突破"), universe: "spot" },
  { ...trade(100, "XRP", "SHORT", 131300.1, .5, "分钟内开平仓"), mfePct: 0, maePct: 0 },
];

async function run(page) {
  const symbols = Object.keys(prices).filter(code => !["SOL", "AVAX"].includes(code)).map((code, i) => ({
    symbol: code + "USDT", price: prices[code], tickSize: i < 4 ? .01 : .001, change1mPct: (i % 3 - .75) * .25,
    change5mPct: .8 - i * .14, change15mPct: (i % 4 - 1) * 1.3, change24hPct: (i % 7 - 3) * 1.4,
    volume1m: 5500, volumeRatio: .85 + i * .31, spreadPct: .01 + .012 * i, quoteVolume24h: 16420000 / (1 + i),
    volatilityPct: 2.57, hasPosition: false, ts: now(), inCooldown: false, cooldownRemainSec: 0,
  }));
  const status = { accountId: "paper", accountName: "本地模拟", accountRevision: revision, execMode: "paper", multiMarket: true,
    running: true, feedMode: "fixture", feedStatus: "connected", weightLimitPerMin: 1200, weightPerMin: 0,
    balanceUsdt: 10025.36, equityUsdt: 10025.36, dailyPnlUsdt: 13.72, dailyLossLimitUsdt: 500,
    openPositions: 0, activeStrategies: 0, monitoredSymbols: symbols.length, lastTickAgeMs: 40,
    configVersion: 1, universe: "futures", ts: now(), halted: false };
  const frame = { status, symbols, positions: [] };
  const endpoints = {
    "/api/status": status, "/api/snapshot": frame, "/api/trades": trades,
    "/api/signals": Array.from({ length: 72 }, (_, i) => ({
      id: 200 + i, ts: now(), type: ["动量突破", "突破回踩", "均线交叉", "放量反转", "动量突破"][i % 5],
      side: i % 3 ? "LONG" : "SHORT", symbol: trades[(i * i + i) % trades.length].symbol,
      price: 100, volumeRatio: 1.1, spreadPct: .01, reason: "均线突破",
    })),
    "/api/orders": trades.map((t, i) => ({ ...t, ts: t.entryTs, status: i === 1 ? "REJECTED" : "FILLED" })),
    "/api/accounts": { activeId: "paper", revision, accounts: [{ id: "paper", name: status.accountName, mode: "paper", running: true, available: true }] },
    "/api/config": { risk: { capitalUsdt: 10000, maxOrderUsdt: 1000, maxOpenPositions: 3, dailyLossLimitUsdt: 500 },
      execution: { mode: "paper", orderType: "MARKET" }, market: { universe: "futures", includeSymbols: [], excludeSymbols: [] },
      scanner: { changeWindowsSec: [60, 300, 900, 86400], radar: { enabled: false } } },
    "/api/radar": { universe: "futures", storageError: false, events: [] }, "/api/pairs/worker": {},
  };
  const errors = [], history = [];
  let socket;
  const snapshot = () => socket.send(JSON.stringify({ type: "snapshot", data: frame }));
  page.on("pageerror", e => errors.push(e.message));
  await page.context().routeWebSocket("**/*", ws => { socket = ws; snapshot(); });
  await page.context().route("**/*", route => {
    const req = route.request(), url = new URL(req.url()), p = url.pathname;
    if (url.origin !== "http://127.0.0.1" || req.method() !== "GET") {
      errors.push(req.method() + " " + req.url());
      return route.abort();
    }
    if (p === "/") return route.fulfill({ path: path.join(dist, "index.html") });
    if (p.startsWith("/assets/")) return route.fulfill({ path: path.join(dist, "assets", path.basename(p)) });
    const send = json => route.fulfill({ json, headers: { "X-Account-Revision": revision, ETag: '"view-1"' } });
    const match = p.match(/^\/api\/symbols\/(\w+)USDT\/klines$/);
    if (!match) return send(endpoints[p] ?? []);
    const rows = candles(match[1], url.searchParams);
    if (url.searchParams.has("endTime")) history.push({ code: match[1], start: rows[0]?.ts, end: Number(url.searchParams.get("endTime")) / 1000 });
    return send(rows);
  });

  // Verify what the chart actually paints, including reversed buy/sell order on shorts.
  await page.addInitScript(() => {
    localStorage.setItem("bt-ui-theme", "midnight");
    localStorage.setItem("bt-chart-tf", "15m");
    window.marks = {};
    const paint = CanvasRenderingContext2D.prototype.fillText;
    CanvasRenderingContext2D.prototype.fillText = function (label, x, y, ...rest) {
      if (/^[BS]\s/.test(label)) window.marks[label.replace(/\s/g, "")] = this.getTransform().transformPoint({ x, y }).x;
      return paint.call(this, label, x, y, ...rest);
    };
  });
  const capture = async name => {
    if (!process.env.BT_REVIEW_SHOTS) return;
    await page.mouse.move(0, 0);
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({ path: path.join(process.env.BT_REVIEW_SHOTS, name + ".png"), animations: "disabled" });
  };
  const review = page.getByTestId("trade-review");
  const clickTrade = id => page.getByTestId("review-trade-" + id).click();
  const chart = page.locator('[data-dock-leaf="p-big-chart"]');
  const btc = chart.getByText("BTC/USDT", { exact: true });
  const logs = page.locator('[data-dock-leaf="p-big-logs"]');
  async function checkMarkers(id) {
    const trade = trades.find(t => t.id === id);
    await page.evaluate(() => { window.marks = {}; });
    await clickTrade(id);
    await review.getByText(trade.symbol.replace("USDT", "/USDT"), { exact: true }).waitFor();
    await page.waitForFunction(long => long ? window.marks.B开多 < window.marks.S平多 : window.marks.S开空 < window.marks.B平空, trade.side === "LONG");
    assert(history.some(h => h.code + "USDT" === trade.symbol && h.start <= Date.parse(trade.entryTs) / 1000
      && h.end >= Date.parse(trade.exitTs) / 1000), "Historical request missed trade " + id);
  }

  await page.goto("http://127.0.0.1/");
  await btc.waitFor();
  await logs.getByTitle("最大化", { exact: true }).click();
  await page.getByTestId("expand-trade-108").click();
  const details = page.getByTestId("trade-details-108");
  await details.waitFor();
  assert.match(await details.innerText(), /RSI/);
  assert.match(await details.innerText(), /分钟补算/);
  assert.equal(await details.evaluate(el => getComputedStyle(el).fontSize), "11px");
  assert.equal(await review.count(), 0);
  await capture("ledger-wide");
  await page.getByTestId("expand-trade-108").click();
  await details.waitFor({ state: "hidden" });
  const filter = page.getByRole("button", { name: "按策略筛选" });
  const menu = page.getByRole("group", { name: "策略多选" });
  await filter.click();
  await menu.getByRole("checkbox", { name: "高位回落" }).check();
  await menu.getByRole("checkbox", { name: "均线交叉" }).check();
  assert.equal(await logs.locator('[data-testid^="review-trade-"]').count(), 5);
  await capture("ledger-filter");
  await page.keyboard.press("Escape");
  const search = page.getByRole("textbox", { name: "搜索复盘与日志" });
  await search.fill("BNB");
  assert.equal(await logs.locator('[data-testid^="review-trade-"]').count(), 1);
  await page.getByTestId("expand-trade-106").click();
  assert.match(await page.getByTestId("trade-details-106").innerText(), /持仓采样/);
  const [download] = await Promise.all([page.waitForEvent("download"), logs.getByTitle("导出复盘台账 CSV").click()]);
  const csv = require("node:fs").readFileSync(await download.path(), "utf8").trim().split("\n");
  assert.equal(csv.length, 2);
  assert.match(csv[1], /BNBUSDT.*持仓采样/);
  await search.fill("");
  await logs.getByRole("button", { name: "统计", exact: true }).click();
  const stats = logs.getByRole("region", { name: "复盘统计" });
  await stats.getByText("9 笔平仓").waitFor();
  const curve = stats.getByRole("slider", { name: "按平仓顺序查看累计净盈亏" });
  await curve.press("Home");
  assert.equal(await curve.inputValue(), "0");
  await stats.getByRole("button", { name: "回到最新" }).click();
  assert.equal(await curve.inputValue(), "9");
  await capture("ledger-stats");
  await logs.getByRole("button", { name: /复盘台账/ }).click();
  await filter.click();
  await menu.getByRole("button", { name: "全部策略" }).click();
  await page.keyboard.press("Escape");
  assert.equal(await logs.locator('[data-testid^="review-trade-"]').count(), 9);
  // The maximized ledger hides the chart. Review in a dialog without changing the saved layout or interval.
  await checkMarkers(107);
  const dialog = page.getByRole("dialog", { name: "台账复盘" });
  await dialog.getByRole("button", { name: "5m", exact: true }).click();
  await review.getByText(/ · 5m$/).waitFor();
  await page.keyboard.press("Escape");
  await dialog.waitFor({ state: "hidden" });
  assert.equal(await page.evaluate(() => localStorage.getItem("bt-chart-tf")), "15m");
  await logs.getByTitle("还原", { exact: true }).click();
  await btc.waitFor();

  await checkMarkers(108);
  await checkMarkers(105);
  await checkMarkers(104);
  symbols.push({ ...symbols[0], symbol: "ADAUSDT", price: .86, change1mPct: .74 });
  snapshot();
  await page.getByText("ADA/USDT", { exact: true }).waitFor();
  await review.getByText("SOL/USDT", { exact: true }).waitFor();
  await capture("ledger-chart");
  await page.getByRole("button", { name: "退出复盘" }).click();
  await review.waitFor({ state: "hidden" });
  await btc.waitFor();

  await clickTrade(103);
  await chart.getByRole("status").filter({ hasText: /缺少.*K 线/ }).waitFor();
  assert.equal(await review.getByRole("button", { name: "重新定位" }).count(), 0);
  await checkMarkers(102);
  await review.getByText(/未记录市场/).waitFor();
  await clickTrade(101);
  await chart.getByRole("status").filter({ hasText: /切换至现货/ }).waitFor();
  assert(!history.some(h => h.code === "LTC"), "Queried a spot trade on the futures market");
  await page.getByRole("button", { name: "退出复盘" }).click();
  await btc.waitFor();
  await page.setViewportSize({ width: 1060, height: 860 });
  await page.getByTestId("expand-trade-108").click();
  await details.waitFor();
  await capture("ledger-narrow");
  // A short opened and covered in one candle still has two distinct badges.
  await logs.getByTitle("最大化", { exact: true }).click();
  await page.setViewportSize({ width: 430, height: 840 });
  await filter.click();
  const rect = await menu.boundingBox();
  assert(rect.x >= 0 && rect.x + rect.width <= 430);
  await page.keyboard.press("Escape");
  await logs.getByRole("button", { name: "统计", exact: true }).click();
  await capture("ledger-stats-mobile");
  await logs.getByRole("button", { name: /复盘台账/ }).click();
  await page.getByTestId("expand-trade-100").click();
  const mobile = page.getByTestId("trade-details-100");
  assert.match(await mobile.innerText(), /未确认/);
  assert(await mobile.evaluate(el => el.scrollWidth <= el.clientWidth));
  await capture("ledger-mobile");
  await page.evaluate(() => { window.marks = {}; });
  await mobile.getByRole("button", { name: "查看买卖点" }).click();
  await dialog.waitFor();
  await page.waitForFunction(() => Number.isFinite(window.marks.S开空) && window.marks.S开空 === window.marks.B平空);
  await capture("ledger-same-bar");
  await page.keyboard.press("Escape");
  await mobile.waitFor();
  assert.deepEqual(errors, []);
  console.log("Ledger details, LONG/SHORT markers, historical snapshots, missing data and chart restoration passed.");
}

async function main() {
  const browser = await chromium.launch({ headless: true, executablePath: process.env.BT_HEADLESS_CHROME });
  try {
    const page = await browser.newPage({ viewport: { width: 1600, height: 1024 }, locale: "zh-CN", colorScheme: "dark", serviceWorkers: "block" });
    page.setDefaultTimeout(6000);
    await run(page);
  } finally {
    await browser.close();
  }
}
main().catch(e => { console.error(e); process.exitCode = 1; });
