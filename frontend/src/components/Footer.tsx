import { useEffect, useMemo, useState } from "react";
import { Terminal } from "lucide-react";
import { useStore } from "../lib/store";
import { healthColor, money } from "../lib/riskFormat";
import { useLogStore } from "../lib/logStore";
import { fmtTaipeiTime } from "../lib/format";
import { Tooltip } from "./ui/tooltip";
import SystemLogDrawer from "./SystemLogDrawer";
import { cn } from "../lib/utils";

/**
 * 全局状态栏（Footer）：与页头互补分工——页头放交易动作与账户指标，
 * Footer 放系统级状态（行情/权重/延迟/连接）与系统日志入口，后续新增系统状态挂这里。
 * 窄宽度下次要段落自动隐藏（hidden lg:flex），不横向滚动、不占第二行。
 */
export default function Footer() {
  const status = useStore((s) => s.status);
  const wsConnected = useStore((s) => s.wsConnected);
  const entries = useLogStore((s) => s.entries);
  const [logsOpen, setLogsOpen] = useState(() => {
    try { return new URLSearchParams(window.location.search).has("syslogs"); } catch { return false; }
  });
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(t);
  }, []);

  const counts = useMemo(() => {
    let err = 0, warn = 0;
    for (const e of entries) {
      if (e.level === "ERROR") err += 1;
      else if (e.level === "WARN") warn += 1;
    }
    return { err, warn, total: entries.length };
  }, [entries]);

  const weightUsed = status?.weightPerMin ?? 0;
  const weightLimit = status?.weightLimitPerMin ?? 0;
  const weightPct = weightLimit > 0 ? Math.round((weightUsed / weightLimit) * 100) : 0;
  const weight = status?.health?.weight;
  const weightClass = healthColor(weight);
  const tickAge = status?.lastTickAgeMs ?? 0;
  const feedOk = status?.feedStatus === "connected";
  const pnl = status?.dailyPnlUsdt ?? 0;

  return (
    <>
      <footer className="relative z-10 flex h-7 shrink-0 select-none items-center gap-3 overflow-hidden whitespace-nowrap border-t border-line bg-panel px-2 text-[11px]">
        <Tooltip placement="top" label="系统日志审查：后端 slog + 前端捕获，可按级别/来源/关键字筛选（点击打开）">
          <button
            type="button"
            aria-haspopup="dialog"
            aria-expanded={logsOpen}
            onClick={() => setLogsOpen((v) => !v)}
            className={cn(
              "flex h-5 shrink-0 items-center gap-1.5 border px-1.5 font-semibold cursor-pointer",
              logsOpen ? "border-accent text-accent" : "border-line2 text-muted hover:text-body"
            )}
          >
            <Terminal className="h-3.5 w-3.5" />
            系统日志
            <span className="tabular-nums text-faint">{counts.total}</span>
            {counts.err > 0 ? <span className="bg-danger px-1 font-bold tabular-nums text-black" title="ERROR 条数">{counts.err} ERR</span> : null}
            {counts.warn > 0 ? <span className="bg-warn px-1 font-bold tabular-nums text-black" title="WARN 条数">{counts.warn} WARN</span> : null}
          </button>
        </Tooltip>

        <span className="flex shrink-0 items-center gap-1.5" title="网页与后端的 WebSocket 连接。断开后页面会重连并尝试通过 HTTP 获取快照。">
          <span className={cn("h-1.5 w-1.5", wsConnected ? "bg-ok" : "bg-danger pulse-dot")} />
          <span className="text-muted">{wsConnected ? "页面已连接" : "页面重连中"}</span>
        </span>

        <span className="hidden shrink-0 items-center gap-1.5 md:flex" title="最近一次快照中，后端与交易所的行情连接状态">
          <span className="text-faint">后端行情</span>
          <span className={feedOk ? "text-body" : "text-warn"}>{status ? status.feedMode + " · " + status.feedStatus : "-"}</span>
        </span>

        <span className="hidden shrink-0 items-center gap-1.5 lg:flex" title="币安 REST 权重（每分钟）：≥75% 起注意、≥95% 时非核心请求被本地保护拦截（回测拉 K 线属此类）">
          <span className="text-faint">权重</span>
          <span className={cn("tabular-nums", weightClass)}>{weightUsed}/{weightLimit || "-"}</span>
          <span className="flex h-[6px] w-12 overflow-hidden bg-line">
            <span className={cn("h-full", weight === "critical" ? "bg-danger" : weight === "warning" ? "bg-warn" : "bg-ok")} style={{ width: Math.min(100, weightPct) + "%" }} />
          </span>
          <span className={cn("tabular-nums", weightClass)}>{weightLimit > 0 ? weightPct + "%" : "-"}</span>
        </span>

        <span className="hidden shrink-0 items-center gap-1.5 lg:flex" title="后端生成快照时，距行情池最近一次报价的时间">
          <span className="text-faint">Tick</span>
          <span className={cn("tabular-nums", healthColor(status?.health?.tick))}>{status ? tickAge + "ms" : "-"}</span>
        </span>

        <span className="hidden shrink-0 items-center gap-1.5 xl:flex" title="监控池币种数 / 当前持仓数">
          <span className="text-faint">持仓</span>
          <span className="tabular-nums text-body">{status?.openPositions ?? "-"}<span className="text-faint"> · 池 {status?.monitoredSymbols ?? "-"}</span></span>
        </span>

        <span className="ml-auto flex shrink-0 items-center gap-3">
          <span className="hidden items-center gap-1.5 md:flex" title="今日盈亏（USDT）">
            <span className="text-faint">今日</span>
            <span className={cn("tabular-nums font-medium", pnl > 0 ? "text-up" : pnl < 0 ? "text-down" : "text-body")}>
              {(pnl > 0 ? "+" : "") + money(pnl) + " USDT"}
            </span>
          </span>
          <span className="tabular-nums text-muted" title="台北时间（UTC+8）">{fmtTaipeiTime(now / 1000, true)}<span className="text-faint"> 台北</span></span>
        </span>
      </footer>
      <SystemLogDrawer open={logsOpen} onClose={() => setLogsOpen(false)} />
    </>
  );
}
