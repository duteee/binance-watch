import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { api, setControlToken } from "../src/lib/api.ts";
import { rollingStrategy, templateStrategy } from "../src/lib/strategyTemplates.ts";
import { defaultEdge, initialMetric, metricExpression, modelNames, parseMetric, triggerFor, triggerLabels } from "../src/lib/eventRules.ts";
import { canSample, eventRange, needsReplay, parseExecutionHistory, parseReplay, selectedReplay } from "../src/lib/eventReplay.ts";
import { backtestDraft, draftError, errorLocation, isPreviewStale } from "../src/lib/strategyDraft.ts";
import { formulaGroups } from "../src/lib/formulas.ts";
import { portfolioBody, portfolioDefaults } from "../src/lib/portfolio.ts";

const options = { universe: "spot", symbol: "BTCUSDT", range: "2000b", capital: 1000 };
const event = { type: "trade", timeMs: 1767225610000, symbol: "BTCUSDT", price: 91000, volume: 0.15 };
const later = { ...event, timeMs: event.timeMs + 3600000, price: 115000 };

test("a price guard needs trades even when the entry only checks closes", () => {
  const draft = templateStrategy();
  draft.exits = { intrabar: true };
  assert.match(draftError(draft, []), /intrabar/);
  draft.exits.stopLoss = { mode: "percent", value: 2 };
  assert.equal(needsReplay(draft), true);
  draft.position.allowPyramid = true;
  draft.position.scaleIn = [{ atPct: 2, fraction: .5 }, { atPct: 2, fraction: .5 }];
  assert.match(draftError(draft, []), /scaleIn/);
  draft.position.scaleIn[1].atPct = 3;
  assert.equal(draftError(draft, []), "");
  draft.entryRules[0].confirmClock = "event";
  assert.match(draftError(draft, []), /confirmClock/);
});

test("shared portfolio requests include extra strategy clocks and keep execution settings separate from saved rules", () => {
  const draft = templateStrategy();
  const extra = { ...rollingStrategy(), id: "intrabar", timeframe: draft.timeframe };
  const history = { funding: [{ symbol: event.symbol, timeMs: event.timeMs, ratePct: 0.01, markPrice: event.price }] };
  const execution = parseExecutionHistory(JSON.stringify(history));
  const form = portfolioDefaults(draft, { ...options, execution });
  form.additionalStrategies = [extra];
  assert.throws(() => portfolioBody(draft, form, options.universe), /事件/);
  form.eventReplay = { mode: "events", events: [event, later] };
  const body = portfolioBody(draft, form, options.universe);
  assert.deepEqual(body.execution, history);
  assert.equal(body.eventReplay, form.eventReplay);
  assert.deepEqual(body.additionalStrategies, [extra]);
  assert.equal(body.strategy.execution, undefined);
  assert.equal(isPreviewStale({ draft, options }, draft, { ...options, execution }), true);
  form.additionalStrategies = [draft];
  assert.throws(() => portfolioBody(draft, form, options.universe), /ID/);
  assert.throws(() => parseExecutionHistory('{"funding":[],"funding":[]}'), /重复/);
  assert.throws(() => parseExecutionHistory('{"margin":{"leverage":100}}'), /仅支持/);
});

test("the rolling example waits for a live edge, then uses a separate 5m MA5/20 close without a profit gate", () => {
  const draft = rollingStrategy();
  const sample = JSON.parse(readFileSync(new URL("../../docs/examples/rolling-ma.json", import.meta.url), "utf8"));
  assert.deepEqual(sample, { ...draft, id: "rolling-ma" });
  assert.equal(draft.enabled, false);
  assert.equal(draftError(draft, []), "");
  const [rule] = draft.entryRules;
  assert.equal(rule.side, "LONG");
  assert.deepEqual(rule.trigger, { type: "trade", edge: "rising" });
  assert.equal(rule.when.expr, 'changePct("1h") >= 20');
  assert.deepEqual(parseMetric(rule.when.expr), initialMetric("trade"));
  assert.deepEqual(draft.exits.trigger, { type: "barClose", timeframe: "5m" });
  assert.equal(draft.exits.takeProfit, undefined);
  assert.deepEqual(draft.exits.onSignal.atom, {
    indicator: "ma", params: { period: 5 }, op: "crossDown",
    value: { indicator: { indicator: "ma", params: { period: 20 } } },
  });
  draft.exits.trigger.profitOnly = true;
  assert.equal(draftError(draft, []), "");
  delete draft.exits.onSignal;
  assert.equal(errorLocation(draftError(draft, [])).id, "exits");
});

