import { useEffect, useMemo, useRef, useState } from "react";
import { Download, Pause, Play, Search, Terminal, Trash2, X } from "lucide-react";
import { api } from "../lib/api";
import { useLogStore } from "../lib/logStore";
import type { LogEntry } from "../lib/types";
import { Tooltip } from "./ui/tooltip";
import { cn } from "../lib/utils";

/**
 * 系统日志审查抽屉（工业级 review 界面，前后端日志同屏）：
 * - 级别过滤（带计数）、来源、来源端（后端/前端）、关键字搜索、展开字段详情；
 * - 实时 tail（跟随滚动）、暂停滚动（缓冲继续增长不丢）、导出筛选结果 JSON、清空本地缓冲；
 * - 打开时 REST /api/logs 回填历史，增量走 WS "log" 事件；Esc/点背景关闭。
 */
type LevelFilter = "ALL" | "DEBUG" | "INFO" | "WARN" | "ERROR";
const LEVEL_FILTERS: LevelFilter[] = ["ALL", "DEBUG", "INFO", "WARN", "ERROR"];
const LEVEL_BADGE: Record<string, string> = {
  DEBUG: "bg-panel2 text-faint border border-line2",
  INFO: "bg-info/15 text-info border border-info/40",
  WARN: "bg-warn/15 text-warn border border-warn/50",
  ERROR: "bg-danger/15 text-danger border border-danger/50"
};

function fmtLogClock(ts: string): string {
  const d = new Date(ts);
  if (isNaN(d.getTime())) return "--:--:--";
  const base = new Intl.DateTimeFormat("en-GB", {
    timeZone: "Asia/Taipei", hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false
  }).format(d);
  return base + "." + String(d.getMilliseconds()).padStart(3, "0");
}

function IconBtn({ label, onClick, children }: { label: string; onClick: () => void; children: React.ReactNode }) {
  return (
    <Tooltip placement="bottom" label={label}>
      <button
        type="button"
        aria-label={label}
        onClick={onClick}
        className="flex h-6 w-6 items-center justify-center border border-line2 text-muted hover:bg-panel2 hover:text-body cursor-pointer"
      >
        {children}
      </button>
    </Tooltip>
  );
}

