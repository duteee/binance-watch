// Run against frontend/dist with Playwright. All HTTP and WebSocket traffic ends here.
const { chromium } = require("playwright");
const assert = require("node:assert/strict");
const path = require("node:path");
const dist = path.resolve(__dirname, "../dist");
const revision = "watch-paper";
const windows = [60, 300, 900, 3600, 14400, 86400];
const bases = Object.entries({
  BANANA: 8.421, STRK: .08621, ROSE: .02794, WLFI: .1282, OPEN: .3127, ETHFI: .8462,
  "1000RATS": .04327, FET: .3316, ONT: .1295, PENGU: .009452, BTC: 67492.53, ETH: 3140.45,
  BNB: 616.02, LINK: 14.27, XRP: .62, SUI: 2.07, DOGE: .154, LTC: 75.31, SOL: 161.32,
  AVAX: 29.74, NEAR: 3.412, PEPE: .00000682, TRX: .1976, ADA: .361, TON: 4.57,
  AAVE: 143.62, BCH: 482.1, XLM: .3218, ARB: .5814, WIF: 1.441, ETHW: 1.24, UNI: 4.12,
});
const start = Date.now() - 12000;
function snapshot(n) {
  const ts = new Date(start + n * 500).toISOString();
  const symbols = Array.from({ length: 776 }, (_, i) => {
    const [code, base] = bases[i] ?? ["ALT" + i, (1 + i % 31) * 10 ** (i % 7 - 5)];
    const price = base * (1 + .003 * Math.sin(i + n * .39) + .001 * Math.cos(i * 7 + n * 1.7) + n * .00021 * Math.cos(i));
    const change1mPct = i === 1 ? 3.37 : .53 * Math.cos(i * 1.41);
    const change5mPct = 1.61 * Math.sin(i * .93), change15mPct = 2.83 * Math.cos(i * .41);
    const change24hPct = i === 775 ? -29.32 : i < bases.length ? 24.36 * Math.exp(-i * .061) : 2.45 * Math.sin(i);
    const hour = ({ ETH: n === 24 ? 8.53 : -2.5, ETHFI: .73, ETHW: 3.71 })[code] ?? 3.9 * Math.sin(i * .72);
    const pct = [change1mPct, change5mPct, change15mPct, hour, 5.72 * Math.cos(i * .25), change24hPct];
    const volumeRatio = i === 1 ? 6.23 : .37 + i * 137 % 390 / 100, spreadPct = .008 + (i % 6) * .013;
    return { symbol: code + "USDT", price, tickSize: 10 ** Math.min(-2, Math.floor(Math.log10(base)) - 4),
      changes: windows.map((windowSec, j) => ({ windowSec, pct: pct[j] })), change1mPct, change5mPct, change15mPct, change24hPct,
      volume1m: 5500, volumeRatio, spreadPct, quoteVolume24h: 3241900000 / (1 + i * 19 % 347),
      volatilityWindowSec: 86400, volatilityPct: i === 3 ? 45.91 : Math.abs(change24hPct) + 1.13 + (i * 83 % 924) / 100,
      ts, hasPosition: i === 2 || i === 10, inCooldown: i === 7, cooldownRemainSec: i === 7 ? 94 : 0,
      radar: i === 1 ? { ts, tags: ["1m急涨", "量价齐升"], change1mPct, change5mPct, volumeRatio, spreadPct } : undefined };
  });
  const positions = symbols.filter(s => s.hasPosition).map(s => ({ symbol: s.symbol, universe: "futures", side: "LONG",
    entryPrice: s.price / 1.01, currentPrice: s.price, qty: 100 / s.price, unrealizedPnlPct: 1, unrealizedPnlUsdt: .99, entryTs: ts }));
  const status = { accountId: "paper", accountName: "本地模拟", accountRevision: revision, execMode: "paper", multiMarket: true,
    running: true, feedMode: "fixture", feedStatus: "connected", weightLimitPerMin: 1200, weightPerMin: 32,
    balanceUsdt: 10025.36, equityUsdt: 10027.34, dailyPnlUsdt: 13.72, dailyLossLimitUsdt: 500,
    openPositions: positions.length, activeStrategies: 0, monitoredSymbols: symbols.length, lastTickAgeMs: 40 + n,
    configVersion: 1, universe: "futures", ts, halted: false };
  return { status, symbols, positions };
}

