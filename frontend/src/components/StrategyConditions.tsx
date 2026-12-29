import { useRef, useState } from "react";
import { ArrowDown, ArrowUp, Plus, Trash2 } from "lucide-react";
import type { Condition, EntryRule, EntryStage, IndicatorMeta, StrategyDef } from "../lib/types";
import { type ConditionPair, hasCondition, moveItem, nextFormulaName, optionalCondition, renameField, switchCondition } from "../lib/strategyDraft";
import { defaultAtom } from "../lib/strategyTemplates";
import { cn } from "../lib/utils";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Switch } from "./ui/switch";
import { ConditionEditor, num } from "./ConditionEditor";
import { ExprInput } from "./ExprInput";
import { RuleTriggerEditor, TriggerContext } from "./RuleTriggerEditor";
import { initialMetric, metricExpression } from "../lib/eventRules";

export function ConditionField({
  title, accentColor, optional, lockToggle, initial, visible = true, exit,
  when, whenExpr, defaultExpr, metas, onChange,
}: ConditionPair & {
  title: string;
  accentColor?: string;
  optional?: boolean;
  lockToggle?: boolean;
  initial?: Condition;
  visible?: boolean;
  exit?: boolean;
  defaultExpr: string;
  metas: IndicatorMeta[];
  onChange: (next: ConditionPair) => void;
}) {
  const previous = useRef<ConditionPair>({});
  const paused = useRef<ConditionPair | undefined>(undefined);
  // Remain mounted when a parent section is hidden so both editing modes survive.
  if (!visible) return null;
  const enabled = !optional || hasCondition(when, whenExpr);
  const isExpr = whenExpr !== undefined && when === undefined;
  const changeMode = (expression: boolean) => {
    if (expression === isExpr) return;
    const next = switchCondition({ when, whenExpr }, previous.current, expression, defaultExpr);
    previous.current = { when, whenExpr };
    onChange(next);
  };
  return (
    <div className="space-y-1.5" style={accentColor ? { borderLeft: "3px solid " + accentColor, paddingLeft: 8 } : undefined}>
      <div className="flex flex-wrap items-center gap-2">
        {optional && <Switch aria-label={title} checked={enabled} disabled={lockToggle} onChange={(active) => {
          if (!active) paused.current = { when, whenExpr };
          onChange(optionalCondition(active, paused.current, initial));
        }} />}
        <span className={cn("font-semibold", enabled ? "text-body" : "text-faint")}>{title}</span>
        {enabled && (
          <span className="inline-flex items-center gap-1 ml-auto" title="切换保留两种写法，保存时只使用当前模式">
            <Button size="xs" variant={!isExpr ? "default" : "ghost"} aria-pressed={!isExpr}
              onClick={() => changeMode(false)}>条件组</Button>
            <Button size="xs" variant={isExpr ? "default" : "ghost"} aria-pressed={isExpr}
              onClick={() => changeMode(true)}>表达式</Button>
          </span>
        )}
      </div>
      {enabled && (isExpr ? (
        <ExprInput className="h-14" exit={exit}
          ariaLabel={title + "表达式"}
          value={whenExpr}
          onChange={(v) => onChange({ when: undefined, whenExpr: v })}
          placeholder={defaultExpr} />
      ) : (
        <ConditionEditor value={when ?? { atom: defaultAtom() }} metas={metas} exit={exit}
          onChange={(c) => onChange({ when: c, whenExpr: undefined })} />
      ))}
    </div>
  );
}

