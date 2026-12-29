import { useEffect, useRef, useState } from "react";
import { ArrowDown, ArrowRight, ArrowUp, Plus, Repeat2, Trash2 } from "lucide-react";
import type { IndicatorMeta, StrategyDef, StrategyWorkflow, WorkflowMove } from "../lib/types";
import { conditionLabel, opensImmediately, renameState, stateInUse, triggerLabel, workflowError, workflowForRules, workflowShortWarning } from "../lib/strategyWorkflow";
import { moveItem, nextName, splitActivation } from "../lib/strategyDraft";
import { useStore } from "../lib/store";
import { cn } from "../lib/utils";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Switch } from "./ui/switch";
import { selCls } from "./ConditionEditor";
import { ConditionField } from "./StrategyConditions";

interface Props {
  draft: StrategyDef;
  metas: IndicatorMeta[];
  onChange: (workflow?: StrategyWorkflow) => void;
  onSide: (rule: number, side: string) => void;
}

const jump = (section: string) => document.getElementById("strategy-" + section)?.scrollIntoView({ block: "start" });

function StateSelect({ states, label, value, onChange, keep }: {
  states: string[]; label: string; value?: string; onChange: (s: string) => void; keep?: boolean;
}) {
  return <select className={cn(selCls, "min-w-0 max-w-full")} aria-label={label} value={value ?? ""} onChange={e => onChange(e.target.value)}>
    {keep && <option value="">保持原状态</option>}
    {states.map((state, i) => <option key={i} value={state}>{state || "未命名"}</option>)}
  </select>;
}

function FlowStart({ draft, metas, flow }: Pick<Props, "draft" | "metas"> & { flow: StrategyWorkflow }) {
  const a = draft.activation;
  const conditions = !a ? [] : splitActivation(a)
    ? [a.longWhen || a.longWhenExpr !== undefined ? conditionLabel(a.longWhen, a.longWhenExpr, metas) : "",
        a.shortWhen || a.shortWhenExpr !== undefined ? conditionLabel(a.shortWhen, a.shortWhenExpr, metas) : ""].filter(Boolean)
    : [conditionLabel(a.when, a.whenExpr, metas)];
  return <div className="flex flex-wrap items-center gap-2 bg-base px-2.5 py-2 border-l-2 border-accent">
    <button type="button" className="text-left cursor-pointer text-body hover:text-accent break-all" onClick={() => jump("activation")}>
      {a ? draft.timeframe + " 收盘 · " + conditions.join(" 或 ") : "符合筛选条件"}
    </button>
    <ArrowRight size={12} className="text-faint" />
    {a && <span className="text-muted">{a.permanent ? "永久激活" : "激活后 " + a.holdBars + " 根"} ·
      {a.firstSide ? (a.firstSide === "LONG" ? " 首笔仅开多" : " 首笔仅开空") : " 首笔不限方向"}</span>}
    <span className="text-accent break-all">进入「{flow.initial}」</span>
    <button type="button" onClick={() => jump("position")} className="inline-flex items-center gap-1 text-muted hover:text-body cursor-pointer ml-auto">
      <Repeat2 size={13} /> {draft.position.reverseOnOpposite ? "允许反手" : "反手关闭"}
    </button>
  </div>;
}

