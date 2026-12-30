import test from "node:test";
import assert from "node:assert/strict";
import { fields, prepareSettings, radarCondition, radarConfig, radarRules, scopeOf, settingHint } from "../src/lib/settings.ts";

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
  for (const f of fields) assert.equal(scopeOf(f.page), ["market", "scanner", "radar", "subscriptions"].includes(f.section) ? "shared" : "account");
});

const legacy = {
  ...base.scanner, volumeSurgeWindowMin: 25, alertChange1mPct: 2.5, alertDrop5mPct: 4.3, alertSpreadPct: 0.7,
};
const radar = Object.freeze({ ...radarConfig(legacy), volumeBaselineMin: 51, dropCooldownSec: 27, riseWindowSec: 95 });
const current = { ...base, scanner: Object.freeze({ ...legacy, radar }) };

test("盘口模式按全账户共享设置保存，不触碰执行模式、风控、雷达及未编辑的旧配置", () => {
  const inputs = { mode: "balanced", intervalSec: "10", followSelection: "false" };
  assert.deepEqual(prepareSettings(current, "account", inputs).next, current);
  assert.deepEqual(prepareSettings(current, "shared", { mode: "realtime", intervalSec: "5", followSelection: "true" }).next, current);
  assert.equal(prepareSettings(current, "shared", { volumeSurgeWindowMin: "3" }).next.scanner.subscriptions, undefined);
  const result = prepareSettings(current, "shared", inputs);
  assert(result.valid);
  const subscriptions = { mode: "balanced", intervalSec: 10, followSelection: false };
  assert.deepEqual(result.next, { ...current, scanner: { ...current.scanner, subscriptions } });
  assert.deepEqual(result.changes.map(({ before, after }) => [before, after]), [["realtime", "balanced"], ["5", "10"], ["true", "false"]]);
  const saved = prepareSettings(result.next, "shared", { mode: "economy", volumeBaselineMin: "10" });
  assert.deepEqual(saved.next.scanner.subscriptions, { ...subscriptions, mode: "economy" });
  assert.equal(saved.next.scanner.radar.volumeBaselineMin, 10);
  for (const input of [{ mode: "live" }, { mode: "__proto__" }, { intervalSec: "4" }, { intervalSec: "6" }, { followSelection: "1" }])
    assert(!prepareSettings(current, "shared", input).valid);
});

test("only options explain the 70-minute calculation cap and preserve a longer statistics window", () => {
  const field = fields.find(f => f.key === "volumeSurgeWindowMin");
  const cfg = { ...base, market: { ...base.market, universe: "options" }, scanner: { ...legacy, volumeSurgeWindowMin: 90 } };
  assert.match(settingHint(field, cfg), /期权量比.*保留原值.*最近 70 分钟/);
  for (const universe of ["spot", "margin", "futures", "coinm"])
    assert.equal(settingHint(field, { ...cfg, market: { ...cfg.market, universe } }), field.hint);
  const edited = prepareSettings(cfg, "shared", { riseWindowSec: "30" });
  assert(edited.valid);
  assert.equal(edited.next.scanner.volumeSurgeWindowMin, 90);
  assert.equal(edited.next.scanner.radar.volumeBaselineMin, 70);
  const longer = prepareSettings(cfg, "shared", { volumeSurgeWindowMin: "120" });
  assert(longer.valid);
  assert.equal(longer.next.scanner.volumeSurgeWindowMin, 120);
  assert.equal(longer.next.scanner.radar, undefined);
});

test("shared radar edits keep rule inputs and statistics independent, including when disabled", () => {
  assert.deepEqual(fields.filter(f => f.page === "scanner").map(f => f.key),
    ["changeWindowsSec", "volatilityWindowSec", "volumeSurgeWindowMin"]);
  const inputs = { enabled: "false", riseEnabled: "false", volumeEnabled: "false", volumeMinRisePct: "1.75",
    volumeWindowSec: "30", alertVolumeRatio: "5", volumeBaselineMin: "18", volumeCooldownSec: "42",
    changeWindowsSec: "60", volumeSurgeWindowMin: "12", alertChange1mPct: "1.25" };
  const result = prepareSettings(current, "shared", inputs);
  assert(result.valid);
  assert.deepEqual(result.next, { ...current, scanner: {
    ...current.scanner, changeWindowsSec: [60], volumeSurgeWindowMin: 12, alertVolumeRatio: 5, alertChange1mPct: 1.25,
    radar: { ...radar, enabled: false, riseEnabled: false, volumeEnabled: false, volumeMinRisePct: 1.75,
      volumeWindowSec: 30, volumeBaselineMin: 18, volumeCooldownSec: 42 },
  } });
  assert.equal(result.changes.length, Object.keys(inputs).length);
  assert.deepEqual(result.changes.filter(c => c.field.label.endsWith("涨幅下限")).map(c => c.field.label),
    ["价格急涨 · 涨幅下限", "量价齐升 · 涨幅下限"]);
  assert.deepEqual(prepareSettings(current, "account", inputs).next, current);
  const restored = prepareSettings(result.next, "shared", { enabled: "true", volumeEnabled: "true" });
  assert.deepEqual(restored.next.scanner.radar, { ...result.next.scanner.radar, enabled: true, volumeEnabled: true });
  assert.equal(restored.next.scanner.alertVolumeRatio, 5);
});