export function EntryConditions({ rule, index, metas, onChange, timeframe }: {
  rule: EntryRule;
  timeframe: string;
  index: number;
  metas: IndicatorMeta[];
  onChange: (patch: Partial<EntryRule>) => void;
}) {
  const stages = rule.stages ?? [];
  const suggested = useRef<Condition | undefined>(undefined);
  const confirmed = hasCondition(rule.confirm, rule.confirmExpr);
  const paused = useRef<(ConditionPair & { bars?: number }) | undefined>(undefined);
  // Stages are positional in JSON. Stable editor keys keep both mode drafts attached on reorder.
  const [keys, setKeys] = useState(() => stages.map((_, i) => i));
  const nextKey = useRef(stages.length);
  function update(i: number, patch: Partial<EntryStage>) {
    onChange({ stages: stages.map((stage, j) => i === j ? { ...stage, ...patch } : stage) });
  }
  function move(i: number, j: number) {
    setKeys(moveItem(keys, i, j));
    onChange({ stages: moveItem(stages, i, j) });
  }
  return (
    <TriggerContext.Provider value={rule.trigger}>
      <RuleTriggerEditor value={rule.trigger} timeframe={timeframe} onChange={trigger => {
        // Update the initial suggestion as the user tries different event types.
        const blank = !rule.whenExpr && rule.when && (rule.when === suggested.current ||
          !rule.trigger && JSON.stringify(rule.when) === JSON.stringify({ atom: defaultAtom() }));
        const confirmClock = trigger ? rule.confirmClock : undefined;
        if (blank && trigger?.type !== rule.trigger?.type) {
          suggested.current = !trigger || trigger.type === "barClose" ? { atom: defaultAtom() } : { expr: metricExpression(initialMetric(trigger.type)) };
          onChange({ trigger, confirmClock, when: suggested.current });
        } else onChange({ trigger, confirmClock });
      }} />
      <ConditionField title="入场规则" when={rule.when} whenExpr={rule.whenExpr} metas={metas}
        defaultExpr="close > ma(20)" onChange={onChange} />
      <div className="border-t border-line pt-2 space-y-2">
        <div className="flex flex-wrap items-center gap-2">
          <Switch checked={confirmed} onChange={(active) => {
            if (!active) paused.current = { when: rule.confirm, whenExpr: rule.confirmExpr, bars: rule.confirmWithinBars };
            const next = optionalCondition(active, paused.current);
            onChange({ confirm: next.when, confirmExpr: next.whenExpr, confirmWithinBars: active ? paused.current?.bars ?? 6 : undefined,
              confirmClock: active || stages.length ? rule.confirmClock : undefined });
          }} />
          <span className="text-muted">两阶段确认</span>
          {confirmed && (
            <label className="inline-flex items-center gap-1 text-muted">
              观察窗口
              <Input className="w-16 h-6 text-[11px]" type="number" min="1"
                value={String(rule.confirmWithinBars ?? 6)}
                onChange={(e) => onChange({ confirmWithinBars: Math.max(1, Math.round(num(e.target.value))) })} />
              根
            </label>
          )}
          <Button className="ml-auto" size="xs" variant="outline" onClick={() => {
            setKeys([...keys, nextKey.current++]);
            onChange({ stages: [...stages, { withinBars: 6, when: { atom: defaultAtom() } }] });
          }}>
            <Plus size={12} />追加阶段
          </Button>
        </div>
        {(confirmed || stages.length > 0) && (
          <div className="text-faint leading-relaxed space-y-1">
            <div className="flex flex-wrap gap-x-2 text-body">
              <span>触发</span>
              {confirmed && <span>→ 二次确认 · {rule.confirmWithinBars} 根</span>}
              {stages.map((stage, i) => (
                <span key={keys[i]} className="break-all">→ {stage.name || "阶段 " + (i + 1)} · {stage.withinBars} 根</span>
              ))}
              <span>→ {rule.side === "SHORT" ? "开空" : "开多"}</span>
            </div>
            {rule.trigger && <div className="flex items-center gap-2">
              <Switch aria-label="按事件推进确认" checked={rule.confirmClock === "event"}
                onChange={v => onChange({ confirmClock: v ? "event" : undefined })} />
              按事件推进确认
            </div>}
            <p>{rule.confirmClock === "event" ? "从下一次有效事件开始检查，同一根 K 线内可连续确认，每次最多一步。窗口仍按主周期计。"
              : "每个窗口从上一步命中后的下一根主周期 K 线起算，按本规则的触发事件检查。"}全部通过才入场，超时重新等待触发。</p>
          </div>
        )}
        <ConditionField title="二次确认" visible={confirmed} when={rule.confirm} whenExpr={rule.confirmExpr} metas={metas}
          defaultExpr="crossUp(maS(5), maS(10))"
          onChange={(next) => onChange({ confirm: next.when, confirmExpr: next.whenExpr })} />
        {stages.map((stage, i) => (
          <div key={keys[i]} id={"strategy-stage-" + index + "-" + i}
            className="space-y-2 border-l-2 border-accent/50 bg-panel2/50 py-2 px-2.5">
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="font-medium text-accent">追加阶段 {i + 1}</span>
              <Input aria-label="阶段名称" className="w-36 h-6 text-[11px]" placeholder="名称（可选）" value={stage.name ?? ""}
                onChange={(e) => update(i, { name: e.target.value })} />
              <label className="inline-flex items-center gap-1 text-muted">
                观察窗口
                <Input className="w-16 h-6 text-[11px]" type="number" min="1" value={stage.withinBars}
                  onChange={(e) => update(i, { withinBars: Math.max(1, Math.round(num(e.target.value))) })} />
                根
              </label>
              <div className="ml-auto flex">
                <Button size="icon" variant="ghost" title="上移阶段" disabled={!i} onClick={() => move(i, i - 1)}><ArrowUp size={13} /></Button>
                <Button size="icon" variant="ghost" title="下移阶段" disabled={i + 1 === stages.length} onClick={() => move(i, i + 1)}><ArrowDown size={13} /></Button>
                <Button size="icon" variant="ghost" title="删除阶段" onClick={() => {
                  setKeys(keys.filter((_, j) => j !== i));
                  onChange({ stages: stages.filter((_, j) => j !== i), confirmClock: confirmed || stages.length > 1 ? rule.confirmClock : undefined });
                }}><Trash2 size={13} /></Button>
              </div>
            </div>
            <ConditionField title={"阶段 " + (i + 1) + " 条件"} when={stage.when} whenExpr={stage.whenExpr}
              defaultExpr="close > prevClose" metas={metas} onChange={(patch) => update(i, patch)} />
          </div>
        ))}
      </div>
    </TriggerContext.Provider>
  );
}

