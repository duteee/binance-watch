import test from "node:test";
import assert from "node:assert/strict";
import { backtestRange, candlePrecision, chartPaneSizes, mapBtMarkers, MAX_BARS, mergePage, tradePoints, reviewWindow, reviewInterval } from "../src/lib/chartData.ts";
import { summarizeTrades, tradeLegs, tradeTime } from "../src/lib/tradeMetrics.ts";
import { supportsLive, TF_SECONDS } from "../src/lib/timeframes.ts";
import { templateStrategy, hotPoolMaStrategy } from "../src/lib/strategyTemplates.ts";

const iso = (t) => new Date(t * 1000).toISOString();
const closed = { entryTs: iso(119.99), exitTs: iso(120), side: "LONG", entryPrice: 1, exitPrice: 2 };
const bars = [60, 120, 240].map(ts => ({ ts, high: 3, low: 1 }));

test("B/S follow fill direction, preserve same-bar round trips and merge repeated entries", () => {
  const short = { ...closed, side: "SHORT", entryTs: iso(120), exitTs: iso(179) };
  const path = trade => tradePoints(bars, "1m", [trade]).map(p => [p.time, p.side, p.price]);
  assert.deepEqual(path(closed), [[60, "B", 1], [120, "S", 2]]);
  assert.deepEqual(path(short), [[120, "S", 1], [120, "B", 2]]);
  assert.equal(tradePoints(bars, "1m", [closed, { ...closed, exitTs: iso(240) }]).length, 3);
  assert.deepEqual(path({ entryTs: iso(120), side: "SHORT", entryPrice: 4 }), [[120, "S", 4]]);
});

test("no marker is borrowed from an adjacent bar for missing, invalid or off-screen times", () => {
  for (const entryTs of [iso(59), iso(180), iso(239.999), iso(300), "bad"]) {
    assert.deepEqual(tradePoints(bars, "1m", [{ ...closed, entryTs, exitTs: iso(310) }]), []);
  }
});

test("review requests a bounded historical page for both fills even for long holds", () => {
  for (const hold of [1, 600, 36000, 30 * 86400, 720 * 86400]) {
    const trade = { ...closed, exitTs: iso(120 + hold) };
    const tf = reviewInterval(trade, "1m");
    const { limit, endTime } = reviewWindow(trade, tf);
    assert.ok(limit <= 1000 && limit > 0);
    assert.ok(endTime > Date.parse(trade.exitTs));
    assert.ok(endTime - limit * TF_SECONDS[tf] * 1000 < Date.parse(trade.entryTs));
  }
  assert.equal(reviewWindow({ ...closed, exitTs: "bad" }, "1m"), undefined);
  assert.equal(reviewWindow({ ...closed, exitTs: iso(100) }, "1m"), undefined);
  assert.equal(reviewWindow({ ...closed, exitTs: iso(31 * 86400) }, "1m"), undefined);
});

test("ledger detail uses the chart's buy/sell convention and includes both Taipei dates", () => {
  const short = { ...closed, side: "SHORT", entryTs: "2026-01-01T15:55:11Z", exitTs: "2026-01-01T16:01:02Z" };
  assert.deepEqual(tradeLegs(short).map(l => [l.buy, l.label, tradeTime(l.ts)]),
    [[false, "开空", "01/01 23:55:11"], [true, "平空", "01/02 00:01:02"]]);
  assert.equal(tradeTime("bad"), "—");
});

test("legacy zero excursions do not dilute recorded MFE and MAE", () => {
  const row = { holdSec: 30, feesUsdt: 0.5, netPnlUsdt: 4, mfePct: 2, maePct: -1 };
  const s = summarizeTrades([row, { ...row, netPnlUsdt: -2, mfePct: 0, maePct: 0 }]);
  assert.deepEqual(s, { wins: 1, losses: 1, net: 2, fees: 1, measured: 1, pf: "2.00", avgHold: 30, avgRange: "+2.00% / -1.00%" });
  const samples = summarizeTrades([
    { ...row, excursionSource: "klines" },
    { ...row, excursionSource: "tracked", mfePct: 0, maePct: 0 },
    { ...row, excursionSource: "endpoints", mfePct: 5, maePct: 0 },
  ]);
  assert.equal(samples.measured, 2);
  assert.equal(samples.avgRange, "+1.00% / -0.50%");
});

