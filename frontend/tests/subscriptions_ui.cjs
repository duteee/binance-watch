// Mounted from risk_ui.cjs. Only the mocked public market and the existing
// settings endpoint are used. No exchange or local application is contacted.
const assert = require("node:assert/strict");

exports.fixture = (cfg, symbols) => {
  const settings = cfg.scanner.subscriptions || { mode: "realtime", intervalSec: 5, followSelection: true };
  const all = settings.mode === "realtime";
  const stats = {
    rxBps: 2 ** 21, txBps: 2 ** 12, connections: 10, rxMinute: 2 ** 27, txMinute: 0,
    rxHour: 2 ** 32, txHour: 0, rxToday: 2 ** 34, txToday: 0,
  };
  return {
    ...settings, universe: cfg.market.universe, total: symbols.length, protected: 1,
    realtime: all ? symbols.length : 1,
    items: symbols.map(({ symbol }, i) => ({
      symbol, book: !i || all ? "realtime" : settings.mode === "balanced" ? "snapshot" : "paused",
      reasons: !i ? ["strategy", "position"] : all ? ["all", "radar"] : [], trade: true, mark: !i,
    })),
    traffic: {
      ...stats, since: Date.now() - 3_600_000, restRequests: { book: 2, history: 5, other: 8 },
      sources: [
        { ...stats, source: "bookTicker", rxBps: 1.5 * 2 ** 20, connections: 6, txBps: 3 * 2 ** 10,
          rxMinute: 3 * 2 ** 25, rxHour: 3 * 2 ** 30, rxToday: 3 * 2 ** 32 },
        { ...stats, source: "aggTrade", rxBps: 2 ** 19, connections: 4, txBps: 2 ** 10,
          rxMinute: 2 ** 25, rxHour: 2 ** 30, rxToday: 2 ** 32 },
      ],
    },
  };
};

exports.check = async ({ page, click, wait, capture, checkSquareCorners, dimensions, review, getConfig, writes }) => {
  const before = structuredClone(getConfig()), count = writes.length;
  await click("设置");
  await click("行情订阅");
  await wait("当前市场沿用原有行情订阅");
  assert.equal(await page.locator("#setting-mode").count(), 0);
  await click("预设 U 本位盘口");
  await wait("切换到 U 本位时生效");
  assert.match(await page.locator("#setting-mode").innerText(), /实时/);
  await click("关闭设置");

  getConfig().market.universe = "futures";
  await page.reload();
  await wait("BTC/USDT");
  await click("设置");
  await click("行情订阅");
  await wait("实时盘口 10 / 10");
  await wait("2 MB/s");
  await wait("16 GB");
  assert.match(await page.locator("#setting-mode").innerText(), /实时/);
  await checkSquareCorners();
  await capture("subscriptions-default", ".control-workspace");
  await click("近 1 分钟");
  await wait("128 MB");
  await click("近 1 小时");
  await wait("4 GB");
  await click("流量明细");
  await wait("策略成交（逐笔或聚合）");
  await capture("subscriptions-traffic", ".control-workspace");
  await click("流量明细");
  await click("查看订阅原因");
  await page.locator(".cc-scroll").evaluate(el => { el.scrollTop = el.scrollHeight; });
  await capture("subscriptions-reasons", ".sub-plan");
  await page.getByLabel("搜索订阅标的").fill("btc/usdt");
  await wait("策略需要盘口、持仓");
  assert.equal(await page.locator(".sub-plan tbody tr").count(), 1);
  await click("查看订阅原因");
  await page.locator(".cc-scroll").evaluate(el => { el.scrollTop = 0; });
  await page.locator(".sub-choices").getByText("节流").click();
  await wait("暂停价差异动提醒");
  await page.locator(".sub-choices").getByText("均衡").click();
  await page.locator("#setting-intervalSec").selectOption("10");
  await page.locator("#setting-followSelection").click();
  await wait("普通标的每 10 秒");
  await capture("subscriptions-balanced", ".control-workspace");
  await dimensions(320);
  await capture("subscriptions-mobile");
  await click("流量明细");
  await click("查看订阅原因");
  await dimensions(320);
  await dimensions(1440);
  await review();
  await wait("实时 → 均衡");
  await click("保存并热更新");
  await wait("共享行情设置已保存");
  await wait("实时盘口 1 / 10");
  assert.equal(writes.length, count + 1);
  assert.deepEqual(getConfig(), {
    ...before, market: { ...before.market, universe: "futures" },
    scanner: { ...before.scanner, subscriptions: { mode: "balanced", intervalSec: 10, followSelection: false } },
  });
  await click("关闭设置");
  getConfig().market.universe = "spot";
  await page.reload();
  await wait("BTC/USDT");
};