function StateEditor({ flow, update }: { flow: StrategyWorkflow; update: (f: StrategyWorkflow) => void }) {
  const [duplicate, setDuplicate] = useState(false);
  const [selected, setSelected] = useState(0);
  const state = flow.states[selected];
  const locked = stateInUse(flow, state);
  function select(idx: number) {
    setSelected(idx);
    setDuplicate(false);
  }
  return <div className="space-y-2">
    <div className="flex flex-wrap gap-1.5 items-center">
      <span className="text-muted mr-1">编辑状态</span>
      {flow.states.map((s, i) => <Button size="xs" key={i} variant={selected === i ? "default" : "outline"}
        aria-pressed={selected === i} className="max-w-full h-auto min-h-6 whitespace-normal break-all" onClick={() => select(i)}>
        {s || "未命名"}
      </Button>)}
      <Button size="xs" variant="ghost" disabled={flow.states.length >= 32} onClick={() => {
        update({ ...flow, states: [...flow.states, nextName("状态", flow.states)] });
        select(flow.states.length);
      }}><Plus size={12} />添加状态</Button>
    </div>
    <div className="flex flex-wrap gap-x-4 gap-y-2 items-center">
      <div className="inline-flex items-center gap-1">
        <Input className="h-6 text-[11px] w-32" aria-label="当前状态名称" value={state} placeholder="状态名称"
          onChange={e => {
            const name = e.target.value;
            setDuplicate(name !== state && flow.states.includes(name));
            update(renameState(flow, state, name));
          }} />
        <span title={locked ? "请先解除起点、终点和动作中的引用" : "删除此状态"}>
          <Button size="icon" className="h-6 w-6" variant="ghost" aria-label="删除状态" disabled={!!locked}
            onClick={() => {
              select(0);
              update({ ...flow, states: flow.states.filter(s => s !== state) });
            }}><Trash2 size={12} /></Button>
        </span>
      </div>
      <label className="inline-flex items-center gap-1.5 text-muted">初始状态
        <StateSelect label="初始状态" states={flow.states} value={flow.initial} onChange={initial => update({ ...flow, initial })} />
      </label>
      <label className="inline-flex items-center gap-1.5 text-muted">完全平仓后
        <StateSelect label="完全平仓后" states={flow.states} keep value={flow.onExit}
          onChange={value => update({ ...flow, onExit: value || undefined })} />
      </label>
    </div>
    {duplicate && <div className="text-warn" role="status">此名称已使用，请更换名称。</div>}
  </div>;
}

function Routes({ flow, draft, metas, update, onSide }: Pick<Props, "draft" | "metas" | "onSide"> & {
  flow: StrategyWorkflow; update: (f: StrategyWorkflow) => void;
}) {
  const rules = (draft.entryRules ?? []).map((rule, index) => ({ rule, index })).sort((a, b) => b.rule.priority - a.rule.priority);
  return <div className="space-y-1.5">
    <div className="flex items-center gap-2">
      <span className="font-semibold">入场连线</span>
      <span className="text-faint">按优先级排列</span>
      <Button size="xs" variant="ghost" className="text-accent ml-auto" onClick={() => jump("entryRules")}>管理入场规则</Button>
    </div>
    {rules.map(({ rule, index }) => {
      const route = flow.routes.find(r => r.ruleId === rule.id)!;
      const change = (p: Partial<typeof route>) => update({ ...flow, routes: flow.routes.map(r => r === route ? { ...r, ...p } : r) });
      const stages = Number(!!(rule.confirm || rule.confirmExpr)) + (rule.stages?.length ?? 0);
      const name = rule.name || rule.id;
      const short = rule.side === "SHORT";
      return <div key={rule.id} id={"strategy-route-" + index}
        className="grid grid-cols-1 sm:grid-cols-[minmax(0,1fr)_16px_minmax(0,1.28fr)_16px_minmax(0,0.78fr)] gap-1.5 items-center border border-line2 bg-panel p-2">
        <fieldset className="min-w-0">
          <legend className="mb-1 text-faint">允许触发 · 可多选</legend>
          <div className="flex flex-wrap gap-1">
            {flow.states.map((state, i) => {
              const checked = route.from.includes(state);
              return <Button key={i} size="xs" variant="outline" aria-pressed={checked}
                aria-label={"规则 " + (index + 1) + " · " + state} className={cn("max-w-full h-auto min-h-6 whitespace-normal break-all",
                  checked ? "text-accent border-accent/70 bg-accent/5" : "text-faint")}
                onClick={() => change({ from: flow.states.filter(s => s === state ? !checked : route.from.includes(s)) })}>
                {checked ? "✓ " : ""}{state || "未命名"}
              </Button>;
            })}
          </div>
        </fieldset>
        <ArrowRight size={14} className="text-faint max-sm:rotate-90 justify-self-center" />
        <button type="button" className="p-2 space-y-0.5 text-left break-all cursor-pointer border border-line bg-base hover:border-accent"
          onClick={() => jump("entry-" + index)} aria-label={"编辑规则 " + (index + 1) + " 条件"}>
          <span className="block text-muted">{triggerLabel(rule, draft.timeframe)}{rule.cooldownMin ? " · 冷却 " + rule.cooldownMin + " 分" : ""}</span>
          <span className="block font-medium text-body">{conditionLabel(rule.when, rule.whenExpr, metas)}</span>
          <span className="block text-faint">规则 {index + 1} · {name}{stages > 0 && " · 另需 " + stages + " 步确认"}</span>
        </button>
        <ArrowRight size={14} className="text-faint max-sm:rotate-90 justify-self-center" />
        <div className="grid gap-1 min-w-0">
          <select aria-label={"规则 " + (index + 1) + " 交易方向"} className={cn(selCls, short ? "text-down" : "text-up")}
            value={rule.side} onChange={e => onSide(index, e.target.value)}>
            <option value="LONG">开多 LONG</option>
            <option value="SHORT">开空 SHORT</option>
          </select>
          <label className="grid gap-1 min-w-0 text-faint">
            成交后进入
            <StateSelect label={"规则 " + (index + 1) + " 成交后"} states={flow.states} value={route.to} onChange={to => change({ to })} />
          </label>
        </div>
      </div>;
    })}
    <p className="text-faint">点条件可编辑。成交前保留原状态，完全平仓先按上方设置切换，反手新单成交后再到对应终点。连回已有状态即可循环。</p>
  </div>;
}