test("review price axis adapts to instruments outside the scanner without showing floating point noise", () => {
  assert.equal(candlePrecision([], 0.00001), 5);
  assert.equal(candlePrecision([{ close: 159.483957085023 }]), 2);
  assert.equal(candlePrecision([{ close: .00000123 }]), 8);
});

test("volume always has its own share of chart height when indicators are toggled", () => {
  for (const macd of [false, true]) {
    for (const kdj of [false, true]) {
      const sizes = chartPaneSizes(macd, kdj);
      assert.equal(sizes.volume, 13);
      assert.equal(sizes.macd > 0, macd);
      assert.equal(sizes.kdj > 0, kdj);
      assert.ok(sizes.price > sizes.volume);
      assert.equal(sizes.price + sizes.volume + sizes.macd + sizes.kdj, 100);
    }
  }
});

test("observation markers distinguish pending stages while retaining old markers", () => {
  const markers = [
    { time: 2, kind: "armed", side: "LONG", stage: 1, stageCount: 2 },
    { time: 3, kind: "armed", side: "LONG", stage: 2, stageCount: 2 },
    { time: 4, kind: "armed", side: "SHORT" },
  ];
  const bars = markers.map(({ time }) => ({ ts: time }));
  assert.deepEqual(mapBtMarkers(markers, bars).map((m) => m.text), ["观1/2", "观2/2", "观"]);
  assert.deepEqual(mapBtMarkers(markers, bars, false), []);
});

test("only candles from the same view merge, sorted and deduplicated", () => {
  const start = { key: "BTC|1m", rows: [{ ts: 200, close: 100 }] };
  const next = mergePage(start, "BTC|1m", [{ ts: 200, close: 200 }, { ts: 100, close: 98 }]);
  assert.deepEqual(next.rows.map((bar) => bar.close), [98, 200]);
  for (const key of ["BTC|5m", "ETH|1m"]) {
    assert.deepEqual(mergePage(next, key, [{ ts: 300 }]), { key, rows: [{ ts: 300 }] });
  }
  const large = Array.from({ length: MAX_BARS + 1 }, (_, ts) => ({ ts }));
  const page = mergePage(start, "ETH|1m", large);
  assert.equal(page.rows.length, MAX_BARS);
  assert.equal(page.rows[0].ts, 1);
});

test("backtest span uses the strategy interval and preserves explicit dates", () => {
  const custom = { startSec: 500, endSec: 1000 };
  assert.deepEqual(backtestRange("custom", "1w", custom, 2000), { startTime: 500, endTime: 1000 });
  assert.equal(backtestRange("2000b", "5m", custom, 700000).startTime, 100000);
  assert.equal(backtestRange("24h", "5m", custom, 90000).startTime, 3600);
  assert.equal(supportsLive("1w"), false);
  assert.equal(supportsLive("1d"), true);
  assert.equal(supportsLive("unknown"), false);
});

test("same-bar reversals render once and markers outside the view stay hidden", () => {
  const markers = [
    { kind: "entryLong", time: 1 }, { kind: "exitLong", time: 2, reason: "reverse" },
    { kind: "entryShort", time: 2 }, { kind: "activated", time: 2 },
  ];
  const result = mapBtMarkers(markers, [{ ts: 2 }], false);
  assert.deepEqual(result.map((m) => m.text), ["反空"]);
});

test("strategy drafts are separate and start disabled", () => {
  for (const factory of [templateStrategy, hotPoolMaStrategy]) {
    const a = factory();
    const b = factory();
    a.entryRules[0].side = "SHORT";
    assert.equal(b.entryRules[0].side, "LONG");
    assert.equal(b.enabled, false);
  }
});
