import test from "node:test";
import assert from "node:assert/strict";
import { api, setControlToken } from "../src/lib/api.ts";
import {
  backtestDraft, compilerHint, draftError, errorLocation, isPreviewStale, moveItem, newDraft,
  indicatorCatalog, nextName, nextFormulaName, optionalCondition, parseSymbols, renameField, splitActivation,
  switchActivation, switchCondition, switchOperand, thresholdValue, validateDraft,
} from "../src/lib/strategyDraft.ts";
import { linkedStrategy, stagedStrategy, templateStrategy } from "../src/lib/strategyTemplates.ts";
import { marketError, rankedRows } from "../src/lib/strategyMarket.ts";
import { formulaGroups } from "../src/lib/formulas.ts";
import { poolSnapshots, portfolioBody, portfolioDefaults, portfolioRange, recordedCoverage, replayPortfolio, selectedSymbols } from "../src/lib/portfolio.ts";

const options = { universe: "spot", symbol: "btcusdt", range: "2000b", capital: 12000 };

test("manual backtests preserve control authorization and get distinct job IDs, chart refreshes do not", async (t) => {
  const jobs = [];
  setControlToken("offline");
  t.after(() => setControlToken(""));
  t.mock.method(globalThis, "fetch", async (url, init) => {
    assert.equal(url, "/api/backtests");
    const headers = new Headers(init.headers);
    assert.equal(headers.get("Authorization"), "Bearer offline");
    assert.equal(headers.get("Content-Type"), "application/json");
    jobs.push(headers.get("X-Backtest-Id"));
    return Response.json({});
  });
  const strategy = linkedStrategy();
  await api.backtest({ ...options, strategy });
  await api.portfolioBacktest(portfolioBody(strategy, portfolioDefaults(strategy, options), "spot"));
  await api.backtest({ ...options, strategyId: strategy.id });
  assert.match(jobs[0], /^[0-9a-f]{32}$/);
  assert.match(jobs[1], /^[0-9a-f]{32}$/);
  assert.notEqual(jobs[0], jobs[1]);
  assert.equal(jobs[2], null);
});

test("portfolio requests use one capital pool, retain the inline draft and never write or place orders", async (t) => {
  const draft = linkedStrategy();
  const form = portfolioDefaults(draft, options);
  const snapshot = structuredClone(draft);
  const controller = new AbortController();
  const result = { symbols: draft.scope.symbols, finalEquity: 12600, unclosedPositions: 1, unknownBars: 4 };
  let calls = 0;
  t.mock.method(globalThis, "fetch", async (url, init) => {
    calls++;
    assert.equal(url, "/api/backtests");
    assert.equal(init.method, "POST");
    assert.equal(init.signal, controller.signal);
    const body = JSON.parse(init.body);
    assert.equal(body.symbol, undefined);
    assert.equal(body.strategyId, undefined);
    assert.deepEqual(body.strategy, snapshot);
    assert.equal(body.capital, 12000);
    assert.equal(body.universe, "spot");
    assert.equal(body.feeRate, 0.001);
    assert.equal(body.slippageBps, 0);
    assert.deepEqual(body.membership, { mode: "fixed" });
    assert.deepEqual(body.portfolio, {
      symbols: ["ETHUSDT", "BTCUSDT", "SOLUSDT"], allocation: "equal", maxPositions: 0, maxPositionPct: 0, reservePct: 0,
    });
    return Response.json(result);
  });
  assert.deepEqual(await replayPortfolio(draft, [], form, "spot", controller.signal), result);
  await assert.rejects(replayPortfolio({ ...draft, name: "" }, [], form, "spot"), /名称/);
  await assert.rejects(replayPortfolio(draft, [], { ...form, capital: "-1" }, "spot"), /初始资金/);
  assert.deepEqual(draft, snapshot);
  assert.equal(calls, 1);
});

