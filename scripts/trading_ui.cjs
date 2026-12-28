// Opt-in integration test. Uses public Binance quotes, an isolated paper server,
// a temporary browser profile, and a built frontend. Never loads project secrets.
const { chromium } = require("playwright");
const { spawn } = require("node:child_process");
const fs = require("node:fs");
const path = require("node:path");
const os = require("node:os");
const net = require("node:net");
const assert = require("node:assert/strict");

async function main() {
  const socket = net.createServer();
  await new Promise((resolve) => socket.listen(0, "127.0.0.1", resolve));
  const addr = "127.0.0.1:" + socket.address().port;
  await new Promise((resolve) => socket.close(resolve));
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "bt-paper-test-"));
  const config = {
    server: { addr },
    market: { universe: "spot", includeSymbols: ["BTCUSDT"] },
    execution: { mode: "paper" },
    binance: { multiMarket: true, liveTrading: false, portfolioMargin: true },
    risk: { capitalUsdt: 10000, maxOrderUsdt: 500, stopLossPct: 0, takeProfitPct: 0, trailingStopPct: 0 },
  };
  fs.writeFileSync(path.join(dir, "test.json"), JSON.stringify(config));
  const env = { BT_CONFIG: "test.json", BT_EXEC_MODE: "paper" };
  for (const key of ["SystemRoot", "TEMP", "TMP", "PATH", "HOME", "USERPROFILE"]) {
    if (process.env[key]) env[key] = process.env[key];
  }
  const server = spawn(path.resolve(process.argv[2] || "bin/trading-smoke-server.exe"), [], {
    cwd: dir,
    windowsHide: true,
    env,
    stdio: "ignore",
  });
  let browser;
  try {
    browser = await chromium.launch({ executablePath: process.env.BT_HEADLESS_CHROME, headless: true });
    const page = await browser.newPage({ viewport: { width: 1440, height: 940 } });
    const base = "http://" + addr;
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    for (let i = 0; i < 70; i++) {
      try {
        if ((await fetch(base + "/api/health")).ok) break;
      } catch {}
      await new Promise((resolve) => setTimeout(resolve, 100));
    }
    const view = async () => (await fetch(base + "/api/trading")).json();
    const { accountRevision } = await (await fetch(base + "/api/status")).json();
    assert(accountRevision);
    assert.equal((await view()).mode, "paper");
    assert.equal((await view()).portfolio.status, "PAPER");
    await page.route(base + "/", (r) => r.fulfill({ path: path.resolve("frontend/dist/index.html") }));
    await page.route(base + "/assets/**", (r) =>
      r.fulfill({
        path: path.resolve("frontend/dist/assets", path.basename(new URL(r.request().url()).pathname)),
      }),
    );
    await page.goto(base + "/");
    const button = (root, name) => root.getByRole("button", { name, exact: true });
    await button(page.locator("header"), "交易").click();
    const desk = page.locator("dialog[open]").first();
    const form = desk.locator(".td-form");
    await form.locator("input[list]").fill("BTCUSDT");
    await desk.locator(".td-book").waitFor({ timeout: 20000 });
    const screenshot = async (name) => page.screenshot({ path: path.resolve("bin", name + ".png") });
    await screenshot("trading-wide");
    await form.locator('input[type="number"]').last().fill("100");
    await button(form, "本地模拟 · 买入开仓").click();
    await button(page, "确认模拟操作").click();
    await page.locator(".td-receipt").filter({ hasText: "FILLED" }).waitFor({ timeout: 15000 });
    assert.equal((await view()).risk.positions.length, 1);
    await button(desk, "持仓 1").click();
    await button(desk, "平仓 / 保护").click();
    await button(form, "本地模拟 · 平仓").click();
    await button(page, "确认模拟操作").click();
    await page.locator(".td-receipt").filter({ hasText: "FILLED" }).waitFor({ timeout: 15000 });
    assert.equal((await view()).risk.positions.length, 0);
    await button(desk, "最近订单").click();
    await page.setViewportSize({ width: 390, height: 840 });
    await screenshot("trading-narrow");
    assert(await desk.evaluate((el) => el.scrollWidth <= el.clientWidth + 1), "dialog overflow");
    await button(desk, "闪兑").click();
    await form.locator('input[type="number"]').fill("20");
    await button(form, "获取报价").click();
    await form.getByRole("button", { name: /确认兑换/ }).click();
    await button(page, "确认模拟操作").click();
    await desk.locator(".td-receipt").filter({ hasText: "SUCCESS" }).waitFor({ timeout: 10000 });
    assert((await view()).assets.BTC > 0);
    await button(desk, "交割记录").click();
    await desk.getByText("结算方式").waitFor();
    await button(desk, "P2P").click();
    const confirmP2P = async (label) => {
      await button(desk, label).click({ timeout: 6000 });
      await button(page, "确认模拟操作").click();
      await button(page, "确认模拟操作").waitFor({ state: "hidden", timeout: 7000 });
    };
    await confirmP2P("模拟买入 USDT");
    await button(desk, "模拟付款").waitFor({ timeout: 5000 });
    await screenshot("p2p-narrow");
    assert(await desk.evaluate((el) => el.scrollWidth <= el.clientWidth + 1), "P2P dialog overflow");
    await confirmP2P("模拟付款");
    await confirmP2P("模拟对方放币");
    await desk.getByText("已完成", { exact: true }).waitFor({ timeout: 5000 });
    await page.setViewportSize({ width: 1440, height: 940 });
    await screenshot("p2p-wide");
    await button(desk, "卖出").click();
    await confirmP2P("模拟卖出 USDT");
    await confirmP2P("取消模拟订单");
    await desk.getByText("已取消", { exact: true }).waitFor({ timeout: 5000 });
    const p2p = await (
      await fetch(base + "/api/trading/p2p", {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-Account-Revision": accountRevision },
        body: JSON.stringify({ mode: "paper", action: "HISTORY" }),
      })
    ).json();
    assert.equal(p2p.wallet.USDT, 110);
    assert.equal(p2p.wallet.CNY, 9929.8);
    assert.deepEqual(p2p.locked ?? {}, {});
    await button(desk, "U 本位").click();
    await form.locator(".td-book").waitFor({ timeout: 20000 });
    await form.locator('input[type="number"]').last().fill("200");
    await button(form, "本地模拟 · 买入开仓").click();
    await button(page, "确认模拟操作").click();
    await desk.locator(".td-receipt").filter({ hasText: "FILLED" }).waitFor({ timeout: 15000 });
    const opened = await view();
    assert.equal(opened.risk.positions[0].universe, "futures");
    assert(opened.portfolio.initial > 0);
    await button(desk, "持仓 1").click();
    await button(desk, "平仓 / 保护").click();
    await button(form, "本地模拟 · 平仓").click();
    await button(page, "确认模拟操作").click();
    await desk.locator(".td-receipt").filter({ hasText: "FILLED" }).waitFor({ timeout: 15000 });
    assert.equal((await view()).portfolio.initial, 0);
    // Browser-only fixture. Leave the actual server in paper mode. Intercept
    // every write and all P2P reads on the page, and reject outside origins.
    const snapshot = await (await fetch(base + "/api/snapshot")).json();
    snapshot.status.execMode = "live";
    const fixture = await view();
    Object.assign(fixture, {
      mode: "live",
      p2pAgent: true,
      p2pMerchant: true,
      portfolio: { ...fixture.portfolio, status: "NORMAL" },
      dust: { mockDust: { universe: "spot", symbol: "BTCUSDT", asset: "BTC", qty: 0.000001, costUsdt: 0.1 } },
      pending: [
        {
          ticket: {},
          local: false,
          canReview: true,
          order: {
            clientOrderId: "bt-unconfirmed",
            universe: "spot",
            symbol: "BTCUSDT",
            side: "BUY",
            status: "UNKNOWN",
            type: "MARKET",
            qty: 1,
            filledQty: 0,
            ts: new Date().toISOString(),
          },
        },
      ],
      settlements: [
        {
          entryClientId: "mockEntry",
          universe: "options",
          symbol: "BTC-261225-100-C",
          expiry: 1798185600000,
          kind: "行权",
          qty: 1,
          price: 20,
          netUsdt: 14.7,
          feesUsdt: 0.2,
          reference: "123456",
        },
      ],
    });
    const demoAd = {
      id: "567",
      side: "SELL",
      status: 3,
      price: 7,
      asset: "USDT",
      fiat: "CNY",
      available: 10,
      minimum: 1,
      maximum: 70,
      methods: ["Test Bank"],
      methodIds: ["BANK"],
      fixed: true,
    };
    const edits = [];
    const reviews = [];
    await page.routeWebSocket("**/ws", (ws) => ws.send(JSON.stringify({ type: "snapshot", data: snapshot })));
    await page.route("**/*", (route) => {
      const request = route.request();
      const url = new URL(request.url());
      if (url.origin !== base) return route.abort();
      if (url.pathname === "/api/trading/reconcile") {
        reviews.push(request.postDataJSON());
        fixture.pending = [];
        return route.fulfill({ json: { status: "EXPIRED" } });
      }
      if (url.pathname === "/api/trading/p2p") {
        const q = request.postDataJSON();
        if (q.action === "REPRICE") {
          edits.push(q);
          demoAd.price = q.newPrice;
        }
        return route.fulfill({
          json: { orders: [], ads: q.action === "MY_ADS" ? [demoAd] : [], message: "已核对模拟响应" },
        });
      }
      if (request.method() !== "GET") return route.abort();
      if (url.pathname === "/api/snapshot") return route.fulfill({ json: snapshot });
      if (url.pathname === "/api/status") return route.fulfill({ json: snapshot.status });
      if (url.pathname === "/api/trading") return route.fulfill({ json: fixture });
      return route.fallback();
    });
    await page.reload();
    await button(page.locator("header"), "交易").click({ timeout: 10000 });
    await desk.getByText(/不足一手的余额/).waitFor({ timeout: 5000 });
    await button(desk, "核对未送达").click();
    await page.getByText(/原委托 bt-unconfirmed/).waitFor({ timeout: 5000 });
    assert.equal(reviews.length, 0);
    await button(page, "确认实盘操作").click();
    await desk.getByText(/已记录未送达/).waitFor({ timeout: 5000 });
    assert.deepEqual(reviews, [
      { mode: "live", clientOrderId: "bt-unconfirmed", confirm: "live-MISSING-bt-unconfirmed" },
    ]);
    await button(desk, "交割记录").click();
    await desk.getByText("BTC-261225-100-C").waitFor({ timeout: 5000 });
    await desk.getByText(/结算费 0\.2/).waitFor({ timeout: 5000 });
    await button(desk, "P2P").click();
    await button(desk, "我的广告").click();
    await button(desk, "改价").click();
    await desk.getByLabel(/新单价/).fill("7.15");
    await button(desk, "确认改价").click();
    await page.getByText(/单价 7 → 7.15 CNY/).waitFor({ timeout: 5000 });
    assert.equal(edits.length, 0);
    await button(page, "确认实盘操作").click();
    await desk.getByText("7.15 CNY", { exact: true }).waitFor({ timeout: 5000 });
    assert.equal(edits.length, 1);
    assert.equal(edits[0].price, 7);
    assert.equal(edits[0].newPrice, 7.15);
    assert.equal(edits[0].confirm, "live-REPRICE");
    assert.deepEqual(edits[0].methods, ["Test Bank"]);
    assert.deepEqual(edits[0].methodIds, ["BANK"]);
    assert.equal((await view()).mode, "paper");
    assert.deepEqual(errors, []);
    console.log(
      "Paper UI passed: depth, open, close, convert, portfolio, P2P buy/release and sell/cancel, mobile layout. Mock UI passed: residuals, missing order confirmation, settlements and ad price confirmation.",
    );
  } finally {
    if (browser) await browser.close();
    server.kill();
  }
}
main().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
