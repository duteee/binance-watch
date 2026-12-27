import { create } from "zustand";
import type { ActiveTarget, AuditEvent, Order, Position, Signal, Snapshot, Status, TerminalFrame, TradeRecord } from "./types";

interface State {
  symbols: Snapshot[];
  /** 各币种最近价格序列（每快照一格，上限见 PRICE_HIST_MAX），供雷达迷你走势图 */
  priceHistory: Record<string, number[]>;
  status: Status | null;
  signals: Signal[];
  orders: Order[];
  positions: Position[];
  activeTargets: ActiveTarget[];
  trades: TradeRecord[];
  audits: AuditEvent[];
  wsConnected: boolean;
  selected: string;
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

const PRICE_HIST_MAX = 48; // 每币种保留最近 48 格价格（快照周期 500ms，约 24 秒走势）

function mergeHistory<T extends { id: number }>(current: T[], incoming: T[], limit: number) {
  const rows = new Map(incoming.map((row) => [row.id, row]));
  for (const row of current) rows.set(row.id, row);
  return [...rows.values()].sort((a, b) => b.id - a.id).slice(0, limit);
}

function stale(current: Status | null, next: Status) {
  return current !== null && Date.parse(next.ts) < Date.parse(current.ts);
}

export const useStore = create<State>((set, get) => ({
  symbols: [],
  priceHistory: {},
  status: null,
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
    if (stale(prev.status, status)) return;
    const switched = prev.status !== null && prev.status.universe !== status.universe;
    const prevHist = switched ? {} : prev.priceHistory;
    const nextHist: Record<string, number[]> = {};
    for (const s of symbols) {
      const h = prevHist[s.symbol];
      nextHist[s.symbol] = h ? (h[h.length - 1] === s.price ? h : [...h, s.price].slice(-PRICE_HIST_MAX)) : [s.price];
    }
    const cur = switched ? "" : prev.selected;
    const has = symbols.some((x) => x.symbol === cur);
    const selected = has ? cur : symbols[0]?.symbol ?? "";
    set({ symbols, status, selected, priceHistory: nextHist, positions,
      activeTargets: switched ? [] : prev.activeTargets });
  },
  setStatus: (status) => {
    const current = get().status;
    if (stale(current, status)) return;
    if (current && current.universe !== status.universe) {
      set({ status, symbols: [], selected: "", priceHistory: {}, positions: [], activeTargets: [] });
    } else set({ status });
  },
  pushSignal: (s) =>
    set((st) => ({ signals: [s, ...st.signals.filter((x) => x.id !== s.id)].slice(0, 200) })),
  pushOrder: (o) =>
    set((st) => ({ orders: [o, ...st.orders.filter((x) => x.id !== o.id)].slice(0, 200) })),
  setPositions: (positions) => set({ positions }),
  setOrders: (orders) => set((s) => ({ orders: mergeHistory(s.orders, orders, 200) })),
  setSignals: (signals) => set((s) => ({ signals: mergeHistory(s.signals, signals, 200) })),
  setActiveTargets: (activeTargets) => set({ activeTargets }),
  setTrades: (trades) => set((s) => ({ trades: mergeHistory(s.trades, trades, 300) })),
  pushTrade: (t) =>
    set((st) => ({ trades: [t, ...st.trades.filter((x) => x.id !== t.id)].slice(0, 300) })),
  setAudits: (audits) => set((s) => ({ audits: mergeHistory(s.audits, audits, 500) })),
  pushAudit: (a) =>
    set((st) => ({ audits: [a, ...st.audits.filter((x) => x.id !== a.id)].slice(0, 500) })),
  setWs: (wsConnected) => set({ wsConnected }),
  select: (selected) => set({ selected })
}));
