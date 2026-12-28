import { lazy, Suspense, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowLeftRight, ChartCandlestick, ChevronDown, CirclePause, Globe2, Layers,
  OctagonAlert, Settings2, ShieldCheck, Wallet, X,
} from "lucide-react";
import { api } from "../lib/api";
import { accountApi, accountSummary } from "../lib/accounts";
import { healthColor, money } from "../lib/riskFormat";
import { useTradePanel, modeLabels } from "../lib/trading";
import { useStore } from "../lib/store";
import { isSettings, type ControlCenter } from "./useControlCenter";
import { pauseNotice, type RiskActions } from "./useRiskActions";
import ConfirmDialog from "./ConfirmDialog";
import LayoutToolbar from "./LayoutToolbar";
import "./header.css";

const MARKETS = [
  { value: "spot", label: "现货" },
  { value: "futures", label: "U本位" },
  { value: "coinm", label: "币本位" },
  { value: "options", label: "期权" },
  { value: "margin", label: "杠杆" },
];

const ControlWorkspace = lazy(() => import("./ControlWorkspace"));
const TradingDesk = lazy(() => import("./TradingDesk"));
const AccountManager = lazy(() => import("./AccountManager"));

function MarketBar({ disabled }: { disabled: boolean }) {
  const status = useStore(s => s.status);
  const qc = useQueryClient();
  const [confirm, setConfirm] = useState<typeof MARKETS[number]>();
  const change = useMutation({
    mutationFn: api.switchUniverse,
    onSuccess(next) {
      useStore.getState().setStatus(next);
      return qc.invalidateQueries({ queryKey: ["config"] });
    },
  });
  return <>
    <div className="terminal-tools">
      <div className="market-switch" role="group" aria-label="市场切换">
        <span>扫描市场</span>
        {MARKETS.map(m => <button key={m.value} aria-pressed={m.value === status?.universe}
          disabled={!status || disabled || change.isPending || status.feedMode === "offline"}
          title={disabled ? "请先保存或放弃草稿" : m.label}
          onClick={() => { if (m.value !== status?.universe) setConfirm(m); }}>{m.label}</button>)}
        {status?.accountRevision && <span className="market-shared"><Globe2 />全账户共享</span>}
      </div>
      <LayoutToolbar />
    </div>
    {change.error && <div role="alert" className="terminal-alert">{change.error.message}
      <button onClick={() => change.reset()} aria-label="关闭提示"><X /></button></div>}
    {confirm && <ConfirmDialog open title="切换市场" confirmText="确认切换" loading={change.isPending || disabled}
      description={"切换到" + confirm.label + (status?.multiMarket
        ? "？所有运行账户的策略扫描都将切到新市场，原市场持仓和未决委托继续在后台管理。"
        : "？将重连行情并重建监控池，有持仓或在途委托时后端会拒绝切换。")}
      onClose={() => setConfirm(undefined)}
      onConfirm={() => { change.mutate(confirm.value); setConfirm(undefined); }} />}
  </>;
}