test("relative weights belong to symbols, inactive inputs do not leak, and zero fees use the no-fee sentinel", () => {
  const draft = linkedStrategy();
  const form = { ...portfolioDefaults(draft, options), allocation: "weights", fixedSymbols: "solusdt，ethusdt  btcusdt",
    weights: { BTCUSDT: "2.5", SOLUSDT: "3", OLD: "" }, maxPositions: "2", maxPositionPct: "55", reservePct: "10",
    feePct: "0", slippageBps: "5.5", snapshots: "unfinished" };
  const weighted = portfolioBody(draft, form, "futures");
  assert.equal(weighted.feeRate, -1);
  assert.equal(weighted.slippageBps, 5.5);
  assert.deepEqual(weighted.portfolio, {
    symbols: ["SOLUSDT", "ETHUSDT", "BTCUSDT"], allocation: "weights", weights: { SOLUSDT: 3, ETHUSDT: 1, BTCUSDT: 2.5 },
    maxPositions: 2, maxPositionPct: 55, reservePct: 10,
  });
  const strategy = portfolioBody(draft, { ...form, allocation: "strategy", feePct: "0.04" }, "futures");
  assert.equal(strategy.portfolio.weights, undefined);
  assert.equal(strategy.feeRate, 0.0004);
  assert.deepEqual(strategy.membership, { mode: "fixed" });
  assert.equal(strategy.strategy.position.sizing.mode, "fixedUsdt");
});

test("historical membership modes keep unknown periods distinct from empty pools and never substitute current symbols", () => {
  const draft = templateStrategy();
  const initial = portfolioDefaults(draft, options);
  const snapshots = JSON.stringify([{ at: 900, unknown: true }, { at: 0, until: 600, symbols: ["bbb"], excluded: ["ccc"] },
    { at: 600, symbols: [] }, { at: 1200, symbols: ["aaa", "bbb"] }]);
  const form = { ...initial, mode: "inline", snapshots, candidates: "AAA，bbb" };
  const inline = portfolioBody(draft, form, "spot");
  assert.deepEqual(selectedSymbols(form), []);
  assert.equal(inline.portfolio.symbols, undefined);
  assert.deepEqual(JSON.parse(JSON.stringify(inline.membership)), { mode: "inline", snapshots: [
    { at: 0, until: 600, symbols: ["BBB"], excluded: ["CCC"] }, { at: 600, symbols: [] },
    { at: 900, unknown: true, symbols: [] }, { at: 1200, symbols: ["AAA", "BBB"] },
  ] });
  const recorded = portfolioBody(draft, { ...form, mode: "recorded" }, "spot");
  assert.deepEqual(recorded.membership, { mode: "recorded" });
  assert.equal(recorded.portfolio.symbols, undefined);
  const rebuilt = portfolioBody(draft, { ...form, tradeSymbols: "bbb", mode: "rebuild" }, "spot");
  assert.deepEqual(rebuilt.membership, { mode: "rebuild", candidates: ["AAA", "BBB"] });
  assert.deepEqual(rebuilt.portfolio.symbols, ["BBB"]);
});

test("recorded coverage is a cancellable read scoped to one market and displays both endpoints in UTC+8", async (t) => {
  const controller = new AbortController();
  t.mock.method(globalThis, "fetch", async (url, init) => {
    assert.equal(url, "/api/backtests/membership?universe=futures");
    assert.equal(init.method, "GET");
    assert.equal(init.body, undefined);
    assert.equal(init.signal, controller.signal);
    return Response.json({ universe: "futures", enabled: true, available: true, firstAt: 1735689601, lastAt: 1735775999 });
  });
  assert.deepEqual(await recordedCoverage("futures", controller.signal), {
    enabled: true, range: { first: "2025/01/01 08:00:01", last: "2025/01/02 07:59:59" },
  });
});

