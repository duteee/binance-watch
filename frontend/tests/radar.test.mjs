import { test } from "node:test";
import assert from "node:assert/strict";
import { formatSpread, formatVolumeRatio, optionVolumeNote, radarFeedNote, radarItems, spreadHint, volumeStatusHint } from "../src/lib/radar.ts";
import { readMetric } from "../src/lib/watchlist.ts";

test("feed notices only apply to enabled rules in the current market", () => {
  const cfg = { enabled: true, volumeEnabled: true, spreadEnabled: true };
  assert.match(radarFeedNote("options", cfg), /盘口中间价.*逐笔累加/);
  assert.match(radarFeedNote("futures", cfg), /实时买卖一/);
  assert.equal(radarFeedNote("spot", cfg), "");
  assert.equal(radarFeedNote("futures", { ...cfg, spreadEnabled: false }), "");
  assert.equal(radarFeedNote("options", { ...cfg, enabled: false }), "");
});

test("an unavailable or stale order book is distinct from a zero spread", () => {
  assert.equal(formatSpread({ hasSpread: false, spreadPct: 0 }), "—");
  assert.equal(formatSpread({ hasSpread: true, spreadPct: 0 }), "0.00%");
  assert.equal(formatSpread({ spreadPct: 1.25 }), "1.25%");
});

test("快照标明采样性质，节流暂停和过期价差不参与排序", () => {
  const radar = { enabled: true, spreadEnabled: true };
  assert.match(radarFeedNote("futures", radar, { mode: "balanced", intervalSec: 10 }), /10 秒.*漏掉短时价差/);
  assert.match(radarFeedNote("futures", radar, { mode: "economy" }), /暂停价差异动/);
  const row = { bookSource: "snapshot", bookAt: Date.now(), spreadPct: .1, hasSpread: true };
  assert.equal(formatSpread(row), "0.10%（快照）");
  assert.equal(formatSpread(row, true), "≈0.10%");
  assert.match(spreadHint(row), /盘口快照/);
  assert.equal(readMetric(row, "spreadPct"), .1);
  const paused = { ...row, bookSource: "paused", spreadPct: 0 };
  assert.equal(formatSpread(paused), "已暂停");
  assert.equal(readMetric(paused, "spreadPct"), undefined);
  assert.equal(formatSpread({ ...row, hasSpread: false }), "—");
  assert.equal(readMetric({ ...row, hasSpread: false }, "spreadPct"), undefined);
});

test("partial option volume never appears as a real ratio, including when it is zero", () => {
  assert.equal(formatVolumeRatio({ volumeRatio: 0, optionVolumeStatus: "syncing" }), "— 回补中");
  assert.equal(formatVolumeRatio({ volumeRatio: 42, optionVolumeStatus: "incomplete" }), "— 重试中");
  assert.equal(formatVolumeRatio({ volumeRatio: 0 }), "0.00x");
  assert.equal(formatVolumeRatio({ volumeRatio: 6.21 }, 1), "6.2x");
});

test("option volume labels, hints and counts describe the same recovery state", () => {
  for (const [status, label, hint, summary] of [
    ["syncing", "回补中", /正在恢复/, "正在回补成交"],
    ["incomplete", "重试中", /自动重试/, "正在重试"],
    ["partial", "等待窗口更新", /窗口边界/, "等待窗口更新"],
    ["unknown", "回补中", /正在恢复/, "正在回补成交"],
  ]) {
    const row = { optionVolumeStatus: status, optionRadarVolumeStatus: status, volumeRatio: 0 };
    assert.equal(formatVolumeRatio(row), "— " + label);
    assert.match(volumeStatusHint(status), hint);
    assert.equal(optionVolumeNote("options", [row, row]), `2 个期权合约暂不显示行情量比，并暂停「量价齐升」提醒，${summary}。`);
  }
  assert.equal(volumeStatusHint(undefined), undefined);
});

