// tickSize 的小数位数（0.05→2、0.0001→4、1e-08→8、整数步→0），非法 tick 返回 -1。
export function tickDecimals(tickSize?: number): number {
  if (!tickSize || !isFinite(tickSize) || tickSize <= 0) return -1;
  const s = String(tickSize);
  const eIdx = s.indexOf("e");
  if (eIdx >= 0) {
    const exp = parseInt(s.slice(eIdx + 1), 10);
    const mant = s.slice(0, eIdx);
    const dot = mant.indexOf(".");
    const fracDigits = dot >= 0 ? mant.slice(dot + 1).replace(/0+$/, "").length : 0;
    const dec = -(exp) + fracDigits;
    return Math.max(0, Math.min(12, dec));
  }
  const dot = s.indexOf(".");
  if (dot < 0) return 0;
  return Math.min(12, s.slice(dot + 1).replace(/0+$/, "").length || 0);
}

// 按交易对真实 tick 精度格式化价格；无 tick 信息时回退 fmtPrice 的量级规则。
export function fmtPriceTick(v: number, tickSize?: number): string {
  const dec = tickDecimals(tickSize);
  if (dec < 0 || !isFinite(v) || v === 0) return fmtPrice(v);
  return v.toLocaleString("en-US", { minimumFractionDigits: dec, maximumFractionDigits: dec });
}

export function fmtPrice(v: number): string {
  if (!isFinite(v) || v === 0) return "-";
  if (v >= 1000) return v.toLocaleString("en-US", { maximumFractionDigits: 2 });
  if (v >= 1) return v.toFixed(4);
  if (v >= 0.01) return v.toFixed(5);
  return v.toPrecision(4);
}

export function fmtPct(v: number): string {
  const sign = v > 0 ? "+" : "";
  return sign + v.toFixed(2) + "%";
}

export function fmtUsdt(v: number): string {
  const sign = v > 0 ? "+" : "";
  return sign + v.toLocaleString("en-US", { maximumFractionDigits: 2 });
}

export function fmtVol(v: number): string {
  if (v >= 1e9) return (v / 1e9).toFixed(2) + "B";
  if (v >= 1e6) return (v / 1e6).toFixed(2) + "M";
  if (v >= 1e3) return (v / 1e3).toFixed(1) + "K";
  return v.toFixed(0);
}

export function fmtTime(iso: string): string {
  return fmtTaipeiTime(new Date(iso).getTime() / 1000, true);
}

// 台湾习惯的时间显示：固定 Asia/Taipei 时区（UTC+8、无夏令时），与使用者浏览器时区无关；
// 日期用斜杠（2026/12/11）、时间为 24 小时制（21:17），月/日刻度为 12/11、跨月为 2026/12、跨年为 2026年。
// 用 formatToParts 手工拼装，避免不同浏览器 Intl 对 zh-TW 标点的差异（如输出横杠或「年/月」字面）。
const taipeiPartsFmt = new Intl.DateTimeFormat("zh-TW", {
  timeZone: "Asia/Taipei",
  year: "numeric",
  month: "2-digit",
  day: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hourCycle: "h23"
});

function taipeiParts(tsSec: number): Record<string, string> {
  const out: Record<string, string> = {};
  for (const p of taipeiPartsFmt.formatToParts(new Date(tsSec * 1000))) out[p.type] = p.value;
  return out;
}

/** 24 小时制时间 HH:mm（withSeconds 时 HH:mm:ss），Asia/Taipei。 */
export function fmtTaipeiTime(tsSec: number, withSeconds = false): string {
  const p = taipeiParts(tsSec);
  return withSeconds ? `${p.hour}:${p.minute}:${p.second}` : `${p.hour}:${p.minute}`;
}

/** 斜杠日期 YYYY/MM/DD，Asia/Taipei。 */
export function fmtTaipeiDate(tsSec: number): string {
  const p = taipeiParts(tsSec);
  return `${p.year}/${p.month}/${p.day}`;
}

/** X 轴刻度：year→2026年、month→2026/12、day→12/11、time→21:17、timeSec→21:17:05，Asia/Taipei。 */
export function fmtTaipeiTick(tsSec: number, kind: "year" | "month" | "day" | "time" | "timeSec"): string {
  const p = taipeiParts(tsSec);
  switch (kind) {
    case "year": return `${p.year}年`;
    case "month": return `${p.year}/${p.month}`;
    case "day": return `${p.month}/${p.day}`;
    case "timeSec": return `${p.hour}:${p.minute}:${p.second}`;
    default: return `${p.hour}:${p.minute}`;
  }
}

/** 完整时间 YYYY/MM/DD HH:mm（dateOnly 时只显示日期，如日线图），Asia/Taipei。 */
export function fmtTaipeiFull(tsSec: number, dateOnly = false): string {
  const d = fmtTaipeiDate(tsSec);
  return dateOnly ? d : `${d} ${fmtTaipeiTime(tsSec)}`;
}

export function fmtSymbol(s: string): string {
  if (s.includes("USDT")) return s.replace("USDT", "/USDT");
  if (s.includes("_")) return s.replace("_", "/");
  return s;
}

export function fmtBase(s: string): string {
  if (s.endsWith("USDT")) return s.slice(0, -4);
  if (s.includes("_")) return s.split("_")[0];
  const dash = s.indexOf("-");
  return dash > 0 ? s.slice(0, dash) : s;
}
