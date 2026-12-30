export interface RadarHit {
  rule: "rise" | "drop" | "volume" | "spread";
  value: number;
  threshold: number;
  windowSec?: number;
  baselineMin?: number;
  risePct?: number;
  minRisePct?: number;
  cooldownSec: number;
}

export interface RadarReading {
  bookSource?: "snapshot";
  referencePrice?: number;
  tags: string[];
  hits?: RadarHit[];
  ts: string;
  change1mPct: number;
  change5mPct: number;
  volumeRatio: number;
  spreadPct: number;
}

export interface RadarEvent extends RadarReading {
  symbol: string;
  universe: string;
  price: number;
  tickSize: number;
}

export interface RadarHistory {
  universe: string;
  events: RadarEvent[];
  storageError: boolean;
}

type OptionVolumeStatus = "syncing" | "incomplete" | "partial";

export interface Snapshot {
  radar?: RadarReading;
  volumeAlert?: boolean;
  optionVolumeStatus?: OptionVolumeStatus;
  optionRadarVolumeStatus?: OptionVolumeStatus;
  hasSpread?: boolean;
  bookSource?: "realtime" | "snapshot" | "paused";
  bookAt?: number;
  exitOnly?: boolean;
  symbol: string;
  price: number;
  changes?: { windowSec: number; pct: number; unavailable?: boolean }[];
  hasChange24h?: boolean;
  hasQuoteVolume24h?: boolean;
  volatilityIncomplete?: boolean;
  volatilityGapped?: boolean;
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
  clientOrderId?: string;
  universe?: string;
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
  marginMode?: string;
  leverage?: number;
  exposureUsdt?: number;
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

export type HealthLevel = "" | "warning" | "critical";
export interface Status {
  accountId?: string;
  accountName?: string;
  accountRevision?: string;
  health?: Record<"tick" | "weight" | "positions" | "dailyLoss", HealthLevel>;
  maxOpenPositions?: number;
  budgetWarning?: string;
  multiMarket?: boolean;
  pairMode?:string;
  balanceSource?: string;
  running: boolean;
  halted: boolean;
  manuallyPaused?: boolean;
  emergencyHalted?: boolean;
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

export interface RadarConfig {
  enabled: boolean;
  riseEnabled: boolean;
  dropEnabled: boolean;
  volumeEnabled: boolean;
  spreadEnabled: boolean;
  riseWindowSec: number;
  dropWindowSec: number;
  volumeWindowSec: number;
  volumeBaselineMin: number;
  volumeMinRisePct: number;
  riseCooldownSec: number;
  dropCooldownSec: number;
  volumeCooldownSec: number;
  spreadCooldownSec: number;
}

export interface ScannerConfig {
  changeWindowsSec: number[];
  volatilityWindowSec: number;
  volumeSurgeWindowMin: number;
  alertChange1mPct: number;
  alertDrop5mPct: number;
  alertVolumeRatio: number;
  alertSpreadPct: number;
  radar?: RadarConfig;
  subscriptions?: SubscriptionConfig;
  showChange24h: boolean;
}

export interface SubscriptionConfig {
  mode: "realtime" | "balanced" | "economy";
  intervalSec: 5 | 10 | 30;
  followSelection: boolean;
}

export interface TrafficStats {
  rxBps: number;
  txBps: number;
  rxMinute: number;
  txMinute: number;
  rxHour: number;
  txHour: number;
  rxToday: number;
  txToday: number;
  connections: number;
}

export interface MarketSubscriptions extends SubscriptionConfig {
  universe: string;
  total: number;
  realtime: number;
  protected: number;
  items: {
    symbol: string;
    book: NonNullable<Snapshot["bookSource"]>;
    reasons: string[];
    trade: boolean;
    mark: boolean;
  }[];
  traffic: TrafficStats & {
    since: number;
    sources: (TrafficStats & { source: string })[];
    restRequests?: { book: number; history: number; other: number };
  };
}

export interface AppConfig {
  /** GET 返回的原始 ETag。保存时随草稿提交，不随后台轮询更新。 */
  settingsETag?: string;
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
  accountRevision?: string;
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
  leftBarsAgo?: number;
  rightBarsAgo?: number;
}

export interface Condition {
  expr?: string;
  all?: Condition[];
  any?: Condition[];
  not?: Condition;
  atom?: AtomCond;
}

export interface EntryStage {
  name?: string;
  withinBars: number;
  when?: Condition;
  whenExpr?: string;
}

export interface RuleTrigger {
  type: "trade" | "mark" | "barClose" | "timer" | "fill" | "position" | "funding" | "external";
  timeframe?: string;
  everySec?: number;
  model?: string;
  edge?: "level" | "rising";
}

export interface SignalTrigger extends RuleTrigger {
  profitOnly?: boolean;
}

export interface EntryRule {
  id: string;
  trigger?: RuleTrigger;
  name: string;
  side: string; // LONG | SHORT
  priority: number;
  when?: Condition;
  whenExpr?: string;
  confirm?: Condition;
  confirmExpr?: string;
  confirmWithinBars?: number;
  confirmClock?: "bar" | "event";
  stages?: EntryStage[];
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
  holdBars?: number;
  permanent?: boolean;
  firstSide?: "LONG" | "SHORT";
  entrySide?: "NONE" | "LONG" | "SHORT" | "AUTO" | string;
}

export interface WorkflowRoute {
  ruleId: string;
  from: string[];
  to: string;
}

export interface WorkflowMove {
  from: string;
  action: "move" | "close";
  to?: string;
  when?: Condition;
  whenExpr?: string;
}

export interface StrategyWorkflow {
  states: string[];
  initial: string;
  onExit?: string;
  routes: WorkflowRoute[];
  moves?: WorkflowMove[];
}

export interface PriceRule {
  mode: string; // percent | atr
  value: number;
}

export interface StrategySource {
  symbol?: string;
  timeframe?: string;
  expr: string;
}

export interface StrategyRanking {
  symbols?: string[];
  timeframe?: string;
  expr: string;
  order?: "asc" | "desc";
  minMembers?: number;
}

export interface StrategyDef {
  id: string;
  name: string;
  version: number;
  switchRevision?: number;
  description?: string;
  enabled: boolean;
  timeframe: string;
  scope: { type: string; symbols?: string[] };
  activation?: ActivationConfig;
  workflow?: StrategyWorkflow;
  params?: Record<string, number>;
  variables?: Record<string, string>;
  sources?: Record<string, StrategySource>;
  rankings?: Record<string, StrategyRanking>;
  entryRules: EntryRule[];
  exits: {
    intrabar?: boolean;
    takeProfit?: PriceRule;
    stopLoss?: PriceRule;
    trailing?: { activationPct: number; retracePct: number };
    timeStop?: { bars: number };
    trigger?: SignalTrigger;
    onSignal?: Condition;
    onSignalExpr?: string;
    scaleOut?: { atPct: number; fraction: number }[];
  };
  position: {
    sizing: { mode: string; value: number; riskBufferPct?: number };
    allowPyramid?: boolean;
    scaleIn?: { atPct: number; fraction: number }[];
    reverseOnOpposite?: boolean;
  };
  filters?: { minQuoteVolume24h?: number; excludeSymbols?: string[] };
  createdAt?: string;
  updatedAt?: string;
}

export interface ModelScope {
  strategyId: string;
  version: number;
  model: string;
  universe: string;
  symbol: string;
}

export interface ModelGrant extends ModelScope {
  id: string;
  createdAt: number;
  expiresAt: number;
  lastAt?: number;
  values?: Record<string, number>;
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
  exprNames?: string[];
  liveOnly?: boolean;
}

export interface BtTrade {
  strategyId?: string;
  fundingUsdt?: number;
  entrySignalTimeMs?: number;
  entryTimeMs?: number;
  exitSignalTimeMs?: number;
  exitTimeMs?: number;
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
  stage?: number;
  stageCount?: number;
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
  permanent?: boolean;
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

export interface RankingSnapshot {
  name: string;
  timeframe: string;
  closedAt: number;
  order: string;
  rows: { symbol: string; rank: number; score: number }[];
  missing?: string[];
  excluded?: string[];
  error?: string;
}

export interface MarketSnapshot {
  asOf: number;
  sources: {
    name: string;
    symbol: string;
    timeframe: string;
    closedAt: number;
    value?: number | boolean;
    error?: string;
  }[];
  rankings: RankingSnapshot[];
}

export interface ReplayExecution {
  participationPct?: number;
  margin?: { leverage: number; maintenancePct: number; liquidationFeePct?: number };
  orderBooks?: { symbol: string; timeMs: number; bids: BookLevel[]; asks: BookLevel[] }[];
  maxBookAgeMs?: number;
  funding?: { symbol: string; timeMs: number; ratePct: number; markPrice: number }[];
}
interface BookLevel { price: number; qty: number }
export interface WorkflowTraceItem {
  timeMs: number;
  symbol: string;
  strategyId: string;
  from: string;
  to: string;
  action: "activate" | "move" | "entry" | "exit";
  side?: "LONG" | "SHORT";
  ruleId?: string;
}

export interface ExecutionReport {
  workflowTrace?: WorkflowTraceItem[];
  workflowTraceOmitted?: number;
  totalFundingUsdt?: number;
  liquidations?: number;
  partialFills?: number;
  unfilledOrders?: number;
}
export interface BacktestResult extends ExecutionReport {
  unclosedPositions?: number;
  warnings?: string[];
  marketSnapshot?: MarketSnapshot;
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

export type PortfolioAllocation = "equal" | "strategy" | "weights";
export type MembershipMode = "fixed" | "recorded" | "inline" | "rebuild";

export interface MembershipCoverage {
  universe: string;
  enabled: boolean;
  available: boolean;
  firstAt: number;
  lastAt: number;
}

export interface PoolSnapshot {
  at: number;
  until?: number;
  symbols: string[];
  excluded?: string[];
  unknown?: boolean;
}

export interface PortfolioRequest {
  execution?: ReplayExecution;
  additionalStrategies?: StrategyDef[];
  universe: string;
  eventReplay?: EventReplay;
  strategy: StrategyDef;
  startTime?: number;
  endTime?: number;
  capital: number;
  feeRate: number;
  slippageBps: number;
  portfolio: {
    symbols?: string[];
    allocation: PortfolioAllocation;
    weights?: Record<string, number>;
    maxPositions: number;
    maxPositionPct: number;
    reservePct: number;
  };
  membership: {
    mode: MembershipMode;
    snapshots?: PoolSnapshot[];
    candidates?: string[];
  };
}

export interface ReplayEvent {
  type: Exclude<RuleTrigger["type"], "barClose">;
  symbol: string;
  timeMs: number;
  price: number;
  volume?: number;
  value?: number;
  model?: string;
  features?: Record<string, number>;
  id?: string;
  sequence?: number;
}

export type EventReplay = { mode: "sampled" } | { mode: "events"; events: ReplayEvent[] };

export interface PortfolioResult extends ExecutionReport {
  strategyIds?: string[];
  strategyId: string;
  interval: string;
  symbols: string[];
  portfolio: Partial<PortfolioRequest["portfolio"]>;
  bars: number;
  startTime: number;
  endTime: number;
  initialCapital: number;
  finalEquity: number;
  openAtEnd: boolean;
  unclosedPositions: number;
  metrics: BtMetrics;
  warnings?: string[];
  membershipMode: MembershipMode;
  membership: PoolSnapshot[];
  unknownBars: number;
  peakPositions: number;
  totalFeesUsdt: number;
  trades: (BtTrade & { symbol: string })[];
  equityCurve: { time: number; equity: number; cash: number; invested: number; positions: number }[];
  contributions: {
    strategyId?: string;
    fundingUsdt?: number;
    symbol: string;
    pnlUsdt: number;
    feesUsdt: number;
    tradeCount: number;
    entries: number;
    skipped: number;
    peakNotionalUsdt: number;
    unrealizedUsdt?: number;
  }[];
  allocations: {
    strategyId?: string;
    kind?: string;
    time: number;
    symbol: string;
    side: string;
    requestedUsdt: number;
    allocatedUsdt: number;
    reason?: string;
  }[];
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
  permanentActive?: boolean;
  firstFilled?: boolean;
  workflowState?: string;
  triggerPrice: number;
  currentPrice: number;
  changeFromActPct: number;
  positionSide?: string;
  positionPnlPct?: number;
  reason?: string;
}

export interface TradeRecord {
  entryNotionalUsdt?: number;
  universe?: string;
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
  excursionSource?: "tracked" | "klines" | "endpoints";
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
