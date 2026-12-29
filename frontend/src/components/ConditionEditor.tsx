import { useContext, useId, useRef, useState } from "react";
import { Plus, Trash2 } from "lucide-react";
import type { AtomCond, Condition, IndicatorMeta, IndicatorRef, ParamValue } from "../lib/types";
import { defaultAtom, maCross } from "../lib/strategyTemplates";
import { eventValues, initialMetric, isTick, metricExpression, metricLabels, parseMetric, windowed, type Metric } from "../lib/eventRules";
import { TriggerContext } from "./RuleTriggerEditor";
import { type RightOperand, maCrossExpression, switchOperand, thresholdValue } from "../lib/strategyDraft";
import { cn } from "../lib/utils";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { ExprInput, FormulaContext } from "./ExprInput";

export const selCls = "bg-input border border-line text-[11px] px-1.5 py-1 text-body cursor-pointer";
const OPS: [string, string][] = [
  ["gt", "大于 >"], ["ge", "大于等于 ≥"], ["lt", "小于 <"], ["le", "小于等于 ≤"],
  ["eq", "等于 ="], ["ne", "不等于 ≠"], ["crossUp", "上穿"], ["crossDown", "下穿"],
];

function condKind(c: Condition): "atom" | "expr" | "all" | "any" | "not" {
  if (c.expr !== undefined) return "expr";
  if (c.atom) return "atom";
  if (c.not) return "not";
  if (c.any) return "any";
  return "all";
}

function MetricPicker({ metric, exit, onChange }: {
  metric: Metric;
  exit: boolean;
  onChange: (metric: Metric) => void;
}) {
  const trigger = useContext(TriggerContext);
  const type = trigger?.type ?? "barClose";
  const names: Metric["name"][] = [];
  if (isTick(type)) names.push("changePct", "highest", "lowest");
  if (type === "trade") names.push("volumeRatio");
  if (type === "external") names.push("feature");
  if (eventValues[type]) names.push("eventValue");
  if (trigger) names.push("price");
  if (exit) names.push("pnlPct", "entryPrice", "barsHeld");
  const patch = (fields: Partial<Metric>) => onChange({ ...metric, ...fields });
  const { name } = metric;
  return <div className="flex flex-wrap items-center gap-1.5 text-muted">
    <select aria-label="比较字段" className={selCls} value={name}
      onChange={e => {
        const name = e.target.value as Metric["name"];
        patch(name === "volumeRatio" && metric.unit === "h" ? { name, window: "5", unit: "m" } : { name });
      }}>
      {!names.includes(name) && <option value={name}>{metricLabels[name]}（请更换触发事件）</option>}
      {names.map(n => <option key={n} value={n}>{n === "eventValue" ? eventValues[type] : metricLabels[n]}</option>)}
    </select>
    {windowed(name) && <label className="inline-flex gap-1 items-center">
      最近
      <Input type="number" aria-label="滚动窗口" className="h-6 w-16 text-[11px]" min={1} value={metric.window}
        onChange={e => patch({ window: e.target.value })} />
      <select aria-label="窗口单位" className={selCls} value={metric.unit} onChange={e => patch({ unit: e.target.value })}>
        <option value="s">秒</option><option value="m">分钟</option><option value="h">小时</option>
      </select>
    </label>}
    {name === "volumeRatio" && <label className="inline-flex gap-1 items-center">
      对照
      <Input className="w-16 h-6 text-[11px]" type="number" min={1} max={100} value={metric.periods}
        onChange={e => patch({ periods: e.target.value })} /> 个窗口
    </label>}
    {name === "feature" && <Input aria-label="模型字段名" className="h-6 w-28 text-[11px]" value={metric.feature}
      maxLength={32} onChange={e => patch({ feature: e.target.value })} />}
    <select aria-label="比较方式" className={selCls} value={metric.op} onChange={e => patch({ op: e.target.value })}>
      {["大于等于 ≥", "大于 >", "小于等于 ≤", "小于 <", "等于 =", "不等于 ≠"].map((label, i) =>
        <option key={label} value={[">=", ">", "<=", "<", "==", "!="][i]}>{label}</option>)}
    </select>
    <Input aria-label="比较阈值" title="数值或 $参数名" className="w-24 h-6 text-[11px]" value={metric.threshold}
      onChange={e => { if (/^(?:-?\d*\.?\d*|\$[\p{L}\p{Nd}_]*)$/u.test(e.target.value)) patch({ threshold: e.target.value }); }} />
    {(name === "changePct" || name === "pnlPct" || name === "eventValue" && type === "funding") && "%"}
    {!names.includes(name) && <span className="w-full text-warn">该字段不适用于当前触发事件，请切换比较字段或恢复原触发事件。</span>}
    {windowed(name) && <span className="w-full text-faint">启动或断线重连后须预热满整个窗口{ name === "volumeRatio" && "（含对照窗口）"}，最长 24 小时。缺少基准时不触发。</span>}
  </div>;
}

