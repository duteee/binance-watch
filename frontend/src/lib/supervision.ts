export interface Flow {
  kind: string;
  ts: string;
  source: string;
  symbol?: string;
  side?: string;
  orderId?: string;
  price?: number;
  qty?: number;
  fee?: number;
  asset?: string;
  amount?: number;
  realized?: number;
  external?: boolean;
  reason?: string;
}
export interface AccountState {
  asOf: string;
  equity: number;
  available: number;
  wallet: number;
  gross: number;
  initialMargin: number;
  maintenanceMargin: number;
  marginPct: number;
  minLiquidationPct: number;
  limits: { maxMarginPct: number; minLiquidationPct: number; maxAgeSec: number };
  positions: {
    symbol: string;
    qty: number;
    side: string;
    markPrice: number;
    liquidationPrice: number;
    liquidationPct: number;
    unrealized: number;
  }[];
  blocked: boolean;
  ready: boolean;
  connected: boolean;
  review: boolean;
  reasons: string[];
  lastEvent: string;
  lastHistory: string;
  since: string;
  fees: Record<string, number>;
  funding: Record<string, number>;
  recent: Flow[];
}
export interface EntryRequest {
  id: string;
  leg: string;
  symbol: string;
  qty: number;
  limit: number;
  timeMs: number;
  txId?: string;
}
interface PairPosition {
  plan: {
    symbol: string;
    strategy: string;
    ts: number;
    qty: number;
    notional: number;
    gross: number;
    binding: string;
    caps: { name: string; amount: number }[];
    stressLoss: number;
    basis: number;
    median: number;
    funding?: number;
    spotClose: number;
    perpClose: number;
  };
  phase: string;
  reason: string;
  loan: number;
  repaid: number;
  debt: number;
  perp: number;
  sold: number;
  bought: number;
  dust: number;
  fees: Record<string, number>;
  feesUnverified: boolean;
}
export interface JournalEvent {
  at: number;
  symbol: string;
  type: string;
  text: string;
  request?: EntryRequest;
  result?: { id: string; qty: number; price: number; fee: number; feeAsset?: string };
}
export interface Worker {
  exitOnly?: boolean;
  mode: string;
  asOf: number;
  lastBar: number;
  paused: boolean;
  emergency: boolean;
  review?: string;
  problem?: string;
  dailyStop: boolean;
  drawdownStop: boolean;
  dayStart: number;
  equity: number;
  peak: number;
  gross: number;
  positions: Record<string, PairPosition>;
  completed: PairPosition[];
  recent: JournalEvent[];
  pending?: EntryRequest;
  waiting?: Record<string, EntryRequest>;
}
export interface WorkerReply {
  enabled: boolean;
  worker?: Worker;
  account?: AccountState;
}
export interface Drill {
  scenario: string;
  state: Worker;
  verified: boolean;
  submits: number;
  final: { freeBase: number; debt: number; perpQty: number };
  atFailure?: { perpQty: number; debt: number };
}