export default function SystemLogDrawer({ open, onClose }: { open: boolean; onClose: () => void }) {
  const entries = useLogStore((s) => s.entries);
  const hydrateBackend = useLogStore((s) => s.hydrateBackend);
  const clearLogs = useLogStore((s) => s.clear);
  const [level, setLevel] = useState<LevelFilter>("ALL");
  const [source, setSource] = useState("");
  const [origin, setOrigin] = useState("all");
  const [q, setQ] = useState("");
  const [paused, setPaused] = useState(false);
  const [frozen, setFrozen] = useState<LogEntry[] | null>(null);
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const listRef = useRef<HTMLDivElement>(null);

  // 打开时回填后端历史缓冲（WS 实时增量另走 logStore.addBackend）
  useEffect(() => {
    if (!open) return;
    api.logs(500).then(hydrateBackend).catch(() => {
      /* 失败已由 api 层统一上报为 http WARN，这里不重复记 */
    });
  }, [open, hydrateBackend]);

  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape") onClose(); };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [open, onClose]);

  const visible = paused && frozen ? frozen : entries;

  const counts = useMemo(() => {
    const c: Record<string, number> = { ALL: visible.length, DEBUG: 0, INFO: 0, WARN: 0, ERROR: 0 };
    for (const e of visible) {
      if (e.level in c && e.level !== "ALL") c[e.level] += 1;
    }
    return c;
  }, [visible]);

  const sources = useMemo(() => {
    const set = new Set<string>();
    for (const e of visible) set.add(e.source);
    return [...set].sort();
  }, [visible]);

  const filtered = useMemo(() => {
    const needle = q.trim().toLowerCase();
    return visible.filter((e) => {
      if (level !== "ALL" && e.level !== level) return false;
      if (source && e.source !== source) return false;
      if (origin !== "all" && e.origin !== origin) return false;
      if (needle) {
        const hay = (e.msg + " " + e.source + " " + (e.loc ?? "") + " " + JSON.stringify(e.fields ?? "")).toLowerCase();
        if (!hay.includes(needle)) return false;
      }
      return true;
    });
  }, [visible, level, source, origin, q]);

  // tail 跟随：未暂停时新条目到来滚到底部
  useEffect(() => {
    if (open && !paused && listRef.current) {
      listRef.current.scrollTop = listRef.current.scrollHeight;
    }
  }, [open, paused, filtered.length]);

  if (!open) return null;

  const togglePause = () => {
    if (!paused) {
      setFrozen([...entries]);
      setPaused(true);
    } else {
      setFrozen(null);
      setPaused(false);
    }
  };

  const doExport = () => {
    const blob = new Blob([JSON.stringify(filtered, null, 2)], { type: "application/json" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = "system-logs.json";
    a.click();
    URL.revokeObjectURL(url);
  };

  const doClear = () => {
    clearLogs();
    setFrozen(null);
    setPaused(false);
    setExpanded({});
  };

  const newWhilePaused = paused ? entries.length - visible.length : 0;

  return (
    <div className="fixed inset-0 z-[90] flex justify-end">
      <div className="absolute inset-0 bg-black/55" onClick={onClose} aria-hidden="true" />
      <div role="dialog" aria-label="系统日志" className="relative flex h-full w-[min(880px,96vw)] flex-col border-l border-line2 bg-panel shadow-2xl">
        <div className="flex h-10 shrink-0 items-center gap-2 border-b border-line bg-input px-3">
          <Terminal className="h-4 w-4 text-accent" />
          <span className="text-[12px] font-bold tracking-wide">系统日志</span>
          <span className="text-[10px] text-faint">后端 slog + 前端捕获 · 实时推送</span>
          <span className="ml-auto flex items-center gap-1">
            <IconBtn label={paused ? "恢复实时滚动（缓冲期间的新日志仍在）" : "暂停滚动（新日志继续进缓冲）"} onClick={togglePause}>
              {paused ? <Play className="h-3.5 w-3.5" /> : <Pause className="h-3.5 w-3.5" />}
            </IconBtn>
            <IconBtn label="导出当前筛选结果（JSON）" onClick={doExport}>
              <Download className="h-3.5 w-3.5" />
            </IconBtn>
            <IconBtn label="清空本地缓冲（后端环形缓冲不受影响，重开会回填）" onClick={doClear}>
              <Trash2 className="h-3.5 w-3.5" />
            </IconBtn>
            <IconBtn label="关闭（Esc）" onClick={onClose}>
              <X className="h-3.5 w-3.5" />
            </IconBtn>
          </span>
        </div>

        <div className="flex shrink-0 flex-wrap items-center gap-1.5 border-b border-line px-2 py-1.5">
          {LEVEL_FILTERS.map((l) => (
            <button
              key={l}
              type="button"
              onClick={() => setLevel(l)}
              className={cn(
                "flex h-6 items-center gap-1 border px-2 text-[11px] font-semibold cursor-pointer whitespace-nowrap",
                level === l ? "border-accent bg-accent text-black" : "border-line2 text-muted hover:text-body"
              )}
            >
              {l === "ALL" ? "全部级别" : l}
              <span className="tabular-nums opacity-75">{counts[l] ?? 0}</span>
            </button>
          ))}
          <select
            aria-label="按来源模块过滤"
            title="按来源模块过滤"
            value={source}
            onChange={(e) => setSource(e.target.value)}
            className="h-6 w-[130px] border border-line2 bg-input px-1.5 text-[11px] font-semibold text-body cursor-pointer"
          >
            <option value="">全部来源</option>
            {sources.map((s) => (<option key={s} value={s}>{s}</option>))}
          </select>
          <select
            aria-label="按来源端过滤"
            title="后端 = Go 服务日志；前端 = 页面捕获的错误/警告"
            value={origin}
            onChange={(e) => setOrigin(e.target.value)}
            className="h-6 w-[96px] border border-line2 bg-input px-1.5 text-[11px] font-semibold text-body cursor-pointer"
          >
            <option value="all">全部来源端</option>
            <option value="backend">后端</option>
            <option value="frontend">前端</option>
          </select>
          <div className="relative min-w-[160px] flex-1">
            <Search className="w-3.5 h-3.5 absolute left-2 top-[7px] text-faint" />
            <input
              value={q}
              onChange={(e) => setQ(e.target.value)}
              placeholder="搜索消息 / 来源 / 字段值，如 weight、timeout…"
              className="h-6 w-full border border-line2 bg-input pl-7 pr-2 text-[11px] text-primary"
            />
          </div>
        </div>

        <div ref={listRef} className="min-h-0 flex-1 overflow-auto font-mono text-[11px]">
          {filtered.length === 0 ? (
            <div className="px-3 py-10 text-center text-faint">
              {visible.length === 0 ? "暂无日志（等待后端推送 / 前端捕获）" : "当前过滤条件下无匹配日志"}
            </div>
          ) : (
            filtered.map((e, idx) => {
              const key = e.id ?? (e.ts + e.source + e.msg + "#" + idx);
              const isOpen = !!expanded[key];
              const hasFields = !!(e.fields && Object.keys(e.fields).length > 0);
              return (
                <div key={key} className={cn("border-b border-line/60", e.level === "ERROR" && "bg-danger/5")}>
                  <button
                    type="button"
                    onClick={() => setExpanded((prev) => ({ ...prev, [key]: !prev[key] }))}
                    className="grid w-full grid-cols-[96px_56px_96px_minmax(0,1fr)_auto] items-baseline gap-2 px-2 py-[3px] text-left hover:bg-panel2 cursor-pointer"
                    title={e.loc ? "调用点 " + e.loc : undefined}
                  >
                    <span className="tabular-nums text-faint">{fmtLogClock(e.ts)}</span>
                    <span className={cn("px-1 py-px text-center text-[9px] font-bold tracking-wide", LEVEL_BADGE[e.level] ?? LEVEL_BADGE.INFO)}>{e.level}</span>
                    <span className="truncate text-muted" title={e.source}>{e.origin === "frontend" ? e.source + "·前端" : e.source}</span>
                    <span className="truncate text-body">{e.msg}</span>
                    <span className="text-[9px] text-faint">{hasFields ? "字段" : ""}</span>
                  </button>
                  {isOpen ? (
                    <div className="border-t border-line/60 bg-input px-3 py-2">
                      <div className="whitespace-pre-wrap break-words text-body">{e.msg}</div>
                      <pre className="mt-1 overflow-auto whitespace-pre-wrap break-all text-[10px] leading-relaxed text-muted">
                        {JSON.stringify({ ts: e.ts, level: e.level, source: e.source, origin: e.origin, loc: e.loc ?? null, seq: e.seq ?? null, fields: e.fields ?? {} }, null, 2)}
                      </pre>
                    </div>
                  ) : null}
                </div>
              );
            })
          )}
        </div>

        <div className="flex shrink-0 flex-wrap items-center gap-x-3 border-t border-line bg-input px-2 py-1 text-[10px] text-faint">
          <span>显示 {filtered.length} / 缓冲 {visible.length} 条</span>
          {paused ? <span className="text-warn">已暂停滚动{newWhilePaused > 0 ? "（期间新增 " + newWhilePaused + " 条仍在缓冲）" : ""}</span> : <span className="text-ok">实时跟随中</span>}
          <span>本地缓冲最近 800 条 · 打开时 REST 回填 + WS 实时推送</span>
          <span className="ml-auto">时间：台北 UTC+8</span>
        </div>
      </div>
    </div>
  );
}

