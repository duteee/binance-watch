import test from "node:test";
import assert from "node:assert/strict";
import { backtestRange, chartPaneSizes, mapBtMarkers, MAX_BARS, mergePage } from "../src/lib/chartData.ts";
import { supportsLive } from "../src/lib/timeframes.ts";
import { templateStrategy, hotPoolMaStrategy } from "../src/lib/strategyTemplates.ts";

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