test("recorded coverage distinguishes empty, disabled and failed histories, with no stale market or epoch fallback", async (t) => {
  const empty = { universe: "spot", enabled: true, available: false, firstAt: 0, lastAt: 0 };
  const replies = [Response.json(empty), Response.json({ ...empty, enabled: false }), Response.json({ ...empty, universe: "futures" }),
    Response.json({ message: "行情市场已切换" }, { status: 409 })];
  t.mock.method(globalThis, "fetch", async () => replies.shift());
  assert.deepEqual(await recordedCoverage("spot"), { enabled: true, range: null });
  assert.deepEqual(await recordedCoverage("spot"), { enabled: false, range: null });
  await assert.rejects(recordedCoverage("spot"), /市场已切换/);
  await assert.rejects(recordedCoverage("spot"), /409.*市场已切换/);
});

test("a missing historical pool leaves the server error visible without retrying today's pool", async (t) => {
  const draft = templateStrategy();
  const form = { ...portfolioDefaults(draft, options), mode: "recorded" };
  const bodies = [];
  t.mock.method(globalThis, "fetch", async (_, init) => {
    bodies.push(JSON.parse(init.body));
    return Response.json({ message: "回测期间没有可用的历史监控池成分" }, { status: 400 });
  });
  await assert.rejects(replayPortfolio(draft, [], form, "spot"), /回测期间没有可用的历史监控池成分/);
  assert.deepEqual(bodies.map((body) => body.membership), [{ mode: "recorded" }]);
  assert.equal(bodies[0].portfolio.symbols, undefined);
});

test("malformed snapshot histories and invalid portfolio constraints are rejected before requests", () => {
  const row = { at: 100, symbols: ["AAA"] };
  for (const snapshots of [
    null, {}, [], [row, row], [{ ...row, until: 99 }], [{ ...row, at: 1800000000000 }], [{ ...row, typo: [] }],
    [{ ...row, excluded: ["aaa"] }], [{ ...row, symbols: ["A", "a"] }], [{ ...row, symbols: ["BTC/USDT"] }],
    [{ ...row, unknown: true }], [{ at: 1, unknown: "true" }], [{ at: 1 }], [{ symbols: [] }], [{ ...row, at: 253402300800 }], [null],
  ]) assert.throws(() => poolSnapshots(JSON.stringify(snapshots)), /快照/);
  const draft = templateStrategy(), form = portfolioDefaults(draft, options);
  for (const invalid of [
    { fixedSymbols: "" }, { fixedSymbols: "A,a" }, { fixedSymbols: "a/b" }, { fixedSymbols: Array.from({ length: 129 }, (_, i) => "S" + i).join(",") },
    { capital: "NaN" }, { capital: "0" }, { reservePct: "100" }, { maxPositions: "1.5" }, { maxPositions: "129" }, { maxPositionPct: "100.1" },
    { slippageBps: "10000" }, { feePct: "-1" }, { feePct: "100" }, { mode: "rebuild", candidates: "" }, { mode: "inline", snapshots: "bad JSON" },
    { allocation: "weights", weights: { BTCUSDT: "0" } }, { allocation: "weights", weights: { BTCUSDT: "1e308" } }, { mode: "recorded", allocation: "weights" },
  ]) assert.throws(() => portfolioBody(draft, { ...form, ...invalid }, "spot"));
});

test("portfolio ranges are based on complete strategy periods and explicit UTC+8 input times", () => {
  const now = 1800000067;
  const form = portfolioDefaults(linkedStrategy(), options, now);
  const latest = Math.floor(now / 300) * 300 - 300;
  assert.deepEqual(portfolioRange(form, "5m", now), { startTime: latest - 1999 * 300, endTime: 0 });
  const custom = { ...form, range: "custom", start: "2025-01-01T08:00", end: "2025-01-01T10:00" };
  assert.deepEqual(portfolioRange(custom, "5m", now), { startTime: 1735689600, endTime: 1735696800 });
  assert.throws(() => portfolioRange({ ...custom, start: custom.end }, "1m", now), /起始时间/);
  assert.throws(() => portfolioRange({ ...custom, end: "2025-02-30T00:00" }, "1m", now), /起止时间/);
  assert.throws(() => portfolioRange({ ...form, range: "30d" }, "1m", now), /15,000/);
  assert.doesNotThrow(() => portfolioRange({ ...custom, end: "2025-01-11T17:59" }, "1m", now));
  assert.throws(() => portfolioRange({ ...custom, end: "2025-01-11T18:00" }, "1m", now), /15,000/);
  const weekly = portfolioRange({ ...form, range: "7d" }, "1w", Date.parse("2025-01-15T00:00:00Z") / 1000);
  assert.equal(weekly.startTime, Date.parse("2025-01-06T00:00:00Z") / 1000);
});