test("an explicit trigger protects event fields without changing legacy aliases or dollar parameters", () => {
  for (const name of ["price", "eventValue"]) {
    for (const field of ["variables", "sources", "rankings"]) {
      const draft = rollingStrategy();
      draft.params = { [name]: 1 };
      assert.equal(draftError(draft, []), "");
      draft[field] = { [name]: field === "variables" ? "close" : { expr: "close" } };
      assert.match(draftError(draft, []), /事件字段重名/);
    }
    const legacy = templateStrategy();
    legacy.variables = { [name]: "close" };
    assert.equal(draftError(legacy, []), "");
  }
});

test("trigger defaults are isolated and malformed timers, model names and close intervals are located", () => {
  const draft = templateStrategy();
  const rule = draft.entryRules[0];
  assert.equal(needsReplay(draft), false);
  assert.equal(selectedReplay(draft, { mode: "sampled" }), undefined);
  for (const type of Object.keys(triggerLabels)) {
    const trigger = triggerFor(type);
    assert.equal(defaultEdge(type), ["trade", "mark"].includes(type) ? "rising" : "level");
    rule.trigger = trigger;
    assert.equal(draftError(draft, []), "");
    assert.equal(needsReplay(draft), type !== "barClose");
    const metric = initialMetric(type);
    assert.equal(metricExpression(parseMetric(metricExpression(metric))), metricExpression(metric));
  }
  draft.exits = { trigger: triggerFor("external"), onSignalExpr: 'feature("score") < 0.1' };
  assert.deepEqual(modelNames(draft), ["alpha"]);
  for (const trigger of [{ type: "missing" }, { type: ["trade"] }, { type: "trade", edge: null }, { type: "external", model: true },
    { type: "trade", model: "other" }, { type: "timer", everySec: 60, timeframe: "1m" },
    { type: "mark", profitOnly: true }, { type: "trade", everySec: 0 }, { type: "fill", edeg: "level" },
    { type: "timer", everySec: -1 }, { type: "timer", everySec: 1.2 },
    { type: "timer", everySec: 86401 }, { type: "external", model: "foo!" }, { type: "barClose", timeframe: "7m" }]) {
    rule.trigger = trigger;
    assert.equal(errorLocation(draftError(draft, [])).id, "entry-0");
  }
});

test("complex formulas stay untouched and trigger hints honor signal type and market-only scope", () => {
  for (const text of ['volumeRatio("5m", 20) >= 1.5', 'feature("beta") < $limit', 'highest("90s") > 12',
    'lowest("1h") <= -3.25', "price != 0", "pnlPct == 1", "eventValue > 0.01"]) {
    assert.equal(metricExpression(parseMetric(text)), text);
  }
  for (const text of ["price > 0 && close > open", 'changePct("1h") > max(1, 2)', 'feature("a") > 2 || true', "changePct(1) > 5"]) {
    assert.equal(parseMetric(text), undefined);
  }
  const codes = (type, local = false) => formulaGroups({ metas: [], scaleOutCount: 0 }, false, undefined, local, triggerFor(type))
    .flatMap(([, hints]) => hints.map(([code]) => code));
  assert.ok(codes("external").includes('feature("score")'));
  assert.ok(!codes("trade").includes('feature("score")'));
  assert.ok(codes("trade").includes('changePct("1h") >= 20'));
  assert.ok(!codes("trade", true).includes("price"));
  assert.ok(codes("timer").includes('cooldown("30s")'));
});

