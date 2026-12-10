export interface Snapshot {
  symbol: string;
  price: number;
  change1mPct: number;
  change5mPct: number;
  change15mPct: number;
  change24hPct: number;
  volume1m: number;
  volumeRatio: number;
  spreadPct: number;
  quoteVolume24h: number;
  volatilityPct: number;
  inCooldown: boolean;
  cooldownRemainSec: number;
  hasPosition: boolean;
  signalType?: string;
  ts: string;
}

export interface Candle {
  ts: number;
  open: number;
  high: number;
  low: number;
  close: number;
  volume: number;
}

export interface Signal {
  id: number;
  symbol: string;
  type: string;
  side: string;
  price: number;
  reason: string;
  change1mPct: number;
  change5mPct: number;
  volumeRatio: number;
  spreadPct: number;
  ts: string;
}

export interface Order {
  id: number;
  symbol: string;
  side: string;
  type: string;
  qty: number;
  price: number;
  filledQty: number;
  filledPrice: number;
  status: string;
  mode: string;
  reason?: string;
  error?: string;
  ts: string;
  updateTs: string;
}

export interface Position {
  symbol: string;
  side: string;
  qty: number;
  entryPrice: number;
  currentPrice: number;
  highestPrice: number;
  lowestPrice: number;
  takeProfitPrice: number;
  stopLossPrice: number;
  unrealizedPnlPct: number;
  unrealizedPnlUsdt: number;
  signalType?: string;
  entryTs: string;
}

export interface Status {
  running: boolean;
  halted: boolean;
  feedMode: string;
  feedStatus: string;
  lastTickAgeMs: number;
  weightPerMin: number;
  weightLimitPerMin: number;
  balanceUsdt: number;
  equityUsdt: number;
  dailyPnlUsdt: number;
  dailyLossLimitUsdt: number;
  openPositions: number;
  monitoredSymbols: number;
  universe: string;
  execMode: string;
  configVersion: number;
  ts: string;
}

export interface MarketConfig {
  feed: string;
  universe: string;
  maxQuoteVolume24h: number;
  minQuoteVolume24h: number;
  maxSymbols: number;
  excludeStable: boolean;
  refreshIntervalSec: number;
}

export interface StrategyConfig {
  enabled: boolean;
  priceChange1mPct: number;
  priceDrop5mPct: number;
  volumeSurgeRatio: number;
  volumeSurgeWindowMin: number;
  spreadExpandPct: number;
  cooldownMin: number;
}

export interface RiskConfig {
  capitalUsdt: number;
  maxOrderUsdt: number;
  maxOpenPositions: number;
  dailyLossLimitUsdt: number;
  takeProfitPct: number;
  stopLossPct: number;
  trailingStopPct: number;
}

export interface AppConfig {
  server: { addr: string };
  market: MarketConfig;
  strategy: StrategyConfig;
  risk: RiskConfig;
  execution: { mode: string; orderType: string };
  binance: {
    liveTrading: boolean;
    apiKeyEnv: string;
    apiSecretEnv: string;
    weightLimitPerMin: number;
    apiBase: string;
    wsBase: string;
  };
  notify: { webhookUrl: string };
  feedModeEffective?: string;
  universeType?: string;
}

export interface WsMessage {
  type: string;
  data?: unknown;
}