test("linked template and JSON copies retain the explicit basket and independent periods with scanning disabled", () => {
  const original = linkedStrategy();
  assert.equal(original.enabled, false);
  const draft = newDraft(JSON.parse(JSON.stringify({ ...original, enabled: true })), [original.id]);
  assert.equal(draft.enabled, false);
  assert.notEqual(draft.id, original.id);
  assert.equal(draftError(draft, []), "");
  assert.equal(draft.timeframe, "5m");
  assert.equal(draft.scope.symbols[0], "ETHUSDT");
  assert.deepEqual(draft.sources.btcUp, { symbol: "BTCUSDT", timeframe: "1h", expr: "close > open" });
  assert.deepEqual(draft.sources.localStrong, { timeframe: "15m", expr: "close > open" });
  assert.deepEqual(draft.rankings.strengthRank, {
    symbols: ["BTCUSDT", "ETHUSDT", "SOLUSDT"], timeframe: "1h", expr: "changePct(1)", order: "desc",
  });
  assert.equal(draft.entryRules[0].whenExpr, "btcUp && localStrong && strengthRank <= $top && close > open");
  assert.equal(draft.params.top, 2);
});

test("market validation catches malformed imports, duplicates and invalid group settings before preview", () => {
  const draft = linkedStrategy();
  for (const sources of [null, [], { bad: null }, { bad: { expr: "   " } }, { "A$B": { expr: "open" } },
    { top: { expr: "close" } }, { ["测".repeat(22)]: { expr: "open" } }, { one: { expr: "close", timeframe: "7h" } },
    { one: { expr: "close", symbol: "BTC,ETH" } }, { one: { expr: "close", symbols: ["BTCUSDT"] } }]) {
    assert.equal(errorLocation(marketError({ ...draft, sources })).id, "sources");
  }
  assert.match(marketError({ ...draft, variables: { btcUp: "close" } }), /重复/);
  assert.match(marketError({ ...draft, rankings: { btcUp: { expr: "close" } } }), /重复/);
  const sources = Object.fromEntries(Array.from({ length: 32 }, (_, i) => ["s" + i, { expr: "low" }]));
  assert.equal(marketError({ sources }), "");
  assert.match(marketError({ ...draft, sources }), /32/);
  for (const invalid of [
    { minMembers: -1 }, { minMembers: 1.5 }, { symbols: ["AAA"], minMembers: 2 }, { order: "high" },
    { symbols: "BTC" }, { symbols: [null] }, { symbols: ["eth", "ETH"] }, { symbol: "BTC" },
    { symbols: Array.from({ length: 129 }, (_, i) => "S" + i) },
  ]) {
    const issue = draftError({ ...draft, rankings: { strengthRank: { expr: "high", ...invalid } } }, []);
    assert.equal(errorLocation(issue).target, "rankings-strengthRank");
  }
  assert.equal(marketError({ sources: { 行情: { expr: "close", symbol: "", timeframe: "" } },
    rankings: { relative: { expr: "changePct(1)", minMembers: 0 }, fast: { expr: "low", timeframe: "1w", order: "asc", minMembers: 2 } } }), "");
  assert.match(compilerHint("sources.a.expr: only K-line fields, indicators and $parameters are available"), /K 线/);
  assert.match(compilerHint("rankings.r.expr: ranking score must be a number"), /数值/);
  assert.match(marketError({ sources: { price: { expr: "close", sybmol: "ETHUSDT" } } }), /无法识别/);
  assert.match(marketError({ rankings: { place: { expr: "close" } }, scope: { type: "symbol", symbols: ["ETH", "BTC/USDT"] } }), /格式无效/);
  assert.match(marketError({ rankings: { place: { expr: "close", minMembers: 3 } }, scope: { type: "symbol", symbols: ["ETH", "BTC"] } }), /最少有效数/);
  assert.equal(errorLocation("HTTP 400: sources.btcUp.expr: unknown variable").target, "sources-btcUp");
  assert.equal(errorLocation("variables.a: unknown variable sources").id, "variables");
});