function Actions({ flow, metas, update }: { flow: StrategyWorkflow; metas: IndicatorMeta[]; update: (f: StrategyWorkflow) => void }) {
  const moves = flow.moves ?? [];
  const [keys, setKeys] = useState(() => moves.map((_, i) => i));
  const serial = useRef(keys.length);
  function change(i: number, p: Partial<WorkflowMove>) {
    update({ ...flow, moves: moves.map((m, j) => j === i ? { ...m, ...p } : m) });
  }
  function reorder(i: number, to: number) {
    setKeys(moveItem(keys, i, to));
    update({ ...flow, moves: moveItem(moves, i, to) });
  }
  return <div className="space-y-2">
    <div className="flex flex-wrap gap-2 items-center">
      <span className="font-semibold">条件动作</span>
      <span className="text-faint">主周期收盘 · 从上到下先于入场和反手 · 只执行首个命中项</span>
      <Button size="xs" variant="outline" className="ml-auto" disabled={moves.length >= 64}
        onClick={() => {
          setKeys([...keys, serial.current++]);
          const to = flow.states.find(s => s !== flow.initial);
          const action: WorkflowMove = { action: to ? "move" : "close", from: flow.initial, to, whenExpr: "" };
          update({ ...flow, moves: [...moves, action] });
        }}><Plus size={12} />添加动作</Button>
    </div>
    {moves.map((m, i) => <div key={keys[i]} id={"strategy-move-" + i} className="border border-line2 bg-panel p-2 space-y-2">
      <div className="flex items-center flex-wrap gap-1.5">
        <span className="text-faint">{i + 1}.</span>
        <StateSelect states={flow.states} label={"动作 " + (i + 1) + " 起点"} value={m.from} onChange={from => change(i, { from })} />
        <ArrowRight size={13} className="text-faint" />
        <select className={selCls} aria-label={"动作 " + (i + 1) + " 类型"} value={m.action}
          onChange={e => change(i, e.target.value === "close" ? { action: "close", to: undefined } :
            { action: "move", to: flow.states.find(s => s !== m.from) })}>
          <option value="move" disabled={flow.states.length < 2}>空仓时切换状态{flow.states.length < 2 ? "（请先添加状态）" : "，不下单"}</option>
          <option value="close">持仓时全部平仓</option>
        </select>
        <ArrowRight size={13} className="text-faint" />
        {m.action === "close" ? <span className="break-all">全平后{flow.onExit ? "进入「" + flow.onExit + "」" : "保持原状态"}</span> :
          <StateSelect states={flow.states} label={"动作 " + (i + 1) + " 终点"} value={m.to} onChange={to => change(i, { to })} />}
        <span className="inline-flex ml-auto">
          <Button size="icon" variant="ghost" aria-label={"上移动作 " + (i + 1)} disabled={i === 0} onClick={() => reorder(i, i - 1)}><ArrowUp size={13} /></Button>
          <Button size="icon" variant="ghost" aria-label={"下移动作 " + (i + 1)} disabled={i === moves.length - 1} onClick={() => reorder(i, i + 1)}><ArrowDown size={13} /></Button>
          <Button size="icon" variant="ghost" aria-label={"删除动作 " + (i + 1)} onClick={() => {
            setKeys(keys.filter((_, j) => j !== i));
            update({ ...flow, moves: moves.length === 1 ? undefined : moves.filter((_, j) => j !== i) });
          }}><Trash2 size={13} /></Button>
        </span>
      </div>
      <ConditionField title={"动作 " + (i + 1) + " 条件"} metas={metas} exit={m.action === "close"}
        when={m.when} whenExpr={m.whenExpr} defaultExpr={m.action === "close" ? "pnlPct >= 5" : "close > ma(20)"}
        onChange={({ when, whenExpr }) => change(i, { when, whenExpr })} />
    </div>)}
  </div>;
}

