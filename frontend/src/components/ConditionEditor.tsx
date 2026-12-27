import { Plus, Trash2 } from "lucide-react";
import type { AtomCond, Condition, IndicatorMeta, ParamValue } from "../lib/types";
import { defaultAtom } from "../lib/strategyTemplates";
import { cn } from "../lib/utils";
import { Button } from "./ui/button";
import { Input } from "./ui/input";

export const selCls = "bg-input border border-line text-[11px] px-1.5 py-1 text-body cursor-pointer";
const OPS: [string, string][] = [
  ["gt", "大于 >"], ["ge", "大于等于 ≥"], ["lt", "小于 <"], ["le", "小于等于 ≤"],
  ["eq", "等于 ="], ["ne", "不等于 ≠"], ["crossUp", "上穿"], ["crossDown", "下穿"],
];

function firstAtom(c: Condition): AtomCond {
  if (c.atom) return c.atom;
  if (c.not) return firstAtom(c.not);
  const kids = c.all ?? c.any ?? [];
  return kids.length ? firstAtom(kids[0]) : defaultAtom();
}

function condKind(c: Condition): "atom" | "all" | "any" | "not" {
  if (c.atom) return "atom";
  if (c.not) return "not";
  if (c.any) return "any";
  return "all";
}

export function num(v: string): number {
  const n = parseFloat(v);
  return isNaN(n) ? 0 : n;
}

// ParamValue 输入：数字解析为数，以 $ 开头视为参数引用原样保留字符串。
function parseParam(text: string): ParamValue {
  const t = text.trim();
  if (t.startsWith("$")) return t;
  const n = parseFloat(t);
  return isNaN(n) ? t : n;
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
          <Input
            className="w-16 h-6 text-[11px] px-1.5"
            value={String(params?.[pd.name] ?? pd.default)}
            onChange={(e) => onChange({ ...(params ?? {}), [pd.name]: parseParam(e.target.value) })}
            title={`${pd.name}：数值或 $参数名`}
          />
        </label>
      ))}
    </>
  );
}

function AtomEditor({
  atom, metas, onChange,
}: {
  atom: AtomCond;
  metas: IndicatorMeta[];
  onChange: (a: AtomCond) => void;
}) {
  const meta = metas.find((m) => m.name === atom.indicator);
  const rightInd = atom.value.indicator;
  const rightMeta = rightInd ? metas.find((m) => m.name === rightInd.indicator) : undefined;
  const set = (patch: Partial<AtomCond>) => onChange({ ...atom, ...patch });
  return (
    <div className="flex flex-wrap items-center gap-1.5">
      <select className={selCls} value={atom.indicator}
        onChange={(e) => set({ indicator: e.target.value, params: {}, output: undefined })}>
        {metas.map((m) => (
          <option key={m.name} value={m.name}>{m.label}{m.liveOnly ? "（仅实盘）" : ""}</option>
        ))}
      </select>
      <ParamInputs meta={meta} params={atom.params} onChange={(p) => set({ params: p })} />
      {meta && (meta.outputs?.length ?? 0) > 1 ? (
        <select className={selCls} value={atom.output ?? meta.outputs![0]}
          onChange={(e) => set({ output: e.target.value })}>
          {meta.outputs!.map((o) => <option key={o} value={o}>{o}</option>)}
        </select>
      ) : null}
      <select className={selCls} value={atom.op} onChange={(e) => set({ op: e.target.value })}>
        {OPS.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
      </select>
      <span className="inline-flex items-center gap-1">
        <Button size="xs" variant={!rightInd ? "default" : "ghost"}
          onClick={() => set({ value: { const: atom.value.const ?? 0 } })}>常数</Button>
        <Button size="xs" variant={rightInd ? "default" : "ghost"}
          onClick={() => set({ value: { indicator: { indicator: "close", params: {} } } })}>指标</Button>
      </span>
      {!rightInd ? (
        <Input
          className="w-24 h-6 text-[11px] px-1.5"
          value={String(atom.value.const ?? (atom.value.param ? "$" + atom.value.param : ""))}
          placeholder="数值或 $参数"
          onChange={(e) => {
            const t = e.target.value.trim();
            if (t.startsWith("$")) set({ value: { param: t.slice(1) } });
            else set({ value: { const: num(t) } });
          }}
        />
      ) : (
        <>
          <select className={selCls} value={rightInd.indicator}
            onChange={(e) => set({ value: { indicator: { indicator: e.target.value, params: {} } } })}>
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
      <label className="inline-flex items-center gap-1 text-[10px] text-faint"
        title="与往前 N 根 K 线的同一指标值比较（0 = 当前根）。例：现价 > 往前 3 根的收盘价；按策略周期计根数（1m 周期 1 根 = 1 分钟）">
        往前
        <Input className="w-12 h-6 text-[11px] px-1.5" type="number" min="0"
          value={String(atom.barsAgo ?? 0)}
          onChange={(e) => set({ barsAgo: Math.max(0, Math.round(num(e.target.value))) })} />
        根
      </label>
    </div>
  );
}

export function ConditionEditor({
  value, metas, onChange, depth = 0,
}: {
  value: Condition;
  metas: IndicatorMeta[];
  onChange: (c: Condition) => void;
  depth?: number;
}) {
  const kind = condKind(value);
  const toKind = (k: typeof kind) => {
    if (k === kind) return;
    if (k === "atom") onChange({ atom: firstAtom(value) });
    else if (k === "not") onChange({ not: value });
    else {
      const kids = kind === "all" || kind === "any" ? (value.all ?? value.any ?? []) : [value];
      onChange({ [k]: kids });
    }
  };
  const kids = value.all ?? value.any ?? [];
  const updateChildren = (next: Condition[]) => {
    if (kind === "all" || kind === "any") onChange({ [kind]: next });
  };
  return (
    <div className={cn("border border-line2 bg-base/60 p-2 space-y-2", depth > 0 && "ml-3")}>
      <div className="flex items-center gap-1">
        {([["atom", "单条件"], ["all", "全部满足"], ["any", "任一满足"], ["not", "非 NOT"]] as const).map(([k, l]) => (
          <Button key={k} size="xs" variant={kind === k ? "default" : "ghost"} onClick={() => toKind(k)}>{l}</Button>
        ))}
      </div>
      {kind === "atom" && value.atom ? (
        <AtomEditor atom={value.atom} metas={metas} onChange={(a) => onChange({ atom: a })} />
      ) : null}
      {kind === "not" && value.not ? (
        <ConditionEditor value={value.not} metas={metas} depth={depth + 1}
          onChange={(c) => onChange({ not: c })} />
      ) : null}
      {(kind === "all" || kind === "any") ? (
        <>
          <div className="space-y-2">
            {kids.map((ch, i) => (
              <div key={i} className="flex items-start gap-1">
                <div className="flex-1 min-w-0">
                  <ConditionEditor value={ch} metas={metas} depth={depth + 1}
                    onChange={(c) => {
                      const next = [...kids];
                      next[i] = c;
                      updateChildren(next);
                    }} />
                </div>
                <Button size="icon" variant="ghost" className="shrink-0 mt-1"
                  onClick={() => {
                    const next = kids.filter((_, x) => x !== i);
                    updateChildren(next);
                  }}>
                  <Trash2 className="w-3.5 h-3.5" />
                </Button>
              </div>
            ))}
          </div>
          <div className="flex gap-1">
            <Button size="xs" variant="outline"
              onClick={() => updateChildren([...kids, { atom: defaultAtom() }])}>
              <Plus className="w-3 h-3" /> 加条件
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