export function NamedFields({ draft, patch, formulas }: {
  draft: StrategyDef;
  patch: (p: Partial<StrategyDef>) => void;
  formulas?: boolean;
}) {
  const [duplicate, setDuplicate] = useState("");
  const fields = formulas ? draft.variables ?? {} : draft.params ?? {};
  const entries = Object.entries(fields);
  const change = (next: Record<string, number | string>) => {
    setDuplicate("");
    patch({ [formulas ? "variables" : "params"]: next });
  };
  const label = formulas ? "命名公式" : "命名参数";
  const prefix = formulas ? "v" : "p";
  return (
    <div id={formulas ? "strategy-variables" : "strategy-params"} className="space-y-2 border-t border-line pt-2.5">
      <div className="grid grid-cols-[1fr_auto] items-center gap-x-2 gap-y-1 sm:flex sm:flex-wrap">
        <span className="text-body font-medium">{label}</span>
        <span className="text-faint max-sm:col-span-full max-sm:row-start-2 [overflow-wrap:anywhere]">
          {formulas ? "按名称复用数值或条件，如 fastLine = ma($fast)" : "用 $ 引用数值，如 $fast"}
        </span>
        <Button size="xs" variant="outline" className="ml-auto shrink-0 h-6 text-[11px] max-sm:h-7 max-sm:px-2 max-sm:text-xs"
          onClick={() => change({ ...fields, [nextFormulaName(draft, prefix)]: formulas ? "ma(20)" : 0 })}>
          <Plus size={12} /> {formulas ? "加变量" : "加参数"}
        </Button>
      </div>
      {duplicate && <div className="text-warn" role="alert">名称 {duplicate} 已被使用，原值已保留。</div>}
      {entries.map(([k, v], i) => (
        <div key={i} className={cn("flex items-start gap-1.5", formulas && "max-sm:grid max-sm:grid-cols-[1fr_auto]")}>
          <Input aria-label={label + "名称"} className="w-32 h-7 text-[11px]" value={k}
            onChange={(e) => {
              const next = renameField<string | number>(fields, k, e.target.value, [draft.sources, draft.rankings]);
              if (next) change(next);
              else setDuplicate(e.target.value);
            }} />
          <span className={cn("text-faint pt-1", formulas && "max-sm:hidden")}>=</span>
          {formulas ? (
            <div className="flex-1 min-w-0 max-sm:row-start-2 max-sm:col-span-full">
              <ExprInput ariaLabel={k + " 的公式"} className="h-9" variable={k} value={String(v)}
                onChange={(value) => change({ ...fields, [k]: value })} />
            </div>
          ) : (
            <Input aria-label={k + " 的数值"} className="w-28 text-[11px]" type="number" value={String(v)}
              onChange={(e) => change({ ...fields, [k]: num(e.target.value) })} />
          )}
          <Button size="icon" variant="ghost" title={"删除" + label} onClick={() => {
            const next = { ...fields };
            delete next[k];
            change(next);
          }}><Trash2 size={14} /></Button>
        </div>
      ))}
    </div>
  );
}