test("a minute-only boundary waits for the rolling window without reporting a retry", () => {
  const row = { optionVolumeStatus: "partial", optionRadarVolumeStatus: "partial", volumeRatio: 12 };
  assert.equal(formatVolumeRatio(row), "— 等待窗口更新");
  assert.match(volumeStatusHint("partial"), /整分钟.*窗口.*自动恢复/);
  const note = optionVolumeNote("options", [row]);
  assert.match(note, /1 个期权合约.*行情量比.*暂停.*量价齐升.*等待窗口更新/);
  assert.equal(note.match(/等待窗口更新/g).length, 1);
  assert.doesNotMatch(note, /回补中|正在回补|重试/);
  const mixed = optionVolumeNote("options", [row, { optionVolumeStatus: "syncing" }, { optionVolumeStatus: "incomplete" }, {}]);
  assert.match(mixed, /3 个期权合约.*1 个正在回补.*1 个正在重试.*1 个等待窗口更新/);
  assert.match(mixed, /1 个期权合约.*暂停.*量价齐升.*等待窗口更新/);
  assert.equal(optionVolumeNote("options", [{ volumeRatio: 12 }]), "");
});

test("option statistics and radar windows can be missing independently", () => {
  const table = { optionVolumeStatus: "partial", volumeRatio: 4 };
  const radar = { optionRadarVolumeStatus: "partial", volumeRatio: 4 };
  assert.doesNotMatch(optionVolumeNote("options", [table]), /暂停|量价齐升/);
  assert.doesNotMatch(optionVolumeNote("options", [radar]), /行情量比/);
  assert.match(optionVolumeNote("options", [radar]), /暂停.*量价齐升.*等待窗口更新/);
  assert.equal(formatVolumeRatio(table), "— 等待窗口更新");
  assert.equal(formatVolumeRatio(radar), "4.00x");
  const equalCounts = optionVolumeNote("options", [table, radar]);
  assert.equal(equalCounts.match(/1 个期权合约/g).length, 2);
  const differentCause = optionVolumeNote("options", [{ ...table, optionRadarVolumeStatus: "incomplete" }]);
  assert.match(differentCause, /行情量比.*等待窗口更新.*暂停.*量价齐升.*正在重试/);
  assert.equal(optionVolumeNote("options", [{}]), "");
  assert.equal(optionVolumeNote("futures", [table, radar]), "");
});

test("custom periods, measured magnitudes and thresholds come from each hit", () => {
  const rows = radarItems({ tags: ["30s急涨", "10m急跌", "价差异动"], hits: [
    { rule: "rise", windowSec: 30, value: 4.0001, threshold: 4.0001, cooldownSec: 600 },
    { rule: "drop", windowSec: 600, value: 6, threshold: 5, cooldownSec: 0 },
    { rule: "spread", value: 0.8, threshold: 0.7, cooldownSec: 0 },
  ] });
  assert.deepEqual(rows.map(r => r.label), ["30 秒急涨", "10 分钟急跌", "价差异动"]);
  assert.deepEqual(rows.map(r => r.detail), ["涨幅 4.0001% ≥ 4.0001%", "跌幅 6% ≥ 5%", "买卖价差 0.8% ≥ 0.7%"]);
  assert.match(rows[0].hint, /冷却 10 分钟/);
  assert.equal(rows[1].field, "alertDrop5mPct");
});

test("价差异动标签以记录的盘口来源区分快照，不受当前盘口模式影响", () => {
  const rows = radarItems({ tags: ["1m急涨", "价差异动"], bookSource: "snapshot" });
  assert.deepEqual(rows.map(r => r.label), ["1 分钟急涨", "价差异动 · 快照"]);
  assert.equal(rows[1].field, "alertSpreadPct");
});

test("volume evidence explains both conditions and the special zero floor", () => {
  const hit = { rule: "volume", value: 6.2, threshold: 5, windowSec: 120, risePct: 0.0001, baselineMin: 30, cooldownSec: 0 };
  const item = extra => radarItems({ tags: ["量价齐升"], hits: [{ ...hit, ...extra }] })[0];
  assert.equal(item().detail, "量比 6.2 ≥ 5 倍 · 2 分钟涨幅 0.0001% > 0%");
  assert.match(item().hint, /30 分钟窗口/);
  assert.match(item({ risePct: 1.2, minRisePct: 1.2 }).detail, /1.2% ≥ 1.2%/);
});

test("legacy history links to current settings without inventing old thresholds", () => {
  const [rise, volume] = radarItems({ tags: ["1m急涨", "量价齐升"], volumeRatio: 2, change1mPct: 10 });
  assert.equal(rise.label, "1 分钟急涨");
  assert.equal(rise.field, "alertChange1mPct");
  assert.equal(volume.field, "alertVolumeRatio");
  assert.equal(rise.detail + volume.hint, "");
});
