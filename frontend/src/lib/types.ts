export interface Snapshot {
  symbol: string;
  price: number;
  changes?: { windowSec: number; pct: number }[];
  change1mPct: number;
  change5mPct: number;
  change15mPct: number;
  change24hPct: number;
  volume1m: number;
  volumeRatio: number;
  spreadPct: number;
  quoteVolume24h: number;
  volatilityPct: number;
  volatilityWindowSec?: number;
  inCooldown: boolean;
  cooldownRemainSec: number;
  /** 交易所最小价格变动；缺失时前端回退到按量级格式化 */
  tickSize?: number;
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
  strategyId?: string;
  strategyVersion?: number;
  ruleId?: string;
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
  strategyId?: string;
  strategyVersion?: number;
  ruleId?: string;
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
  wsCompression?: boolean;
  maxQuoteVolume24h: number;
  minQuoteVolume24h: number;
  maxSymbols: number;
  excludeStable: boolean;
  excludeSymbols?: string[];
  includeSymbols?: string[];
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

export interface ScannerConfig {
  changeWindowsSec: number[];
  volatilityWindowSec: number;
  showChange24h?: boolean;
}

export interface AppConfig {
  server: { addr: string };
  market: MarketConfig;
  scanner?: ScannerConfig;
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

export type LogLevel = "DEBUG" | "INFO" | "WARN" | "ERROR";

/** 系统日志条目（后端 slog 捕获 / 前端捕获统一契约，见 internal/api/logcapture.go）。 */
export interface LogEntry {
  /** 前端生成的唯一键；后端条目为 "b"+seq */
  id?: string;
  /** 后端单调递增序号（前端条目无） */
  seq?: number;
  ts: string;
  level: LogLevel | string;
  source: string;
  msg: string;
  fields?: Record<string, unknown>;
  /** 后端调用点 file:line（前端条目通常无） */
  loc?: string;
  origin: "backend" | "frontend" | string;
}

// ---- 策略系统（与后端 internal/strategyx 模型一一对应） ----

export type ParamValue = number | string; // 数字字面量或 "$参数名"

export interface IndicatorRef {
  indicator: string;
  params?: Record<string, ParamValue>;
  output?: string;
}

export interface ValueRef {
  const?: number;
  param?: string;
  indicator?: IndicatorRef;
}

export interface AtomCond {
  indicator: string;
  params?: Record<string, ParamValue>;
  output?: string;
  op: string; // gt|ge|lt|le|eq|ne|crossUp|crossDown
  value: ValueRef;
  barsAgo?: number;
}

export interface Condition {
  all?: Condition[];
  any?: Condition[];
  not?: Condition;
  atom?: AtomCond;
}

export interface EntryRule {
  id: string;
  name: string;
  side: string; // LONG | SHORT
  priority: number;
  when?: Condition;
  whenExpr?: string;
  cooldownMin?: number;
  note?: string;
}

export interface PriceRule {
  mode: string; // percent | atr
  value: number;
}

export interface StrategyDef {
  id: string;
  name: string;
  version: number;
  description?: string;
  enabled: boolean;
  timeframe: string;
  scope: { type: string; symbols?: string[] };
  params?: Record<string, number>;
  entryRules: EntryRule[];
  exits: {
    takeProfit?: PriceRule;
    stopLoss?: PriceRule;
    trailing?: { activationPct: number; retracePct: number };
    timeStop?: { bars: number };
    onSignal?: Condition;
    onSignalExpr?: string;
    scaleOut?: { atPct: number; fraction: number }[];
  };
  position: {
    sizing: { mode: string; value: number };
    allowPyramid?: boolean;
    reverseOnOpposite?: boolean;
  };
  filters?: { minQuoteVolume24h?: number; excludeSymbols?: string[] };
  createdAt?: string;
  updatedAt?: string;
}

export interface IndicatorParamDef {
  name: string;
  label: string;
  kind: string; // int | float
  default: number;
  min?: number;
  max?: number;
}

export interface IndicatorMeta {
  name: string;
  label: string;
  params: IndicatorParamDef[];
  outputs: string[];
  liveOnly?: boolean;
}

export interface BtTrade {
  side: string;
  ruleId?: string;
  entryTime: number;
  entryIndex: number;
  entryPrice: number;
  exitTime: number;
  exitIndex: number;
  exitPrice: number;
  qty: number;
  entryReason: string;
  exitReason: string;
  pnlUsdt: number;
  pnlPct: number;
  feesUsdt: number;
  barsHeld: number;
}

export interface BtMarker {
  time: number;
  index: number;
  kind: string; // entryLong|entryShort|exitLong|exitShort|scaleOut
  price: number;
  reason: string;
  pnlPct?: number;
}

export interface BtMetrics {
  totalPnlUsdt: number;
  totalReturnPct: number;
  tradeCount: number;
  winRatePct: number;
  profitFactor: number;
  grossProfitUsdt: number;
  grossLossUsdt: number;
  avgWinUsdt: number;
  avgLossUsdt: number;
  expectancyUsdt: number;
  maxDrawdownPct: number;
  sharpe: number;
  exposurePct: number;
  avgHoldBars: number;
}

export interface BacktestResult {
  strategyId: string;
  symbol: string;
  interval: string;
  bars: number;
  startTime: number;
  endTime: number;
  initialCapital: number;
  finalEquity: number;
  openAtEnd: boolean;
  trades: BtTrade[];
  markers: BtMarker[];
  equityCurve: { time: number; equity: number }[];
  metrics: BtMetrics;
}
