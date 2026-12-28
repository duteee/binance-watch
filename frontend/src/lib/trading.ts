import { create } from "zustand";
import { req } from "./api.ts";
import type { Order } from "./types";
import type { RiskSnapshot } from "./risk";

export const modeLabels: Record<string, string> = {
  off: "仅监控",
  paper: "本地模拟",
  demo: "官方模拟",
  live: "实盘 LIVE",
};
export const marketLabels: Record<string, string> = {
  spot: "现货",
  margin: "杠杆",
  futures: "U 本位",
  coinm: "币本位",
  options: "期权",
  convert: "闪兑",
  p2p: "P2P",
};
export const orderLabels: Record<string, string> = {
  MARKET: "市价",
  LIMIT: "限价",
  STOP: "止损市价",
  STOP_LIMIT: "止损限价",
  TAKE_PROFIT: "止盈市价",
  TAKE_PROFIT_LIMIT: "止盈限价",
  TRAILING_STOP: "跟踪止损",
  OCO: "双向止盈止损",
};
export type Target = { universe: string; symbol: string };
export type Ticket = Target & {
  portfolio?: boolean;
  mode: string;
  requestId: string;
  type: string;
  side: string;
  action: string;
  qty?: number;
  usdt?: number;
  marginMode?: string;
  borrow?: boolean;
  timeInForce?: string;
  price?: number;
  trigger?: number;
  trailPct?: number;
  entryClientId?: string;
  expectedQty?: number;
};
export type Quote = {
  quoteId: string;
  fromAsset: string;
  toAsset: string;
  fromAmount: number;
  toAmount: number;
  validTimestamp: number;
  status: string;
};
export type Portfolio = {
  portfolio?: {
    status: string;
    equity: number;
    available: number;
    initial: number;
    maintenance: number;
    uniMMR: number;
    estimated: boolean;
    asOf: string;
  };
  expiries: Record<string, number>;
  settlements: {
    symbol: string;
    universe: string;
    entryClientId: string;
    reference: string;
    kind: string;
    expiry: number;
    qty: number;
    price: number;
    index?: number;
    feesUsdt: number;
    netUsdt: number;
  }[];
  p2pAgent: boolean;
  p2pMerchant: boolean;
  p2pUnknown?: string;
  mode: string;
  auto: boolean;
  borrow: boolean;
  leverage: boolean;
  optionShort: boolean;
  markets: string[];
  risk: RiskSnapshot;
  assets: Record<string, number>;
  dust?: Record<
    string,
    { universe: string; symbol: string; asset: string; qty: number; costUsdt: number; borrow?: boolean }
  >;
  exposure: Record<string, number>;
  leverages?: Record<string, number>;
  pending: { ticket: Ticket; order: Order; local: boolean; canReview?: boolean }[];
  recent: Order[];
  quotes: Quote[];
};
export type Book = Target & {
  mode: string;
  bid: number;
  ask: number;
  step: number;
  tick: number;
  unit: number;
  minQty: number;
  minValue: number;
  base: string;
  quote: string;
  fx: number;
  underlying: number;
  expiry: number;
};
export const useTradePanel = create<{
  target: Target | null;
  open: (universe: string, symbol: string) => void;
  close: () => void;
}>((set) => ({
  target: null,
  open: (universe, symbol) => set({ target: { universe, symbol } }),
  close: () => set({ target: null }),
}));

const post = <T>(path: string, body: object) =>
  req<T>("/api/trading/" + path, { method: "POST", body: JSON.stringify(body) });
export const trading = {
  view: () => req<Portfolio>("/api/trading"),
  book: (universe: string, symbol: string) =>
    req<Book>("/api/trading/book?" + new URLSearchParams({ universe, symbol })),
  submit: (t: Ticket) => post<Order>("orders", t),
  query: (mode: string, clientOrderId: string) => post<Order>("query", { mode, clientOrderId }),
  reconcile: (mode: string, clientOrderId: string) =>
    post<Order>("reconcile", { mode, clientOrderId, confirm: mode + "-MISSING-" + clientOrderId }),
  cancel: (mode: string, clientOrderId: string) => post<Order>("cancel", { mode, clientOrderId }),
  leverage: (mode: string, universe: string, symbol: string, leverage: number, portfolio: boolean) =>
    post("leverage", { mode, universe, symbol, leverage, portfolio }),
  p2p: (mode: string, input: P2PRequest) => post<P2PResult>("p2p", { ...input, mode }),
  quote: (mode: string, fromAsset: string, toAsset: string, fromAmount: number) =>
    post<Quote>("convert/quote", { mode, fromAsset, toAsset, fromAmount }),
  accept: (mode: string, quoteId: string) => post<Quote>("convert/accept", { mode, quoteId }),
};
export type P2PRequest = {
  action: string;
  requestId?: string;
  id?: string;
  side?: string;
  asset?: string;
  fiat?: string;
  price?: number;
  amount?: number;
  minimum?: number;
  maximum?: number;
  method?: string;
  methods?: string[];
  methodIds?: string[];
  newPrice?: number;
  confirm?: string;
  page?: number;
  startTimestamp?: number;
  endTimestamp?: number;
};
export type P2PAd = {
  id: string;
  side: string;
  asset: string;
  fiat: string;
  price: number;
  minimum: number;
  maximum: number;
  available: number;
  methods: string[];
  methodIds?: string[];
  status?: number;
  fixed: boolean;
};
export type P2PResult = {
  wallet?: Record<string, number>;
  locked?: Record<string, number>;
  methods?: { id: string; name: string }[];
  more: boolean;
  message?: string;
  ads: P2PAd[];
  orders: {
    id: string;
    asset: string;
    fiat: string;
    price: number;
    amount: number;
    total: number;
    side: string;
    status: string;
    at: number;
    deadline?: number;
  }[];
};
