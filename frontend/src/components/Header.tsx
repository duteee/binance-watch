import { lazy, Suspense, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowLeftRight, ChevronDown, CirclePause, Globe2, Layers,
  OctagonAlert, Settings2, ShieldCheck, X,
} from "lucide-react";
import { api } from "../lib/api";
import { accountApi, accountSummary } from "../lib/accounts";
import { healthColor, money } from "../lib/riskFormat";
import { useTradePanel, modeLabels } from "../lib/trading";
import { useStore } from "../lib/store";
import { isSettings, type ControlCenter } from "./useControlCenter";
import { pauseNotice, type RiskActions } from "./useRiskActions";
import { Button } from "./ui/button";
import { Segmented } from "./ui/segmented";
import { AccountModeBadge } from "./AccountModeBadge";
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
const StrategyLib = lazy(() => import("./StrategyLib"));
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
      <div className="market-switch" title={disabled ? "请先保存或放弃草稿" : undefined}>
        <span className="text-[10px] font-bold tracking-[0.14em] text-faint">扫描市场</span>
        <Segmented variant="primary" ariaLabel="市场切换" options={MARKETS} value={status?.universe ?? ""}
          disabled={!status || disabled || change.isPending || status.feedMode === "offline"}
          onChange={value => {
            if (value !== status?.universe) setConfirm(MARKETS.find(m => m.value === value));
          }} />
        {status?.accountRevision && <span className="market-shared"><Globe2 size={13} />全账户共享</span>}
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

export default function Header({ center, risk }: {
  center: ControlCenter; risk: RiskActions;
}) {
  const status = useStore(s => s.status);
  const wsConnected = useStore(s => s.wsConnected);
  const panel = useTradePanel();
  const [accounts, setAccounts] = useState(false);
  const [strategies, setStrategies] = useState(false);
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
  function openAccounts() {
    setAccounts(true);
    void directory.refetch();
  }
  // 模态窗口打开后，背景工具栏不可操作。风控窗口复用同一组应急入口和确认流程。
  const shortcuts = <>
    <Button variant="outline" size="sm" disabled={!status || risk.pending} onClick={() => manual ? center.open("overview") : risk.ask("halt")}>
      <CirclePause size={14} className="text-warn" />{manual ? "查看停开" : "暂停开仓"}
    </Button>
    <Button variant={pair ? "outline" : "destructive"} size="sm" disabled={(!status || mode === "off") && !pair || risk.pending}
      onClick={() => pair ? center.open("worker") : risk.ask("close")}>
      <OctagonAlert size={14} />{pair ? "存量退出管理" : "紧急全平"}
    </Button>
  </>;
  return <>
    <header className="terminal-header">
      <div className="terminal-top">
        <button className="terminal-brand flex items-center gap-2 shrink-0 cursor-pointer" aria-label="返回行情工作区" onClick={() => center.open(null)}>
          <span className="w-6 h-6 bg-accent text-black flex items-center justify-center font-black text-sm">B</span>
          <span className="leading-tight text-left">
            <b className="block font-bold text-[13px] tracking-[0.18em]">小盘异动终端</b>
            <span className="block text-[9px] uppercase tracking-[0.22em] text-faint">Binance Trader</span>
          </span>
        </button>
        {status?.accountId && status.accountRevision ?
          <Button variant="outline" size="sm" aria-label="账户管理" aria-haspopup="dialog" className="terminal-account"
            title={[modeLabels[mode], status.accountName, ...accountNotices].join(" · ")}
            onClick={openAccounts}>
            <span className="terminal-name"><AccountModeBadge mode={mode} />
              <b className="truncate font-semibold">{status.accountName}</b><ChevronDown size={12} className="shrink-0 text-muted" /></span>
            <span className="terminal-count">
              {summary && <span>运行中 {summary.running}</span>}
              {!!accountNotices.length && <strong className={summary?.failed || summary?.liveBackground || directory.error ? "text-danger" : "text-warn"}>
                {accountNotices.map(item => <span key={item}>{item}</span>)}
              </strong>}
            </span>
          </Button> :
          <AccountModeBadge mode={pair ? "live" : mode}
            label={pair ? "存量退出 LIVE" : status?.feedMode === "offline" ? "离线演练" : undefined} />}
        <nav aria-label="主要功能" className="terminal-nav">
          {status?.multiMarket && <Button variant="outline" size="sm" aria-haspopup="dialog" aria-expanded={!!panel.target}
            onClick={() => panel.open(status.universe, useStore.getState().selected)}>
            <ArrowLeftRight size={14} />交易</Button>}
          <Button variant="outline" size="sm" aria-label="策略库" aria-haspopup="dialog" aria-expanded={strategies}
            title={"启用扫描 " + count + " 个策略"} disabled={!status} onClick={() => setStrategies(true)}>
            <Layers size={14} />策略库<small className="text-[10px] text-muted">{count}</small>
          </Button>
          <Button variant="outline" size="sm" aria-label="风控中心" aria-haspopup="dialog" aria-expanded={!!center.page && !shared} onClick={center.openRisk}>
            <ShieldCheck size={14} className="text-accent" />风控中心<i className={status?.halted ? "bg-danger" : !wsConnected || !status ||
              (center.page === "overview" && risk.stale) ? "bg-warn" : "bg-ok"} />
          </Button>
          <Button variant="outline" size="sm" aria-haspopup="dialog" aria-expanded={shared} disabled={!status} onClick={() => center.open("market")}>
            <Settings2 size={14} />设置
          </Button>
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
        <div className="terminal-emergency">{shortcuts}</div>
      </div>
      <MarketBar disabled={center.dirty || center.saving} />
      {!!alerts.length && <div className="terminal-alert" role="status">{alerts.join("　·　")}
        {status?.halted && <button onClick={() => center.open("overview")}>查看原因</button>}</div>}
      {accounts && <Suspense fallback={null}>
        <AccountManager list={directory} editing={center.dirty || center.saving} onClose={() => setAccounts(false)} onAuthorize={() => {
          setAccounts(false); center.open("access");
        }} />
      </Suspense>}
    </header>
    {panel.target && status?.multiMarket && <Suspense fallback={null}>
      <TradingDesk key={status.accountRevision ?? mode} mode={mode} start={panel.target} onClose={panel.close} />
    </Suspense>}
    {strategies && <Suspense fallback={null}>
      <StrategyLib onClose={() => setStrategies(false)} />
    </Suspense>}
    {center.page && <Suspense fallback={null}>
      <ControlWorkspace center={center} risk={risk} liveCount={summary?.liveBackground}
        shortcuts={shortcuts} onOpenAccounts={openAccounts} />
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
