import test from "node:test";
import assert from "node:assert/strict";
import { useStore } from "../src/lib/store.ts";
import { watchMetrics, rankWatchlist, readMetric, watchSort, visibleMetrics } from "../src/lib/watchlist.ts";

const ticks = [
  { symbol: "AUSDT", changes: [{ windowSec: 3600, pct: 0 }, { windowSec: 86400, pct: -7 }],
    volatilityPct: 9, volatilityWindowSec: 3600, volumeRatio: 2, hasSpread: false, spreadPct: 0 },
  { symbol: "BUSDT", changes: [{ windowSec: 3600, pct: -5 }, { windowSec: 86400, pct: 1 }],
    volatilityPct: 11, volatilityWindowSec: 3600, volumeRatio: 0, optionVolumeStatus: "syncing", spreadPct: 0.2 },
  { symbol: "CUSDT", changes: [{ windowSec: 3600, pct: 0, unavailable: true }], volatilityIncomplete: true,
    volatilityWindowSec: 3600, volatilityPct: 22, volumeRatio: 1, spreadPct: 0 },
];
const metrics = watchMetrics(ticks, { changeWindowsSec: [60, 300], volatilityWindowSec: 900 });
const sort = (key, desc = true) => watchSort(metrics, { key, desc });
const order = (key, desc) => rankWatchlist(ticks, "", sort(key, desc)).rows.map(s => s.symbol[0]).join("");

test("迷你走势忽略冷启动零价和无效行情，冻结时保留独立轨迹", t => {
  const initial = useStore.getState();
  t.after(() => useStore.setState(initial, true));
  const update = price => initial.pushSnapshot({
    status: { universe: "futures", ts: "2026-01-01T00:00:00Z" },
    symbols: [{ symbol: "TESTUSDT", price }], positions: [],
  });
  for (const price of [0, 0, 10, 10, 0, NaN, -1, 11]) update(price);
  const frozen = useStore.getState().priceHistory;
  update(12);
  assert.deepEqual(frozen.TESTUSDT, [10, 11]);
  assert.deepEqual(useStore.getState().priceHistory.TESTUSDT, [10, 11, 12]);
});

test("快照优先于配置，记住的周期失效后回到有效小时列", () => {
  assert.equal(sort("chg:60", false).active.key, "chg:86400");
  assert.equal(sort("chg:60", false).desc, true);
  assert.equal(sort("volatilityPct").active.label, "1h波动");
  assert.equal(watchSort(metrics, { key: "volatilityPct", changeKey: "chg:3600", desc: false }).change.key, "chg:3600");
  assert.equal(watchSort(watchMetrics([], { changeWindowsSec: [900, 900, 300] })).active.key, "chg:300");
  assert.equal(watchMetrics([], { changeWindowsSec: [60, 60] }).filter(c => c.key === "chg:60").length, 1);
});

test("按原值排序，涨跌保留方向，真零与缺失分开且不修改快照", () => {
  assert.equal(order("chg:3600"), "ABC");
  assert.equal(order("chg:3600", false), "BAC");
  assert.equal(order("chg:86400"), "BAC");
  assert.equal(order("volatilityPct"), "BAC");
  assert.equal(order("volatilityPct", false), "ABC");
  assert.equal(order("volumeRatio"), "ACB");
  assert.equal(order("volumeRatio", false), "CAB");
  assert.equal(order("spreadPct", false), "CBA");
  const result = rankWatchlist(ticks, " /usdt ", sort("chg:3600"));
  assert.deepEqual([result.up, result.down, result.flat, result.rows.length], [0, 1, 1, 3]);
  assert.equal(rankWatchlist(ticks, "b/usdt", sort("chg:3600")).rows[0], ticks[1]);
  assert.equal(ticks[0].symbol, "AUSDT");
});

test("旧行情支持 24h，明确缺失的成交额和涨跌不参与排名", () => {
  const zero = { change24hPct: 0, quoteVolume24h: 0 };
  assert.equal(readMetric(zero, "chg:86400"), 0);
  assert.equal(readMetric({ ...zero, hasChange24h: false }, "chg:86400"), undefined);
  assert.equal(readMetric({ ...zero, hasQuoteVolume24h: false }, "quoteVolume24h"), undefined);
  assert.equal(readMetric({ bookSource: "paused", spreadPct: 0 }, "spreadPct"), undefined);
  assert.equal(readMetric({ ...zero, change1mPct: 5 }, "chg:3600"), undefined);
  assert.equal(readMetric({ changes: [{ windowSec: 86400, pct: 2 }], change24hPct: 1 }, "chg:86400"), 2);
});

test("缺分钟的观测振幅单独排序，排在完整周期之后、缺数据之前", () => {
  const partial = ["D", "E"].map((symbol, i) => ({ symbol, volatilityPct: i * 99, volatilityGapped: true }));
  const list = [...ticks, ...partial];
  const symbols = desc => rankWatchlist(list, "", sort("volatilityPct", desc)).rows.map(s => s.symbol[0]).join("");
  assert.equal(symbols(true), "BAEDC");
  assert.equal(symbols(false), "ABDEC");
});

test("已显示的周期切换方向时，保持表头位置", () => {
  const list = watchMetrics([], { changeWindowsSec: [60, 300, 3600, 14400, 86400] });
  const original = visibleMetrics(list, watchSort(list), 5);
  for (const m of original) {
    const current = watchSort(list, { key: m.key, desc: false });
    assert.deepEqual(visibleMetrics(list, current, 5), original);
  }
});

test("窄窗优先当前排名指标，涨跌和波动成对保留，不会重复挤占列宽", () => {
  for (const c of metrics) {
    const current = sort(c.key);
    assert.equal(visibleMetrics(metrics, current, 1)[0].key, c.key);
    const keys = visibleMetrics(metrics, current, 3).map(m => m.key);
    assert.equal(new Set(keys).size, 3);
    for (const key of [c.key, current.change.key, "volatilityPct"]) assert.ok(keys.includes(key));
  }
});
