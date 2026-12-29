import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { draftError, errorLocation, newDraft, switchActivation, switchCondition } from "../src/lib/strategyDraft.ts";
import { permanentReversalStrategy, hotPoolMaStrategy } from "../src/lib/strategyTemplates.ts";
import {
  conditionLabel, opensImmediately, renameState, stateInUse, triggerLabel, workflowError, workflowImportError, workflowForRules, workflowShortWarning,
} from "../src/lib/strategyWorkflow.ts";

test("the activation and reversal editor opens the exact disabled engine fixture", () => {
  const draft = permanentReversalStrategy();
  const exported = JSON.parse(readFileSync(new URL("../../docs/examples/permanent-reversal.json", import.meta.url), "utf8"));
  assert.deepEqual(draft, exported);
  assert.equal(draftError(draft, []), "");
  assert.equal(draft.enabled, false);
  assert.equal(draft.activation.holdBars, undefined);
  assert.equal(draft.activation.permanent, true);
  assert.equal(draft.activation.firstSide, "LONG");
  assert.equal(draft.position.reverseOnOpposite, true);
  assert.deepEqual(draft.entryRules.map(r => conditionLabel(r.when)), ["MA(5) 上穿 MA(20)", "MA(5) 下穿 MA(20)"]);
  const copy = newDraft({ ...exported, enabled: true }, [draft.id]);
  assert.equal(copy.enabled, false);
  assert.notEqual(copy.id, draft.id);
  assert.deepEqual(copy.workflow, draft.workflow);
  assert.equal(errorLocation("workflow.routes[1] missing").id, "workflow");
});

test("switching activation modes shares the duration and first fill direction only", () => {
  const a = permanentReversalStrategy().activation;
  const split = switchActivation(a);
  assert.equal(split.entrySide, "NONE");
  assert.equal(split.permanent, true);
  assert.equal(split.firstSide, "LONG");
  assert.equal(split.holdBars, undefined);
  const restored = switchActivation({ ...split, firstSide: "SHORT", permanent: undefined, holdBars: 9 }, a);
  assert.equal(restored.firstSide, "SHORT");
  assert.equal(restored.permanent, undefined);
  assert.equal(restored.holdBars, 9);
  assert.equal(restored.whenExpr, a.whenExpr);
  assert.equal(opensImmediately({ shortWhenExpr: "true", holdBars: 2 }), true);
  assert.equal(opensImmediately(a), false);
  assert.equal(draftError(hotPoolMaStrategy(), []), "");
  const draft = permanentReversalStrategy();
  for (const patch of [{ holdBars: 10 }, { permanent: false }, { entrySide: "AUTO" }, { firstSide: "BOTH" }]) {
    assert.match(workflowError({ ...draft, activation: { ...a, ...patch } }), /activation/);
  }
});

test("short entries and reversals show market-specific live permissions", () => {
  const draft = permanentReversalStrategy();
  assert.match(workflowShortWarning(draft, "spot"), /不支持开空/);
  assert.match(workflowShortWarning(draft, "margin"), /自动开仓.*授权借币.*全仓借币开空/);
  assert.match(workflowShortWarning(draft, "options"), /单独授权期权卖方/);
  assert.equal(workflowShortWarning(draft, "futures"), "");
  draft.entryRules.pop();
  assert.equal(workflowShortWarning(draft, "margin"), "");
});

test("an import must never silently remove a mistyped activation or workflow gate", () => {
  const draft = permanentReversalStrategy();
  const { firstSide, ...a } = draft.activation;
  assert.equal(workflowImportError({ ...draft, activation: undefined }), "");
  for (const activation of [null, false, "", 0, { ...a, entrySide: null }, { ...a, firstSide: "" }]) {
    assert.match(workflowImportError({ ...draft, activation }), /activation/);
  }
  assert.match(workflowImportError({ ...draft, activation: { ...a, firstside: firstSide } }), /activation.firstside.*firstSide/);
  assert.match(workflowImportError({ ...draft, activation: { ...a, permanant: true } }), /activation.permanant/);
  assert.match(workflowImportError({ ...draft, workflow: undefined, workFlow: draft.workflow }), /workFlow.*workflow/);
  assert.match(workflowImportError({ ...draft, activation: undefined, activate: draft.activation }), /activate/);
  assert.match(workflowImportError({ ...draft, activation: { ...a, longWhenExpr: "true" } }), /统一条件/);
  assert.equal(workflowImportError(hotPoolMaStrategy()), "");
});