export function num(v: string): number {
  const n = parseFloat(v);
  return isNaN(n) ? 0 : n;
}

// Preserve intermediate text such as "-" and "1." so users can enter a negative or decimal
// number one key at a time. Do not turn invalid constants into a valid zero threshold.
function ReferenceInput({ value, onChange, title, className }: {
  value: ParamValue;
  onChange: (next: ParamValue) => void;
  title: string;
  className: string;
}) {
  const [editing, setEditing] = useState<string>();
  const params = Object.entries(useContext(FormulaContext).params ?? {});
  const listId = useId();
  return (
    <>
      <Input title={title} className={className} value={editing ?? String(value)} placeholder="数值或 $参数"
        list={params.length ? listId : undefined}
        onBlur={() => setEditing(undefined)}
        onChange={(e) => {
          setEditing(e.target.value);
          const t = e.target.value.trim();
          onChange(t && Number.isFinite(Number(t)) ? Number(t) : t);
        }} />
      {params.length > 0 && (
        <datalist id={listId}>
          {params.map(([key, v]) => <option key={key} value={"$" + key} label={String(v)} />)}
        </datalist>
      )}
    </>
  );
}

function ParamInputs({
  meta, params, onChange,
}: {
  meta?: IndicatorMeta;
  params?: Record<string, ParamValue>;
  onChange: (p: Record<string, ParamValue>) => void;
}) {
  if (!meta || !(meta.params?.length)) return null;
  return (
    <>
      {meta.params.map((pd) => (
        <label key={pd.name} className="inline-flex items-center gap-1 text-[10px] text-faint">
          {pd.label}
          <ReferenceInput
            className="w-16 h-6 text-[11px] px-1.5"
            value={params?.[pd.name] ?? pd.default}
            onChange={(v) => onChange({ ...(params ?? {}), [pd.name]: v })}
            title={`${pd.name}：数值或 $参数名`}
          />
        </label>
      ))}
    </>
  );
}

function indicatorText(ref: IndicatorRef, offset: number) {
  const params = Object.entries(ref.params ?? {}).map(([key, value]) => key + "=" + value);
  return ref.indicator + (params.length ? "(" + params.join(", ") + ")" : "")
    + (ref.output ? "." + ref.output : "") + (offset ? "（前 " + offset + " 根）" : "");
}