export default function Header({ center, risk, onOpenStrategies }: {
  center: ControlCenter; risk: RiskActions; onOpenStrategies: () => void;
}) {
  const status = useStore(s => s.status);
  const wsConnected = useStore(s => s.wsConnected);
  const panel = useTradePanel();
  const [accounts, setAccounts] = useState(false);
  const directory = useQuery({
    queryKey: ["accounts", status?.accountRevision], queryFn: accountApi.list, retry: false, gcTime: 0,
    enabled: !!status?.accountRevision, refetchInterval: accounts ? 2500 : 5000,
  });
  const summary = directory.data && !directory.error && directory.data.revision === status?.accountRevision
    ? accountSummary(directory.data) : undefined;
  const accountNotices = directory.error ? ["账户状态未知"] : !summary ? ["读取账户…"]
    : [summary.liveBackground && "实盘后台 " + summary.liveBackground,
       summary.failed && "后台异常 " + summary.failed,
       summary.paused && "后台暂停 " + summary.paused].filter(Boolean);
  const pair = status?.pairMode === "live";
  const mode = status?.execMode ?? "off";
  const manual = status?.manuallyPaused ?? status?.halted;
  const count = status?.activeStrategies ?? 0;
  const pnl = status?.dailyPnlUsdt;
  const alerts = [
    !wsConnected && "页面重连中",
    status && status.feedMode !== "offline" && status.feedStatus !== "connected" && "后端行情 " + status.feedStatus,
    status?.health?.tick === "critical" && "行情延迟 " + status.lastTickAgeMs + "ms",
    status?.health?.weight === "critical" && "请求权重过高",
    status?.halted && (status.emergencyHalted ? "紧急退出停开 · 需核对后恢复" : manual ? "人工暂停开仓" : "风控停开 · 可能自动恢复"),
  ].filter(Boolean);
  const shared = isSettings(center.page);
  return <>
    <header className="terminal-header">
      <div className="terminal-top">
        <button className="terminal-brand" aria-label="返回行情工作区" onClick={() => center.open(null)}>
          <ChartCandlestick /><b>小盘异动终端</b>
        </button>
        {status?.accountId && status.accountRevision ?
          <button aria-label="账户管理" aria-haspopup="dialog" className="terminal-account"
            title={[modeLabels[mode], status.accountName, ...accountNotices].join(" · ")}
            onClick={() => { setAccounts(true); void directory.refetch(); }}>
            <span className="terminal-name"><span className={"terminal-mode " + mode}><Wallet />{modeLabels[mode]}</span>
              <b>{status.accountName}</b><ChevronDown /></span>
            <span className="terminal-count">
              {summary && <span>运行中 {summary.running}</span>}
              {!!accountNotices.length && <strong className={summary?.failed || summary?.liveBackground || directory.error ? "text-danger" : "text-warn"}>
                {accountNotices.map(item => <span key={item}>{item}</span>)}
              </strong>}
            </span>
          </button> :
          <span className={"terminal-mode " + (pair ? "live" : mode)}>
            {pair ? "存量退出 LIVE" : status?.feedMode === "offline" ? "离线演练" : modeLabels[mode]}
          </span>}
        <nav aria-label="主要功能" className="terminal-nav">
          {status?.multiMarket && <button onClick={() => panel.open(status.universe, useStore.getState().selected)}>
            <ArrowLeftRight />交易</button>}
          <button aria-label="策略库" title={"启用扫描 " + count + " 个策略"} disabled={!status} onClick={onOpenStrategies}>
            <Layers />策略库<small>{count}</small>
          </button>
          <button aria-label="风控中心" aria-pressed={!!center.page && !shared} onClick={center.openRisk}>
            <ShieldCheck />风控中心<i className={status?.halted ? "bg-danger" : !wsConnected || !status ||
              (center.page === "overview" && risk.stale) ? "bg-warn" : "bg-ok"} />
          </button>
          <button aria-pressed={shared} disabled={!status} onClick={() => center.open("market")}>
            <Settings2 />设置
          </button>
        </nav>
        <div className="terminal-summary">
          <span title={"今日盈亏 (USDT) · 日亏上限 " + (status?.dailyLossLimitUsdt || "未设置")}>今日盈亏
            <b className={healthColor(status?.health?.dailyLoss, !pnl ? "text-primary" : pnl < 0 ? "text-down" : "text-up")}>
              {pnl === undefined ? "—" : (pnl > 0 ? "+" : "") + money(pnl)}
            </b>
          </span>
          <span title={"影子权益 (USDT) · " + (status?.balanceSource === "unknown" ? "交易所余额未知" :
            (status?.balanceSource === "exchange_available" ? "交易所可用 " : "影子现金 ") + (status ? money(status.balanceUsdt) : "—"))}>
            影子权益<b className="text-primary">{status ? money(status.equityUsdt) : "—"}</b>
          </span>
        </div>
        <div className="terminal-emergency">
          <button disabled={!status || risk.pending} onClick={() => manual ? center.open("overview") : risk.ask("halt")}>
            <CirclePause />{manual ? "查看停开" : "暂停开仓"}
          </button>
          <button disabled={(!status || mode === "off") && !pair || risk.pending}
            onClick={() => pair ? center.open("worker") : risk.ask("close")}>
            <OctagonAlert />{pair ? "存量退出管理" : "紧急全平"}
          </button>
        </div>
      </div>
      <MarketBar disabled={center.dirty || center.saving} />
      {!!alerts.length && <div className="terminal-alert" role="status">{alerts.join("　·　")}
        {status?.halted && <button onClick={() => center.open("overview")}>查看原因</button>}</div>}
      {accounts && <Suspense fallback={null}>
        <AccountManager list={directory} editing={center.dirty || center.saving} onClose={() => setAccounts(false)} onAuthorize={() => {
          setAccounts(false); center.open("tools");
        }} />
      </Suspense>}
      {panel.target && status?.multiMarket && <Suspense fallback={null}>
        <TradingDesk key={status.accountRevision ?? mode} mode={mode} start={panel.target} onClose={panel.close} />
      </Suspense>}
    </header>
    {center.page && <Suspense fallback={<p role="status" className="flex-1 p-5">加载工作区…</p>}>
      <ControlWorkspace center={center} risk={risk} liveCount={summary?.liveBackground} />
    </Suspense>}
    {center.leave && <ConfirmDialog open title="还有未保存的修改" description="离开会放弃草稿。取消可继续编辑。"
      confirmText="放弃并离开" onClose={() => center.resolveLeave(false)} onConfirm={() => center.resolveLeave(true)} />}
    {risk.request && <RiskConfirmation risk={risk} />}
  </>;
}

function RiskConfirmation({ risk }: { risk: RiskActions }) {
  const { kind, target } = risk.request!;
  const label = kind === "close" ? "紧急全平" : kind === "halt" ? "暂停开仓" : "恢复开仓";
  const scope = target.accountName ? " · " + target.accountName + "。仅当前账户，其他后台账户不受影响。" : "。";
  return <ConfirmDialog open title={label} confirmText={"确认" + label} danger={kind !== "resume"}
    description={<>
      <strong className={target.execMode === "live" ? "text-danger" : ""}>{modeLabels[target.execMode]}{scope}</strong><br />
      {kind === "close" ? "先停开，" + (target.multiMarket ? "尝试撤单并" : "尝试") +
        "退出所有受管持仓（快照 " + target.openPositions + " 仓）。请核对残仓、未决单及外部负债，操作不可撤销。"
        : kind === "halt" ? pauseNotice
        : "确认已核对风险锁、原委托、余额和仓位。解除停开后，已启用的策略可能重新开仓。"}
      {kind === "halt" && target.pairMode === "live" && "同时向存量配对账本发送暂停指令。"}
      {risk.blocked && !risk.pending && <span className="block mt-2 text-danger">账户或快照已变化，请取消后重新核对。</span>}
    </>}
    loading={risk.pending} onClose={risk.cancel} onConfirm={risk.submit} disabled={risk.blocked} />;
}
