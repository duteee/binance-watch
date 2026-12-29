import { useEffect, useRef, useState, type ReactNode } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { ChartPie, Play, Upload } from "lucide-react";
import { api, newBacktestId } from "../lib/api";
import type { MarketConfig, StrategyDef } from "../lib/types";
import { parseSymbols, type PreviewOptions } from "../lib/strategyDraft";
import { BT_RANGE_OPTS } from "../lib/chartData";
import {
  allocationNames, membershipNames, portfolioDefaults, portfolioRange,
  recordedCoverage, replayPortfolio, selectedSymbols, weightOf, type PortfolioForm,
} from "../lib/portfolio";
import { useStore } from "../lib/store";
import { triggers } from "../lib/eventRules";
import { TF_SECONDS } from "../lib/timeframes";
import { Button } from "./ui/button";
import { Dialog } from "./ui/dialog";
import { Input } from "./ui/input";
import { PortfolioReport } from "./PortfolioReport";
import { EventReplayInput } from "./EventReplayInput";
import { needsReplay } from "../lib/eventReplay";

type PanelProps = {
  draft: StrategyDef;
  existingIds: string[];
  options: PreviewOptions;
  market?: MarketConfig;
  disabled: boolean;
};
type Patch = (diff: Partial<PortfolioForm>) => void;
type Controls = { form: PortfolioForm; patch: Patch };
const marketLabel: Record<string, string> = { spot: "现货", futures: "U 本位", coinm: "币本位", options: "期权", margin: "杠杆" };
const inputStyle = "w-full min-w-0 mt-1 h-8 text-xs text-primary";
const selectStyle = inputStyle + " border border-line2 bg-input px-1.5 cursor-pointer";
const fieldStyle = "block min-w-0 text-[11px] text-muted";