function AtomEditor({
  atom, metas, onChange,
}: {
  atom: AtomCond;
  metas: IndicatorMeta[];
  onChange: (a: AtomCond) => void;
}) {
  const meta = metas.find((m) => m.name === atom.indicator);
  const rightInd = atom.value?.indicator;
  const rightMeta = rightInd ? metas.find((m) => m.name === rightInd.indicator) : undefined;
  const set = (patch: Partial<AtomCond>) => onChange({ ...atom, ...patch });
  const otherOperand = useRef<RightOperand | undefined>(undefined);
  const changeOperand = (indicator: boolean) => {
    if (indicator === !!rightInd) return;
    const next = switchOperand(atom, otherOperand.current);
    otherOperand.current = { value: atom.value, rightBarsAgo: atom.rightBarsAgo };
    set(next);
  };
  if (!metas.length) {
    const offset = atom.barsAgo ?? 0;
    const right = rightInd ? indicatorText(rightInd, offset + (atom.rightBarsAgo ?? 0))
      : atom.value?.const ?? (atom.value?.param !== undefined ? "$" + atom.value.param : "未填写");
    return (
      <div className="text-muted space-y-1">
        <span>指标条件 · 只读</span>
        <code className="block break-all text-body">
          {indicatorText(atom, offset + (atom.leftBarsAgo ?? 0))} {OPS.find(([op]) => op === atom.op)?.[1] ?? atom.op} {right}
        </code>
      </div>
    );
  }
  return (
    <div className="flex flex-wrap items-center gap-1.5">
      <select aria-label="左侧指标" className={selCls} value={atom.indicator}
        onChange={(e) => set({ indicator: e.target.value, params: {}, output: undefined })}>
        {!meta && <option value={atom.indicator}>{atom.indicator}（不在目录中）</option>}
        {metas.map((m) => (
          <option key={m.name} value={m.name}>{m.label}</option>
        ))}
      </select>
      <ParamInputs meta={meta} params={atom.params} onChange={(p) => set({ params: p })} />
      {meta && (meta.outputs?.length ?? 0) > 1 ? (
        <select className={selCls} value={atom.output ?? meta.outputs![0]}
          onChange={(e) => set({ output: e.target.value })}>
          {meta.outputs!.map((o) => <option key={o} value={o}>{o}</option>)}
        </select>
      ) : null}
      <select aria-label="指标比较方式" className={selCls} value={atom.op} onChange={(e) => set({ op: e.target.value })}>
        {OPS.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
      </select>
      <span className="inline-flex items-center gap-1">
        <Button size="xs" variant={!rightInd ? "default" : "ghost"} aria-pressed={!rightInd}
          onClick={() => changeOperand(false)}>数值或参数</Button>
        <Button size="xs" variant={rightInd ? "default" : "ghost"} aria-pressed={!!rightInd}
          onClick={() => changeOperand(true)}>指标</Button>
      </span>
      {!rightInd ? (
        <ReferenceInput className="w-24 h-6 text-[11px] px-1.5" title="数值或 $参数名"
          value={atom.value?.const ?? (atom.value?.param !== undefined ? "$" + atom.value.param : "")}
          onChange={(v) => set({ value: thresholdValue(v) })}
        />
      ) : (
        <>
          <select aria-label="右侧指标" className={selCls} value={rightInd.indicator}
            onChange={(e) => set({ value: { indicator: { indicator: e.target.value, params: {} } } })}>
            {!rightMeta && <option value={rightInd.indicator}>{rightInd.indicator}（不在目录中）</option>}
            {metas.map((m) => <option key={m.name} value={m.name}>{m.label}</option>)}
          </select>
          <ParamInputs meta={rightMeta} params={rightInd.params}
            onChange={(p) => set({ value: { indicator: { ...rightInd, params: p } } })} />
          {rightMeta && (rightMeta.outputs?.length ?? 0) > 1 ? (
            <select className={selCls} value={rightInd.output ?? rightMeta.outputs![0]}
              onChange={(e) => set({ value: { indicator: { ...rightInd, output: e.target.value } } })}>
              {rightMeta.outputs!.map((o) => <option key={o} value={o}>{o}</option>)}
            </select>
          ) : null}
        </>
      )}
      <div className="flex flex-wrap items-center gap-2 w-full text-[10px] text-muted">
        <span>回看根数</span>
        {([["barsAgo", "整项"], ["leftBarsAgo", "左侧另加"], ["rightBarsAgo", "右侧另加"]] as const)
          .map(([key, label]) => key === "rightBarsAgo" && !rightInd ? null : (
            <label key={key} className="inline-flex items-center gap-1">
              {label}
              <Input className="w-14 h-6 text-[11px] px-1.5" type="number" min="0"
                value={String(atom[key] ?? 0)}
                onChange={(e) => set({ [key]: Math.max(0, Math.round(num(e.target.value))) })} />
            </label>
          ))}
        <span className="text-faint">0 为当前根，整项偏移同时作用于两侧指标</span>
      </div>
    </div>
  );
}

export function ConditionEditor({
  value, metas, onChange, depth = 0, exit = false,
}: {
  value: Condition;
  metas: IndicatorMeta[];
  onChange: (c: Condition) => void;
  depth?: number;
  exit?: boolean;
}) {
  const trigger = useContext(TriggerContext);
  const offerMetric = exit || !!trigger;
  const [rawMode, setRawMode] = useState(false);
  const [edited, setEdited] = useState<Metric>();
  const candidate = edited && value.expr === metricExpression(edited) ? edited : parseMetric(value.expr);
  const usable = (m?: Metric) => trigger || (m && ["pnlPct", "entryPrice", "barsHeld"].includes(m.name)) ? m : undefined;
  const metric = !rawMode && offerMetric ? usable(candidate) : undefined;
  const kind = metric && value.expr !== undefined ? "metric" : condKind(value);
  const leaf = useRef<Condition>({});
  const savedMetric = useRef<Metric | undefined>(undefined);
  function showMetric(next: Metric) {
    setRawMode(false);
    setEdited(next);
    onChange({ expr: metricExpression(next) });
  }
  const childKeys = useRef<number[]>([]);
  const keyCounter = useRef(0);
  const toKind = (k: typeof kind) => {
    if (k === kind) return;
    if (k === "metric") {
      leaf.current = { ...leaf.current, ...value };
      showMetric(usable(candidate) ?? usable(savedMetric.current) ?? initialMetric(trigger?.type));
      return;
    }
    if (metric) savedMetric.current = metric;
    setRawMode(k === "expr");
    if (k === "atom" || k === "expr") {
      leaf.current = { ...leaf.current, ...value };
      onChange(k === "atom" ? { atom: leaf.current.atom ?? defaultAtom() } : { expr: leaf.current.expr ?? maCrossExpression(value) ?? "close > ma(20)" });
    }
    else if (k === "not") onChange({ not: value });
    else {
      const kids = kind === "all" || kind === "any" ? (value.all ?? value.any ?? []) : [value];
      onChange({ [k]: kids });
    }
  };
  const kids = value.all ?? value.any ?? [];
  const grouped = kind === "all" || kind === "any" || kind === "not";
  while (childKeys.current.length < kids.length) childKeys.current.push(keyCounter.current++);
  const updateChildren = (next: Condition[]) => {
    if (kind === "all" || kind === "any") onChange({ [kind]: next });
  };
  return (
    <div className={cn("border border-line2 bg-base/60 p-2 space-y-2", depth > 0 && depth < 4 && "sm:ml-2")}>
      <div className="flex flex-wrap items-center gap-1">
        {([["atom", "单条件"], ["metric", "字段比较"], ["expr", "公式"], ["all", "全部满足"], ["any", "任一满足"], ["not", "非 NOT"]] as const).map(([k, l]) => (
          (k === "metric" && !offerMetric && !metric) || (grouped && (k === "atom" || k === "metric" || k === "expr")) ? null :
          <Button key={k} size="xs" aria-pressed={kind === k} variant={kind === k ? "default" : "ghost"} onClick={() => toKind(k)}>{l}</Button>
        ))}
        {kind === "atom" && metas.some(m => m.name === "ma") && <Button size="xs" variant="outline"
          className="text-accent ml-auto" onClick={() => onChange({ atom: maCross(exit) })}>均线交叉</Button>}
        {value.not && <Button size="xs" variant="outline" onClick={() => onChange(value.not!)}>取消取反</Button>}
        {kids.length === 1 && <Button size="xs" variant="outline" onClick={() => onChange(kids[0])}>取消分组</Button>}
      </div>
      {kind === "metric" && metric && <MetricPicker metric={metric} exit={exit} onChange={showMetric} />}
      {kind === "expr" && <ExprInput className="h-12" ariaLabel="条件公式" exit={exit}
        value={value.expr ?? ""} onChange={(expr) => onChange({ expr })} />}
      {kind === "atom" && value.atom ? (
        <AtomEditor atom={value.atom} metas={metas} onChange={(a) => onChange({ atom: a })} />
      ) : null}
      {kind === "not" && value.not ? (
        <ConditionEditor value={value.not} metas={metas} depth={depth + 1} exit={exit}
          onChange={(c) => onChange({ not: c })} />
      ) : null}
      {(kind === "all" || kind === "any") ? (
        <>
          <div className="space-y-2">
            {kids.map((ch, i) => (
              <div key={childKeys.current[i]} className="flex items-start gap-1">
                <div className="flex-1 min-w-0">
                  <ConditionEditor value={ch} metas={metas} depth={depth + 1} exit={exit}
                    onChange={(c) => {
                      const next = [...kids];
                      next[i] = c;
                      updateChildren(next);
                    }} />
                </div>
                <Button size="icon" variant="ghost" className="shrink-0 mt-1" aria-label="删除条件"
                  onClick={() => {
                    childKeys.current.splice(i, 1);
                    const next = kids.filter((_, x) => x !== i);
                    updateChildren(next);
                  }}>
                  <Trash2 className="w-3.5 h-3.5" />
                </Button>
              </div>
            ))}
          </div>
          <div className="flex flex-wrap gap-1">
            <Button size="xs" variant="outline"
              onClick={() => updateChildren([...kids, { atom: defaultAtom() }])}>
              <Plus className="w-3 h-3" /> 加条件
            </Button>
            {offerMetric && <Button size="xs" variant="outline"
              onClick={() => updateChildren([...kids, { expr: metricExpression(initialMetric(trigger?.type)) }])}>
              <Plus className="w-3 h-3" /> 加字段比较
            </Button>}
            <Button size="xs" variant="outline"
              onClick={() => updateChildren([...kids, { expr: "close > ma(20)" }])}>
              <Plus className="w-3 h-3" /> 加公式
            </Button>
            <Button size="xs" variant="outline"
              onClick={() => updateChildren([...kids, { all: [{ atom: defaultAtom() }] }])}>
              <Plus className="w-3 h-3" /> 加分组
            </Button>
          </div>
        </>
      ) : null}
    </div>
  );
}
