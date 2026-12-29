import assert from "node:assert/strict";
import test from "node:test";
import { findFormulas, formulaExamples, formulaGroups } from "../src/lib/formulas.ts";

const source = {
  metas: [
    { name: "ema", label: "EMA 指数均线", outputs: ["value"], params: [{ default: 20 }] },
    { name: "ma", label: "MA 简单均线", outputs: ["value"], params: [{ default: 30 }] },
    { name: "changePct", label: "涨跌幅%", outputs: ["value"], params: [{ default: 1 }] },
    { name: "spreadPct", label: "价差", liveOnly: true },
  ],
  variables: { myTrend: "close > ma(20)" },
  params: { cutoff: 3 },
  scaleOutCount: 1,
};
const codes = groups => groups.flatMap(([, items]) => items.map(([code]) => code));
const suggestions = (groups, numeric = false) => codes([formulaExamples(groups, numeric)]);

test("quick examples respect the current trigger, exit and result type", () => {
  const normal = formulaGroups(source, false);
  const tick = formulaGroups(source, false, undefined, false, { type: "trade" });
  const exit = formulaGroups(source, true, undefined, false, { type: "mark" });
  const rolling = 'changePct("1h") >= 20';
  assert.equal(suggestions(tick)[0], rolling);
  assert.ok(!suggestions(normal).includes(rolling));
  assert.ok(suggestions(normal).includes("close >= open * 1.2"));
  assert.ok(suggestions(exit).includes("pnlPct >= 3"));
  assert.ok(!suggestions(tick).includes("pnlPct >= 3"));
  const numeric = suggestions(normal, true);
  assert.ok(numeric.includes("ma(30)"), "the registered indicator default must be preserved");
  assert.ok(numeric.includes("changePct(1)"));
  assert.ok(numeric.every(code => !code.includes(">=") && !code.startsWith("cross")));
});

test("search by intent, mixed Chinese and code, or exact formula without duplicate suggestions", () => {
  const groups = formulaGroups(source, false);
  const before = codes(groups);
  const search = query => codes(findFormulas(groups, query));
  assert.deepEqual(search("  MA5 金叉  "), ["crossUp(maS(5), maS(20))"]);
  assert.deepEqual(search("死叉"), ["crossDown(maS(5), maS(20))"]);
  assert.deepEqual(search("上涨 20%"), ["close >= open * 1.2"]);
  assert.deepEqual(search("放量"), ["volumeRatio(20) >= 2"]);
  assert.equal(search("MA")[0], "ma(30)");
  assert.equal(search("涨幅 指标")[0], "changePct(1)");
  assert.deepEqual(search("不存在"), []);
  assert.deepEqual(codes(groups), before, "search must preserve browsing order");
});

test("global search never exposes unavailable fields or edits insertion text", () => {
  const market = formulaGroups(source, true, undefined, true, { type: "trade" });
  for (const word of ["price", "myTrend", "pnlPct", "滚动", "spreadPct"]) {
    assert.deepEqual(findFormulas(market, word), []);
  }
  assert.deepEqual(codes(findFormulas(market, "$cutoff")), ["$cutoff"]);
  assert.deepEqual(codes(findFormulas(market, "并且")), [" && "]);
  assert.deepEqual(findFormulas(formulaGroups(source, false, "myTrend"), "myTrend"), []);
});
