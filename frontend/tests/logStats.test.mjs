import test from "node:test";
import assert from "node:assert/strict";
import { countRate, realizedCurve, summarizeActivity, summarizeStrategies } from "../src/lib/logStats.ts";

test("realized drawdown starts from zero, handles ties, excludes later recoveries and preserves ledger order", () => {
  const rows = [13, -6, -3, 10, -5].map((netPnlUsdt, i) => ({ id: 5 - i, netPnlUsdt, exitTs: "2026-01-01T12:00:00Z" }));
  const { values, drawdown } = realizedCurve(rows);
  assert.deepEqual(values, [0, -5, 5, 2, -4, 9]);
  assert.equal(drawdown, 9);
  assert.equal(realizedCurve(rows.slice(4)).drawdown, 5);
  assert.equal(rows[0].id, 5);
});

test("only today's signal count is restricted to the UTC+8 day", () => {
  const one = { symbol: "ETHUSDT", type: "突破", side: "LONG" };
  const rows = [
    { ...one, ts: "2026-01-01T15:59:59Z" },
    { ...one, ts: "2026-01-01T16:00:00Z", side: "SHORT" },
    { ...one, ts: "2026-01-02T23:59:59+08:00", symbol: "BTCUSDT" },
    { ...one, ts: "invalid", type: "旧记录", side: "" },
  ];
  const s = summarizeActivity(rows, [], "2026/01/02");
  assert.equal(s.todaySignals, 2);
  assert.deepEqual(s.byType, [["突破", { count: 3, long: 2, short: 1 }], ["旧记录", { count: 1, long: 0, short: 0 }]]);
  assert.deepEqual(s.topSymbols, [["ETHUSDT", 3], ["BTCUSDT", 1]]);
});

test("filled orders exclude partial fills and use all statuses as denominator", () => {
  const orders = ["FILLED", "PARTIALLY_FILLED", "REJECTED", "NEW", "CANCELED"].map((status, i) => ({
    status, mode: i < 2 ? "live" : "paper",
  }));
  const s = summarizeActivity([], orders, "2026/01/02");
  assert.deepEqual([s.filled, s.rejected, s.live, countRate(s.filled, orders.length)], [1, 1, 2, "20.0%"]);
  assert.equal(countRate(0, 0), "—");
});

test("frequent symbols keep six ordered by signal count across all types", () => {
  const rows = Array.from({ length: 7 }, (_, i) => ({ symbol: String(i), type: "A" }));
  const { topSymbols } = summarizeActivity([...rows, { symbol: "6", type: "B" }], [], "2026/01/02");
  assert.deepEqual(topSymbols, [["6", 2], ["0", 1], ["1", 1], ["2", 1], ["3", 1], ["4", 1]]);
});

test("rank by net P&L, keep distinct strategy IDs, include flat and untagged trades", () => {
  const trade = { strategyName: "趋势", strategyId: "v", holdSec: 10, feesUsdt: 1, netPnlUsdt: 4 };
  const rows = summarizeStrategies([
    trade, { ...trade, strategyName: "原名", netPnlUsdt: 0 },
    { ...trade, strategyId: "other", netPnlUsdt: -3 },
    { ...trade, strategyName: undefined, strategyId: undefined, netPnlUsdt: 1 },
  ]);
  assert.deepEqual(rows.map(r => [r.id, r.count, r.wins, r.losses, r.net]),
    [["v", 2, 1, 0, 4], [undefined, 1, 1, 0, 1], ["other", 1, 0, 1, -3]]);
  assert.equal(countRate(rows[0].wins, rows[0].count), "50.0%");
});
