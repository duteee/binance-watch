import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { OctagonX, Play, Pause, Settings2, Trash2 } from "lucide-react";
import { api, fmtUsdt } from "../lib/api";
import { useStore } from "../lib/store";
import { Badge } from "./ui/badge";
import { Button } from "./ui/button";

export default function Header({ onOpenConfig }: { onOpenConfig: () => void }) {
  const status = useStore((s) => s.status);
  const wsConnected = useStore((s) => s.wsConnected);
  const qc = useQueryClient();

  const cfgQ = useQuery({ queryKey: ["config"], queryFn: api.config, refetchInterval: 5000 });
  const strategyOn = cfgQ.data?.strategy.enabled ?? false;

  const killMut = useMutation({
    mutationFn: (halted: boolean) => api.killswitch(halted),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["config"] })
  });
  const closeAllMut = useMutation({ mutationFn: () => api.closeAll() });
  const toggleMut = useMutation({
    mutationFn: (enabled: boolean) => api.toggleStrategy(enabled),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["config"] })
  });

  const halted = status?.halted ?? false;
  const pnl = status?.dailyPnlUsdt ?? 0;
  const feedLabel = status ? status.feedMode + " · " + status.feedStatus : "-";
  const weightPct = status && status.weightLimitPerMin > 0
    ? Math.round((status.weightPerMin / status.weightLimitPerMin) * 100)
    : 0;

  return (
    <header className="flex items-center gap-3 px-3 h-11 border-b border-[#21262e] bg-[#12161c] shrink-0">
      <div className="flex items-center gap-2">
        <div className="w-6 h-6 bg-[#f0b90b] text-black flex items-center justify-center font-black text-sm shrink-0">B</div>
        <div className="leading-tight">
          <div className="font-bold text-[13px] tracking-[0.18em]">小盘异动终端</div>
          <div className="text-[9px] uppercase tracking-[0.22em] text-[#5e6673]">Binance Trader · {status?.universe ?? "-"}</div>
        </div>
      </div>

      <div className="flex items-center gap-2 ml-2">
        <span className={"w-2 h-2 pulse-dot " + (wsConnected ? "bg-[#0ecb81]" : "bg-[#f6465d]")} />
        <span className="text-xs text-slate-400">{wsConnected ? "WS 已连接" : "WS 重连中（REST 兜底）"}</span>
        {!halted ? (
          <Badge tone="up">运行中</Badge>
        ) : (
          <Badge tone="down">已熔断 · 暂停开仓</Badge>
        )}
        <Badge tone={status?.execMode === "live" ? "warn" : "muted"}>
          {status?.execMode === "live" ? "实盘 LIVE" : "实盘未启用"}
        </Badge>
        <Badge tone="muted">行情 {feedLabel}</Badge>
      </div>

      <div className="flex items-center divide-x divide-[#21262e] ml-auto">
        <Stat label="监控池" value={String(status?.monitoredSymbols ?? "-")} />
        <Stat label="Tick 延迟" value={status ? status.lastTickAgeMs + "ms" : "-"} />
        <Stat label="API 权重" value={status ? status.weightPerMin + "/" + status.weightLimitPerMin + " (" + weightPct + "%)" : "-"} />
        <Stat label="可用余额" value={status ? fmtUsdt(status.balanceUsdt).replace("+", "") + " USDT" : "-"} />
        <Stat
          label="今日盈亏"
          value={fmtUsdt(pnl) + " USDT"}
          valueClass={pnl >= 0 ? "text-[#0ecb81]" : "text-[#f6465d]"}
        />
        <Stat label="净值" value={status ? status.equityUsdt.toLocaleString("en-US", { maximumFractionDigits: 0 }) + " USDT" : "-"} />
      </div>

      <div className="flex items-center gap-2">
        <Button
          variant="outline"
          size="sm"
          onClick={() => toggleMut.mutate(!strategyOn)}
          title="启停策略引擎（热更新）"
        >
          {strategyOn ? <Pause className="w-3.5 h-3.5" /> : <Play className="w-3.5 h-3.5" />}
          策略{strategyOn ? "运行中" : "已停止"}
        </Button>
        <Button variant="outline" size="sm" onClick={onOpenConfig}>
          <Settings2 className="w-3.5 h-3.5" /> 策略配置
        </Button>
        <Button
          variant="outline"
          size="sm"
          onClick={() => {
            if (window.confirm("确认紧急平仓全部持仓？")) closeAllMut.mutate();
          }}
        >
          <Trash2 className="w-3.5 h-3.5" /> 紧急全平
        </Button>
        {halted ? (
          <Button
            size="sm"
            onClick={() => killMut.mutate(false)}
          >
            解除熔断
          </Button>
        ) : (
          <Button
            variant="destructive"
            size="sm"
            onClick={() => {
              if (window.confirm("确认触发熔断？将暂停所有新开仓。")) killMut.mutate(true);
            }}
          >
            <OctagonX className="w-3.5 h-3.5" /> 熔断
          </Button>
        )}
      </div>
    </header>
  );
}

function Stat({ label, value, valueClass }: { label: string; value: string; valueClass?: string }) {
  return (
    <div className="text-right leading-tight px-3">
      <div className="text-[9px] uppercase tracking-[0.14em] text-[#5e6673]">{label}</div>
      <div className={"font-semibold text-[13px] " + (valueClass ?? "text-slate-100")}>{value}</div>
    </div>
  );
}