test("switching the reversal rules to expressions preserves the actual MA crossing direction and periods", () => {
  const [golden, death] = permanentReversalStrategy().entryRules;
  const asExpr = (rule, previous = {}) => switchCondition(rule, previous, true, "close > ma(20)").whenExpr;
  assert.equal(asExpr(golden), "crossUp(maS(5), maS(20))");
  assert.equal(asExpr(death), "crossDown(maS(5), maS(20))");
  death.when.atom.params.period = "$fast";
  death.when.atom.value.indicator.params.period = 25;
  assert.equal(asExpr(death), "crossDown(maS($fast), maS(25))");
  assert.equal(asExpr(death, { whenExpr: "close < open" }), "close < open");
  death.when.atom.rightBarsAgo = 1;
  assert.equal(asExpr(death), "", "a shifted operand cannot be replaced by an unshifted crossing");
});

test("a renamed state updates all connections, including full exit and both action types", () => {
  const draft = permanentReversalStrategy();
  const source = draft.workflow;
  source.onExit = "等待首多";
  source.moves = [
    { from: "等待首多", action: "move", to: "等待金叉", whenExpr: "close > open" },
    { from: "等待死叉", action: "move", to: "等待首多", when: { expr: "true" } },
    { from: "等待首多", action: "close", whenExpr: "pnlPct < -1" },
  ];
  const flow = renameState(source, "等待首多", "首单");
  assert.equal(workflowError({ ...draft, workflow: flow }), "");
  assert.equal(flow.initial, "首单");
  assert.equal(flow.onExit, "首单");
  assert.equal(flow.moves[0].from, "首单");
  assert.equal(flow.moves[1].to, "首单");
  assert.equal(flow.moves[2].to, undefined);
  assert.equal(flow.routes[0].from[0], "首单");
  assert.equal(stateInUse(flow, "首单"), true);
  assert.equal(renameState(flow, "首单", "等待金叉"), flow);
  assert.equal(source.initial, "等待首多");
});

test("only reachable permitted first fills validate, including multistep flat movement", () => {
  const draft = permanentReversalStrategy();
  draft.activation.firstSide = "SHORT";
  assert.match(draftError(draft, []), /初始状态/);
  draft.workflow.moves = [
    { action: "move", from: "等待金叉", to: "等待死叉", whenExpr: "true" },
    { action: "move", from: "等待首多", to: "等待金叉", whenExpr: "true" },
  ];
  assert.equal(draftError(draft, []), "");
  draft.workflow.moves[1] = { action: "close", from: "等待首多", whenExpr: "true" };
  assert.match(draftError(draft, []), /初始状态/);
});

test("missing, ambiguous and stale bindings are blocked before validation and import", () => {
  const draft = permanentReversalStrategy();
  const { routes, initial } = draft.workflow;
  for (const invalid of [
    { states: ["a", "a"] }, { states: ["a\nb"] }, { initial: "missing" }, { onExit: "missing" }, { routes: [] },
    { routes: [routes[0], routes[0]] }, { routes: [{ ...routes[0], from: [initial, initial] }, routes[1]] },
    { routes: [{ ...routes[0], from: [] }, routes[1]] }, { routes: [{ ...routes[0], ruleId: "unknown" }] },
    { moves: [{ action: "close", from: initial, to: initial, whenExpr: "true" }] },
    { moves: [{ action: "move", from: initial, to: initial, whenExpr: "true" }] },
    { moves: [{ action: "close", from: initial, when: { expr: "true" }, whenExpr: "false" }] },
    { moves: [{ action: "sell", from: initial, whenExpr: "true" }] },
    { moves: [{ action: "close", from: initial, whenExpr: "", when: { expr: "true" } }] },
    { moves: [{ action: "close", from: initial, whenExpr: "true", typo: 1 }] },
  ]) assert.match(workflowError({ ...draft, workflow: { ...draft.workflow, ...invalid } }), /^workflow/);
});

test("rules retain their bindings when reordered and newly added rules need explicit sources", () => {
  const draft = permanentReversalStrategy();
  const rules = [...draft.entryRules].reverse();
  assert.deepEqual(workflowForRules(rules, draft.workflow).routes, [...draft.workflow.routes].reverse());
  const extra = { ...rules[0], id: "new" };
  draft.entryRules = [rules[1], extra];
  draft.workflow = workflowForRules(draft.entryRules, draft.workflow);
  assert.deepEqual(draft.workflow.routes[1].from, []);
  assert.match(workflowError(draft), /可触发/);
  draft.workflow = workflowForRules(draft.entryRules);
  assert.equal(draftError(draft, []), "");
});

test("condition previews show the actual operands and event clock, independent of stale labels", () => {
  const rule = permanentReversalStrategy().entryRules[0];
  rule.when.atom.leftBarsAgo = 1;
  rule.when.atom.value.indicator.params.period = "$slow";
  assert.equal(conditionLabel({ any: [rule.when, { not: { expr: "a" } }] }), "（MA(5)〔前 1 根〕 上穿 MA($slow) 或 非（a））");
  assert.equal(triggerLabel(rule, "1h"), "1h 收盘");
  rule.trigger = { type: "trade" };
  assert.match(triggerLabel(rule, "1h"), /实时最新价 · 由假变真/);
});
