import type { EventReplay, ReplayEvent, ReplayExecution, StrategyDef } from "./types";
import { modelIdentifier, triggerLabels, triggers } from "./eventRules.ts";
import { validSymbol } from "./strategyMarket.ts";
import { TF_SECONDS } from "./timeframes.ts";

export function needsReplay(draft: StrategyDef) {
  return triggers(draft).some(t => t.type !== "barClose");
}

export function canSample(draft: StrategyDef) {
  return draft.timeframe === "1m" && triggers(draft).every(t => t.type === "barClose" || t.type === "trade" ||
    t.type === "timer" && !!t.everySec && t.everySec % 60 === 0);
}

export function selectedReplay(draft: StrategyDef, replay?: EventReplay) {
  if (!needsReplay(draft)) return undefined;
  if (!replay) throw new Error("请导入事件文件或选择可用的近似回放方式");
  if (replay.mode === "sampled" && !canSample(draft)) throw new Error("当前策略需要导入事件文件");
  return replay;
}

export function eventRange(replay: EventReplay, timeframe: string, tailBars = 0) {
  if (replay.mode !== "events") return;
  const width = TF_SECONDS[timeframe];
  const origin = timeframe === "1w" ? 4 * 86400 : 0;
  const start = (ms: number) => origin + Math.floor((ms / 1000 - origin) / width) * width;
  const startTime = start(replay.events[0].timeMs);
  const endTime = start(replay.events[replay.events.length - 1].timeMs);
  return { startTime, endTime: Math.max(endTime + tailBars * width, startTime + width) };
}

const fields = new Set(["type", "symbol", "timeMs", "price", "volume", "value", "model", "features", "id", "sequence"]);
// JSON.parse silently retains the last of two equal keys. Inspect only
// object boundaries and key tokens after syntax validation, including escapes.
export function assertUniqueFields(raw: string) {
  const stack: Set<string>[] = [];
  for (const [token] of raw.matchAll(/"(?:[^"\\]|\\.)*"\s*:?|[{}]/g)) {
    if (token === "{") stack.push(new Set());
    else if (token === "}") stack.pop();
    else if (token.endsWith(":")) {
      const key = JSON.parse(token.slice(0, -1));
      const fields = stack[stack.length - 1];
      if (fields.has(key)) throw new Error("JSON 存在重复字段 " + key);
      fields.add(key);
    }
  }
}

export function parseExecutionHistory(raw: string): Pick<ReplayExecution, "orderBooks" | "funding" | "maxBookAgeMs"> {
  const data = JSON.parse(raw);
  assertUniqueFields(raw);
  if (!data || Object.keys(data).some(k => !["orderBooks", "funding", "maxBookAgeMs"].includes(k)) ||
      [data.orderBooks, data.funding].some(v => v !== undefined && !Array.isArray(v))) {
    throw new Error("仅支持 orderBooks、funding 数组和 maxBookAgeMs，模拟参数请在页面设置");
  }
  const count = (data.orderBooks?.length ?? 0) + (data.funding?.length ?? 0);
  if (!count || count > 250000) throw new Error("请导入 1 至 250,000 条盘口快照或资金费记录");
  return data;
}

export function parseReplay(raw: string): EventReplay {
  let rows: unknown;
  try {
    const text = raw.trim();
    rows = text.startsWith("[") ? JSON.parse(text) : text.split(/\r?\n/).filter(line => line.trim()).map(line => JSON.parse(line));
  } catch {
    throw new Error("请使用 JSON 数组或每行一条事件的 NDJSON 文件");
  }
  if (!Array.isArray(rows) || !rows.length || rows.length > 250000) throw new Error("请导入 1 至 250,000 条事件");
  assertUniqueFields(raw);
  const encoder = new TextEncoder();
  let previous = 0;
  const events = rows.map((r, i): ReplayEvent => {
    const label = "第 " + (i + 1) + " 条事件";
    if (!r || typeof r !== "object" || Object.keys(r).some(k => !fields.has(k)) ||
      typeof r.type !== "string" || !Object.hasOwn(triggerLabels, r.type) || r.type === "barClose" || !validSymbol(r.symbol)) {
      throw new Error(label + "的字段、事件类型或标的无效，收盘事件由 K 线生成");
    }
    if (!Number.isSafeInteger(r.timeMs) || r.timeMs < 1e12 || r.timeMs >= 253402300800000 || r.timeMs < previous) {
      throw new Error(label + "请按时间顺序填写 Unix 毫秒时间戳");
    }
    if (!Number.isFinite(r.price) || r.price <= 0 || r.volume !== undefined && !(Number.isFinite(r.volume) && r.volume >= 0) ||
      r.value !== undefined && !Number.isFinite(r.value) || r.sequence !== undefined && !(Number.isSafeInteger(r.sequence) && r.sequence >= 0) ||
      r.id !== undefined && (typeof r.id !== "string" || encoder.encode(r.id).length > 256)) throw new Error(label + "的价格、成交量、事件值、序号或编号无效");
    if (["fill", "position", "funding"].includes(r.type)) {
      if (r.value === undefined || r.type === "fill" && r.value <= 0 || r.type === "position" && r.value < 0) {
        throw new Error(label + "请填写有效的事件数值 value");
      }
    } else if (r.value !== undefined) {
      throw new Error(label + "仅成交回报、持仓变动和资金费率可填写 value，逐笔成交量请填写 volume");
    }
    if (r.type === "external") {
      if (typeof r.model !== "string" || !modelIdentifier.test(r.model) || !r.features || typeof r.features !== "object" ||
        Array.isArray(r.features) || !Object.keys(r.features).length || Object.keys(r.features).length > 32 ||
        Object.entries(r.features).some(([k, v]) => !modelIdentifier.test(k) || !Number.isFinite(v))) {
        throw new Error(label + "请填写有效模型名与 1 至 32 个数值特征");
      }
    } else if (r.model !== undefined || r.features !== undefined) throw new Error(label + "仅外部模型事件能携带模型字段");
    previous = r.timeMs;
    return { ...r, symbol: r.symbol.toUpperCase() };
  });
  return { mode: "events", events };
}
