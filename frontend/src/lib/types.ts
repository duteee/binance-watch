export interface Snapshot {
  exitOnly?: boolean;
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
  entryClientId?: string;
  protection?: string;
  universe?: string;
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
  pairMode?:string;
  balanceSource?: string;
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
  activeStrategies?: number;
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
  excludeSymbols: string[];
  includeSymbols: string[];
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
  maxGrossPct: number;
  maxDrawdownPct: number;
  capitalUsdt: number;
  maxOrderUsdt: number;
  maxOpenPositions: number;
  dailyLossLimitUsdt: number;
  dailyLossLimitPct: number;
  maxSpreadPct: number;
  takeProfitPct: number;
  stopLossPct: number;
  trailingStopPct: number;
}

export interface ScannerConfig {
  changeWindowsSec: number[];
  volatilityWindowSec: number;
  volumeSurgeWindowMin: number;
  alertChange1mPct: number;
  alertDrop5mPct: number;
  alertVolumeRatio: number;
  alertSpreadPct: number;
  showChange24h: boolean;
}

export interface AppConfig {
  server: { addr: string };
  market: MarketConfig;
  scanner: ScannerConfig;
  strategy: StrategyConfig;
  risk: RiskConfig;
  execution: { mode: string; orderType: string; maxSlippageBps: number };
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

export interface TerminalFrame {
  symbols: Snapshot[];
  status: Status;
  positions: Position[];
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
  confirm?: Condition;
  confirmExpr?: string;
  confirmWithinBars?: number;
  cooldownMin?: number;
  note?: string;
}

export interface ActivationConfig {
  when?: Condition;
  whenExpr?: string;
  longWhen?: Condition;
  longWhenExpr?: string;
  shortWhen?: Condition;
  shortWhenExpr?: string;
  holdBars: number;
  entrySide?: "NONE" | "LONG" | "SHORT" | "AUTO" | string;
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
  activation?: ActivationConfig;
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
  ruleName?: string;
  entryTime: number;
  entryIndex: number;
  entryPrice: number;
  exitTime: number;
  exitIndex: number;
  exitPrice: number;
  qty: number;
  entryNotionalUsdt?: number;
  entryReason: string;
  entryDetail?: string;
  exitReason: string;
  exitDetail?: string;
  pnlUsdt: number;
  pnlPct: number;
  feesUsdt: number;
  barsHeld: number;
}

export interface BtMarker {
  time: number;
  index: number;
  kind: string; // entryLong|entryShort|exitLong|exitShort|reverseLong|reverseShort|scaleOut|activated|armed
  side?: string;
  price: number;
  reason: string;
  pnlPct?: number;
}

export interface BtActivation {
  time: number;
  index: number;
  price: number;
  endTime?: number;
  endIndex?: number;
  holdBars: number;
  tradesDuring: number;
  reason: string;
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
  activations?: BtActivation[];
  candles?: Candle[];
  equityCurve: { time: number; equity: number }[];
  metrics: BtMetrics;
}

export interface ActiveTarget {
  strategyId: string;
  strategyName: string;
  timeframe: string;
  symbol: string;
  phase: "ACTIVE" | "ARMED" | "IN_POSITION" | string;
  activatedAt: string;
  expiresAt?: string;
  remainBars: number;
  triggerPrice: number;
  currentPrice: number;
  changeFromActPct: number;
  positionSide?: string;
  positionPnlPct?: number;
  reason?: string;
}

export interface TradeRecord {
  id: number;
  symbol: string;
  side: string;
  strategyId?: string;
  strategyName?: string;
  strategyVersion?: number;
  ruleId?: string;
  qty: number;
  entryPrice: number;
  exitPrice: number;
  entryTs: string;
  exitTs: string;
  holdSec: number;
  grossPnlUsdt: number;
  feesUsdt: number;
  netPnlUsdt: number;
  pnlPct: number;
  mfePct: number;
  maePct: number;
  entryReason?: string;
  exitReason?: string;
  mode: string;
  entryMetrics?: Record<string, number>;
  exitMetrics?: Record<string, number>;
}

export interface AuditEvent {
  id: number;
  ts: string;
  kind: string;
  symbol: string;
  side?: string;
  strategyId?: string;
  ruleId?: string;
  price?: number;
  qty?: number;
  pnlUsdt?: number;
  reason: string;
  detail?: string;
  metrics?: Record<string, number>;
}
