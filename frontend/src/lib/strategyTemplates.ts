import type { ActivationConfig, AtomCond, Condition, StrategyDef } from "./types";

export function defaultAtom(): AtomCond {
  return { indicator: "close", params: {}, op: "ge", value: { const: 0 } };
}

export function templateStrategy(): StrategyDef {
  const id = "my-strategy-" + Date.now().toString(36);
  return {
    id, name: "新策略", version: 1, description: "", enabled: false, timeframe: "1m",
    scope: { type: "universe" },
    params: {},
    entryRules: [{
      id: "rule-1", name: "入场1", side: "LONG", priority: 10, cooldownMin: 10,
      when: { atom: defaultAtom() },
    }],
    exits: {
      takeProfit: { mode: "percent", value: 5 },
      stopLoss: { mode: "percent", value: 2 },
    },
    position: { sizing: { mode: "fixedUsdt", value: 2000 }, allowPyramid: false, reverseOnOpposite: false },
    filters: {},
  };
}

export function linkedStrategy(): StrategyDef {
  return {
    ...templateStrategy(),
    id: "linked-" + Date.now().toString(36),
    name: "多周期联动 · 小时强度排名",
    description: "BTC 的 1 小时线与当前标的的 15 分钟线均收阳，标的小时涨幅在 BTC、ETH、SOL 中排前两名，且 5 分钟线收阳时触发。",
    timeframe: "5m",
    scope: { type: "symbol", symbols: ["ETHUSDT", "BTCUSDT", "SOLUSDT"] },
    params: { top: 2 },
    sources: {
      btcUp: { symbol: "BTCUSDT", timeframe: "1h", expr: "close > open" },
      localStrong: { timeframe: "15m", expr: "close > open" },
    },
    rankings: {
      strengthRank: { symbols: ["BTCUSDT", "ETHUSDT", "SOLUSDT"], timeframe: "1h", expr: "changePct(1)", order: "desc" },
    },
    entryRules: [{
      id: "leaders", name: "联动走强", side: "LONG", priority: 10, cooldownMin: 10,
      whenExpr: "btcUp && localStrong && strengthRank <= $top && close > open",
    }],
  };
}

export function stagedStrategy(): StrategyDef {
  return {
    ...templateStrategy(),
    id: "staged-" + Date.now().toString(36),
    name: "放量突破 · 回踩确认",
    description: "5 分钟线放量突破前 20 根高点，等待回踩快线，再收回快线。示例用于演示条件组合与逐步确认。",
    timeframe: "5m",
    params: { fast: 10, slow: 20, ratio: 1.5 },
    variables: {
      fastLine: "ma($fast)",
      upTrend: "fastLine > ma($slow)",
      strongVolume: "volumeRatio($slow) >= $ratio",
    },
    entryRules: [{
      id: "breakout", name: "突破后回踩", side: "LONG", priority: 10, cooldownMin: 10,
      when: { all: [
        { expr: "idx >= max($fast, $slow) && upTrend && strongVolume" },
        { atom: { indicator: "close", op: "gt", rightBarsAgo: 1,
          value: { indicator: { indicator: "highest", params: { window: "$slow" } } } } },
      ] },
      stages: [
        { name: "回踩快线", withinBars: 6, whenExpr: "low <= fastLine" },
        { name: "重新站稳", withinBars: 3, whenExpr: "upTrend && close > fastLine" },
      ],
    }],
    exits: {
      stopLoss: { mode: "percent", value: 2 },
      scaleOut: [{ atPct: 3, fraction: 0.5 }],
      onSignalExpr: "(scaledOut(1) && close < fastLine) || (barsHeld >= 12 && pnlPct < 0)",
    },
  };
}

export function activationThreshold(long: boolean): Condition {
  return { atom: { indicator: "changePct", params: { window: 1 }, op: long ? "ge" : "le", value: { const: long ? 3 : -3 } } };
}

export function defaultActivation(): ActivationConfig {
  return {
    holdBars: 48,
    entrySide: "NONE",
    when: { any: [
      { atom: { indicator: "volatility", params: { window: 12 }, op: "ge", value: { const: 5 } } },
      activationThreshold(true), activationThreshold(false),
    ] },
  };
}

export function hotPoolMaStrategy(): StrategyDef {
  const id = "hotpool-ma-" + Date.now().toString(36);
  return {
    id,
    name: "小盘异动 5m 双均线反手",
    version: 1,
    description: "异动后保持活跃 48 根 5 分钟 K 线（4 小时）。活跃期内按 MA5/MA10 金叉做多、死叉做空。过期后反向规则只平仓。",
    enabled: false,
    timeframe: "5m",
    scope: { type: "universe" },
    activation: defaultActivation(),
    params: {},
    entryRules: [
      {
        id: "ma-golden-cross",
        name: "MA5上穿MA10做多",
        side: "LONG",
        priority: 10,
        cooldownMin: 0,
        when: {
          atom: {
            indicator: "ma", params: { period: 5 }, op: "crossUp",
            value: { indicator: { indicator: "ma", params: { period: 10 } } },
          },
        },
      },
      {
        id: "ma-death-cross",
        name: "MA5下穿MA10做空",
        side: "SHORT",
        priority: 10,
        cooldownMin: 0,
        when: {
          atom: {
            indicator: "ma", params: { period: 5 }, op: "crossDown",
            value: { indicator: { indicator: "ma", params: { period: 10 } } },
          },
        },
      },
    ],
    exits: {
      stopLoss: { mode: "percent", value: 3 },
      trailing: { activationPct: 4, retracePct: 2 },
    },
    position: { sizing: { mode: "fixedUsdt", value: 1000 }, allowPyramid: false, reverseOnOpposite: true },
    filters: {},
  };
}
