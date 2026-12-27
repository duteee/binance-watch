import type { AtomCond, StrategyDef } from "./types";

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

export function hotPoolMaStrategy(): StrategyDef {
  const id = "hotpool-ma-" + Date.now().toString(36);
  return {
    id,
    name: "小盘异动 5m 双均线反手",
    version: 1,
    description: "日常横盘票休眠过滤；仅突然拉升/暴跌或高振幅才激活进入活跃目标池 48 根 5m（4小时），期内按 MA5/MA10 金叉做多、死叉平多反手做空循环。",
    enabled: false,
    timeframe: "5m",
    scope: { type: "universe" },
    activation: {
      holdBars: 48,
      when: {
        any: [
          { atom: { indicator: "volatility", params: { window: 12 }, op: "ge", value: { const: 5 } } },
          { atom: { indicator: "changePct", params: { window: 1 }, op: "ge", value: { const: 3 } } },
          { atom: { indicator: "changePct", params: { window: 1 }, op: "le", value: { const: -3 } } },
        ],
      },
    },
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
