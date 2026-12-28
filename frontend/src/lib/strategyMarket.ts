import type { RankingSnapshot, StrategyDef } from "./types";
import { strategyIntervals } from "./timeframes.ts";

export const MAX_MARKET_ALIASES = 32;
export const MAX_RANK_SYMBOLS = 128;

export function validSymbol(symbol: string) {
  return typeof symbol === "string" && /^[\p{L}\p{Nd}_.+-]+$/u.test(symbol)
    && new TextEncoder().encode(symbol.toUpperCase()).length <= 64;
}

// Used before opening imported JSON as well as before compilation. The compiler
// owns the indicator catalog, reserved names and expression types.
export function marketError(draft: StrategyDef): string {
  const used = new Set([...Object.keys(draft.params ?? {}), ...Object.keys(draft.variables ?? {})]);
  let count = 0;
  for (const group of ["sources", "rankings"] as const) {
    const fields = draft[group];
    if (fields === undefined) continue;
    if (!fields || typeof fields !== "object" || Array.isArray(fields)) return group + " 需要按名称填写配置对象";
    count += Object.keys(fields).length;
    if (count > MAX_MARKET_ALIASES) return group + " 行情和排名合计最多 " + MAX_MARKET_ALIASES + " 项";
    for (const [name, value] of Object.entries(fields)) {
      const path = group + "." + name;
      if (!/^[\p{L}_][\p{L}\p{Nd}_]*$/u.test(name) || new TextEncoder().encode(name).length > 64) {
        return path + " 名称限 64 字节，请使用字母、数字或下划线，首位不能是数字";
      }
      if (used.has(name)) return path + " 名称与参数、公式、行情或排名重复";
      used.add(name);
      if (typeof value?.expr !== "string" || !value.expr.trim()) return path + ".expr 请填写表达式";
      if (group === "sources" && Object.hasOwn(value, "symbols")) return path + " 单个交易对请使用 symbol";
      if (group === "rankings" && Object.hasOwn(value, "symbol")) return path + " 比较标的请使用 symbols 数组";
      const allowed = group === "rankings" ? ["expr", "timeframe", "symbols", "order", "minMembers"] : ["expr", "timeframe", "symbol"];
      const extra = Object.keys(value).find((key) => !allowed.includes(key));
      if (extra !== undefined) return path + "." + extra + " 是无法识别的字段";
      if (value.timeframe !== undefined && value.timeframe !== "" && !strategyIntervals.includes(value.timeframe)) {
        return path + ".timeframe 请使用有效周期";
      }
    }
  }
  for (const [name, { symbol }] of Object.entries(draft.sources ?? {})) {
    if (symbol !== undefined && symbol !== "" && !validSymbol(symbol)) {
      return "sources." + name + ".symbol 请填写单个交易对，留空表示当前标的";
    }
  }
  for (const [name, { symbols, order, minMembers }] of Object.entries(draft.rankings ?? {})) {
    const path = "rankings." + name;
    if (symbols !== undefined && (!Array.isArray(symbols) || !symbols.every(validSymbol))) {
      return path + ".symbols 比较标的应为交易对数组";
    }
    const inherited = !symbols?.length && draft.scope?.type === "symbol";
    const members = inherited ? draft.scope.symbols : symbols;
    if (members && (!Array.isArray(members) || !members.every(validSymbol))) return path + " 指定作用域的标的格式无效";
    const size = new Set(members?.map((s) => s.toUpperCase())).size;
    if (members && size !== members.length) return path + (inherited ? " 指定作用域的标的不能重复" : ".symbols 比较标的不能重复");
    if (!inherited && size > MAX_RANK_SYMBOLS) return path + ".symbols 最多指定 " + MAX_RANK_SYMBOLS + " 个比较标的";
    if (order !== undefined && order !== "asc" && order !== "desc") return path + ".order 请选择升序或降序";
    if (minMembers !== undefined) {
      if (!Number.isSafeInteger(minMembers) || minMembers < 0) return path + ".minMembers 最少有效数须为非负整数";
      if (size && minMembers > size) return path + ".minMembers 最少有效数超过指定标的数";
    }
  }
  return "";
}

// Only display ranks assigned by the engine. A failed group may still contain
// partial scores, which cannot be presented as an ordering.
export function rankedRows(group: RankingSnapshot) {
  if (group.error || !group.rows?.length) return [];
  const rows = [...group.rows].sort((a, b) => a.rank - b.rank);
  return rows.every(({ rank, score }, i) => rank === i + 1 && Number.isFinite(score)) ? rows : [];
}
