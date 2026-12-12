import { Component, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Copy, Download, Plus, Trash2, Upload, X } from "lucide-react";
import { api } from "../lib/api";
import type {
  AtomCond, Condition, EntryRule, IndicatorMeta, ParamValue, StrategyDef,
} from "../lib/types";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Switch } from "./ui/switch";
import { cn } from "../lib/utils";

// 策略库：策略定义（纯数据）的增删改查、启停与导入导出。
// 条件树编辑器递归渲染 Condition；表达式模式作为每条规则的高级替代（与条件树二选一）。

// 错误边界：策略库渲染异常时只显示错误卡片（不再整页黑屏），关闭即恢复。
export class StrategyErrorBoundary extends Component<
  { children: ReactNode; onClose: () => void },
  { err: string | null }
> {
  state: { err: string | null } = { err: null };
  static getDerivedStateFromError(e: Error) {
    return { err: e.message };
  }
  render() {
    if (this.state.err) {
      return (
        <div className="fixed inset-0 z-50 flex items-center justify-center p-4">
          <div className="absolute inset-0 bg-black/60" onClick={this.props.onClose} />
          <div className="relative bg-panel border border-danger/50 px-5 py-4 max-w-md">
            <div className="text-danger font-semibold text-sm mb-1">策略库渲染出错</div>
            <div className="text-xs text-muted break-all mb-3">{this.state.err}</div>
            <Button size="sm" onClick={this.props.onClose}>关闭</Button>
          </div>
        </div>
      );
    }
    return this.props.children;
  }
}

const selCls = "bg-input border border-line text-[11px] px-1.5 py-1 text-body cursor-pointer";
const OPS: [string, string][] = [
  ["gt", "大于 >"], ["ge", "大于等于 ≥"], ["lt", "小于 <"], ["le", "小于等于 ≤"],
  ["eq", "等于 ="], ["ne", "不等于 ≠"], ["crossUp", "上穿"], ["crossDown", "下穿"],
];
const TFS = ["1m", "3m", "5m", "15m", "30m", "1h", "2h", "4h", "6h", "12h", "1d", "1w"];

// 指标接口未就绪时的兜底元数据（与后端注册表常用指标对齐）。
const FALLBACK_INDICATORS: IndicatorMeta[] = [
  { name: "close", label: "收盘价", params: [], outputs: ["value"] },
  { name: "changePct", label: "涨跌幅%", params: [{ name: "window", label: "窗口", kind: "int", default: 1 }], outputs: ["value"] },
  { name: "ma", label: "MA 简单均线", params: [{ name: "period", label: "周期", kind: "int", default: 20 }], outputs: ["value"] },
  { name: "ema", label: "EMA 指数均线", params: [{ name: "period", label: "周期", kind: "int", default: 20 }], outputs: ["value"] },
  { name: "macd", label: "MACD", params: [
    { name: "fast", label: "快线", kind: "int", default: 12 },
    { name: "slow", label: "慢线", kind: "int", default: 26 },
    { name: "signal", label: "信号", kind: "int", default: 9 }], outputs: ["dif", "dea", "hist"] },
  { name: "rsi", label: "RSI", params: [{ name: "period", label: "周期", kind: "int", default: 14 }], outputs: ["value"] },
  { name: "kdj", label: "KDJ", params: [{ name: "period", label: "周期", kind: "int", default: 9 }], outputs: ["k", "d", "j"] },
  { name: "bollinger", label: "布林带", params: [
    { name: "period", label: "周期", kind: "int", default: 20 },
    { name: "mult", label: "倍数", kind: "float", default: 2 }], outputs: ["upper", "mid", "lower"] },
  { name: "atr", label: "ATR", params: [{ name: "period", label: "周期", kind: "int", default: 14 }], outputs: ["value"] },
  { name: "volumeRatio", label: "量比", params: [{ name: "window", label: "窗口", kind: "int", default: 60 }], outputs: ["value"] },
  { name: "highest", label: "区间最高价", params: [{ name: "window", label: "窗口", kind: "int", default: 20 }], outputs: ["value"] },
  { name: "lowest", label: "区间最低价", params: [{ name: "window", label: "窗口", kind: "int", default: 20 }], outputs: ["value"] },
  { name: "spreadPct", label: "价差%（仅实盘）", params: [], outputs: ["value"], liveOnly: true },
];

