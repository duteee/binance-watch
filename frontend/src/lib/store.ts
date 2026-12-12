import { create } from "zustand";
import type { Order, Position, Signal, Snapshot, Status } from "./types";

interface State {
  symbols: Snapshot[];
  /** 各币种最近价格序列（每快照一格，上限见 PRICE_HIST_MAX），供雷达迷你走势图 */
  priceHistory: Record<string, number[]>;
  status: Status | null;
  signals: Signal[];
  orders: Order[];
  positions: Position[];
  wsConnected: boolean;
  selected: string;
  pushSnapshot: (symbols: Snapshot[], status: Status) => void;
  setStatus: (s: Status) => void;
  pushSignal: (s: Signal) => void;
  pushOrder: (o: Order) => void;
  setPositions: (p: Position[]) => void;
  setOrders: (o: Order[]) => void;
  setSignals: (s: Signal[]) => void;
  setWs: (v: boolean) => void;
  select: (sym: string) => void;
}

const PRICE_HIST_MAX = 48; // 每币种保留最近 48 格价格（快照周期 500ms，约 24 秒走势）

export const useStore = create<State>((set, get) => ({
  symbols: [],
  priceHistory: {},
  status: null,
  signals: [],
  orders: [],
  positions: [],
  wsConnected: false,
  selected: "",
  // 合并一轮全量快照：价格走势序列每轮重建（离开池的币种不残留）；
  // 选中币种不在当前池内时自动切到快照首个币种，保证图表始终有数据。
  pushSnapshot: (symbols, status) => {
    const prevHist = get().priceHistory;
    const nextHist: Record<string, number[]> = {};
    for (const s of symbols) {
      const h = prevHist[s.symbol];
      nextHist[s.symbol] = h ? (h[h.length - 1] === s.price ? h : [...h, s.price].slice(-PRICE_HIST_MAX)) : [s.price];
    }
    const cur = get().selected;
    const has = symbols.some((x) => x.symbol === cur);
    const selected = has ? cur : symbols.length > 0 ? symbols[0].symbol : cur;
    set({ symbols, status, selected, priceHistory: nextHist });
  },
  setStatus: (status) => set({ status }),
  pushSignal: (s) =>
    set((st) => ({ signals: [s, ...st.signals.filter((x) => x.id !== s.id)].slice(0, 200) })),
  pushOrder: (o) =>
    set((st) => ({ orders: [o, ...st.orders.filter((x) => x.id !== o.id)].slice(0, 200) })),
  setPositions: (positions) => set({ positions }),
  setOrders: (orders) => set({ orders }),
  setSignals: (signals) => set({ signals }),
  setWs: (wsConnected) => set({ wsConnected }),
  select: (selected) => set({ selected })
}));
