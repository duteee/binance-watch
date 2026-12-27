import { Component, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Copy, Download, Plus, Trash2, Upload, X } from "lucide-react";
import { api } from "../lib/api";
import { ConditionEditor, num, selCls } from "./ConditionEditor";
import { defaultAtom, templateStrategy, hotPoolMaStrategy } from "../lib/strategyTemplates";
import { strategyIntervals, supportsLive } from "../lib/timeframes";
import type {
  Condition, EntryRule, IndicatorMeta, StrategyDef,
} from "../lib/types";
import { Button } from "./ui/button";
import { ExprInput } from "./ExprInput";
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
  function openDraft(def: StrategyDef, creating = false) {
    setDraft(structuredClone(def));
    setSelectedId(creating ? "" : def.id);
    setIsNew(creating);
    setErrMsg("");
  }

  // Refreshes must not overwrite a draft. Explicit selection and mutation
  // responses carry the actual definition, even before the list refetches.
  useEffect(() => {
    if (isNew) return;
    if (!open) {
      setDraft(null);
      return;
    }
    if (!draft && strategies.length) {
      openDraft(strategies.find((s) => s.id === selectedId) ?? strategies[0]);
    }
  }, [open, isNew, draft, strategies, selectedId]);

  const invalidate = () => {
    qc.invalidateQueries({ queryKey: ["strategies"] });
    qc.invalidateQueries({ queryKey: ["backtest"] });
  };
  const onSaved = (saved: StrategyDef) => {
    qc.setQueryData<StrategyDef[]>(["strategies"], (list = []) => [
      saved, ...list.filter((s) => s.id !== saved.id),
    ]);
    openDraft(saved);
    invalidate();
  };
  const saveMut = useMutation({
    mutationFn: async (def: StrategyDef) => {
      const v = await api.validateStrategy(def);
      if (!v.ok) throw new Error("校验失败：" + (v.error ?? ""));
      return isNew ? api.createStrategy(def) : api.updateStrategy(def);
    },
    onSuccess: onSaved,
    onError: (e) => setErrMsg(e instanceof Error ? e.message : String(e)),
  });
  const cloneMut = useMutation({
    mutationFn: (id: string) => api.cloneStrategy(id),
    onSuccess: onSaved,
    onError: (e) => setErrMsg(e instanceof Error ? e.message : String(e)),
  });
  const deleteMut = useMutation({
    mutationFn: (id: string) => api.deleteStrategy(id),
    onSuccess: (_d, id) => {
      qc.setQueryData<StrategyDef[]>(["strategies"], (list = []) => list.filter((s) => s.id !== id));
      if (selectedId === id) { setSelectedId(""); setDraft(null); }
      invalidate();
    },
    onError: (e) => setErrMsg(e instanceof Error ? e.message : String(e)),
  });

  if (!open) return null;

  const patch = (p: Partial<StrategyDef>) => setDraft((d) => (d ? { ...d, ...p } : d));
  const patchRule = (idx: number, p: Partial<EntryRule>) =>
    setDraft((d) => (d ? { ...d, entryRules: (d.entryRules ?? []).map((r, i) => (i === idx ? { ...r, ...p } : r)) } : d));

  const onImport = (f: File | undefined) => {
    if (!f) return;
    f.text().then((t) => {
      try {
        const def = JSON.parse(t) as StrategyDef;
        openDraft(def, true);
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
          <div className="px-3 h-12 border-b border-line flex items-center justify-between gap-1 shrink-0">
            <span className="font-bold text-[11px] tracking-[0.14em] uppercase">策略库</span>
            <div className="flex items-center gap-1">
              <Button size="xs" variant="outline" title="套用「小盘突发异动激活 + 5m MA5/MA10 多空反手」模板"
                onClick={() => openDraft(hotPoolMaStrategy(), true)}>
                异动模板
              </Button>
              <Button size="xs" variant="outline" onClick={() => openDraft(templateStrategy(), true)}>
                <Plus className="w-3 h-3" /> 新建
              </Button>
            </div>
          </div>
          <div className="flex-1 overflow-auto p-1.5 space-y-1">
            {listQ.isLoading ? <div className="text-[11px] text-faint p-2">加载中…</div> : null}
            {strategies.map((s) => (
              <button key={s.id}
                className={cn("w-full text-left px-2 py-1.5 border cursor-pointer",
                  selectedId === s.id && !isNew ? "border-accent bg-panel2" : "border-transparent hover:bg-panel2")}
                onClick={() => openDraft(s)}>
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
            启用=参与实盘信号扫描；停用仅保留定义（回测仍可用）。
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
                      <Switch checked={draft.enabled} disabled={!supportsLive(draft.timeframe) && !draft.enabled} onChange={(v) => patch({ enabled: v })} />
                      <span className="text-faint">实盘启用</span>
                    </span>
                    <label className="inline-flex items-center gap-1.5 text-faint">
                      周期
                      <select className={selCls} value={draft.timeframe} onChange={(e) => patch({ timeframe: e.target.value, enabled: supportsLive(e.target.value) && draft.enabled })}>
                        {strategyIntervals.map((t) => <option key={t} value={t}>{supportsLive(t) ? t : t + "（仅回测）"}</option>)}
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

                {/* 动态异动激活池（Hot Pool） */}
                <section className="space-y-2 border border-line2 bg-panel2/40 p-3">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <CtlLabel>动态异动激活池（过滤横盘 · 支持入池即开仓）</CtlLabel>
                    <span className="inline-flex items-center gap-1.5">
                      <Switch
                        checked={!!draft.activation}
                        onChange={(v) => patch({
                          activation: v
                            ? {
                                holdBars: 48,
                                entrySide: "NONE",
                                when: {
                                  any: [
                                    { atom: { indicator: "volatility", params: { window: 12 }, op: "ge", value: { const: 5 } } },
                                    { atom: { indicator: "changePct", params: { window: 1 }, op: "ge", value: { const: 3 } } },
                                    { atom: { indicator: "changePct", params: { window: 1 }, op: "le", value: { const: -3 } } },
                                  ],
                                },
                              }
                            : undefined,
                        })}
                      />
                      <span className="text-faint">{draft.activation ? "已开启：仅异动激活标的才交易并入「活跃目标池」窗口" : "未开启：对作用域全部币种评估"}</span>
                    </span>
                  </div>
                  {!draft.activation ? (
                    <div className="text-[10px] text-faint leading-relaxed">
                      开启右上角开关后，可配置「异动入池条件」「活跃保留根数」以及「<b className="text-body">入池时动作</b>（仅入池 / 入池当场开多 / 入池当场开空 / 顺势开仓）」。
                    </div>
                  ) : null}
                  {draft.activation ? (() => {
                    const a = draft.activation!;
                    const hasLong = a.longWhen !== undefined || a.longWhenExpr !== undefined;
                    const hasShort = a.shortWhen !== undefined || a.shortWhenExpr !== undefined;
                    const isSplit = hasLong || hasShort;
                    return (
                      <div className="space-y-2.5 pt-1">
                        <div className="flex flex-wrap items-center gap-3">
                          <label className="inline-flex items-center gap-1.5 text-faint">
                            激活后保持活跃(K线根数)
                            <Input className="w-20 h-6 text-[11px]" type="number" min="1"
                              value={String(a.holdBars ?? 48)}
                              onChange={(e) => patch({
                                activation: { ...a, holdBars: Math.max(1, Math.round(num(e.target.value))) },
                              })} />
                          </label>
                          <div className="inline-flex items-center gap-1 ml-auto">
                            <Button size="xs" variant={!isSplit ? "default" : "outline"}
                              onClick={() => {
                                if (!isSplit) return;
                                patch({
                                  activation: {
                                    holdBars: a.holdBars ?? 48,
                                    entrySide: a.entrySide === "NONE" ? "NONE" : (a.entrySide || "AUTO"),
                                    when: a.longWhen ?? a.shortWhen ?? (!(a.longWhenExpr ?? a.shortWhenExpr) ? { atom: defaultAtom() } : undefined),
                                    whenExpr: (!a.longWhen && !a.shortWhen) ? (a.longWhenExpr ?? a.shortWhenExpr) : undefined,
                                  },
                                });
                              }}>
                              统一条件
                            </Button>
                            <Button size="xs" variant={isSplit ? "default" : "outline"}
                              onClick={() => {
                                if (isSplit) return;
                                patch({
                                  activation: {
                                    holdBars: a.holdBars ?? 48,
                                    entrySide: a.entrySide === "NONE" ? "NONE" : "AUTO",
                                    longWhen: a.when ?? (a.whenExpr ? undefined : { atom: { indicator: "changePct", params: { window: 1 }, op: "ge", value: { const: 3 } } }),
                                    longWhenExpr: a.whenExpr,
                                    shortWhen: { atom: { indicator: "changePct", params: { window: 1 }, op: "le", value: { const: -3 } } },
                                  },
                                });
                              }}>
                              分多空独立条件
                            </Button>
                          </div>
                        </div>

                        {!isSplit ? (
                          <>
                            <div className="flex flex-wrap items-center gap-1.5 border border-line bg-base/70 px-2.5 py-2">
                              <span className="text-muted font-semibold mr-1 shrink-0">入池时自动开仓：</span>
                              {([
                                ["NONE", "仅入池（等下方规则）"],
                                ["LONG", "当场开多 (LONG)"],
                                ["SHORT", "当场开空 (SHORT)"],
                                ["AUTO", "顺势（涨开多 / 跌开空）"],
                              ] as const).map(([val, label]) => (
                                <Button
                                  key={val}
                                  size="xs"
                                  variant={(a.entrySide || "NONE") === val ? "default" : "outline"}
                                  onClick={() => patch({ activation: { ...a, entrySide: val } })}
                                >
                                  {label}
                                </Button>
                              ))}
                            </div>
                            <ActCondBlock
                              title="统一入池条件"
                              when={a.when}
                              whenExpr={a.whenExpr}
                              defaultExpr="volatility(12) >= 5 || changePct(1) >= 3 || changePct(1) <= -3"
                              metas={metas}
                              onChange={(next) => patch({ activation: { ...a, when: next.when, whenExpr: next.whenExpr } })}
                            />
                          </>
                        ) : (
                          <>
                            <div className="flex flex-wrap items-center gap-1.5 border border-line bg-base/70 px-2.5 py-2">
                              <span className="text-muted font-semibold mr-1 shrink-0">命中多/空入池条件时：</span>
                              {([
                                ["AUTO", "当场开对应方向（开多/开空）"],
                                ["NONE", "仅分条件入池（等下方规则）"],
                              ] as const).map(([val, label]) => (
                                <Button
                                  key={val}
                                  size="xs"
                                  variant={(a.entrySide === "NONE" ? "NONE" : "AUTO") === val ? "default" : "outline"}
                                  onClick={() => patch({ activation: { ...a, entrySide: val } })}
                                >
                                  {label}
                                </Button>
                              ))}
                            </div>
                            <ActCondBlock
                              title="开多入池条件（满足即入池 → 当场开多）"
                              accentColor="#0ecb81"
                              enabled={hasLong}
                              onToggle={(v) => {
                                if (!v && !hasShort) return;
                                patch({
                                  activation: {
                                    ...a,
                                    longWhen: v ? { atom: { indicator: "changePct", params: { window: 1 }, op: "ge", value: { const: 3 } } } : undefined,
                                    longWhenExpr: undefined,
                                  },
                                });
                              }}
                              when={a.longWhen}
                              whenExpr={a.longWhenExpr}
                              defaultExpr="changePct(1) >= 3 && volumeRatio(20) >= 3"
                              metas={metas}
                              onChange={(next) => patch({ activation: { ...a, longWhen: next.when, longWhenExpr: next.whenExpr } })}
                            />
                            <ActCondBlock
                              title="开空入池条件（满足即入池 → 当场开空）"
                              accentColor="#f6465d"
                              enabled={hasShort}
                              onToggle={(v) => {
                                if (!v && !hasLong) return;
                                patch({
                                  activation: {
                                    ...a,
                                    shortWhen: v ? { atom: { indicator: "changePct", params: { window: 1 }, op: "le", value: { const: -3 } } } : undefined,
                                    shortWhenExpr: undefined,
                                  },
                                });
                              }}
                              when={a.shortWhen}
                              whenExpr={a.shortWhenExpr}
                              defaultExpr="changePct(1) <= -3 && volumeRatio(20) >= 3"
                              metas={metas}
                              onChange={(next) => patch({ activation: { ...a, shortWhen: next.when, shortWhenExpr: next.whenExpr } })}
                            />
                          </>
                        )}
                        <div className="text-[10px] text-faint leading-relaxed">
                          平时横盘不满足激活条件时，入场与反手均休眠；一旦命中（如 5m 周期保持 48 根 = 4 小时），该标的立即进入「活跃目标池」窗口。
                          分多空模式下可为「入池开多」和「入池开空」分别设不同指标/阈值；命中后立即按对应方向开仓，并继续受下方反手规则与退出规则管理。
                        </div>
                      </div>
                    );
                  })() : null}
                </section>

                {/* 入场规则 */}
                <section className="space-y-3">
                  <div className="flex items-center justify-between">
                    <CtlLabel>入场规则（开多 / 开空）</CtlLabel>
                    <Button size="xs" variant="outline"
                      onClick={() => patch({
                        entryRules: [...(draft.entryRules ?? []), {
                          id: "rule-" + ((draft.entryRules?.length ?? 0) + 1), name: "新规则", side: "LONG",
                          priority: 0, cooldownMin: 10, when: { atom: defaultAtom() },
                        }],
                      })}>
                      <Plus className="w-3 h-3" /> 加规则
                    </Button>
                  </div>
                  {(draft.activation?.entrySide && draft.activation.entrySide !== "NONE") && (draft.entryRules?.length ?? 0) === 0 ? (
                    <div className="text-[10px] text-faint border border-dashed border-line2 px-2.5 py-2">
                      当前策略已设置「入池当场开仓」，可不额外配置入场规则（仅按止盈/止损/移动止损/信号离场退出）；也可点击右上「加规则」补充加减仓信号或反向反手条件。
                    </div>
                  ) : null}
                  {(draft.entryRules ?? []).map((rule, idx) => (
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
                          <Button size="xs" variant={!(rule.when === undefined && rule.whenExpr !== undefined) ? "default" : "ghost"}
                            onClick={() => patchRule(idx, { when: rule.when ?? { atom: defaultAtom() }, whenExpr: undefined })}>条件组</Button>
                          <Button size="xs" variant={(rule.when === undefined && rule.whenExpr !== undefined) ? "default" : "ghost"}
                            onClick={() => patchRule(idx, { when: undefined, whenExpr: rule.whenExpr ?? "close > ma(20)" })}>表达式</Button>
                          <Button size="icon" variant="ghost"
                            onClick={() => patch({ entryRules: draft.entryRules.filter((_, i) => i !== idx) })}>
                            <Trash2 className="w-3.5 h-3.5" />
                          </Button>
                        </span>
                      </div>
                      {(rule.when === undefined && rule.whenExpr !== undefined) ? (
                        <div className="space-y-1">
                          <ExprInput className="h-16"
                            ariaLabel="入场规则表达式"
                            value={rule.whenExpr ?? ""}
                            onChange={(v) => patchRule(idx, { when: undefined, whenExpr: v })}
                            placeholder="如：crossUp(maS(5), maS(20)) && changePct(1) >= 3" />
                        </div>
                      ) : (
                        <ConditionEditor value={rule.when ?? { atom: defaultAtom() }} metas={metas}
                          onChange={(c) => patchRule(idx, { when: c, whenExpr: undefined })} />
                      )}
                      <div className="border-t border-line pt-2 space-y-1.5">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="inline-flex items-center gap-1.5">
                            <Switch
                              checked={rule.confirm !== undefined || rule.confirmExpr !== undefined}
                              onChange={(v) => patchRule(idx, v
                                ? { confirm: { atom: defaultAtom() }, confirmExpr: undefined, confirmWithinBars: rule.confirmWithinBars || 6 }
                                : { confirm: undefined, confirmExpr: undefined, confirmWithinBars: undefined })}
                            />
                            <span className="text-faint">两阶段确认（先触发进入观察期 ARMED，窗口内确认再开仓）</span>
                          </span>
                          {(rule.confirm !== undefined || rule.confirmExpr !== undefined) ? (
                            <label className="inline-flex items-center gap-1 text-faint ml-auto">
                              观察窗(根)
                              <Input className="w-16 h-6 text-[11px]" type="number" min="1"
                                value={String(rule.confirmWithinBars ?? 6)}
                                onChange={(e) => patchRule(idx, { confirmWithinBars: Math.max(1, Math.round(num(e.target.value))) })} />
                            </label>
                          ) : null}
                        </div>
                        {(rule.confirm !== undefined || rule.confirmExpr !== undefined) ? (
                          (rule.confirm === undefined && rule.confirmExpr !== undefined) ? (
                            <ExprInput className="h-12"
                              ariaLabel="二次确认表达式"
                              value={rule.confirmExpr ?? ""}
                              onChange={(v) => patchRule(idx, { confirm: undefined, confirmExpr: v })}
                              placeholder="二次确认表达式，如：crossUp(maS(5), maS(10))" />
                          ) : (
                            <ConditionEditor value={rule.confirm ?? { atom: defaultAtom() }} metas={metas}
                              onChange={(c) => patchRule(idx, { confirm: c, confirmExpr: undefined })} />
                          )
                        ) : null}
                      </div>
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
                        <option value="riskPct">以损定仓（单笔最大风险 %）</option>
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

function ActCondBlock({
  title, accentColor, enabled = true, onToggle,
  when, whenExpr, defaultExpr, metas, onChange,
}: {
  title: string;
  accentColor?: string;
  enabled?: boolean;
  onToggle?: (v: boolean) => void;
  when?: Condition;
  whenExpr?: string;
  defaultExpr: string;
  metas: IndicatorMeta[];
  onChange: (next: { when?: Condition; whenExpr?: string }) => void;
}) {
  const isExpr = whenExpr !== undefined && when === undefined;
  return (
    <div
      className="border border-line bg-panel p-2.5 space-y-2"
      style={accentColor ? { borderLeft: `3px solid ${accentColor}` } : undefined}
    >
      <div className="flex flex-wrap items-center gap-2">
        {onToggle ? <Switch checked={enabled} onChange={onToggle} /> : null}
        <span className={cn("font-semibold text-[11px]", enabled ? "text-body" : "text-faint")}>{title}</span>
        {enabled ? (
          <span className="inline-flex items-center gap-1 ml-auto">
            <Button size="xs" variant={!isExpr ? "default" : "ghost"}
              onClick={() => onChange({ when: when ?? { atom: defaultAtom() }, whenExpr: undefined })}>
              条件组
            </Button>
            <Button size="xs" variant={isExpr ? "default" : "ghost"}
              onClick={() => onChange({ when: undefined, whenExpr: whenExpr ?? defaultExpr })}>
              表达式
            </Button>
          </span>
        ) : null}
      </div>
      {enabled ? (
        isExpr ? (
          <ExprInput className="h-14"
            ariaLabel={`${title}表达式`}
            value={whenExpr ?? ""}
            onChange={(v) => onChange({ when: undefined, whenExpr: v })}
            placeholder={`如：${defaultExpr}`} />
        ) : (
          <ConditionEditor value={when ?? { atom: defaultAtom() }} metas={metas}
            onChange={(c) => onChange({ when: c, whenExpr: undefined })} />
        )
      ) : null}
    </div>
  );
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
          <Switch checked={ex.onSignal !== undefined || ex.onSignalExpr !== undefined}
            onChange={(v) => setEx(v
              ? { ...ex, onSignal: ex.onSignal ?? { atom: defaultAtom() }, onSignalExpr: undefined }
              : { ...ex, onSignal: undefined, onSignalExpr: undefined })} />
          <span className="text-faint">信号离场（条件满足即平仓）</span>
        </span>
        {(ex.onSignal !== undefined || ex.onSignalExpr !== undefined) ? (
          <>
            <span className="inline-flex items-center gap-1">
              <Button size="xs" variant={!(ex.onSignal === undefined && ex.onSignalExpr !== undefined) ? "default" : "ghost"}
                onClick={() => setEx({ ...ex, onSignal: ex.onSignal ?? { atom: defaultAtom() }, onSignalExpr: undefined })}>条件组</Button>
              <Button size="xs" variant={(ex.onSignal === undefined && ex.onSignalExpr !== undefined) ? "default" : "ghost"}
                onClick={() => setEx({ ...ex, onSignal: undefined, onSignalExpr: ex.onSignalExpr ?? "close < ma(20)" })}>表达式</Button>
            </span>
            {(ex.onSignal === undefined && ex.onSignalExpr !== undefined) ? (
              <ExprInput className="h-12"
                ariaLabel="信号离场表达式"
                value={ex.onSignalExpr ?? ""}
                onChange={(v) => setEx({ ...ex, onSignal: undefined, onSignalExpr: v })}
                placeholder="如：close < ma(20) || rsi(14) > 80" />
            ) : ex.onSignal ? (
              <ConditionEditor value={ex.onSignal} metas={metas}
                onChange={(c) => setEx({ ...ex, onSignal: c, onSignalExpr: undefined })} />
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