export function PortfolioPreview({ draft, existingIds, options, market, disabled }: PanelProps) {
  const [open, setOpen] = useState(false);
  const [form, setForm] = useState<PortfolioForm>();
  const { data: strategies } = useQuery({ queryKey: ["strategies"], queryFn: api.strategies, enabled: open });
  const choices = strategies?.filter(s => s.id !== draft.id && s.timeframe === draft.timeframe);
  const additional = form?.additionalStrategies ?? [];
  const previous = useRef(options);
  const cancel = useMutation({ mutationFn: api.cancelBacktest, retry: false });
  const output = useRef<HTMLDivElement>(null);
  const run = useMutation({
    mutationFn: (input: { draft: StrategyDef; form: PortfolioForm; universe: string; id: string }) =>
      replayPortfolio(input.draft, existingIds, input.form, input.universe, undefined, input.id),
    retry: false,
    gcTime: 0,
  });
  const stale = !!run.variables && (run.variables.form !== form || run.variables.draft !== draft || run.variables.universe !== options.universe);
  useEffect(() => {
    if (!run.data && !run.error) return;
    if (window.matchMedia("(min-width: 1024px)").matches) output.current?.closest("dialog")?.scrollTo({ top: 0 });
    else output.current?.scrollIntoView({ block: "start" });
  }, [run.data, run.error]);

  function close() {
    setOpen(false);
  }
  function start() {
    if (!form || run.isPending) return;
    cancel.reset();
    run.mutate({ draft, form, universe: options.universe, id: newBacktestId() });
  }
  function patch(diff: Partial<PortfolioForm>) {
    setForm((prev) => prev && { ...prev, ...diff });
  }
  return (
    <>
      <Button size="sm" variant="outline" className="text-accent" disabled={disabled || !options.universe} onClick={() => {
        const last = previous.current;
        previous.current = options;
        setForm(prev => !prev || last.eventReplay !== options.eventReplay || last.replayTailBars !== options.replayTailBars
          ? portfolioDefaults(draft, options) : prev.execution === options.execution ? prev : { ...prev, execution: options.execution });
        setOpen(true);
      }}>
        <ChartPie size={13} /> 组合回测
      </Button>
      <Dialog open={open} title="组合回测" onClose={close} widthClass="w-[1070px] max-sm:max-w-full max-sm:max-h-[100dvh]">
        {form && <div className="text-xs text-body space-y-3" onKeyDown={(e) => e.stopPropagation()}>
          <div className="flex items-center flex-wrap gap-2">
            <strong className="text-primary max-w-full truncate">{draft.name}</strong>
            <span className="text-accent">{marketLabel[options.universe] ?? options.universe} · {draft.timeframe}</span>
            <span className="text-muted text-[11px]">当前草稿 · 共用一份资金 · 不保存或下单 · UTC+8</span>
            {form.execution && <span className="text-accent">已应用成交与资金模拟</span>}
            {form.eventReplay && <span className="text-warn">{form.eventReplay.mode === "sampled"
              ? "1 分钟收盘价近似，可能漏掉盘中触发" : "按文件回放 · " + form.eventReplay.events.length + " 条事件"}</span>}
            <Button size="sm" className="ml-auto" variant="outline" onClick={close}>返回策略</Button>
          </div>
          <div className="grid grid-cols-1 lg:grid-cols-[318px_minmax(0,1fr)] gap-4">
            <div className="min-w-0 space-y-3">
              <fieldset className="space-y-3 min-w-0" disabled={run.isPending}>
                <MembershipInputs draft={draft} universe={options.universe} market={market} form={form} patch={patch} />
                {(!!choices?.length || additional.length > 0) && <details className="space-y-1.5 text-[11px]">
                  <summary className="cursor-pointer text-primary">多策略共享资金 · 当前 {additional.length + 1} 个策略</summary>
                  <p className="text-faint">可追加 7 个同周期策略，按勾选时的版本回放。同一标的同时只持有一份仓位。</p>
                  {additional.map(s => <div key={s.id} className="flex justify-between items-center gap-2">
                    <span className="truncate">{s.name} · v{s.version}</span>
                    <Button size="xs" variant="outline" onClick={() => patch({ additionalStrategies: additional.filter(a => a.id !== s.id) })}>移除</Button>
                  </div>)}
                  <select className={selectStyle} aria-label="追加回测策略" value="" disabled={additional.length >= 7}
                    onChange={e => { const s = choices?.find(x => x.id === e.target.value); if (s) patch({ additionalStrategies: [...additional, s] }); }}>
                    <option value="">选择同周期策略</option>
                    {choices?.filter(s => !additional.some(a => a.id === s.id)).map(s => <option key={s.id} value={s.id}>{s.name} · v{s.version}</option>)}
                  </select>
                  {additional.some(needsReplay) && <EventReplayInput draft={draft} additional={additional} value={form.eventReplay}
                    onChange={eventReplay => {
                      const { range, start, end, fixedSymbols } = portfolioDefaults(draft, { ...options, eventReplay });
                      patch({ eventReplay, range, start, end, ...(eventReplay?.mode === "events" && { fixedSymbols }) });
                    }} />}
                </details>}
                <AllocationInputs form={form} patch={patch} />
              </fieldset>
              <div className="flex gap-2">
                <Button className="flex-1" disabled={run.isPending || !options.universe} onClick={start}>
                  <Play size={13} /> {run.isPending ? "正在回放…" : "运行组合回测"}
                </Button>
                {run.isPending && <Button variant="outline" disabled={cancel.isPending || cancel.isSuccess}
                  onClick={() => cancel.mutate(run.variables.id)}>取消</Button>}
              </div>
              {run.isPending && cancel.error && <div role="alert" className="text-danger">{cancel.error.message}</div>}
            </div>
            <div ref={output} className="min-w-0 space-y-3 [overflow-wrap:anywhere]">
              {run.isPending ? (
                <div role="status" className="p-4 bg-panel2">正在回放各标的已收盘行情。后台受理后可关闭页面，稍后在策略库的「回测记录」查看结果。</div>
              ) : !stale && run.data ? (
                <PortfolioReport key={run.submittedAt} result={run.data} />
              ) : (
                <>
                  {stale && run.data && <div className="text-warn" role="status">组合结果已过期，请重新运行回测。</div>}
                  {!stale && run.error && <div role="alert" className="bg-danger/10 text-danger p-3">{run.error.message}</div>}
                  <PortfolioGuide draft={draft} form={form} />
                </>
              )}
            </div>
          </div>
        </div>}
      </Dialog>
    </>
  );
}

function Group({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="border-t border-line2 pt-2 space-y-2">
      <h3 className="font-semibold text-primary">{title}</h3>
      {children}
    </section>
  );
}

