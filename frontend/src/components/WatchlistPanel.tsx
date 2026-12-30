import { useEffect, useMemo, useRef, useState } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { ArrowDown, ArrowUp, ChevronDown, List, Pause, Play, Search, Table2, X } from "lucide-react";
import { api } from "../lib/api";
import { fmtSymbol, fmtTaipeiTime } from "../lib/format";
import { useLayoutStore } from "../lib/layoutStore";
import { useStore } from "../lib/store";
import { useTradePanel } from "../lib/trading";
import type { Snapshot } from "../lib/types";
import { cn } from "../lib/utils";
import { rankWatchlist, watchMetrics, watchSort, type SortChoice, type WatchKey } from "../lib/watchlist";
import ConfirmDialog from "./ConfirmDialog";
import ScannerTable from "./ScannerTable";
import { Button } from "./ui/button";

const sortStorage = "bt-watch-sort";
function savedSort(): SortChoice | undefined {
  try { return JSON.parse(localStorage.getItem(sortStorage) ?? "null") ?? undefined; }
  catch { return undefined; }
}

type Freeze = { symbols: Snapshot[]; history: Record<string, number[]>; time: string; universe?: string };

export default function WatchlistPanel() {
  const symbols = useStore(s => s.symbols);
  const history = useStore(s => s.priceHistory);
  const status = useStore(s => s.status);
  const universe = status?.universe;
  const multi = status?.multiMarket;
  const mode = status?.execMode;
  const connected = useStore(s => s.wsConnected);
  const compact = useLayoutStore(s => s.watchlistMode === "compact");
  const setMode = useLayoutStore(s => s.setWatchlistMode);
  const { data: config } = useQuery({ queryKey: ["config"], queryFn: api.config, refetchInterval: 5000 });
  const [pending, setPending] = useState<{ order: Parameters<typeof api.manualOrder>[0]; mode: string } | null>(null);
  const [error, setError] = useState("");
  const [freeze, setFreeze] = useState<Freeze>();
  const [choice, setChoice] = useState(savedSort);
  const [search, setSearch] = useState("");
  const searchRef = useRef<HTMLInputElement>(null);
  const frozen = freeze?.universe === universe ? freeze : undefined;
  const snapshots = frozen?.symbols ?? symbols;

  useEffect(() => {
    setFreeze(undefined);
    setPending(null);
    setError("");
  }, [universe]);
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "/" || e.defaultPrevented || e.ctrlKey || e.altKey || e.metaKey) return;
      if ((e.target instanceof HTMLElement && (e.target.isContentEditable || e.target.matches("input, textarea, select"))) ||
        document.querySelector("dialog:modal")) return;
      e.preventDefault();
      searchRef.current?.select();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  const metrics = useMemo(() => watchMetrics(snapshots, config?.scanner), [snapshots, config?.scanner]);
  const sort = useMemo(() => watchSort(metrics, choice), [metrics, choice]);
  const { active, change, volatility, desc } = sort;
  const { rows, up, down, flat, max } = useMemo(() => rankWatchlist(snapshots, search, sort), [snapshots, search, sort]);
  const onSort = (key: WatchKey) => {
    const next = { key, desc: key !== active.key || !desc, changeKey: key.startsWith("chg:") ? key : change.key };
    setChoice(next);
    try { localStorage.setItem(sortStorage, JSON.stringify(next)); } catch { /* 禁用本地存储时仍可排序 */ }
  };

  const manual = useMutation({
    mutationFn: api.manualOrder,
    onError: e => setError(e instanceof Error ? e.message : String(e)),
  });
  const limit = config?.risk.maxOrderUsdt ?? 0;
  // 冻结只锁定展示。交易资格始终取实时池，单市场确认时再次核对。
  const live = useMemo(() => frozen ? new Map(symbols.map(s => [s.symbol, s])) : undefined, [frozen, symbols]);
  const canTrade = (s?: Snapshot) => !!(s && universe && universe === config?.market.universe && !s.exitOnly &&
    (multi || (connected && mode && mode !== "off" && !status?.halted && !s.hasPosition)) && !manual.isPending && limit > 0);
  const order = pending?.order;
  const canConfirm = !!order && !multi && pending.mode === mode && order.universe === universe && order.usdt <= limit &&
    canTrade(symbols.find(s => s.symbol === order.symbol));
  useEffect(() => {
    if (pending && !canConfirm) {
      setPending(null);
      setError("行情或交易条件已变化，请重新核对后操作。");
    }
  }, [pending, canConfirm]);
  const tradeButton = (s: Snapshot) => {
    const current = live ? live.get(s.symbol) : s;
    return <Button size="xs" variant="ghost" className="gap-0 px-1.5 text-muted hover:text-accent group-hover:bg-active group-hover:text-body"
      disabled={s.exitOnly || !canTrade(current)} onClick={e => {
        e.stopPropagation();
        if (!universe || !canTrade(current)) return;
        setError("");
        if (multi) useTradePanel.getState().open(universe, s.symbol);
        else if (mode) setPending({ order: { symbol: s.symbol, universe, side: "LONG", usdt: limit }, mode });
      }}>
      {s.exitOnly || current?.exitOnly ? "仅退出" : multi ? "交易" : "手动做多"}
    </Button>;
  };

  const Direction = desc ? ArrowDown : ArrowUp;
  const otherSort = active !== change && active !== volatility;
  const valid = up + flat + down;
  const breadth = `${change.period} · 上涨 ${up} · 平盘 ${flat} · 下跌 ${down} · 暂无数据 ${rows.length - valid}`;
  return <section data-testid="market-watch" className="@container flex min-h-0 flex-1 flex-col bg-panel text-[11px] tabular-nums">
    <div className="flex shrink-0 flex-wrap items-center gap-1 border-b border-line bg-input/40 p-1.5 @[490px]:gap-2">
      <div className="relative min-w-0 flex-1 @[490px]:max-w-56">
        <Search size={13} className="pointer-events-none absolute left-1.5 top-1.5 text-muted" />
        <input ref={searchRef} type="text" aria-label="搜索交易对" placeholder="搜索交易对"
          className="h-6 w-full min-w-0 border border-line2 bg-input pl-5 pr-1 text-primary outline-none placeholder:text-transparent focus:border-accent @[180px]:placeholder:text-faint @[210px]:pr-5"
          value={search} onChange={e => setSearch(e.target.value)}
          onKeyDown={e => { if (e.key === "Escape") setSearch(""); }} />
        {search ? <button type="button" aria-label="清空搜索" className="absolute inset-y-0 right-0 flex w-5 cursor-pointer items-center justify-center bg-input text-muted hover:text-primary"
          onClick={() => { setSearch(""); searchRef.current?.focus(); }}><X size={12} /></button>
          : <kbd className="pointer-events-none absolute right-2 top-1 hidden text-[10px] text-faint @[210px]:block">/</kbd>}
      </div>
      <div className="order-last flex h-6 w-full items-stretch gap-px border border-line2 bg-line2 @[490px]:order-none @[490px]:w-auto">
        {[change, volatility].map(m => (
          <button type="button" key={m.key} data-testid={m === change ? "sort-change" : "sort-volatility"}
            title={m.title + "，再次点击反向排序"} aria-pressed={m === active}
            className={cn("inline-flex min-w-0 flex-1 cursor-pointer items-center justify-center gap-0.5 whitespace-nowrap bg-panel text-[10px] font-semibold hover:bg-raised @[216px]:text-[11px] @[490px]:w-20 @[490px]:flex-auto",
              m === active ? "bg-active text-accent" : "text-muted")}
            onClick={() => onSort(m.key)}>
            {m === change ? change.period + "涨跌" : m.label}
            {m === active && <Direction className="hidden @[190px]:block" size={12} />}
          </button>
        ))}
        <label title="选择涨跌周期或其他排序指标"
          className={cn("relative inline-flex items-center justify-center gap-0.5 whitespace-nowrap bg-panel px-1 text-muted hover:bg-raised focus-within:outline",
            otherSort && "bg-active text-accent")}>
          {otherSort ? <>{active.label}<Direction size={11} /></> : <span className="hidden @[256px]:inline">更多</span>}
          <ChevronDown size={12} />
          <select data-testid="watch-sort" aria-label="排序指标" value={active.key}
            className="absolute inset-0 h-full w-full cursor-pointer bg-panel text-primary opacity-0"
            onChange={e => onSort(e.target.value as WatchKey)}>
            {metrics.map(m => <option key={m.key} value={m.key}>{m.period ? m.period + " 涨跌幅" : m.label}</option>)}
          </select>
        </label>
      </div>
      <div className="ml-auto hidden min-w-0 items-center gap-1.5 text-[10px] @[580px]:flex" title={breadth} aria-label={breadth}>
        <span className="text-muted">{change.period}</span>
        <span className="text-up">涨 {up}</span>
        <span className="flex h-1 w-14 gap-px bg-line2 @[780px]:w-24" aria-hidden>
          <span className="bg-up" style={{ flex: up }} /><span style={{ flex: flat }} /><span className="bg-down" style={{ flex: down }} />
        </span>
        <span className="text-down">跌 {down}</span>
      </div>
      <div className="ml-auto flex shrink-0 items-center gap-1 @[580px]:ml-1">
        <Button variant="outline" size="xs" className={cn("h-6 gap-1 px-1 @[300px]:px-1.5", frozen && "border-warn/50 text-warn")}
          aria-label={frozen ? "恢复实时" : "冻结"} title={frozen ? "恢复实时行情" : "冻结当前行情和走势，便于阅读"}
          onClick={() => setFreeze(frozen ? undefined : { symbols, history, universe, time: fmtTaipeiTime(Date.now() / 1000, true) })}>
          {frozen ? <Play size={12} /> : <Pause size={12} />}
          <span className="hidden @[240px]:inline">{frozen ? "恢复实时" : "冻结"}</span>
        </Button>
        <Button variant="outline" size="xs" className="h-6 gap-1 px-1 @[300px]:px-1.5"
          title={compact ? "显示完整行情、信号和交易操作" : "缩小行高，优先显示排名指标"}
          onClick={() => setMode(compact ? "full" : "compact")}>
          {compact ? <Table2 size={12} /> : <List size={12} />}{compact ? "全表" : "紧凑"}
        </Button>
      </div>
    </div>
    {(frozen || error) && <div className="flex shrink-0 flex-wrap gap-x-2 border-b border-line px-2 py-1 text-[10px]">
      {frozen && <span className="text-warn">已冻结 · {frozen.time}</span>}
      {error && <span role="alert" className="text-danger">{error}</span>}
    </div>}
    <ScannerTable key={universe} rows={rows} history={frozen?.history ?? history} metrics={metrics}
      compact={compact} search={search} sort={sort} max={max} onSort={onSort} tradeButton={tradeButton} />
    <ConfirmDialog open={canConfirm} title="手动做多确认"
      description={<>
        将对 <b className="text-primary">{order && order.universe + " · " + fmtSymbol(order.symbol)}</b> 以单笔金额{" "}
        <b className="text-primary">{order?.usdt.toLocaleString("en-US")} USDT</b>{" "}
        手动做多。{mode === "live" ? "当前为实盘，将真实下单。" : "当前环境为 " + mode + "。"}确认执行？
      </>}
      confirmText="确认做多" danger loading={manual.isPending} disabled={!canConfirm}
      onClose={() => setPending(null)} onConfirm={() => {
        if (order && canConfirm) manual.mutate(order);
        setPending(null);
      }} />
  </section>;
}