export function WorkflowEditor({ draft, metas, onChange, onSide }: Props) {
  const flow = draft.workflow;
  const universe = useStore(s => s.status?.universe);
  const paused = useRef<StrategyWorkflow | undefined>(undefined);
  // Also forget deleted routes while paused. A replacement rule can reuse
  // the deleted rule's generated ID before the workflow is re-enabled.
  useEffect(() => {
    if (!flow && paused.current) paused.current = workflowForRules(draft.entryRules ?? [], paused.current);
  }, [flow, draft.entryRules]);
  const locked = opensImmediately(draft.activation);
  const issue = workflowError(draft);
  const shortWarning = workflowShortWarning(draft, universe);
  return <section id="strategy-workflow" className="space-y-3 border border-line2 bg-panel2/40 p-2 sm:p-3">
    <div className="flex items-center flex-wrap gap-2">
      <h4 className="text-[11px] font-bold tracking-[0.14em] text-body"><span className="inline-block w-1.5 h-3 bg-accent mr-2 align-[-2px]" />策略编排</h4>
      <span className="text-faint">每个账户、市场、策略和标的分别记忆状态</span>
      <span className="ml-auto inline-flex items-center gap-1.5 text-muted">
        <Switch aria-label="启用策略编排" checked={!!flow} disabled={locked && !flow} onChange={enabled => {
          if (!enabled) paused.current = flow;
          onChange(enabled ? workflowForRules(draft.entryRules ?? [], paused.current) : undefined);
        }} />
        {flow ? "已开启" : "未开启"}
      </span>
    </div>
    {!flow ? <p className="text-faint">{locked ? "使用编排前先将入池时动作改为「仅入池」。" :
      "用状态限定入场顺序、空仓等待、持仓平仓和循环。关闭后入场规则不受编排限制。"}</p> : <>
      <FlowStart draft={draft} metas={metas} flow={flow} />
      {shortWarning && <p className="text-warn">{shortWarning}</p>}
      <StateEditor flow={flow} update={onChange} />
      {issue && <p role="status" className="text-warn break-all">{issue}</p>}
      <Actions flow={flow} metas={metas} update={onChange} />
      <Routes flow={flow} draft={draft} metas={metas} update={onChange} onSide={onSide} />
    </>}
  </section>;
}