function defaultAtom(): AtomCond {
  return { indicator: "close", params: {}, op: "ge", value: { const: 0 } };
}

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

function num(v: string): number {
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
      onChange(k === "all" ? { all: kids } : { any: kids });
    }
  };
  const kids = value.all ?? value.any ?? [];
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
                      onChange(kind === "all" ? { all: next } : { any: next });
                    }} />
                </div>
                <Button size="icon" variant="ghost" className="shrink-0 mt-1"
                  onClick={() => {
                    const next = kids.filter((_, x) => x !== i);
                    onChange(kind === "all" ? { all: next } : { any: next });
                  }}>
                  <Trash2 className="w-3.5 h-3.5" />
                </Button>
              </div>
            ))}
          </div>
          <div className="flex gap-1">
            <Button size="xs" variant="outline"
              onClick={() => onChange(kind === "all" ? { all: [...kids, { atom: defaultAtom() }] } : { any: [...kids, { atom: defaultAtom() }] })}>
              <Plus className="w-3 h-3" /> 加条件
            </Button>
            <Button size="xs" variant="outline"
              onClick={() => onChange(kind === "all"
                ? { all: [...kids, { all: [{ atom: defaultAtom() }] }] }
                : { any: [...kids, { all: [{ atom: defaultAtom() }] }] })}>
              <Plus className="w-3 h-3" /> 加分组
            </Button>
          </div>
        </>
      ) : null}
    </div>
  );
}

function templateStrategy(): StrategyDef {
  const id = "my-strategy-" + Date.now().toString(36);
  return {
    id, name: "新策略", version: 1, description: "", enabled: false, timeframe: "1m",
    scope: { type: "universe" },
    params: {},
    entryRules: [{
      id: "rule-1", name: "入场1", side: "LONG", priority: 10, cooldownMin: 10,
      when: { atom: defaultAtom() },
    }],
    exits: {
      takeProfit: { mode: "percent", value: 5 },
      stopLoss: { mode: "percent", value: 2 },
    },
    position: { sizing: { mode: "fixedUsdt", value: 2000 }, allowPyramid: false, reverseOnOpposite: false },
    filters: {},
  };
}

