import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { Layers, OctagonX, Settings2, Trash2, ShieldCheck } from "lucide-react";
import { api } from "../lib/api";
import { useStore } from "../lib/store";
import { Badge } from "./ui/badge";
import { Button } from "./ui/button";

const MARKETS = [
  { value: "spot", label: "现货" },
  { value: "futures", label: "U本位" },
  { value: "coinm", label: "币本位" },
  { value: "options", label: "期权" },
  { value: "margin", label: "杠杆" },
];

import ConfirmDialog from "./ConfirmDialog";
import { Segmented } from "./ui/segmented";

import { lazy, Suspense, useState } from "react";

const RiskDesk = lazy(() => import("./RiskDesk"));

type ConfirmKind = { kind: "kill" } | { kind: "closeAll" } | { kind: "market"; universe: string; label: string };

export default function Header({
  onOpenConfig,
  onOpenStrategies,
}: {
  onOpenConfig: () => void;
  onOpenStrategies: () => void;
}) {
  const status = useStore((s) => s.status);
  const wsConnected = useStore((s) => s.wsConnected);
  const qc = useQueryClient();

  const cfgQ = useQuery({ queryKey: ["config"], queryFn: api.config, refetchInterval: 5000 });
  const activeStrategies = status?.activeStrategies ?? 0;

  const [desk, setDesk] = useState(() => location.hash === "#risk");
  const [notice, notify] = useState("");
  const failed = (e: Error) => notify(e.message);
  const killMut = useMutation({
    onError: failed,
    mutationFn: (halted: boolean) => api.killswitch(halted),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["config"] }),
  });
  const closeAllMut = useMutation({
    mutationFn: () => api.closeAll(),
    onError: failed,
    onSuccess: ({ closed, risk }) => {
      qc.setQueryData(["risk"], risk);
      notify(
        "已暂停新仓，完整平仓 " +
          closed +
          " 笔，剩余 " +
          risk.positions.length +
          " 仓，未决 " +
          risk.pending.length +
          " 单",
      );
      setDesk(true);
    },
  });

  const [confirm, setConfirm] = useState<ConfirmKind | null>(null);
  const currentUniverse = status?.universe ?? cfgQ.data?.market.universe ?? "spot";
  const switchMut = useMutation({
    onError: failed,
    mutationFn: (u: string) => api.switchUniverse(u),
    onSuccess: (next) => {
      useStore.getState().setStatus(next);
      return qc.invalidateQueries({ queryKey: ["config"] });
    },
  });
  const onSwitchMarket = (u: string, label: string) => {
    if (u === currentUniverse || switchMut.isPending) return;
    setConfirm({ kind: "market", universe: u, label });
  };

  const halted = status?.halted ?? false;
  const pnl = status?.dailyPnlUsdt ?? 0;
  const feedLabel = status ? status.feedMode + " · " + status.feedStatus : "-";
  const weightPct =
    status && status.weightLimitPerMin > 0
      ? Math.round((status.weightPerMin / status.weightLimitPerMin) * 100)
      : 0;
  // 风险消耗：今日亏损占当日熔断额度的比例（盈利时为 0），距熔断剩余 = 额度 + 今日盈亏。
  const lossLimit = status?.dailyLossLimitUsdt ?? cfgQ.data?.risk.dailyLossLimitUsdt ?? 0;
  const lossUsedPct = lossLimit > 0 ? Math.min(100, Math.max(0, (-pnl / lossLimit) * 100)) : 0;
  const maxPos = cfgQ.data?.risk.maxOpenPositions ?? 0;
  const tickAge = status?.lastTickAgeMs ?? 0;
  const posRatio = maxPos > 0 && status ? status.openPositions / maxPos : 0;

  return (
    <header className="flex items-center gap-3 px-3 h-11 whitespace-nowrap overflow-x-auto overflow-y-hidden border-b border-line bg-panel shrink-0">
      <div className="flex items-center gap-2">
        <div className="w-6 h-6 bg-accent text-black flex items-center justify-center font-black text-sm shrink-0">
          B
        </div>
        <div className="hidden xl:block leading-tight">
          <div className="font-bold text-[13px] tracking-[0.18em]">小盘异动终端</div>
          <div className="text-[9px] uppercase tracking-[0.22em] text-faint">Binance Trader</div>
        </div>
      </div>

      <div className="flex items-center gap-2 ml-2">
        <span className={"w-2 h-2 pulse-dot " + (wsConnected ? "bg-ok" : "bg-danger")} />
        <span className="hidden lg:inline text-xs text-muted">
          {wsConnected ? "WS 已连接" : "WS 重连中（REST 兜底）"}
        </span>
        {/* 异常才出声：正常运行不挂徽标，熔断与行情断开时才显示（行情正常时与 WS 点重复） */}
        {halted ? <Badge tone="down">已熔断 · 暂停开仓</Badge> : null}
        <Badge tone={status?.execMode === "live" || status?.pairMode==="live" ? "warn" : "muted"}>
          {status?.pairMode === "live" ? "存量退出 LIVE" : status?.execMode === "live" ? "实盘 LIVE" : status?.feedMode === "offline" ? "离线演练" : "实盘未启用"}
        </Badge>
        {status && status.feedMode !== "offline" && status.feedStatus !== "connected" ? (
          <Badge tone="warn">行情 {feedLabel}</Badge>
        ) : null}
      </div>

      <div className="shrink-0 max-lg:order-last">
        <Segmented
          variant="primary"
          ariaLabel="市场切换"
          options={MARKETS.map((m) => ({ value: m.value, label: m.label }))}
          value={currentUniverse}
          disabled={switchMut.isPending || status?.feedMode === "offline"}
          onChange={(u) => {
            const m = MARKETS.find((x) => x.value === u);
            if (m) onSwitchMarket(m.value, m.label);
          }}
        />
      </div>

      {/* 右侧指标组（单行制）：两字标签与数值同基线，无计量条、无火花线；
          风险信号只靠数值变色（接近上限转 warn/danger），完整口径在 Tooltip。
          顺序按重要性：今日盈亏 → 净值 → 持仓 →（系统）延迟 → 权重。 */}
      <div className="ml-auto hidden xl:flex items-stretch divide-x divide-line">
        <Metric
          label="今日"
          value={(pnl > 0 ? "+" : "") + Math.round(pnl).toLocaleString("en-US") + " USDT"}
          valueClass={
            lossUsedPct >= 80 ? "text-danger" : pnl > 0 ? "text-up" : pnl < 0 ? "text-down" : "text-primary"
          }
          tooltip={
            "今日盈亏 " +
            (pnl > 0 ? "+" : "") +
            pnl.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 }) +
            " USDT" +
            (lossLimit > 0
              ? " · 距熔断还剩 " +
                Math.max(0, lossLimit + pnl).toLocaleString("en-US", { maximumFractionDigits: 0 }) +
                "（额度 " +
                lossLimit.toLocaleString("en-US", { maximumFractionDigits: 0 }) +
                "）"
              : "")
          }
        />
        <Metric
          label="影子权益"
          value={status ? status.equityUsdt.toLocaleString("en-US", { maximumFractionDigits: 0 }) : "-"}
          tooltip={
            status
              ? "影子权益 " +
                status.equityUsdt.toLocaleString("en-US", { maximumFractionDigits: 0 }) +
                (status.balanceSource === "unknown"
                  ? " · 交易所余额未知"
                  : (status.balanceSource === "exchange_available" ? " · 交易所可用 " : " · 影子现金 ") +
                    status.balanceUsdt.toLocaleString("en-US", { maximumFractionDigits: 2 }) +
                    " USDT")
              : undefined
          }
        />
        <div className="hidden min-[1640px]:flex items-stretch divide-x divide-line">
          <Metric
            label="持仓"
            value={status ? status.openPositions + "/" + (maxPos > 0 ? maxPos : "-") : "-"}
            valueClass={posRatio >= 1 ? "text-danger" : posRatio >= 0.7 ? "text-warn" : "text-primary"}
            tooltip={
              status && maxPos > 0
                ? "持仓 " + status.openPositions + "/" + maxPos + "（上限 " + maxPos + "）"
                : undefined
            }
          />
          <Metric
            label="延迟"
            value={status ? tickAge + "ms" : "-"}
            valueClass={tickAge > 5000 ? "text-danger" : tickAge > 2000 ? "text-warn" : "text-body"}
            tooltip="行情 Tick 延迟"
          />
          <Metric
            label="权重"
            value={status ? weightPct + "%" : "-"}
            valueClass={weightPct >= 90 ? "text-danger" : weightPct >= 70 ? "text-warn" : "text-body"}
            tooltip={
              status
                ? "API 权重 " + status.weightPerMin + "/" + status.weightLimitPerMin + " (" + weightPct + "%)"
                : undefined
            }
          />
        </div>
      </div>

      <div className="ml-auto xl:ml-0 flex items-center gap-2 shrink-0">
        <Button variant="outline" size="sm" onClick={() => setDesk(true)}>
          <ShieldCheck className="w-3.5 h-3.5 text-accent" />
          风控中心
        </Button>
        {desk && (
          <Suspense fallback={null}>
            <RiskDesk onClose={() => setDesk(false)} />
          </Suspense>
        )}
        {notice && (
          <button
            className="fixed z-50 top-12 right-4 max-w-lg bg-panel2 border border-line2 rounded px-3 py-2 text-warn text-xs"
            role="alert"
            onClick={() => notify("")}
          >
            {notice}　×
          </button>
        )}
        <span className="hidden lg:inline-flex" title="点击打开策略库管理实盘策略">
          <button type="button" onClick={onOpenStrategies} className="cursor-pointer">
            <Badge tone={activeStrategies > 0 ? "up" : "muted"}>
              {activeStrategies > 0 ? `策略运行 (${activeStrategies})` : "策略未启用"}
            </Badge>
          </button>
        </span>
        <Button variant="outline" size="sm" onClick={onOpenStrategies}>
          <Layers className="w-3.5 h-3.5" /> 策略库
        </Button>
        <Button variant="outline" size="sm" onClick={onOpenConfig}>
          <Settings2 className="w-3.5 h-3.5" /> 设置
        </Button>
        <Button
          variant="outline"
          size="sm"
          disabled={status?.execMode !== "live" && status?.pairMode !== "live"}
          onClick={() => {
            if (status?.pairMode === "live") setDesk(true);
            else setConfirm({ kind: "closeAll" });
          }}
        >
          <Trash2 className="w-3.5 h-3.5" /> {status?.pairMode === "live" ? "存量退出管理" : "紧急全平"}
        </Button>
        {halted ? (
          <Button size="sm" onClick={() => setDesk(true)}>
            查看原因
          </Button>
        ) : (
          <Button
            variant="destructive"
            size="sm"
            onClick={() => {
              setConfirm({ kind: "kill" });
            }}
          >
            <OctagonX className="w-3.5 h-3.5" /> 熔断
          </Button>
        )}
      </div>
      <ConfirmDialog
        open={confirm !== null}
        title={confirm?.kind === "kill" ? "触发熔断" : confirm?.kind === "closeAll" ? "紧急全平" : "切换市场"}
        description={
          confirm?.kind === "kill"
            ? "熔断后将暂停所有新开仓策略，当前持仓保持不变。确认触发？"
            : confirm?.kind === "closeAll"
              ? "先冻结新仓，再尝试平掉所有本地持仓（共 " +
                (status?.openPositions ?? 0) +
                " 个），操作不可撤销。确认执行？"
              : "切换到" +
                (confirm?.label ?? "") +
                "？将重连行情并重建监控池（约需十余秒），有持仓或在途委托时后端会拒绝切换。"
        }
        confirmText={
          confirm?.kind === "kill" ? "触发熔断" : confirm?.kind === "closeAll" ? "紧急全平" : "确认切换"
        }
        danger={confirm?.kind !== "market"}
        loading={killMut.isPending || closeAllMut.isPending || switchMut.isPending}
        onClose={() => setConfirm(null)}
        onConfirm={() => {
          if (!confirm) return;
          if (confirm.kind === "kill") killMut.mutate(true);
          else if (confirm.kind === "closeAll") closeAllMut.mutate();
          else switchMut.mutate(confirm.universe);
          setConfirm(null);
        }}
      />
    </header>
  );
}

// 单行指标：两字标签与数值同一行、同一基线，整高撑满页头；完整口径在 Tooltip。
function Metric({
  label,
  value,
  valueClass,
  tooltip,
}: {
  label: string;
  value: string;
  valueClass?: string;
  tooltip?: string;
}) {
  const inner = (
    <div className="flex h-11 items-center gap-1.5 px-3">
      <span className="text-[10px] text-muted">{label}</span>
      <span className={"text-[13px] font-semibold tabular-nums " + (valueClass ?? "text-primary")}>{value}</span>
    </div>
  );
  return <span title={tooltip}>{inner}</span>;
}