test("legacy radar is only inferred when needed and re-enabling a zero threshold shows its preset in review", () => {
  const off = { ...legacy, alertChange1mPct: 0, alertDrop5mPct: 0, alertVolumeRatio: 0, alertSpreadPct: 0 };
  const cfg = { ...base, scanner: off };
  assert.equal(radarConfig(off).volumeBaselineMin, 25);
  assert.equal(radarConfig({ ...off, volumeSurgeWindowMin: 0 }).volumeBaselineMin, 60);
  assert.equal(radarConfig({ ...off, volumeSurgeWindowMin: 200 }).volumeBaselineMin, 70);
  assert.equal(prepareSettings(cfg, "shared", { volumeSurgeWindowMin: "10", riseWindowSec: "60.0" }).next.scanner.radar, undefined);
  assert.equal(prepareSettings(cfg, "shared", { alertVolumeRatio: "2" }).next.scanner.radar, undefined);
  for (const [key, threshold, value] of [
    ["riseEnabled", "alertChange1mPct", 3], ["dropEnabled", "alertDrop5mPct", 4],
    ["volumeEnabled", "alertVolumeRatio", 5], ["spreadEnabled", "alertSpreadPct", 1.5],
  ]) {
    const r = prepareSettings(cfg, "shared", { [key]: "true" });
    assert(r.valid);
    assert.deepEqual(r.next.scanner, { ...off, [threshold]: value, radar: { ...radarConfig(off), [key]: true } });
    assert.deepEqual(r.changes.map(c => [c.field.key, c.before, c.after]),
      [[key, "false", "true"], [threshold, "0", String(value)]]);
    assert.equal(prepareSettings(cfg, "shared", { [key]: "true", [threshold]: "7.25" }).next.scanner[threshold], 7.25);
    assert(!prepareSettings(cfg, "shared", { [key]: "true", [threshold]: "0" }).valid);
    assert.deepEqual(prepareSettings(cfg, "shared", { [key]: "false" }).next, cfg);
  }
});

test("radar fields enforce backend ranges and preview the draft thresholds and volume baseline", () => {
  for (const [key, min, max] of [
    ["riseWindowSec", 10, 3600], ["dropWindowSec", 10, 3600], ["volumeWindowSec", 10, 3600],
    ["volumeBaselineMin", 1, 70], ...radarRules.map(rule => [rule.cooldown, 0, 86400]),
  ]) {
    for (const n of [min, max]) assert(prepareSettings(current, "shared", { [key]: String(n) }).valid);
    for (const bad of ["", min - 1, min + 0.5, max + 1, "Infinity"])
      assert(prepareSettings(current, "shared", { [key]: String(bad) }).errors[key]);
  }
  for (const rule of radarRules) {
    assert(!prepareSettings(current, "shared", { [rule.threshold]: "0" }).valid);
    assert(!prepareSettings(current, "shared", { [rule.enabled]: "1" }).valid);
  }
  assert(!prepareSettings(current, "shared", { volumeMinRisePct: "-0.2" }).valid);
  assert.match(radarCondition(radarRules[2], current.scanner), /涨幅 > 0%/);
  const result = prepareSettings(current, "shared", {
    volumeMinRisePct: "0.4", volumeWindowSec: "180", volumeBaselineMin: "14", alertVolumeRatio: "8.5",
  });
  assert.deepEqual(radarRules.map(rule => radarCondition(rule, result.next.scanner)), [
    "95 秒涨幅 ≥ 2.5%", "5 分钟跌幅 ≥ 4.3%", "3 分钟涨幅 ≥ 0.4% 且量比 ≥ 8.5 倍（14 分钟基准）", "买卖价差 ≥ 0.7%",
  ]);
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