export default function StrategyLib({ open, onClose }: { open: boolean; onClose: () => void }) {
  const qc = useQueryClient();
  const listQ = useQuery({ queryKey: ["strategies"], queryFn: api.strategies, enabled: open });
  const indQ = useQuery({ queryKey: ["indicators"], queryFn: api.indicators, enabled: open });
  // 后端对无参指标返回 params:null、个别字段可能缺省——在此统一归一化为空数组，
  // 避免编辑器渲染时对 null 取 .length 把整页打成黑屏（曾发生过）。
  const metas = useMemo(
    () =>
      (indQ.data && indQ.data.length ? indQ.data : FALLBACK_INDICATORS).map((m) => ({
        ...m,
        params: m.params ?? [],
        outputs: m.outputs?.length ? m.outputs : ["value"],
      })),
    [indQ.data]
  );
  const [selectedId, setSelectedId] = useState<string>("");
  const [draft, setDraft] = useState<StrategyDef | null>(null);
  const [isNew, setIsNew] = useState(false);
  const [errMsg, setErrMsg] = useState("");
  const importRef = useRef<HTMLInputElement>(null);

  const strategies = useMemo(() => listQ.data ?? [], [listQ.data]);
  useEffect(() => {
    if (!open) return;
    if (!selectedId && strategies.length) setSelectedId(strategies[0].id);
  }, [open, strategies, selectedId]);
  useEffect(() => {
    if (!open || isNew) return;
    const found = strategies.find((s) => s.id === selectedId);
    if (found) setDraft(JSON.parse(JSON.stringify(found)) as StrategyDef);
    // 仅在切换选中策略时同步草稿（编辑中列表刷新不覆盖未保存修改）。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, selectedId]);

  const invalidate = () => qc.invalidateQueries({ queryKey: ["strategies"] });
  const saveMut = useMutation({
    mutationFn: async (def: StrategyDef) => {
      const v = await api.validateStrategy(def);
      if (!v.ok) throw new Error("校验失败：" + (v.error ?? ""));
      return isNew ? api.createStrategy(def) : api.updateStrategy(def);
    },
    onSuccess: (saved) => {
      setErrMsg("");
      setIsNew(false);
      setSelectedId(saved.id);
      invalidate();
    },
    onError: (e) => setErrMsg(e instanceof Error ? e.message : String(e)),
  });
  const cloneMut = useMutation({
    mutationFn: (id: string) => api.cloneStrategy(id),
    onSuccess: (saved) => { setSelectedId(saved.id); invalidate(); },
    onError: (e) => setErrMsg(e instanceof Error ? e.message : String(e)),
  });
  const deleteMut = useMutation({
    mutationFn: (id: string) => api.deleteStrategy(id),
    onSuccess: (_d, id) => {
      if (selectedId === id) { setSelectedId(""); setDraft(null); }
      invalidate();
    },
    onError: (e) => setErrMsg(e instanceof Error ? e.message : String(e)),
  });

  if (!open) return null;

  const patch = (p: Partial<StrategyDef>) => setDraft((d) => (d ? { ...d, ...p } : d));
  const patchRule = (idx: number, p: Partial<EntryRule>) =>
    setDraft((d) => (d ? { ...d, entryRules: d.entryRules.map((r, i) => (i === idx ? { ...r, ...p } : r)) } : d));

  const onImport = (f: File | undefined) => {
    if (!f) return;
    f.text().then((t) => {
      try {
        const def = JSON.parse(t) as StrategyDef;
        setDraft(def);
        setSelectedId(def.id);
        setIsNew(true);
        setErrMsg("");
      } catch (e) {
        setErrMsg("导入失败：JSON 解析错误 " + String(e));
      }
    }).catch(() => setErrMsg("读取文件失败"));
  };

  const onExport = () => {
    if (!draft) return;
    const blob = new Blob([JSON.stringify(draft, null, 2)], { type: "application/json" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = draft.id + ".json";
    a.click();
    URL.revokeObjectURL(url);
  };

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center p-4">
      {/* 遮罩仅作变暗背景，不响应点击关窗——只有 X / 底部「关闭」按钮能关（按明确要求）。 */}
      <div className="absolute inset-0 bg-black/60" />
      <aside className="relative h-[92vh] w-[1080px] max-w-[96vw] bg-panel border border-line flex shadow-2xl">
        {/* 策略列表 */}
        <div className="w-56 shrink-0 border-r border-line flex flex-col">
          <div className="px-3 h-12 border-b border-line flex items-center justify-between shrink-0">
            <span className="font-bold text-[11px] tracking-[0.14em] uppercase">策略库</span>
            <Button size="xs" variant="outline" onClick={() => { setDraft(templateStrategy()); setIsNew(true); setSelectedId(""); }}>
              <Plus className="w-3 h-3" /> 新建
            </Button>
          </div>
          <div className="flex-1 overflow-auto p-1.5 space-y-1">
            {listQ.isLoading ? <div className="text-[11px] text-faint p-2">加载中…</div> : null}
            {strategies.map((s) => (
              <button key={s.id}
                className={cn("w-full text-left px-2 py-1.5 border cursor-pointer",
                  selectedId === s.id && !isNew ? "border-accent bg-panel2" : "border-transparent hover:bg-panel2")}
                onClick={() => { setSelectedId(s.id); setIsNew(false); }}>
                <div className="flex items-center justify-between gap-1">
                  <span className="text-[11px] font-semibold text-body truncate">{s.name}</span>
                  <span className={cn("text-[9px] px-1 border shrink-0",
                    s.enabled ? "text-up border-up/50" : "text-faint border-line2")}>
                    {s.enabled ? "实盘开" : "停用"}
                  </span>
                </div>
                <div className="text-[9px] text-faint truncate">{s.id} · v{s.version} · {s.timeframe} · {s.entryRules?.length ?? 0} 条入场规则</div>
              </button>
            ))}
            {!listQ.isLoading && strategies.length === 0 ? (
              <div className="text-[11px] text-faint p-2">暂无策略，点击新建创建。</div>
            ) : null}
          </div>
          <div className="p-2 border-t border-line text-[10px] text-faint leading-relaxed">
            启用=参与实盘信号扫描；停用仅保留定义（回测仍可用）。内置默认策略与页头开关联动。
          </div>
        </div>

        {/* 编辑区 */}
        <div className="flex-1 min-w-0 flex flex-col">
          <div className="px-4 h-12 border-b border-line flex items-center gap-2 shrink-0">
            <span className="font-bold text-[11px] tracking-[0.14em] uppercase">
              {isNew ? "新建策略" : "编辑策略"}{draft ? ` · ${draft.name}` : ""}
            </span>
            <span className="ml-auto flex items-center gap-1.5">
              <Button size="xs" variant="ghost" onClick={onExport} disabled={!draft} title="导出 JSON">
                <Download className="w-3.5 h-3.5" />
              </Button>
              <Button size="xs" variant="ghost" onClick={() => importRef.current?.click()} title="导入 JSON">
                <Upload className="w-3.5 h-3.5" />
              </Button>
              <input ref={importRef} type="file" accept=".json,application/json" className="hidden"
                onChange={(e) => { onImport(e.target.files?.[0]); e.target.value = ""; }} />
              <Button size="xs" variant="ghost" disabled={!draft || isNew}
                onClick={() => draft && cloneMut.mutate(draft.id)} title="复制策略">
                <Copy className="w-3.5 h-3.5" />
              </Button>
              <Button size="xs" variant="ghost" disabled={!draft || isNew}
                onClick={() => {
                  if (draft && window.confirm(`删除策略「${draft.name}」？`)) deleteMut.mutate(draft.id);
                }} title="删除策略">
                <Trash2 className="w-3.5 h-3.5" />
              </Button>
              <Button size="icon" variant="ghost" onClick={onClose}><X className="w-4 h-4" /></Button>
            </span>
          </div>

          {!draft ? (
            <div className="p-4 text-xs text-muted">{listQ.isLoading ? "加载中…" : "从左侧选择或新建一个策略。"}</div>
          ) : (
            <>
              <div className="flex-1 overflow-auto min-h-0 px-4 py-4 space-y-5 text-[11px]">
                <section className="space-y-2">
                  <CtlLabel>基本信息</CtlLabel>
                  <div className="grid grid-cols-2 gap-2">
                    <label className="block">
                      <span className="text-faint">名称</span>
                      <Input className="mt-0.5" value={draft.name} onChange={(e) => patch({ name: e.target.value })} />
                    </label>
                    <label className="block">
                      <span className="text-faint">ID（新建后锁定）</span>
                      <Input className="mt-0.5" value={draft.id} disabled={!isNew}
                        onChange={(e) => patch({ id: e.target.value })} />
                    </label>
                  </div>
                  <label className="block">
                    <span className="text-faint">说明</span>
                    <Input className="mt-0.5" value={draft.description ?? ""} onChange={(e) => patch({ description: e.target.value })} />
                  </label>
                  <div className="flex flex-wrap items-center gap-3">
                    <span className="inline-flex items-center gap-1.5">
                      <Switch checked={draft.enabled} onChange={(v) => patch({ enabled: v })} />
                      <span className="text-faint">实盘启用</span>
                    </span>
                    <label className="inline-flex items-center gap-1.5 text-faint">
                      周期
                      <select className={selCls} value={draft.timeframe} onChange={(e) => patch({ timeframe: e.target.value })}>
                        {TFS.map((t) => <option key={t} value={t}>{t}</option>)}
                      </select>
                    </label>
                    <label className="inline-flex items-center gap-1.5 text-faint">
                      作用域
                      <select className={selCls} value={draft.scope.type}
                        onChange={(e) => patch({ scope: { ...draft.scope, type: e.target.value } })}>
                        <option value="universe">监控池扫描</option>
                        <option value="symbol">单币种</option>
                      </select>
                    </label>
                    {draft.scope.type === "symbol" ? (
                      <Input className="w-48 h-6 text-[11px]"
                        placeholder="币种，逗号分隔，如 BTCUSDT"
                        value={(draft.scope.symbols ?? []).join(", ")}
                        onChange={(e) => patch({ scope: { ...draft.scope, symbols: e.target.value.split(/[,，\s]+/).map((x) => x.trim().toUpperCase()).filter(Boolean) } })} />
                    ) : null}
                  </div>
                  <ParamPoolEditor params={draft.params ?? {}}
                    onChange={(p) => patch({ params: p })} />
                </section>

                {/* 入场规则 */}
                <section className="space-y-3">
                  <div className="flex items-center justify-between">
                    <CtlLabel>入场规则（开多 / 开空）</CtlLabel>
                    <Button size="xs" variant="outline"
                      onClick={() => patch({
                        entryRules: [...draft.entryRules, {
                          id: "rule-" + (draft.entryRules.length + 1), name: "新规则", side: "LONG",
                          priority: 0, cooldownMin: 10, when: { atom: defaultAtom() },
                        }],
                      })}>
                      <Plus className="w-3 h-3" /> 加规则
                    </Button>
                  </div>
                  {draft.entryRules.map((rule, idx) => (
                    <div key={idx} className="border border-line2 bg-panel p-3 space-y-2.5 shadow-sm"
                      style={{ borderLeft: `3px solid ${rule.side === "SHORT" ? "#f6465d" : "#0ecb81"}` }}>
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="inline-flex h-5 items-center border border-line2 px-1.5 text-[10px] font-bold text-faint shrink-0">
                          规则 {idx + 1}
                        </span>
                        <Input className="w-36 h-6 text-[11px]" value={rule.name}
                          onChange={(e) => patchRule(idx, { name: e.target.value })} placeholder="规则名" />
                        <select className={selCls} value={rule.side}
                          onChange={(e) => patchRule(idx, { side: e.target.value })}>
                          <option value="LONG">开多 LONG</option>
                          <option value="SHORT">开空 SHORT</option>
                        </select>
                        <label className="inline-flex items-center gap-1 text-faint">优先级
                          <Input className="w-14 h-6 text-[11px]" type="number" value={String(rule.priority)}
                            onChange={(e) => patchRule(idx, { priority: Math.round(num(e.target.value)) })} />
                        </label>
                        <label className="inline-flex items-center gap-1 text-faint">冷却(分)
                          <Input className="w-14 h-6 text-[11px]" type="number" value={String(rule.cooldownMin ?? 0)}
                            onChange={(e) => patchRule(idx, { cooldownMin: Math.round(num(e.target.value)) })} />
                        </label>
                        <span className="inline-flex items-center gap-1 ml-auto">
                          <Button size="xs" variant={!rule.whenExpr ? "default" : "ghost"}
                            onClick={() => patchRule(idx, { when: rule.when ?? { atom: defaultAtom() }, whenExpr: undefined })}>条件组</Button>
                          <Button size="xs" variant={rule.whenExpr !== undefined && rule.whenExpr !== "" || rule.when === undefined ? "default" : "ghost"}
                            onClick={() => patchRule(idx, { when: undefined, whenExpr: rule.whenExpr ?? "close > ma(20)" })}>表达式</Button>
                          <Button size="icon" variant="ghost"
                            onClick={() => patch({ entryRules: draft.entryRules.filter((_, i) => i !== idx) })}>
                            <Trash2 className="w-3.5 h-3.5" />
                          </Button>
                        </span>
                      </div>
                      {rule.whenExpr ? (
                        <div className="space-y-1">
                          <textarea className="w-full h-16 bg-input border border-line text-[11px] p-1.5 font-mono text-body"
                            value={rule.whenExpr}
                            onChange={(e) => patchRule(idx, { whenExpr: e.target.value })}
                            placeholder="如：crossUp(maS(5), maS(20)) && changePct(1) >= 3" />
                          <div className="text-[10px] text-faint leading-relaxed">
                            变量：close/open/high/low/volume/idx/prevClose/spreadPct（仅实盘）；
                            函数：ma/ema/rsi/atr/macdDif/macdHist/kdjK/bollMid/changePct/highest/lowest/volumeRatio（当前值），
                            maS/emaS/…S 序列版，crossUp/crossDown 吃序列。
                          </div>
                        </div>
                      ) : (
                        <ConditionEditor value={rule.when ?? { atom: defaultAtom() }} metas={metas}
                          onChange={(c) => patchRule(idx, { when: c })} />
                      )}
                    </div>
                  ))}
                </section>

                {/* 退出规则 */}
                <ExitEditor draft={draft} patch={patch} metas={metas} />

                {/* 仓位 */}
                <section className="space-y-2">
                  <CtlLabel>仓位规则</CtlLabel>
                  <div className="flex flex-wrap items-center gap-3">
                    <label className="inline-flex items-center gap-1.5 text-faint">
                      下单模式
                      <select className={selCls} value={draft.position.sizing.mode}
                        onChange={(e) => patch({ position: { ...draft.position, sizing: { ...draft.position.sizing, mode: e.target.value } } })}>
                        <option value="fixedUsdt">固定金额 USDT</option>
                        <option value="pctEquity">权益比例 %</option>
                      </select>
                    </label>
                    <Input className="w-28 h-6 text-[11px]" type="number" value={String(draft.position.sizing.value)}
                      onChange={(e) => patch({ position: { ...draft.position, sizing: { ...draft.position.sizing, value: num(e.target.value) } } })} />
                    <span className="inline-flex items-center gap-1.5">
                      <Switch checked={!!draft.position.reverseOnOpposite}
                        onChange={(v) => patch({ position: { ...draft.position, reverseOnOpposite: v } })} />
                      <span className="text-faint">反向信号直接反手</span>
                    </span>
                  </div>
                  <div className="text-[10px] text-faint leading-relaxed">
                    实盘按单仓位执行（同币种已有持仓时新信号跳过）；回测与实盘同口径。分批止盈在退出规则中设置，
                    实盘以部分平仓单执行。
                  </div>
                </section>

                {errMsg ? (
                  <div className="border border-danger/40 bg-danger/10 px-2.5 py-2 text-[11px] text-danger">{errMsg}</div>
                ) : null}
              </div>
              <div className="px-4 py-3 border-t border-line flex gap-2 shrink-0">
                <Button variant="outline" onClick={onClose}>关闭</Button>
                <Button disabled={saveMut.isPending || !draft}
                  onClick={() => draft && saveMut.mutate(draft)}>
                  {saveMut.isPending ? "保存中…" : isNew ? "创建策略" : "保存（版本 +1）"}
                </Button>
                <span className="ml-auto text-[10px] text-faint self-center">
                  当前版本 v{draft.version}
                </span>
              </div>
            </>
          )}
        </div>
      </aside>
    </div>
  );
}

function CtlLabel({ children }: { children: React.ReactNode }) {
  return <h4 className="text-[11px] font-bold tracking-[0.14em] text-body uppercase"><span className="inline-block w-1.5 h-3 bg-accent mr-2 align-[-2px]"></span>{children}</h4>;
}

function ParamPoolEditor({
  params, onChange,
}: {
  params: Record<string, number>;
  onChange: (p: Record<string, number>) => void;
}) {
  const entries = Object.entries(params);
  return (
    <div className="space-y-1">
      <div className="text-faint text-[10px]">命名参数（在条件中以 $名 引用，如 $fast）</div>
      {entries.map(([k, v], i) => (
        <div key={k + i} className="flex items-center gap-1.5">
          <Input className="w-36 h-6 text-[11px]" value={k}
            onChange={(e) => {
              const next = { ...params };
              delete next[k];
              next[e.target.value] = v;
              onChange(next);
            }} />
          <Input className="w-24 h-6 text-[11px]" type="number" value={String(v)}
            onChange={(e) => onChange({ ...params, [k]: num(e.target.value) })} />
          <Button size="icon" variant="ghost" onClick={() => {
            const next = { ...params };
            delete next[k];
            onChange(next);
          }}><Trash2 className="w-3.5 h-3.5" /></Button>
        </div>
      ))}
      <Button size="xs" variant="outline"
        onClick={() => onChange({ ...params, ["p" + (entries.length + 1)]: 0 })}>
        <Plus className="w-3 h-3" /> 加参数
      </Button>
    </div>
  );
}

function ExitEditor({
  draft, patch, metas,
}: {
  draft: StrategyDef;
  patch: (p: Partial<StrategyDef>) => void;
  metas: IndicatorMeta[];
}) {
  const ex = draft.exits;
  const setEx = (next: StrategyDef["exits"]) => patch({ exits: next });
  return (
    <section className="space-y-2">
      <CtlLabel>退出规则（离场）</CtlLabel>
      <div className="grid grid-cols-2 gap-2">
        <PriceRuleEditor label="止盈" rule={ex.takeProfit}
          onChange={(r) => setEx({ ...ex, takeProfit: r })} />
        <PriceRuleEditor label="止损" rule={ex.stopLoss}
          onChange={(r) => setEx({ ...ex, stopLoss: r })} />
      </div>
      <div className="flex flex-wrap items-center gap-3">
        <span className="inline-flex items-center gap-1.5">
          <Switch checked={!!ex.trailing}
            onChange={(v) => setEx({ ...ex, trailing: v ? { activationPct: 3, retracePct: 1.5 } : undefined })} />
          <span className="text-faint">移动止损</span>
        </span>
        {ex.trailing ? (
          <>
            <label className="inline-flex items-center gap-1 text-faint">激活(浮盈%)
              <Input className="w-16 h-6 text-[11px]" type="number" value={String(ex.trailing.activationPct)}
                onChange={(e) => setEx({ ...ex, trailing: { ...ex.trailing!, activationPct: num(e.target.value) } })} />
            </label>
            <label className="inline-flex items-center gap-1 text-faint">回撤%
              <Input className="w-16 h-6 text-[11px]" type="number" value={String(ex.trailing.retracePct)}
                onChange={(e) => setEx({ ...ex, trailing: { ...ex.trailing!, retracePct: num(e.target.value) } })} />
            </label>
          </>
        ) : null}
        <label className="inline-flex items-center gap-1 text-faint">时间止损(K线数，0=不限)
          <Input className="w-20 h-6 text-[11px]" type="number" value={String(ex.timeStop?.bars ?? 0)}
            onChange={(e) => {
              const b = Math.round(num(e.target.value));
              setEx({ ...ex, timeStop: b > 0 ? { bars: b } : undefined });
            }} />
        </label>
      </div>
      <div className="space-y-1.5">
        <span className="inline-flex items-center gap-1.5">
          <Switch checked={!!ex.onSignal || !!ex.onSignalExpr}
            onChange={(v) => setEx(v
              ? { ...ex, onSignal: ex.onSignal ?? { atom: defaultAtom() }, onSignalExpr: undefined }
              : { ...ex, onSignal: undefined, onSignalExpr: undefined })} />
          <span className="text-faint">信号离场（条件满足即平仓）</span>
        </span>
        {ex.onSignal || ex.onSignalExpr ? (
          <>
            <span className="inline-flex items-center gap-1">
              <Button size="xs" variant={!ex.onSignalExpr ? "default" : "ghost"}
                onClick={() => setEx({ ...ex, onSignal: ex.onSignal ?? { atom: defaultAtom() }, onSignalExpr: undefined })}>条件组</Button>
              <Button size="xs" variant={ex.onSignalExpr ? "default" : "ghost"}
                onClick={() => setEx({ ...ex, onSignal: undefined, onSignalExpr: ex.onSignalExpr ?? "close < ma(20)" })}>表达式</Button>
            </span>
            {ex.onSignalExpr ? (
              <textarea className="w-full h-12 bg-input border border-line text-[11px] p-1.5 font-mono text-body"
                value={ex.onSignalExpr}
                onChange={(e) => setEx({ ...ex, onSignalExpr: e.target.value })}
                placeholder="如：close < ma(20) || rsi(14) > 80" />
            ) : ex.onSignal ? (
              <ConditionEditor value={ex.onSignal} metas={metas}
                onChange={(c) => setEx({ ...ex, onSignal: c })} />
            ) : null}
          </>
        ) : null}
      </div>
      <div className="space-y-1.5">
        <div className="flex items-center justify-between">
          <span className="text-faint text-[10px]">分批止盈（浮盈达阈值时平掉比例）</span>
          <Button size="xs" variant="outline"
            onClick={() => setEx({ ...ex, scaleOut: [...(ex.scaleOut ?? []), { atPct: 3, fraction: 0.5 }] })}>
            <Plus className="w-3 h-3" /> 加一档
          </Button>
        </div>
        {(ex.scaleOut ?? []).map((so, i) => (
          <div key={i} className="flex items-center gap-1.5">
            <label className="inline-flex items-center gap-1 text-faint">浮盈%
              <Input className="w-16 h-6 text-[11px]" type="number" value={String(so.atPct)}
                onChange={(e) => setEx({
                  ...ex,
                  scaleOut: (ex.scaleOut ?? []).map((x, j) => (j === i ? { ...x, atPct: num(e.target.value) } : x)),
                })} />
            </label>
            <label className="inline-flex items-center gap-1 text-faint">平掉比例(0~1)
              <Input className="w-16 h-6 text-[11px]" type="number" step="0.1" value={String(so.fraction)}
                onChange={(e) => setEx({
                  ...ex,
                  scaleOut: (ex.scaleOut ?? []).map((x, j) => (j === i ? { ...x, fraction: num(e.target.value) } : x)),
                })} />
            </label>
            <Button size="icon" variant="ghost"
              onClick={() => setEx({ ...ex, scaleOut: (ex.scaleOut ?? []).filter((_, j) => j !== i) })}>
              <Trash2 className="w-3.5 h-3.5" />
            </Button>
          </div>
        ))}
      </div>
    </section>
  );
}

function PriceRuleEditor({
  label, rule, onChange,
}: {
  label: string;
  rule?: { mode: string; value: number };
  onChange: (r?: { mode: string; value: number }) => void;
}) {
  return (
    <div className="border border-line p-2 flex items-center gap-2">
      <Switch checked={!!rule} onChange={(v) => onChange(v ? { mode: "percent", value: label === "止盈" ? 5 : 2 } : undefined)} />
      <span className="text-faint">{label}</span>
      {rule ? (
        <>
          <select className={selCls} value={rule.mode} onChange={(e) => onChange({ ...rule, mode: e.target.value })}>
            <option value="percent">百分比 %</option>
            <option value="atr">ATR 倍数</option>
          </select>
          <Input className="w-20 h-6 text-[11px]" type="number" value={String(rule.value)}
            onChange={(e) => onChange({ ...rule, value: num(e.target.value) })} />
        </>
      ) : null}
    </div>
  );
}