test("event files validate rows and chronological order without sorting or silently replacing a failed import", () => {
  const replay = parseReplay(JSON.stringify([event, later]));
  assert.deepEqual(replay, parseReplay([event, later].map(row => JSON.stringify(row)).join("\n")));
  assert.deepEqual(replay.events, [event, later]);
  assert.deepEqual(eventRange(replay, "1m"), { startTime: 1767225600, endTime: 1767229200 });
  assert.deepEqual(eventRange(replay, "1m", 60), { startTime: 1767225600, endTime: 1767232800 });
  for (const rows of [[], [null], [later, event], [{ ...event, token: "bad" }], [{ ...event, type: "barClose" }], [{ ...event, type: ["trade"] }],
    [{ ...event, timeMs: event.timeMs / 1000 }], [{ ...event, price: -1 }], [{ ...event, type: "external" }],
    [{ ...event, type: "fill", value: 0 }], [{ ...event, id: "中".repeat(86) }], [{ ...event, value: 42 }],
    [{ ...event, type: "external", model: "alpha", features: { score: null } }],
    [{ ...event, type: "external", model: "alpha", features: { score: "1" } }]]) {
    assert.throws(() => parseReplay(JSON.stringify(rows)));
  }
  const row = JSON.stringify({ ...event, type: "external", model: "alpha", features: { score: 1 } });
  assert.throws(() => parseReplay(row.replace('"score":1', '"score":1,"sc\\u006fre":0')), /重复字段/);
  assert.throws(() => parseReplay(row.replace('"external"', '"external","type":"external"')), /重复字段/);
  const special = { ...event, id: 'test {"type":"trade"}' };
  assert.deepEqual(parseReplay(JSON.stringify(special)).events, [special]);
});

test("event backtests require explicit precision and pass the same data to single and portfolio previews", async t => {
  const draft = rollingStrategy();
  const events = parseReplay(JSON.stringify([event, later]));
  const sampled = { mode: "sampled" };
  const calls = [];
  t.mock.method(globalThis, "fetch", async (path, init) => {
    calls.push([path, JSON.parse(init.body)]);
    return Response.json({ ok: true, warnings: ["精度提示"] });
  });
  await assert.rejects(backtestDraft(draft, [], options), /事件文件/);
  assert.equal(calls.length, 0);
  for (const eventReplay of [events, sampled]) {
    const opts = { ...options, eventReplay };
    const result = await backtestDraft(draft, [], opts);
    assert.deepEqual(result.warnings, ["精度提示"]);
    assert.deepEqual(calls.at(-2)[1], draft);
    const single = calls.at(-1)[1];
    assert.deepEqual(single.eventReplay, eventReplay);
    const group = portfolioBody(draft, portfolioDefaults(draft, opts), opts.universe);
    assert.deepEqual(group.eventReplay, eventReplay);
    if (eventReplay.mode === "events") {
      assert.equal(group.startTime, single.startTime);
      assert.equal(group.endTime, single.endTime);
    }
    assert.equal(isPreviewStale({ draft, options: opts }, draft, options), true);
  }
  assert.equal(canSample({ ...draft, timeframe: "5m" }), false);
  for (const type of ["mark", "fill", "position", "funding", "external", "timer"]) {
    draft.entryRules[0].trigger = { ...triggerFor(type), ...(type === "timer" ? { everySec: 5 } : {}) };
    assert.throws(() => selectedReplay(draft, sampled), /事件文件/);
  }
});

test("model credentials are sent only on scoped administration calls and never become the terminal session", async t => {
  const scope = { strategyId: "study", version: 2, model: "alpha", symbol: "BTCUSDT", universe: "spot" };
  setControlToken("offline");
  t.after(() => setControlToken(""));
  const calls = [];
  t.mock.method(globalThis, "fetch", async (path, init) => {
    assert.equal(init.headers.get("Authorization"), "Bearer offline");
    calls.push([path, init.method, init.body && JSON.parse(init.body)]);
    return Response.json(init.method === "POST" ? { token: "sample", grant: scope } : []);
  });
  assert.equal((await api.grantModel(scope)).token, "sample");
  await api.modelGrants();
  await api.revokeModel("model/1");
  assert.deepEqual(calls, [["/api/models", "POST", scope], ["/api/models", undefined, undefined],
    ["/api/models/model%2F1", "DELETE", undefined]]);
});