async function run(page) {
  let socket, frame = snapshot(0);
  const errors = [];
  const endpoints = {
    "/api/accounts": { activeId: "paper", revision, accounts: [{ id: "paper", name: "本地模拟", mode: "paper", running: true, available: true }] },
    "/api/config": { risk: { capitalUsdt: 10000, maxOrderUsdt: 1000, maxOpenPositions: 3, dailyLossLimitUsdt: 500 },
      execution: { mode: "paper", orderType: "MARKET" }, market: { universe: "futures", includeSymbols: [], excludeSymbols: [] },
      scanner: { changeWindowsSec: windows, volatilityWindowSec: 86400, radar: { enabled: true } } },
    "/api/radar": { universe: "futures", storageError: false, events: [] }, "/api/pairs/worker": {},
  };
  const push = (n, update) => {
    frame = snapshot(n);
    update?.(frame);
    socket.send(JSON.stringify({ type: "snapshot", data: frame }));
  };
  page.on("pageerror", e => errors.push(e.message));
  await page.context().routeWebSocket("**/*", ws => { socket = ws; push(0); });
  await page.context().route("**/*", route => {
    const req = route.request(), url = new URL(req.url()), p = url.pathname;
    if (url.origin !== "http://127.0.0.1" || req.method() !== "GET") {
      errors.push(req.method() + " " + req.url());
      return route.abort();
    }
    if (p === "/") return route.fulfill({ path: path.join(dist, "index.html") });
    if (p.startsWith("/assets/")) return route.fulfill({ path: path.join(dist, "assets", path.basename(p)) });
    const json = p === "/api/snapshot" ? frame : p === "/api/status" ? frame.status : endpoints[p] ?? [];
    return route.fulfill({ json, headers: { "X-Account-Revision": revision, ETag: '"watch-1"' } });
  });
  await page.addInitScript(() => {
    localStorage.setItem("bt-ui-theme", "midnight");
    const children = ["watchlist", "chart"].map(id => ({ kind: "leaf", id, tabs: [id], active: id }));
    localStorage.setItem("bt-dock-v2", JSON.stringify({ maximizedLeaf: "watchlist", watchlistMode: "full",
      tree: { kind: "split", id: "root", dir: "row", sizes: [.46, .54], children } }));
  });

  const dock = page.locator('[data-dock-leaf="watchlist"]'), watch = dock.getByTestId("market-watch");
  const splitter = page.locator('[data-dock-workspace] [role="separator"][aria-orientation="vertical"]').first();
  const rows = watch.locator("[data-symbol]"), sort = watch.getByTestId("watch-sort");
  const search = watch.getByLabel("搜索交易对", { exact: true });
  const click = name => watch.getByRole("button", { name, exact: true }).click();
  const tick = n => page.locator("footer").getByText((40 + n) + "ms", { exact: true }).waitFor();
  const order = () => rows.evaluateAll(els => els.slice(0, 6).map(el => el.dataset.symbol));
  async function checkRank(key, direction) {
    const sorted = [...frame.symbols].sort((a, b) => direction * (a[key] - b[key]));
    assert.deepEqual(await order(), sorted.slice(0, 6).map(s => s.symbol), key + " " + direction);
  }
  async function capture(name) {
    await page.mouse.move(0, 0);
    await page.evaluate(() => document.fonts.ready);
    const overflow = await watch.evaluate(root => [root, ...root.querySelectorAll("*")].filter(el =>
      el.scrollWidth > el.clientWidth + 1 && (el === root || /auto|scroll/.test(getComputedStyle(el).overflowX))).map(el => el.className));
    assert.deepEqual(overflow, [], name + " horizontal overflow");
    if (process.env.BT_REVIEW_SHOTS) await dock.screenshot({
      path: path.join(process.env.BT_REVIEW_SHOTS, "watchlist-" + name + ".png"), animations: "disabled" });
  }

  await page.goto("http://127.0.0.1/");
  await page.locator("footer").getByText("页面已连接").waitFor();
  await tick(0);
  for (let i = 1; i < 24; i++) push(i);
  await tick(23);
  await rows.first().locator("polyline[points]").first().waitFor();
  for (const [column, value] of [["chg:86400", 24.36], ["volatilityPct", 25.49]]) {
    const cell = rows.first().locator('[data-column="' + column + '"]');
    await cell.waitFor();
    assert.equal(parseFloat(await cell.innerText()), value, column);
  }
  await checkRank("change24hPct", -1);
  await capture("wide");
  await watch.getByTestId("sort-change").click();
  await checkRank("change24hPct", 1);
  for (const direction of [-1, 1]) {
    await watch.getByTestId("sort-volatility").click();
    await checkRank("volatilityPct", direction);
  }
  await dock.getByTitle("还原", { exact: true }).click();
  await splitter.waitFor();
  await sort.selectOption("chg:3600");
  await search.fill("eth");
  const expected = ["ETHWUSDT", "ETHFIUSDT", "ETHUSDT"];
  assert.deepEqual(await order(), expected);
  await click("冻结");
  await click("紧凑");
  assert.equal(await search.inputValue(), "eth");
  assert.deepEqual(await order(), expected);
  const displayed = () => rows.evaluateAll(els => els.map(el => [el.innerText, el.querySelector("polyline")?.getAttribute("points")]));
  const frozen = await displayed();
  push(24);
  await tick(24);
  assert.deepEqual(await displayed(), frozen);
  await click("全表");
  assert.equal(await sort.inputValue(), "chg:3600");
  assert.deepEqual(await order(), expected);
  await click("恢复实时");
  assert.deepEqual(await order(), ["ETHUSDT", "ETHWUSDT", "ETHFIUSDT"]);
  await rows.first().click();
  await page.locator('[data-dock-leaf="chart"]').getByText("ETH/USDT", { exact: true }).waitFor();
  await search.clear();
  await sort.selectOption("chg:86400");
  await search.blur();
  await capture("docked");
  const view = watch.locator("table").locator("..");
  assert(await rows.count() < 100, "large lists should mount the visible slice only");
  await view.evaluate(el => { el.scrollTop = el.scrollHeight; });
  await watch.locator('[data-symbol="ALT775USDT"]').waitFor();
  await watch.getByTestId("sort-volatility").click();
  await checkRank("volatilityPct", -1);
  assert.equal(await view.evaluate(el => el.scrollTop), 0);
  await capture("volatility");
  await click("WLFI/USDT 行情详情");
  await watch.getByLabel("关闭行情详情").waitFor();
  await capture("detail");
  await click("关闭行情详情");
  await watch.getByTestId("sort-change").click();
  await click("紧凑");
  await capture("dense");
  const divider = await splitter.boundingBox();
  await page.mouse.move(divider.x + 3, divider.y + 20);
  await page.mouse.down();
  await page.mouse.move(254, divider.y + 20);
  await page.mouse.up();
  assert((await dock.boundingBox()).width < 270);
  await checkRank("change24hPct", -1);
  await capture("compact");
  await page.keyboard.press("/");
  assert(await search.evaluate(el => document.activeElement === el));
  await search.fill("banana/usdt");
  assert.deepEqual(await order(), ["BANANAUSDT"]);
  await dock.getByTitle("最大化", { exact: true }).click();
  await click("全表");
  await search.fill("banana");
  await click("冻结");
  push(25, data => { data.symbols[0].exitOnly = true; });
  await tick(25);
  assert(await rows.first().getByRole("button", { name: "仅退出" }).isDisabled());
  await click("恢复实时");
  push(26, data => { data.status.multiMarket = false; });
  await tick(26);
  await click("手动做多");
  await page.getByRole("dialog", { name: "手动做多确认" }).waitFor();
  push(27, data => { data.status.multiMarket = false; data.status.halted = true; });
  await tick(27);
  await page.getByRole("dialog", { name: "手动做多确认" }).waitFor({ state: "hidden" });
  assert(await rows.first().getByRole("button", { name: "手动做多" }).isDisabled());
  assert.deepEqual(errors, []);
  console.log("Watchlist regression passed: 776 symbols, signed sort, frozen snapshots, search, mode switches, chart selection and panel widths.");
}

(async () => {
  const browser = await chromium.launch({ headless: true, executablePath: process.env.BT_HEADLESS_CHROME });
  try {
    const page = await browser.newPage({ viewport: { width: 1600, height: 1024 }, locale: "zh-CN", colorScheme: "dark", serviceWorkers: "block" });
    page.setDefaultTimeout(12000);
    await run(page);
  } finally { await browser.close(); }
})().catch(e => { console.error(e); process.exitCode = 1; });
