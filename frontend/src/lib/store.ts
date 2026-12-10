import { create } from "zustand";
import type { Order, Position, Signal, Snapshot, Status } from "./types";

interface State {
  symbols: Snapshot[];
  prevPrices: Record<string, number>;
  flash: Record<string, "up" | "down">;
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

export const useStore = create<State>((set, get) => ({
  symbols: [],
  prevPrices: {},
  flash: {},
  status: null,
  signals: [],
  orders: [],
  positions: [],
  wsConnected: false,
  selected: "",
  pushSnapshot: (symbols, status) => {
    const prev = get().prevPrices;
    const nextPrev: Record<string, number> = {};
    const flash: Record<string, "up" | "down"> = {}; // 每轮重建：离开监控池的币种不残留闪烁状态
    for (const s of symbols) {
      const p = prev[s.symbol];
      if (p !== undefined && p !== s.price) {
        flash[s.symbol] = s.price > p ? "up" : "down";
      }
      nextPrev[s.symbol] = s.price;
    }
    // 选中币种不在当前池内（初始/池子刷新后被剔除）时自动切到池内首个币种，保证图表始终有数据。
    const cur = get().selected;
    const has = symbols.some((x) => x.symbol === cur);
    const selected = has ? cur : symbols.length > 0 ? symbols[0].symbol : cur;
    set({ symbols, status, prevPrices: nextPrev, flash, selected });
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
