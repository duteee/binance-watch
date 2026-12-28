import test from "node:test";
import assert from "node:assert/strict";
import { fields, prepareSettings, scopeOf } from "../src/lib/settings.ts";

const base = {
  settingsETag: '"view-a"',
  risk: { capitalUsdt: 1234, dailyLossLimitUsdt: 20, maxDrawdownPct: 10, stopLossPct: 2, maxOpenPositions: 5 },
  execution: { mode: "paper", orderType: "MARKET", maxSlippageBps: 37 },
  market: { universe: "spot", minQuoteVolume24h: 10, maxQuoteVolume24h: 100, excludeSymbols: ["ABC", "def"] },
  scanner: { changeWindowsSec: [15, 300, 86400], showChange24h: false, alertVolumeRatio: 12.2 },
};
for (const section of Object.values(base)) Object.freeze(section);
Object.freeze(base);

test("a risk draft carries the exact unedited market, scanner, original capital, mode and version", () => {
  const result = prepareSettings(base, "account", {
    dailyLossLimitUsdt: "17.5", stopLossPct: "1", changeWindowsSec: "60",
    excludeSymbols: "", capitalUsdt: "1", mode: "live",
  });
  assert(result.valid);
  assert.deepEqual(result.next, { ...base, risk: { ...base.risk, dailyLossLimitUsdt: 17.5, stopLossPct: 1 } });
  assert.deepEqual(result.changes.map(c => [c.field.key, c.before, c.after]), [
    ["dailyLossLimitUsdt", "20", "17.5"], ["stopLossPct", "2", "1"],
  ]);
  assert.equal(new Set(fields.map(f => f.key)).size, fields.length);
  for (const f of fields) assert.equal(scopeOf(f.page), ["market", "scanner"].includes(f.section) ? "shared" : "account");
});

test("only explicitly entered zero disables a limit, blank and invalid changes block the whole save", () => {
  for (const raw of ["", " ", "-1", "NaN", "Infinity", "no"]) {
    const r = prepareSettings(base, "account", { dailyLossLimitUsdt: raw, maxDrawdownPct: "0" });
    assert(!r.valid && r.errors.dailyLossLimitUsdt);
    assert.equal(r.next.risk.dailyLossLimitUsdt, 20);
  }
  const r = prepareSettings(base, "account", { dailyLossLimitUsdt: "0", stopLossPct: "2.00" });
  assert(r.valid && r.changes.length === 1);
  assert.equal(r.next.risk.dailyLossLimitUsdt, 0);
  for (const inputs of [{ maxDrawdownPct: "101" }, { maxGrossPct: "-1" }, { maxOrderUsdt: "0" },
    { maxOpenPositions: "1.5" }, { orderType: "LIMIT_IOC", maxSlippageBps: "0" },
    { orderType: "LIMIT_IOC", maxSlippageBps: "1001" }, { orderType: "LIMIT" }]) {
    assert(!prepareSettings(base, "account", inputs).valid);
  }
  assert(prepareSettings(base, "account", { orderType: "LIMIT_IOC", maxSlippageBps: "13" }).valid);
  assert.equal(prepareSettings(base, "account", { maxSlippageBps: "19" }).next.execution.maxSlippageBps, 19);
});

test("editing shared fields cannot alter account rules or normalize untouched lists", () => {
  const r = prepareSettings(base, "shared", { dailyLossLimitUsdt: "0", orderType: "LIMIT_IOC", alertVolumeRatio: "7.5" });
  assert.deepEqual(r.next, { ...base, scanner: { ...base.scanner, alertVolumeRatio: 7.5 } });
  const formatted = prepareSettings(base, "shared", { changeWindowsSec: "15,300,86400", maxSymbols: "90" });
  assert.deepEqual(formatted.next.scanner, base.scanner);
  const market = prepareSettings(base, "shared", { includeSymbols: " eth，btc,ETH  ", excludeSymbols: "", excludeStable: "false" });
  assert.deepEqual(market.next.market.includeSymbols, ["ETH", "BTC"]);
  assert.deepEqual(market.next.market.excludeSymbols, []);
  assert.equal(market.next.market.excludeStable, false);
  assert(!prepareSettings(base, "shared", { minQuoteVolume24h: "101" }).valid);
  assert(prepareSettings(base, "shared", { minQuoteVolume24h: "100" }).valid);
  assert(prepareSettings(base, "shared", { maxQuoteVolume24h: "0" }).valid);
});

test("scanner windows reject invalid values, deduplicate and update the legacy day flag only on edit", () => {
  for (const value of ["", " , ", "0", "12.5", "9", "86401", "10,abc", Array.from({ length: 13 }, (_, i) => i + 11).join(",")])
    assert(!prepareSettings(base, "shared", { changeWindowsSec: value }).valid);
  const r = prepareSettings(base, "shared", { changeWindowsSec: "86400,60,60，10" });
  assert.deepEqual(r.next.scanner.changeWindowsSec, [10, 60, 86400]);
  assert.equal(r.next.scanner.showChange24h, true);
  assert.equal(prepareSettings(r.next, "shared", { changeWindowsSec: "60" }).next.scanner.showChange24h, false);
});
