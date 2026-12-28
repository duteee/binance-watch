import { Component, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ChartNoAxesColumn, Copy, Download, List, Plus, Trash2, Upload, X } from "lucide-react";
import { api, APIError } from "../lib/api";
import { useStore } from "../lib/store";
import { num, selCls } from "./ConditionEditor";
import { activationThreshold, defaultActivation, defaultAtom, templateStrategy, hotPoolMaStrategy, linkedStrategy, stagedStrategy } from "../lib/strategyTemplates";
import { strategyIntervals, supportsLive } from "../lib/timeframes";
import type {
  ActivationConfig, EntryRule, IndicatorMeta, StrategyDef,
} from "../lib/types";
import { Button } from "./ui/button";
import { FormulaContext } from "./ExprInput";
import { ConditionField, EntryConditions, NamedFields } from "./StrategyConditions";
import { StrategyPreview } from "./StrategyPreview";
import { BacktestHistory } from "./BacktestHistory";
import { StrategyMarketInputs, SymbolList } from "./StrategyMarketInputs";
import { marketError } from "../lib/strategyMarket";
import { hasCondition, indicatorCatalog, newDraft, nextName, splitActivation, switchActivation, validateDraft } from "../lib/strategyDraft";
import { Input } from "./ui/input";
import { Switch } from "./ui/switch";
import { cn } from "../lib/utils";

// 策略库：策略定义（纯数据）的增删改查、启停与导入导出。
// 条件组可以包含公式叶子。整条条件也可直接使用表达式。

// 错误边界：策略库渲染异常时只显示错误卡片（不再整页黑屏），关闭即恢复。
class StrategyErrorBoundary extends Component<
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


export default function StrategyLib({ onClose }: { onClose: () => void }) {
  return (
    <StrategyErrorBoundary onClose={onClose}>
      <StrategyEditor onClose={onClose} />
    </StrategyErrorBoundary>
  );
}