function RecordedMembership({ universe, patch }: { universe: string; patch: Patch }) {
  const coverage = useQuery({
    queryKey: ["membershipCoverage", universe],
    queryFn: ({ signal }) => recordedCoverage(universe, signal),
    enabled: !!universe,
    retry: false,
    gcTime: 0,
  });
  const range = coverage.data?.range;
  return (
    <div role="status" className="space-y-1 bg-panel2 p-2 text-[11px] text-muted leading-relaxed [overflow-wrap:anywhere]">
      <div className="flex items-center justify-between gap-1">
        <strong className="text-primary">本地记录范围 · UTC+8</strong>
        <Button size="xs" variant="outline" disabled={!universe || coverage.isFetching} onClick={() => coverage.refetch()}>刷新范围</Button>
      </div>
      {coverage.isPending ? <p>{universe ? "正在读取监控池历史记录…" : "等待市场信息…"}</p>
        : !coverage.error && range ? (
          <>
            <div className="tabular-nums text-body">最早 {range.first}<br />最晚 {range.last}</div>
            <p>含首尾时间，中间可能有缺口。建议自定义回测区间。每根 K 线按收盘时刻查找成分，缺失时暂停开仓。</p>
          </>
        ) : (
          <>
            {coverage.error ? <p className="text-warn">无法读取记录范围。{coverage.error.message}</p> : <>
              <p className="text-warn">当前市场暂无监控池历史记录</p>
              {!coverage.data?.enabled && <p>服务未启用历史记录。</p>}
            </>}
            <div className="flex flex-wrap gap-1">
              <Button size="xs" variant="outline" onClick={() => patch({ mode: "inline" })}>改用自带成分快照</Button>
              <Button size="xs" variant="outline" onClick={() => patch({ mode: "rebuild" })}>改用历史成交额重建</Button>
            </div>
          </>
        )}
    </div>
  );
}

function MembershipInputs({ draft, universe, market, form, patch }: Controls & { draft: StrategyDef; universe: string; market?: MarketConfig }) {
  const fixed = form.mode === "fixed";
  const values = fixed ? form.fixedSymbols : form.tradeSymbols;
  const symbols = parseSymbols(values);
  const update = (s: string) => patch(fixed ? { fixedSymbols: s } : { tradeSymbols: s });
  const file = useRef<HTMLInputElement>(null);
  const [fileError, setFileError] = useState("");
  function example() {
    const now = Math.floor(Date.now() / 1000);
    const period = TF_SECONDS[draft.timeframe];
    try {
      const { startTime, endTime } = portfolioRange(form, draft.timeframe, now);
      const group = symbols.length ? symbols : ["BTCUSDT", "ETHUSDT"];
      const halfway = startTime + Math.max(period, Math.floor(((endTime || now) - startTime) / 2 / period) * period);
      patch({ snapshots: JSON.stringify([{ at: startTime, symbols: group }, { at: halfway, symbols: group.slice(1) }], null, 2) });
      setFileError("");
    } catch (err) {
      setFileError((err as Error).message);
    }
  }
  return (
    <Group title="区间与成分">
      <div className="grid grid-cols-2 gap-2">
        <label className={fieldStyle}>组合区间
          <select className={selectStyle} aria-label="组合区间" value={form.range}
            onChange={(e) => patch({ range: e.target.value as PortfolioForm["range"] })}>
            {BT_RANGE_OPTS.map((r) => <option value={r.key} key={r.key}>{r.label}</option>)}
          </select>
        </label>
        <label className={fieldStyle}>成分来源
          <select className={selectStyle} aria-label="成分来源" value={form.mode}
            onChange={(e) => patch({ mode: e.target.value as PortfolioForm["mode"] })}>
            {Object.entries(membershipNames).map(([key, label]) => <option key={key} value={key}>{label}</option>)}
          </select>
        </label>
      </div>
      {form.range === "custom" && <div className="space-y-1.5 text-muted text-[11px]">
        <label className="grid grid-cols-[3.5rem_minmax(0,1fr)] items-center gap-1">起始时间
          <Input type="datetime-local" aria-label="组合起始时间" className="w-full min-w-0 h-8 text-xs text-primary" value={form.start} onChange={(e) => patch({ start: e.target.value })} />
        </label>
        <label className="grid grid-cols-[3.5rem_minmax(0,1fr)] items-center gap-1">结束时间
          <Input type="datetime-local" aria-label="组合结束时间" className="w-full min-w-0 h-8 text-xs text-primary" value={form.end} onChange={(e) => patch({ end: e.target.value })} />
        </label>
        <div>按 UTC+8 开盘时间筛选，含两端，最多 15,000 根。</div>
      </div>}
      {form.mode === "recorded" && <RecordedMembership universe={universe} patch={patch} />}
      {form.mode === "inline" && <>
        <div className="flex items-center gap-1 text-[11px]">
          <span className="mr-auto text-muted">成分快照 · JSON 数组</span>
          <Button size="xs" variant="outline" disabled={!!form.snapshots.trim()} onClick={example}>填入示例</Button>
          <Button size="xs" variant="outline" onClick={() => file.current?.click()}><Upload size={11} /> 导入</Button>
          <input type="file" className="hidden" accept=".json,application/json" ref={file} onChange={(e) => {
            const selected = e.target.files?.[0];
            e.target.value = "";
            if (!selected) return;
            selected.text().then((text) => { patch({ snapshots: text }); setFileError(""); })
              .catch(() => setFileError("无法读取成分快照文件"));
          }} />
        </div>
        <textarea className="block resize-y w-full h-28 font-mono p-2 text-[11px] border border-line2 bg-input text-primary" aria-label="成分快照"
          value={form.snapshots} spellCheck={false} onChange={(e) => { patch({ snapshots: e.target.value }); setFileError(""); }}
          placeholder={'[{"at":0,"symbols":["ETHUSDT"]}]'} />
        {fileError && <p className="text-danger" role="alert">{fileError}</p>}
        <p className="text-muted text-[11px] leading-relaxed">
          按 Unix 秒递增，at 起生效，until 之前有效，省略则延续至下一条。symbols 为可交易标的，excluded 为仅跟踪标的。空数组表示空池，unknown 为 true 表示缺失。
        </p>
      </>}
      {form.mode === "rebuild" && <>
        <label className={fieldStyle}>重建候选 · 最多 128 个
          <Input className={inputStyle} aria-label="重建候选" value={form.candidates} placeholder="BTCUSDT, ETHUSDT"
            onChange={(e) => patch({ candidates: e.target.value })} />
        </label>
        <p className="text-warn text-[11px] leading-relaxed">
          按候选的历史 24 小时成交额和当前监控池规则估算。缺少退市标的或历史筛选参数可能造成偏差。
        </p>
        {market && <details className="text-muted text-[11px] leading-relaxed [overflow-wrap:anywhere]">
          <summary className="cursor-pointer">当前筛选条件</summary>
          <div>24 小时成交额 {(market.minQuoteVolume24h ?? 0).toLocaleString()} 至 {market.maxQuoteVolume24h ? market.maxQuoteVolume24h.toLocaleString() : "不限"} · 最多 {market.maxSymbols || "不限"} 个</div>
          <div>排除稳定币 {market.excludeStable ? "是" : "否"} · 黑名单 {market.excludeSymbols?.join("、") || "无"}</div>
          {!!market.includeSymbols?.length && <div>白名单绕过成交额和数量限制 · {market.includeSymbols.join("、")}</div>}
        </details>}
      </>}
      <div className="flex items-center justify-between text-[11px] text-muted gap-1">
        <span>组合标的 · {symbols.length} / 128</span>
        {draft.scope.type === "symbol"
          ? <Button size="xs" variant="outline" onClick={() => update(draft.scope.symbols?.join(", ") ?? "")}>取策略范围</Button>
          : fixed && <Button size="xs" variant="outline" onClick={() =>
            update(useStore.getState().symbols.filter((s) => !s.exitOnly).map((s) => s.symbol).join(", "))}>填入当前监控池</Button>}
      </div>
      <textarea className="block resize-y w-full h-14 p-1.5 text-xs border border-line2 bg-input text-primary"
        aria-label="组合标的" value={values} spellCheck={false} onChange={(e) => update(e.target.value)}
        placeholder={fixed ? "BTCUSDT, ETHUSDT" : "留空使用区间内有效成员并集"} />
      <p className="text-muted text-[11px]">{fixed
        ? "逗号或空格分隔。固定名单仍受策略作用域限制，无法还原监控池的历史变化。"
        : "留空跟随历史成分，填写后限制可交易范围。策略作用域仍生效。"}</p>
    </Group>
  );
}

