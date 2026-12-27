import { useLogStore } from "./logStore.ts";
import type { LogEntry, LogLevel } from "./types";

/**
 * 前端日志捕获：与后端 slog 同一契约（level/source/msg/fields），让系统日志抽屉里
 * 前后端日志同屏可审。捕获范围刻意收窄防噪音：
 * - window "error" 与 unhandledrejection（全局未捕获异常）：ERROR
 * - console.error / console.warn：透传原输出的同时镜像一份进缓冲
 * - 其余级别走显式 clientLog()（目前仅系统日志 UI 自身的打开失败等）
 * console.log/info 不镜像，避免把业务噪声灌爆缓冲。
 */

let counter = 0;
let installed = false;
let capturing = false;

function stringifyArg(v: unknown): string {
  if (v instanceof Error) return v.stack ?? v.message;
  if (typeof v === "string") return v;
  try {
    const s = JSON.stringify(v);
    return (s ?? String(v)).slice(0, 600);
  } catch {
    return String(v);
  }
}

export function clientLog(level: LogLevel, source: string, msg: string, fields?: Record<string, unknown>): void {
  if (capturing) return;
  capturing = true;
  try {
    counter += 1;
    const entry: LogEntry = {
      id: "f" + counter + "-" + Date.now(),
      ts: new Date().toISOString(),
      level,
      source,
      msg: String(msg).slice(0, 2000),
      fields,
      origin: "frontend"
    };
    useLogStore.getState().add(entry);
  } catch {
    /* 日志系统自身故障绝不反噬业务 */
  } finally {
    capturing = false;
  }
}

export const logDebug = (source: string, msg: string, fields?: Record<string, unknown>) => clientLog("DEBUG", source, msg, fields);
export const logInfo = (source: string, msg: string, fields?: Record<string, unknown>) => clientLog("INFO", source, msg, fields);
export const logWarn = (source: string, msg: string, fields?: Record<string, unknown>) => clientLog("WARN", source, msg, fields);
export const logError = (source: string, msg: string, fields?: Record<string, unknown>) => clientLog("ERROR", source, msg, fields);

export function installClientLogCapture(): void {
  if (installed || typeof window === "undefined") return;
  installed = true;

  window.addEventListener("error", (e) => {
    clientLog("ERROR", "window", e.message || "window error", {
      file: e.filename || undefined,
      line: e.lineno || undefined,
      col: e.colno || undefined,
      stack: e.error instanceof Error ? (e.error.stack ?? e.error.message) : undefined
    });
  });
  window.addEventListener("unhandledrejection", (e) => {
    clientLog("ERROR", "promise", "unhandled promise rejection", { reason: stringifyArg(e.reason) });
  });

  const origError = console.error.bind(console);
  const origWarn = console.warn.bind(console);
  console.error = (...args: unknown[]) => {
    captureConsole("ERROR", args);
    origError(...args);
  };
  console.warn = (...args: unknown[]) => {
    captureConsole("WARN", args);
    origWarn(...args);
  };
}

function captureConsole(level: LogLevel, args: unknown[]): void {
  if (capturing) return;
  const first = args[0];
  let msg = args.length > 0 ? stringifyArg(first) : "";
  const rest = args.slice(1);
  // 浏览器 console 惯例：首个字符串里的 %s/%d/%o 等占位符依次吃掉后续参数，
  // 必须在这里格式化，否则 React 的 "Encountered two children with the same key, %s"
  // 这类警告在抽屉里只剩模板、看不到实际 key 值（曾经踩过这个坑）。
  if (typeof first === "string" && rest.length > 0) {
    let ai = 0;
    msg = first.replace(/%[sdifoOc%]/g, (m) => {
      if (m === "%%") return "%";
      if (m === "%c") { ai += 1; return ""; }
      if (ai >= rest.length) return m;
      const v = rest[ai];
      ai += 1;
      if (m === "%d" || m === "%i") return String(Math.trunc(Number(v)));
      if (m === "%f") return String(Number(v));
      return stringifyArg(v);
    });
    const tail = rest.slice(ai).map(stringifyArg);
    if (tail.length > 0) msg = msg + " " + tail.join(" ");
    clientLog(level, "console", msg || "(empty)", undefined);
    return;
  }
  clientLog(level, "console", msg || "(empty console." + level.toLowerCase() + ")", rest.length > 0 ? { args: rest.map(stringifyArg) } : undefined);
}