test("market aliases are insertable by name, while market expressions see only their own candles and parameters", () => {
  const source = {
    ...linkedStrategy(), variables: { other: "close" }, scaleOutCount: 2,
    metas: [{ name: "spreadPct", liveOnly: true }, { name: "ma", outputs: ["value"], params: [{ default: 5 }] }],
  };
  assert.equal(nextFormulaName(source, "rank"), "rank1");
  assert.equal(nextFormulaName({ ...source, params: { rank1: 5 }, variables: { rank3: "open" } }, "rank"), "rank4");
  assert.equal(nextFormulaName({ ...source, sources: { v1: { expr: "close" } } }, "v"), "v2");
  const codes = (seriesOnly) => formulaGroups(source, true, undefined, seriesOnly).flatMap(([, items]) => items.map(([code]) => code));
  const global = codes(false), local = codes(true);
  for (const code of ["btcUp", "localStrong", "strengthRank", "other", "entryPrice", "scaledOut(2)", "spreadPct"]) {
    assert.ok(global.includes(code), code);
    assert.ok(!local.includes(code), code);
  }
  for (const code of ["$top", "close", "ma(5)", "maS(5)"]) assert.ok(local.includes(code), code);
});

test("ranking display preserves backend tie order and suppresses failed or incomplete ranks", () => {
  const rows = [{ rank: 2, symbol: "ETH", score: 0 }, { rank: 1, symbol: "BTC", score: 0 }];
  assert.deepEqual(rankedRows({ rows, missing: ["SOL"] }), [rows[1], rows[0]]);
  assert.equal(rows[0].rank, 2);
  assert.deepEqual(rankedRows({ rows, error: "insufficient members" }), []);
  assert.deepEqual(rankedRows({ rows: null }), []);
  assert.deepEqual(rankedRows({ rows: [rows[0]] }), []);
  assert.deepEqual(rankedRows({ rows: [{ rank: 1, symbol: "BTC", score: null }] }), []);
});

test("market alias collisions cannot replace definitions and condition mode switches keep both drafts", () => {
  const draft = linkedStrategy();
  draft.variables = { trend: "btcUp && localStrong" };
  const original = structuredClone(draft);
  const occupied = [draft.params, draft.variables, draft.sources, draft.rankings];
  for (const name of ["top", "trend", "localStrong", "strengthRank"]) {
    assert.equal(renameField(draft.sources, "btcUp", name, occupied), null);
  }
  assert.equal(renameField(draft.params, "top", "strengthRank", occupied), null);
  assert.equal(renameField(draft.variables, "trend", "btcUp", occupied), null);
  const renamed = renameField(draft.sources, "btcUp", "btcTrend", occupied);
  assert.deepEqual(renamed, { btcTrend: draft.sources.btcUp, localStrong: draft.sources.localStrong });
  const expr = { whenExpr: draft.entryRules[0].whenExpr };
  const tree = switchCondition(expr, {}, false, "false");
  assert.deepEqual(tree.when, { expr: expr.whenExpr });
  const edited = { when: { all: [tree.when, { expr: "trend && strengthRank == 1" }] } };
  const restored = switchCondition(edited, expr, true, "false");
  assert.deepEqual(JSON.parse(JSON.stringify(restored)), expr);
  assert.deepEqual(JSON.parse(JSON.stringify(switchCondition(restored, edited, false, "false"))), edited);
  assert.deepEqual(draft, original);
});