function AllocationInputs({ form, patch }: Controls) {
  const symbols = selectedSymbols(form);
  const field = (name: "capital" | "reservePct" | "maxPositions" | "maxPositionPct" | "feePct" | "slippageBps", label: string, unit: string, max?: number) => (
    <label className={fieldStyle}>{label} · {unit}
      <Input type="number" min={0} max={max} step={name === "maxPositions" ? 1 : "any"} aria-label={label} className={inputStyle}
        value={form[name]} onChange={(e) => patch({ [name]: e.target.value })} />
    </label>
  );
  return (
    <Group title="分配与成本">
      <div className="grid grid-cols-2 gap-2">
        {field("capital", "初始资金", "USDT")}
        <label className={fieldStyle}>资金分配
          <select aria-label="资金分配" className={selectStyle} value={form.allocation}
            onChange={(e) => patch({ allocation: e.target.value as PortfolioForm["allocation"] })}>
            {Object.entries(allocationNames).map(([key, label]) => <option key={key} value={key}>{label}</option>)}
          </select>
        </label>
        {field("maxPositions", "最大持仓数", "个", 128)}
        {field("maxPositionPct", "单标的上限", "%", 100)}
        {field("reservePct", "现金预留", "%", 100)}
        {field("feePct", "单边手续费", "%", 100)}
        {field("slippageBps", "单边滑点", "基点", 10000)}
        <p className="self-end text-[11px] text-muted">持仓数、单标的上限填 0 表示不限。1 基点为 0.01%。</p>
      </div>
      {form.allocation === "weights" && <>
        <div className="text-[11px] text-muted">每个标的填写正权重，按当时可交易成员的权重合计归一化。</div>
        {!symbols.length ? <div className="text-warn text-[11px]">请先填写组合标的。</div>
          : <div className="max-h-32 overflow-auto space-y-1">
            {symbols.slice(0, 128).map((s) => (
              <label className="flex items-center gap-2 justify-between text-[11px]" key={s}>
                <span className="truncate">{s}</span>
                <Input className="w-24 text-right" type="number" step="any" min={0} aria-label={s + " 权重"} value={weightOf(form, s)}
                  onChange={(e) => patch({ weights: { ...form.weights, [s]: e.target.value } })} />
              </label>
            ))}
          </div>}
      </>}
    </Group>
  );
}

