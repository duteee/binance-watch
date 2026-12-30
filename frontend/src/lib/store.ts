import { create } from "zustand";
import type { ActiveTarget, AuditEvent, Order, Position, Signal, Snapshot, Status, TerminalFrame, TradeRecord } from "./types";

interface State {
  symbols: Snapshot[];
  /** 各币种最近有效价格，连续同价只保留一个点，供迷你走势图使用。 */
  priceHistory: Record<string, number[]>;
  status: Status | null;
  accountChanging: boolean;
  /** 首帧前已收到的 HTTP 账本版本。null 是旧版单账户，undefined 是尚未收到账本。 */
  initialRevision?: string | null;
  reloadAccount: () => void;
  signals: Signal[];
  orders: Order[];
  positions: Position[];
  activeTargets: ActiveTarget[];
  trades: TradeRecord[];
  audits: AuditEvent[];
  wsConnected: boolean;
  selected: string;
  // Review must never redirect trading controls or depend on live pool membership.
  review?: { trade: TradeRecord; popup: boolean };
  reviewTrade: (trade?: TradeRecord, popup?: boolean) => void;
  pushSnapshot: (frame: TerminalFrame) => void;
  setStatus: (s: Status) => void;
  pushSignal: (s: Signal) => void;
  pushOrder: (o: Order) => void;
  setPositions: (p: Position[]) => void;
  setOrders: (o: Order[]) => void;
  setSignals: (s: Signal[]) => void;
  setActiveTargets: (a: ActiveTarget[]) => void;
  setTrades: (t: TradeRecord[]) => void;
  pushTrade: (t: TradeRecord) => void;
  setAudits: (a: AuditEvent[]) => void;
  pushAudit: (a: AuditEvent) => void;
  setWs: (v: boolean) => void;
  select: (sym: string) => void;
}

const PRICE_HIST_MAX = 48;

function mergeHistory<T extends { id: number }>(current: T[], incoming: T[], limit: number) {
  const rows = new Map(incoming.map((row) => [row.id, row]));
  for (const row of current) rows.set(row.id, row);
  return [...rows.values()].sort((a, b) => b.id - a.id).slice(0, limit);
}

// Go sends RFC3339Nano. Date.parse alone discards updates within one millisecond.
function orderTime(order: Order) {
  const raw = order.updateTs || order.ts;
  const fraction = raw?.match(/\.(\d+)/)?.[1] ?? "";
  return [Date.parse(raw) || 0, Number(fraction.padEnd(9, "0").slice(3, 9))];
}

const terminal = new Set(["FILLED", "CANCELED", "CANCELLED", "EXPIRED", "EXPIRED_IN_MATCH", "REJECTED"]);

function newerOrder(next: Order, prev: Order) {
  const [ms, ns] = orderTime(next);
  const [oldMs, oldNs] = orderTime(prev);
  return (ms - oldMs || ns - oldNs ||
    Number(terminal.has(next.status)) - Number(terminal.has(prev.status)) ||
    next.filledQty - prev.filledQty) > 0;
}

function mergeOrders(current: Order[], incoming: Order[]) {
  const rows = new Map<number, Order>();
  for (const order of [...current, ...incoming]) {
    const prev = rows.get(order.id);
    if (!prev || newerOrder(order, prev)) rows.set(order.id, order);
  }
  return [...rows.values()].sort((a, b) => b.id - a.id).slice(0, 200);
}

function ignoreStatus(state: State, next: Status) {
  if (state.accountChanging) return true;
  const current = state.status;
  // 初次连接时，HTTP 订单历史也可能先于首帧到达。
  if (!current && state.initialRevision === undefined) return false;
  // 不把新账户的版本交给仍在显示旧订单的确认框。重新装载后，所有查询缓存、
  // 页面令牌和待确认交易都与原页面一起释放，切回同名账户也须重新确认。
  if ((current && current.accountId !== next.accountId) ||
      (current?.accountRevision ?? state.initialRevision ?? undefined) !== next.accountRevision) {
    state.reloadAccount();
    return true;
  }
  return !!current && Date.parse(next.ts) < Date.parse(current.ts);
}

export const useStore = create<State>((set, get) => ({
  symbols: [],
  priceHistory: {},
  status: null,
  accountChanging: false,
  reloadAccount: () => {
    if (get().accountChanging) return;
    set({ accountChanging: true, status: null, activeTargets: [], positions: [], wsConnected: false,
      initialRevision: undefined, symbols: [], selected: "", review: undefined, priceHistory: {},
      signals: [], orders: [], trades: [], audits: [] });
    window.location.reload();
  },
  signals: [],
  orders: [],
  positions: [],
  activeTargets: [],
  trades: [],
  audits: [],
  wsConnected: false,
  selected: "",
  // 合并一轮全量快照：价格走势序列每轮重建（离开池的币种不残留）；
  // 选中币种不在当前池内时自动切到快照首个币种，保证图表始终有数据。
  pushSnapshot: ({ symbols, status, positions }) => {
    const prev = get();
    if (ignoreStatus(prev, status)) return;
    const switched = prev.status !== null && prev.status.universe !== status.universe;
    const prevHist = switched ? {} : prev.priceHistory;
    const nextHist: Record<string, number[]> = {};
    for (const s of symbols) {
      const h = prevHist[s.symbol] ?? [];
      // 首帧可能尚未收到成交价，零价会把整段真实走势压成一条直线。
      nextHist[s.symbol] = s.price > 0 && Number.isFinite(s.price) && h.at(-1) !== s.price
        ? [...h, s.price].slice(-PRICE_HIST_MAX) : h;
    }
    const cur = switched ? "" : prev.selected;
    const has = symbols.some((x) => x.symbol === cur);
    const selected = has ? cur : symbols[0]?.symbol ?? "";
    set({ symbols, status, selected, review: switched ? undefined : prev.review, priceHistory: nextHist, positions,
      activeTargets: switched ? [] : prev.activeTargets });
  },
  setStatus: (status) => {
    const state = get();
    if (ignoreStatus(state, status)) return;
    const current = state.status;
    if (current && current.universe !== status.universe) {
      set({ status, symbols: [], selected: "", review: undefined, priceHistory: {}, positions: [], activeTargets: [] });
    } else set({ status });
  },
  pushSignal: (s) =>
    set((st) => ({ signals: [s, ...st.signals.filter((x) => x.id !== s.id)].slice(0, 200) })),
  pushOrder: (o) =>
    set((st) => ({ orders: mergeOrders(st.orders, [o]) })),
  setPositions: (positions) => set({ positions }),
  setOrders: (orders) => set((s) => ({ orders: mergeOrders(s.orders, orders) })),
  setSignals: (signals) => set((s) => ({ signals: mergeHistory(s.signals, signals, 200) })),
  setActiveTargets: (activeTargets) => set({ activeTargets }),
  // The journal can enrich an already received closed trade with a historical range.
  setTrades: (trades) => set((s) => ({ trades: mergeHistory(trades, s.trades, 300) })),
  pushTrade: (t) =>
    set((st) => ({ trades: [t, ...st.trades.filter((x) => x.id !== t.id)].slice(0, 300) })),
  setAudits: (audits) => set((s) => ({ audits: mergeHistory(s.audits, audits, 500) })),
  pushAudit: (a) =>
    set((st) => ({ audits: [a, ...st.audits.filter((x) => x.id !== a.id)].slice(0, 500) })),
  setWs: (wsConnected) => set({ wsConnected }),
  reviewTrade: (trade, popup = false) => set({ review: trade ? { trade, popup } : undefined }),
  select: (selected) => set({ selected, review: undefined })
}));