test("market backtest sends the complete draft and preserves false values, zero scores and UTC timestamps", async (t) => {
  const draft = linkedStrategy();
  const marketSnapshot = {
    asOf: 1800000300,
    sources: [{ name: "btcUp", symbol: "BTCUSDT", timeframe: "1h", closedAt: 1800000000, value: false }],
    rankings: [{ name: "strengthRank", timeframe: "1h", closedAt: 1800000000, order: "desc",
      rows: [{ symbol: "BTCUSDT", rank: 1, score: 0 }], missing: ["SOLUSDT"] }],
  };
  t.mock.method(globalThis, "fetch", async (url, init) => {
    const body = JSON.parse(init.body);
    if (url.endsWith("/validate")) {
      assert.deepEqual(body, draft);
      return Response.json({ ok: true });
    }
    assert.equal(url, "/api/backtests");
    assert.deepEqual(body.strategy, draft);
    return Response.json({ marketSnapshot });
  });
  const result = await backtestDraft(draft, [], options);
  assert.deepEqual(result.marketSnapshot, marketSnapshot);
});

test("the staged template is disabled and combines named formulas, shifted indicators and sequential windows", () => {
  const draft = stagedStrategy();
  assert.equal(draft.enabled, false);
  assert.equal(draftError(draft, []), "");
  assert.equal(draft.variables.fastLine, "ma($fast)");
  const [rule] = draft.entryRules;
  assert.match(rule.when.all[0].expr, /upTrend/);
  assert.equal(rule.when.all[1].atom.rightBarsAgo, 1);
  assert.equal(rule.when.all[1].atom.value.indicator.params.window, "$slow");
  assert.deepEqual(rule.stages.map((stage) => stage.withinBars), [6, 3]);
  assert.match(draft.exits.onSignalExpr, /scaledOut\(1\)/);
  assert.equal(draft.exits.scaleOut.length, 1);
  const reversed = moveItem(rule.stages, 1, 0);
  assert.deepEqual(reversed.map((stage) => stage.withinBars), [3, 6]);
  assert.equal(rule.stages[0].withinBars, 6);
});

test("switching modes restores both drafts, including incomplete edits, and serializes one mode", () => {
  const tree = { when: { all: [{ not: { expr: "close < open" } }, templateStrategy().entryRules[0].when] } };
  const first = switchCondition(tree, {}, true, "close > ma(20)");
  assert.deepEqual(JSON.parse(JSON.stringify(first)), { whenExpr: "close > ma(20)" });
  const edited = { ...first, whenExpr: "" };
  const restored = switchCondition(edited, tree, false, "");
  assert.deepEqual(JSON.parse(JSON.stringify(restored)), tree);
  assert.equal(switchCondition(restored, edited, true, "fallback").whenExpr, "");
  const fromFormula = switchCondition({ whenExpr: "isLong" }, {}, false, "");
  assert.deepEqual(fromFormula.when, { expr: "isLong" });
});

test("names, rule IDs and imported strategies never overwrite an existing value", () => {
  assert.equal(nextName("rule-", ["rule-1", "rule-3"]), "rule-4");
  const original = { fast: 5, slow: 20 };
  assert.equal(renameField(original, "slow", "fast"), null);
  assert.deepEqual(renameField(original, "fast", "fastPeriod"), { fastPeriod: 5, slow: 20 });
  assert.deepEqual(Object.keys(renameField(original, "fast", "speed")), ["speed", "slow"]);
  const source = { ...templateStrategy(), id: "sample", enabled: true, version: 7 };
  const copy = newDraft(source, ["sample", "sample-3"]);
  assert.equal(copy.id, "sample-4");
  assert.equal(copy.enabled, false);
  assert.equal(copy.version, 1);
  assert.equal(source.enabled, true);
  assert.match(draftError(source, ["sample"]), /ID/);
  source.entryRules.push({ ...source.entryRules[0] });
  assert.match(draftError(source, []), /entryRules\[1\].id/);
});