function PortfolioGuide({ draft, form }: { draft: StrategyDef; form: PortfolioForm }) {
  const names = selectedSymbols(form);
  const sizing = draft.position.sizing;
  const total = names.reduce((sum, s) => sum + Number(weightOf(form, s)), 0);
  const weighted = form.allocation === "weights";
  const valid = names.every((s) => Number(weightOf(form, s)) > 0) && Number.isFinite(total);
  const capital = Number(form.capital);
  const reserve = capital * Number(form.reservePct) / 100;
  const budget = capital - reserve;
  const money = (n: number) => n.toLocaleString("en-US", { maximumFractionDigits: 2 }) + " USDT";
  return (
    <div className="border border-line2 bg-panel2/40 p-4 space-y-4 leading-relaxed">
      <h3 className="font-semibold text-primary">{membershipNames[form.mode]} · {allocationNames[form.allocation]}</h3>
      {Number.isFinite(budget) && budget > 0 && reserve >= 0 && form.reservePct && (
        <div className="flex flex-wrap gap-x-6 gap-y-1 tabular-nums text-muted">
          <span>期初可投资 <strong className="text-primary">{money(budget)}</strong></span>
          <span>期初预留 <strong className="text-primary">{money(reserve)}</strong></span>
        </div>
      )}
      {form.allocation === "equal" && <p>从组合权益扣除预留现金后，按最大持仓数等分。未限制持仓数时，按当时可交易成员数等分。</p>}
      {form.allocation === "strategy" && <p>沿用策略仓位规则。{sizing.mode === "riskPct" ? "按止损距离定仓，单笔风险 " + sizing.value + "%" :
        sizing.mode === "pctEquity" ? "每笔使用组合权益的 " + sizing.value + "%" : "每笔名义金额 " + sizing.value + " USDT"}。</p>}
      {weighted && names.length > 0 && valid && <div className="space-y-1 max-h-56 overflow-auto">
        <div className="mb-2 text-[11px] text-muted">所有填写的标的均可交易时的权重占比</div>
        {names.slice(0, 128).map((s) => {
          const share = Number(weightOf(form, s)) / total * 100;
          return <div key={s} className="grid grid-cols-[minmax(0,1fr)_minmax(0,2fr)_4rem] gap-2 items-center text-[11px]">
            <span className="truncate">{s}</span>
            <div className="h-2 bg-raised"><div className="h-full bg-accent" style={{ width: share + "%" }} /></div>
            <span className="text-right">{share.toFixed(2)}%</span>
          </div>;
        })}
      </div>}
      <div className="space-y-2 text-muted">
        <p>{[draft, ...form.additionalStrategies ?? []].some(s => triggers(s).length) ? "各规则按自身触发事件判断，信号和模拟成交可能有时间差。" : "每根主周期收盘后统一判断，下一根开盘先退出再开仓。"}多空按 {form.execution?.margin?.leverage ?? 1} 倍杠杆计算资金占用，另计手续费。</p>
        <p>现金预留和单标的上限按开仓时的总权益计算。仓位不足时按入场规则优先级选择，同优先级按交易对名称排序。资金不足时，入选标的按比例缩减。</p>
        <p>仅在出现新信号时分配，不自动调仓。移出监控池的标的停止开仓，已有持仓按策略退出。</p>
      </div>
      <div className="border-t border-line2 pt-3 text-[11px] text-muted">运行后可查看组合权益曲线、标的贡献、资金分配记录与各期成分。</div>
    </div>
  );
}