function StrategyEditor({ onClose }: { onClose: () => void }) {
  const qc = useQueryClient();
  const accountName = useStore(s => s.status?.accountName);
  const mode = useStore(s => s.status?.execMode);
  const listQ = useQuery({ queryKey: ["strategies"], queryFn: api.strategies });
  const indQ = useQuery({ queryKey: ["indicators"], queryFn: api.indicators, retry: false });
  const metas = useMemo(() => indicatorCatalog(indQ.isError ? undefined : indQ.data), [indQ.data, indQ.isError]);
  const [selectedId, setSelectedId] = useState<string>("");
  const [draft, setDraft] = useState<StrategyDef | null>(null);
  const [expectedEnabled, setExpectedEnabled] = useState(false);
  const [draftKey, setDraftKey] = useState(0);
  const [showList, setShowList] = useState(true);
  const [isNew, setIsNew] = useState(false);
  const [errMsg, setErrMsg] = useState("");
  const importRef = useRef<HTMLInputElement>(null);

  const strategies = useMemo(() => listQ.data ?? [], [listQ.data]);
  function openDraft(def: StrategyDef, creating = false, keepList = false) {
    if (!keepList) setShowList(false);
    // 账户开关可独立于共享策略版本变更。只在明确打开策略时记录原值。
    setExpectedEnabled(!creating && !!def.enabled);
    setDraft(structuredClone(creating ? newDraft(def, strategies.map((s) => s.id)) : def));
    setDraftKey((key) => key + 1);
    setSelectedId(creating ? "" : def.id);
    setIsNew(creating);
    setErrMsg("");
  }

  // Refreshes must not overwrite a draft. Explicit selection and mutation
  // responses carry the actual definition, even before the list refetches.
  useEffect(() => {
    if (isNew) return;
    if (!draft && strategies.length) {
      openDraft(strategies.find((s) => s.id === selectedId) ?? strategies[0], false, true);
    }
  }, [isNew, draft, strategies, selectedId]);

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
  const existingIds = isNew ? strategies.map((s) => s.id) : [];
  const onMutationError = (e: Error) => {
    setErrMsg(e.message);
    // 刷新共享列表，不用新版本覆盖尚未保存的本地草稿。
    if (e instanceof APIError && (e.status === 409 || e.status === 404)) invalidate();
  };
  const saveMut = useMutation({
    mutationFn: async ({ def, original }: { def: StrategyDef; original: boolean }) => {
      await validateDraft(def, existingIds);
      return isNew ? api.createStrategy(def) : api.updateStrategy(def, original);
    },
    onSuccess: onSaved,
    onError: onMutationError,
  });
  const cloneMut = useMutation({
    mutationFn: (id: string) => api.cloneStrategy(id),
    onSuccess: onSaved,
    onError: onMutationError,
  });
  const deleteMut = useMutation({
    mutationFn: ({ id, version }: Pick<StrategyDef, "id" | "version">) => api.deleteStrategy(id, version),
    onSuccess: (_d, { id }) => {
      qc.setQueryData<StrategyDef[]>(["strategies"], (list = []) => list.filter((s) => s.id !== id));
      if (selectedId === id) { setSelectedId(""); setDraft(null); setShowList(true); }
      invalidate();
    },
    onError: onMutationError,
  });

  const patch = (p: Partial<StrategyDef>) => {
    setErrMsg("");
    setDraft((d) => (d ? { ...d, ...p } : d));
  };
  const patchRule = (idx: number, p: Partial<EntryRule>) =>
    patch({ entryRules: (draft?.entryRules ?? []).map((r, i) => (i === idx ? { ...r, ...p } : r)) });

  const onImport = (f: File | undefined) => {
    if (!f) return;
    setShowList(false);
    f.text().then((t) => {
      try {
        const def = JSON.parse(t) as StrategyDef;
        if (!def?.id || !def.scope || !def.exits || !def.position?.sizing || (def.entryRules && !Array.isArray(def.entryRules))) {
          setErrMsg("导入失败，请检查策略 ID、作用域、入场、退出和仓位设置。");
          return;
        }
        const issue = marketError(def);
        if (issue) {
          setErrMsg("导入失败，" + issue);
          return;
        }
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
    <div className="fixed inset-0 z-50 flex items-center justify-center sm:p-4">
      {/* 遮罩仅作变暗背景，不响应点击关窗——只有 X / 底部「关闭」按钮能关（按明确要求）。 */}
      <div className="absolute inset-0 bg-black/60" />
      <aside role="dialog" aria-modal="true" aria-label="策略库" className="relative h-full sm:h-[92vh] max-h-full w-full max-w-[1140px] bg-panel border border-line flex shadow-2xl">
        {/* 策略列表 */}
        <div className={cn("w-full lg:w-56 shrink-0 lg:border-r border-line lg:flex flex-col", showList ? "flex" : "hidden")}>
          <div className="px-3 h-12 border-b border-line flex items-center justify-between gap-1 shrink-0">
            <span className="font-bold text-[11px] tracking-[0.14em] uppercase">策略库</span>
            <div className="ml-auto flex gap-1 lg:hidden">
              {draft && <Button size="sm" variant="ghost" onClick={() => setShowList(false)}>返回编辑</Button>}
              <Button size="sm" variant="ghost" onClick={() => importRef.current?.click()}>导入</Button>
            </div>
            <Button size="xs" variant="outline" className="max-lg:h-7" onClick={() => openDraft(templateStrategy(), true)}>
              <Plus className="w-3 h-3" /> 新建
            </Button>
            <Button size="icon" variant="ghost" aria-label="关闭策略库" className="lg:hidden" onClick={onClose}><X size={16} /></Button>
          </div>
          <div className="grid grid-cols-2 gap-1.5 p-2 border-b border-line">
            <Button size="sm" variant="outline" title="小盘异动激活与双均线反手"
              onClick={() => openDraft(hotPoolMaStrategy(), true)}>异动模板</Button>
            <Button size="sm" variant="secondary" title="命名公式、混合条件与分阶段确认"
              onClick={() => openDraft(stagedStrategy(), true)}>多阶段模板</Button>
            <Button size="sm" variant="outline" className="col-span-2 text-accent" title="多周期联动、跨币种引用与横截面排名"
              onClick={() => openDraft(linkedStrategy(), true)}><ChartNoAxesColumn size={13} /> 联动排名模板</Button>
              <BacktestHistory />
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
                    {s.enabled ? "扫描中" : "停用"}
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
            {accountName ? "扫描开关只影响当前账户。其他账户正在启用的策略不能修改或删除，可复制另存，或先在其他账户停用。" : "启用后参与当前市场的信号扫描。"}
            下单环境和策略授权以交易中心显示为准。
          </div>
        </div>

        {/* 编辑区 */}
        <div className={cn("flex-1 min-w-0 lg:flex flex-col", showList ? "hidden" : "flex")}>
          <div className="px-2 sm:px-4 h-12 border-b border-line flex items-center gap-2 shrink-0">
            <Button size="sm" variant="outline" className="lg:hidden shrink-0" onClick={() => setShowList(true)}><List size={13} /> 列表</Button>
            <span className="font-bold text-[11px] tracking-[0.14em] uppercase truncate">
              {isNew ? "新建策略" : "编辑策略"}{draft ? ` · ${draft.name}` : ""}
            </span>
            <span className="ml-auto flex items-center sm:gap-1.5">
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
              <Button size="xs" variant="ghost" disabled={!draft || isNew || deleteMut.isPending || saveMut.isPending}
                onClick={() => {
                  if (draft && window.confirm(`删除${accountName ? "所有账户共享的" : ""}策略「${draft.name}」v${draft.version}？`)) {
                    deleteMut.mutate({ id: draft.id, version: draft.version });
                  }
                }} title="删除策略">
                <Trash2 className="w-3.5 h-3.5" />
              </Button>
              <Button size="icon" variant="ghost" aria-label="关闭策略库" onClick={onClose}><X className="w-4 h-4" /></Button>
            </span>
          </div>

          {!draft ? (
            <div className="p-4 text-xs text-muted">{errMsg || (listQ.isLoading ? "加载中…" : "请从列表选择或新建一个策略。")}</div>
          ) : (
            <FormulaContext.Provider key={draftKey} value={{
              metas, params: draft.params, variables: draft.variables, sources: draft.sources, rankings: draft.rankings,
              scaleOutCount: draft.exits.scaleOut?.length ?? 0,
            }}>
              {!metas.length && (
                <div role="status" className="px-3 py-1.5 flex flex-wrap items-center gap-2 text-[11px] border-b border-line">
                  {indQ.isFetching ? (
                    <span className="text-muted">正在加载指标目录…</span>
                  ) : (
                    <>
                      <span className="text-warn">指标目录暂不可用，已有指标条件保留为只读。</span>
                      <Button size="xs" variant="outline" onClick={() => void indQ.refetch()}>重试加载指标</Button>
                    </>
                  )}
                </div>
              )}
              <nav aria-label="策略分区" className="flex items-center flex-wrap justify-between sm:justify-start sm:gap-2 px-1 sm:px-3 py-1 border-b border-line bg-panel2/50">
                {Object.entries({ basic: "基本", params: "参数与公式", market: "联动与排名", activation: "激活", entryRules: "入场", exits: "退出", position: "仓位" }).map(([id, label]) => (
                  <Button key={id} size="xs" variant="ghost" className="h-6 max-sm:px-1 text-[11px] text-muted hover:text-accent"
                    onClick={() => document.getElementById("strategy-" + id)?.scrollIntoView({ block: "start" })}>{label}</Button>
                ))}
              </nav>
              <div className="flex-1 overflow-auto min-h-0 p-2.5 sm:p-4 space-y-5 text-[11px] scroll-pt-3 [&_select]:max-w-full [&_input]:min-w-0 [&_label]:min-w-0">
                <section id="strategy-basic" className="space-y-2">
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
                      <Switch checked={draft.enabled} disabled={isNew || (!supportsLive(draft.timeframe) && !draft.enabled)} onChange={(v) => patch({ enabled: v })} />
                      <span className="text-faint">启用扫描</span>
                      {accountName && <span className="text-accent max-w-32 truncate" title={accountName}>· {accountName}</span>}
                    </span>
                    {expectedEnabled && !draft.enabled && <span className="text-warn">保存后会尝试撤销该策略的开仓余单，已有持仓继续执行退出规则。</span>}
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
                        <option value="symbol">指定标的</option>
                      </select>
                    </label>
                    {draft.scope.type === "symbol" ? (
                      <>
                        <SymbolList label="指定标的" symbols={draft.scope.symbols}
                          onChange={(symbols) => patch({ scope: { ...draft.scope, symbols } })} />
                        {!draft.scope.symbols?.length && <span className="text-danger">请至少填写一个标的</span>}
                      </>
                    ) : null}
                  </div>
                  <div className="flex flex-wrap items-center gap-3 pb-1 text-muted">
                    <label className="inline-flex items-center gap-1.5">
                      排除标的
                      <SymbolList label="排除标的" symbols={draft.filters?.excludeSymbols}
                        onChange={(excludeSymbols) => patch({ filters: { ...draft.filters, excludeSymbols } })} />
                    </label>
                    <label className="inline-flex items-center gap-1.5">
                      24 小时最低成交额
                      <Input className="w-28 h-6 text-[11px]" type="number" min={0} placeholder="不限"
                        value={draft.filters?.minQuoteVolume24h ?? ""}
                        onChange={(e) => patch({ filters: { ...draft.filters, minQuoteVolume24h: e.target.value === "" ? undefined : num(e.target.value) } })} />
                      计价币
                    </label>
                  </div>
                  <NamedFields draft={draft} patch={patch} />
                  <NamedFields draft={draft} patch={patch} formulas />
                </section>

                <StrategyMarketInputs draft={draft} patch={patch} />

                <ActivationEditor value={draft.activation} metas={metas} onChange={(activation) => patch({ activation })} />

                {/* 入场规则 */}
                <section id="strategy-entryRules" className="space-y-3">
                  <div className="flex items-center justify-between">
                    <CtlLabel>入场规则（开多 / 开空）</CtlLabel>
                    <Button size="xs" variant="outline"
                      onClick={() => patch({
                        entryRules: [...(draft.entryRules ?? []), {
                          id: nextName("rule-", (draft.entryRules ?? []).map((r) => r.id)), name: "新规则", side: "LONG",
                          priority: 0, cooldownMin: 10, when: { atom: defaultAtom() },
                        }],
                      })}>
                      <Plus className="w-3 h-3" /> 加规则
                    </Button>
                  </div>
                  {(draft.activation?.entrySide && draft.activation.entrySide !== "NONE") && (draft.entryRules?.length ?? 0) === 0 ? (
                    <div className="text-[10px] text-faint border border-dashed border-line2 px-2.5 py-2">
                      已设置入池开仓，可不额外配置入场规则，也可点击「加规则」补充反向信号。
                    </div>
                  ) : null}
                  {(draft.entryRules ?? []).map((rule, idx) => (
                    <div key={rule.id} id={"strategy-entry-" + idx} className="border border-line2 bg-panel p-3 space-y-2.5 shadow-sm"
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
                        <Button size="icon" variant="ghost" className="ml-auto" title="删除入场规则"
                          onClick={() => patch({ entryRules: draft.entryRules.filter((_, i) => i !== idx) })}>
                          <Trash2 className="w-3.5 h-3.5" />
                        </Button>
                      </div>
                      <EntryConditions rule={rule} index={idx} metas={metas} onChange={(p) => patchRule(idx, p)} />
                    </div>
                  ))}
                </section>

                {/* 退出规则 */}
                <ExitEditor draft={draft} patch={patch} metas={metas} />

                {/* 仓位 */}
                <section id="strategy-position" className="space-y-2">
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
                      <span className="text-faint">反向规则确认后反手</span>
                    </span>
                  </div>
                  <div className="text-[10px] text-faint leading-relaxed">
                    持仓时跳过同向入场信号。启用反手后，反向规则须完成全部确认，才会先平仓再反向开仓。
                    活跃期已结束或当前禁止开仓时，只平仓。分批止盈在退出规则中设置。
                  </div>
                </section>

              </div>
              <StrategyPreview draft={draft} existingIds={existingIds} saving={saveMut.isPending} isNew={isNew}
                error={errMsg} clearError={() => setErrMsg("")} onClose={onClose}
                onSave={() => {
                  if (draft.enabled && mode === "live" && !window.confirm(
                    `实盘账户「${accountName ?? "当前账户"}」将启用策略「${draft.name}」。已获自动交易授权时可能使用真实资金下单。确认保存？`
                  )) return;
                  setErrMsg("");
                  saveMut.mutate({ def: draft, original: expectedEnabled });
                }} />
            </FormulaContext.Provider>
          )}
        </div>
      </aside>
    </div>
  );
}

function CtlLabel({ children }: { children: React.ReactNode }) {
  return <h4 className="text-[11px] font-bold tracking-[0.14em] text-body uppercase"><span className="inline-block w-1.5 h-3 bg-accent mr-2 align-[-2px]"></span>{children}</h4>;
}

function ActivationEditor({ value, metas, onChange }: {
  value?: ActivationConfig;
  metas: IndicatorMeta[];
  onChange: (next?: ActivationConfig) => void;
}) {
  // The keyed strategy provider resets these references only when a different draft opens.
  const paused = useRef<ActivationConfig | undefined>(undefined);
  const alternate = useRef<ActivationConfig | undefined>(undefined);
  const split = !!value && splitActivation(value);
  const changeMode = (toSplit: boolean) => {
    if (!value || split === toSplit) return;
    const next = switchActivation(value, alternate.current);
    alternate.current = value;
    onChange(next);
  };
  const update = (fields: Partial<ActivationConfig>) => {
    if (value) onChange({ ...value, ...fields });
  };
  const actions = split
    ? [["AUTO", "当场开对应方向（开多/开空）"], ["NONE", "仅入池（等下方规则）"]]
    : [["NONE", "仅入池（等下方规则）"], ["LONG", "当场开多 (LONG)"], ["SHORT", "当场开空 (SHORT)"], ["AUTO", "顺势（涨开多 / 跌开空）"]];
  return (
    <section id="strategy-activation" className="space-y-2 border border-line2 bg-panel2/40 p-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <CtlLabel>动态异动激活池（过滤横盘 · 支持入池即开仓）</CtlLabel>
        <span className="inline-flex items-center gap-1.5">
          <Switch checked={!!value} onChange={(active) => {
            if (!active) paused.current = value;
            onChange(active ? paused.current ?? defaultActivation() : undefined);
          }} />
          <span className="text-faint">{value ? "已开启，仅在活跃期允许新开仓" : "未开启，直接评估符合筛选条件的标的"}</span>
        </span>
      </div>
      {!value ? (
        <p className="text-[10px] text-faint">开启后可设置入池条件、活跃窗口和入池时的开仓动作。</p>
      ) : (
        <>
          <div className="flex flex-wrap items-center gap-3">
            <label className="inline-flex items-center gap-1.5 text-faint">
              激活后保持活跃（K 线根数）
              <Input className="w-20 h-6 text-[11px]" type="number" min="1" value={value.holdBars ?? 48}
                onChange={(e) => update({ holdBars: Math.max(1, Math.round(num(e.target.value))) })} />
            </label>
            <div className="inline-flex items-center gap-1 ml-auto">
              <Button size="xs" variant={!split ? "default" : "outline"} aria-pressed={!split}
                onClick={() => changeMode(false)}>统一条件</Button>
              <Button size="xs" variant={split ? "default" : "outline"} aria-pressed={split}
                onClick={() => changeMode(true)}>分多空独立条件</Button>
            </div>
          </div>
          <div className="flex flex-wrap items-center gap-1.5 border border-line bg-base/70 px-2.5 py-2">
            <span className="text-muted font-semibold mr-1 shrink-0">入池时动作</span>
            {actions.map(([side, label]) => (
              <Button key={side} size="xs" variant={(value.entrySide || (split ? "AUTO" : "NONE")) === side ? "default" : "outline"}
                onClick={() => update({ entrySide: side })}>{label}</Button>
            ))}
          </div>
        </>
      )}
      <ConditionField title="统一入池条件" visible={!!value && !split}
        when={value?.when} whenExpr={value?.whenExpr} metas={metas}
        defaultExpr="volatility(12) >= 5 || changePct(1) >= 3 || changePct(1) <= -3"
        onChange={(next) => update({ when: next.when, whenExpr: next.whenExpr })} />
      <ConditionField title="开多入池条件" accentColor="#0ecb81" visible={split} optional
        lockToggle={!hasCondition(value?.shortWhen, value?.shortWhenExpr)} initial={activationThreshold(true)}
        when={value?.longWhen} whenExpr={value?.longWhenExpr} metas={metas}
        defaultExpr="changePct(1) >= 3 && volumeRatio(20) >= 3"
        onChange={(next) => update({ longWhen: next.when, longWhenExpr: next.whenExpr })} />
      <ConditionField title="开空入池条件" accentColor="#f6465d" visible={split} optional
        lockToggle={!hasCondition(value?.longWhen, value?.longWhenExpr)} initial={activationThreshold(false)}
        when={value?.shortWhen} whenExpr={value?.shortWhenExpr} metas={metas}
        defaultExpr="changePct(1) <= -3 && volumeRatio(20) >= 3"
        onChange={(next) => update({ shortWhen: next.when, shortWhenExpr: next.whenExpr })} />
      {value && (
        <p className="text-[10px] text-faint leading-relaxed">
          命中入池条件后，标的在设定窗口内保持活跃。选择「仅入池」时仍需等待入场规则。
          活跃期结束后继续管理已有持仓。若已启用反手，反向规则完成全部确认后只平仓，不开新仓。
        </p>
      )}
    </section>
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
    <section id="strategy-exits" className="space-y-2">
      <CtlLabel>退出规则（离场）</CtlLabel>
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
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
      <ConditionField title="信号离场" exit optional
        when={ex.onSignal} whenExpr={ex.onSignalExpr} defaultExpr="close < ma(20)" metas={metas}
        onChange={(next) => setEx({ ...ex, onSignal: next.when, onSignalExpr: next.whenExpr })} />
      <div className="space-y-1.5">
        <div className="flex items-center justify-between">
          <span className="text-faint text-[10px]">分批止盈（浮盈达阈值时平掉比例）</span>
          <Button size="xs" variant="outline"
            onClick={() => setEx({ ...ex, scaleOut: [...(ex.scaleOut ?? []), { atPct: 3, fraction: 0.5 }] })}>
            <Plus className="w-3 h-3" /> 加一档
          </Button>
        </div>
        {(ex.scaleOut ?? []).map((so, i) => (
          <div key={i} className="flex flex-wrap items-center gap-1.5">
            <span className="text-muted">第 {i + 1} 档</span>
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
    <div className="border border-line p-2 flex flex-wrap items-center gap-2">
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