test("activation restores separate and unified conditions and actions, sharing only the window", () => {
  const unified = { holdBars: 6, entrySide: "LONG", whenExpr: "close > open" };
  const split = switchActivation(unified);
  assert.equal(splitActivation(split), true);
  assert.equal(split.entrySide, "AUTO");
  assert.equal(split.longWhenExpr, unified.whenExpr);
  assert.equal(split.whenExpr, undefined);
  delete split.shortWhen;
  split.shortWhenExpr = "close < prevClose";
  split.holdBars = 14;
  const restored = switchActivation(split, unified);
  assert.deepEqual(restored, { ...unified, holdBars: 14 });
  assert.deepEqual(switchActivation(restored, split), split);
  const onlyShort = { holdBars: 4, shortWhenExpr: "" };
  assert.equal(switchActivation(onlyShort).whenExpr, "");
  assert.equal(switchActivation({ holdBars: 6, whenExpr: "true" }).entrySide, "NONE");
});

test("disabled conditions omit both alternatives on the wire and retain incomplete edits in memory", () => {
  for (const saved of [{ whenExpr: "" }, { whenExpr: "isShort" }, { when: { all: [{ expr: "close > open" }] } }]) {
    assert.equal(JSON.stringify({ ...saved, ...optionalCondition(false, saved) }), "{}");
    assert.deepEqual(optionalCondition(true, saved), saved);
  }
});

test("missing indicator metadata never substitutes a different catalog", () => {
  assert.deepEqual(indicatorCatalog(), []);
  assert.deepEqual(indicatorCatalog(null), []);
  assert.deepEqual(indicatorCatalog([]), []);
  const data = [{ name: "custom", params: null, outputs: ["first", "second"], exprNames: ["x", "y"] }];
  assert.deepEqual(indicatorCatalog(data), [{ ...data[0], params: [] }]);
  assert.equal(data[0].params, null);
});

test("right thresholds retain the parameter reference when switching to an indicator and back", () => {
  const scalar = { value: thresholdValue("$threshold"), rightBarsAgo: undefined };
  assert.deepEqual(scalar.value, { param: "threshold" });
  assert.deepEqual(thresholdValue(0), { const: 0 });
  assert.deepEqual(thresholdValue("missing"), {});
  const indicator = { ...switchOperand(scalar), rightBarsAgo: 3 };
  const restored = { ...indicator, ...switchOperand(indicator, scalar) };
  assert.deepEqual(restored, scalar);
  assert.deepEqual(switchOperand(restored, indicator), indicator);
});

test("successful validation returns history advisories without blocking use of the draft", async (t) => {
  const warnings = ["所需历史 K 线超过后台可用窗口"];
  const paths = [];
  t.mock.method(globalThis, "fetch", async (url) => {
    paths.push(url);
    return Response.json(url.endsWith("/validate") ? { ok: true, warnings } : { warnings });
  });
  const draft = templateStrategy();
  assert.deepEqual(await validateDraft(draft, []), { warnings });
  assert.deepEqual((await backtestDraft(draft, [], options)).warnings, warnings);
  assert.deepEqual(paths, ["/api/strategies/validate", "/api/strategies/validate", "/api/backtests"]);
});

test("local validation locates empty nested leaves, confirmation windows and symbols", () => {
  assert.deepEqual(parseSymbols("btcUSDT， ethUsdt, btcUsdt "), ["BTCUSDT", "ETHUSDT"]);
  const draft = stagedStrategy();
  const rule = draft.entryRules[0];
  rule.stages[1].whenExpr = " ";
  assert.equal(errorLocation(draftError(draft, [])).id, "stage-0-1");
  rule.stages[0].withinBars = 0;
  assert.equal(errorLocation(draftError(draft, [])).id, "stage-0-0");
  rule.confirmExpr = "";
  assert.match(draftError(draft, []), /confirm/);
  rule.when = { all: [{ not: { expr: "" } }] };
  assert.match(draftError(draft, []), /when/);
  rule.when = { atom: { indicator: "changePct", op: "le", value: {} } };
  assert.match(draftError(draft, []), /when/);
  rule.when.atom.value.const = -1.5;
  assert.match(draftError(draft, []), /confirm/);
  draft.scope = { type: "symbol", symbols: [] };
  assert.equal(errorLocation(draftError(draft, [])).id, "basic");
  assert.equal(errorLocation("entryRules[3].stages[2].whenExpr: expected a series").id, "stage-3-2");
  assert.equal(errorLocation("variables.avg: unknown strategy param").id, "variables");
  assert.match(compilerHint("entryRules[1]: expression must return bool"), /比较/);
  assert.match(compilerHint("position values are only available in exit expressions"), /离场/);
});

test("formula suggestions use registered aliases, defaults and exit-only fields", () => {
  const source = {
    params: { fast: 8 }, variables: { trend: "ma($fast)", other: "trend > close" }, scaleOutCount: 2,
    metas: [
      { name: "multi", label: "多列指标", outputs: ["a", "b"], exprNames: ["firstVal", "secondVal"], params: [{ default: 6 }] },
      { name: "spreadPct", label: "价差", outputs: ["value"], params: [], liveOnly: true },
      { name: "close", label: "收盘价", outputs: ["value"] },
    ],
  };
  const codes = (exit, editing) => formulaGroups(source, exit, editing).flatMap(([, items]) => items.map(([code]) => code));
  const entry = codes(false, "other");
  for (const code of ["$fast", "trend", "firstVal(6)", "secondValS(6)", "spreadPct", "closeS()"]) assert.ok(entry.includes(code), code);
  for (const code of ["other", "spreadPctS()", "entryPrice", "scaledOut(1)"]) assert.ok(!entry.includes(code), code);
  const exit = codes(true);
  for (const code of ["entryPrice", "barsHeld", "pnlPct", "isLong", "isShort", "peak", "trough", "scaledOut(2)"]) assert.ok(exit.includes(code), code);
  assert.ok(!exit.includes("scaledOut(3)"));
});

test("draft backtest validates first, sends the unsaved definition and never creates or updates a strategy", async (t) => {
  const requests = [];
  t.mock.method(globalThis, "fetch", async (url, init) => {
    requests.push({ url, method: init.method, body: JSON.parse(init.body) });
    return Response.json(url.endsWith("/validate") ? { ok: true } : { warnings: ["历史数据不足"] });
  });
  const draft = stagedStrategy();
  const result = await backtestDraft(draft, [], options);
  assert.deepEqual(result.warnings, ["历史数据不足"]);
  assert.deepEqual(requests.map(({ url, method }) => [url, method]), [
    ["/api/strategies/validate", "POST"], ["/api/backtests", "POST"],
  ]);
  const body = requests[1].body;
  assert.deepEqual(body.strategy, draft);
  assert.ok(!Object.hasOwn(body, "strategyId"));
  assert.equal(body.symbol, "BTCUSDT");
  assert.equal(body.universe, "spot");
  assert.equal(body.interval, draft.timeframe);
  assert.equal(body.capital, options.capital);
  assert.ok(Math.abs(Math.floor(Date.now() / 1000) - body.startTime - 2000 * 300) <= 1);
});

test("failed local or server validation blocks trial runs", async (t) => {
  const sent = [];
  t.mock.method(globalThis, "fetch", async (url) => {
    sent.push(url);
    return Response.json({ ok: false, error: "variables.a: cyclic variable reference" });
  });
  const draft = stagedStrategy();
  await assert.rejects(() => validateDraft(draft, [draft.id]), /ID/);
  assert.equal(sent.length, 0);
  await assert.rejects(() => backtestDraft(draft, [], options), /cyclic/);
  assert.deepEqual(sent, ["/api/strategies/validate"]);
});

test("preview results become stale after edits, market switches or changed backtest settings", () => {
  const draft = stagedStrategy();
  const checked = { draft, options };
  assert.equal(isPreviewStale(checked, draft, { ...options }), false);
  assert.equal(isPreviewStale(checked, { ...draft, timeframe: "1h" }, options), true);
  for (const patch of [{ symbol: "ETHUSDT" }, { universe: "futures" }, { capital: 1500 }, { range: "24h" }]) {
    assert.equal(isPreviewStale(checked, draft, { ...options, ...patch }), true);
    assert.equal(isPreviewStale({ draft }, draft, { ...options, ...patch }), false);
  }
});
