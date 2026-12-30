import { useLayoutEffect, useRef, type ReactNode } from "react";
import {
  Activity, ArrowLeftRight, Bell, ChartColumn, Globe2, LayoutDashboard, Monitor, Radar, Radio,
  Settings2, Shield, ShieldCheck, SlidersHorizontal, Unplug, UserRound, KeyRound, X, type LucideIcon,
} from "lucide-react";
import Authorization from "./Authorization";
import { useStore } from "../lib/store";
import { AccountModeBadge } from "./AccountModeBadge";
import { Button } from "./ui/button";
import { ModalSurface } from "./ui/dialog";
import { isSettings, type CenterPage, type ControlCenter } from "./useControlCenter";
import type { RiskActions } from "./useRiskActions";
import { ThemeSettingsPanel } from "./ThemeSettings";
import { Drills, WorkerDesk } from "./Supervision";
import SettingsEditor from "./SettingsEditor";
import RiskDesk from "./RiskDesk";
import Notifications from "./Notifications";
import "./riskDesk.css";
import "./controlWorkspace.css";

const tabs: Record<CenterPage, [string, LucideIcon]> = {
  overview: ["风险概览", LayoutDashboard],
  limits: ["风险限额", SlidersHorizontal],
  manual: ["手动仓保护", Shield],
  execution: ["委托执行", ArrowLeftRight],
  access: ["操作授权", KeyRound],
  drills: ["故障演练", Unplug],
  worker: ["存量退出", Activity],
  market: ["监控池", Globe2],
  scanner: ["行情统计", ChartColumn],
  subscriptions: ["行情订阅", Radio],
  radar: ["异动雷达", Radar],
  appearance: ["界面外观", Monitor],
  notifications: ["消息通知", Bell],
};



export default function ControlWorkspace({ center: c, risk, liveCount, shortcuts, onOpenAccounts }: {
  center: ControlCenter; risk: RiskActions; liveCount?: number;
  shortcuts: ReactNode; onOpenAccounts: () => void;
}) {
  const status = useStore(s => s.status);
  const { page } = c;
  const ref = useRef<HTMLDivElement>(null);
  const settings = isSettings(page);
  const title = settings ? "设置" : "风控中心";
  const TitleIcon = settings ? Settings2 : ShieldCheck;
  const pair = status?.pairMode === "live";
  useLayoutEffect(() => {
    if (ref.current) ref.current.scrollTop = 0;
  }, [page, risk.receipt]);
  if (!page) return null;
  const close = () => c.open(null);
  const account = status && <>
    <UserRound size={14} />
    <b title={status.accountName}>{status.accountName || "当前账户"}</b>
    <AccountModeBadge mode={status.execMode} />
  </>;
  const heading = <div className="cc-title">
    <h1><TitleIcon size={19} className="text-accent" />{title}</h1>
    {(!settings || page === "notifications" || page === "access") && status && (status.accountId && status.accountRevision
      ? <button className="cc-account" aria-label="账户管理" aria-haspopup="dialog" onClick={onOpenAccounts}>{account}</button>
      : <div className="cc-account">{account}</div>)}
    <span className="cc-spacer" />
    {page === "overview" && risk.data && <small>快照　{new Date(risk.data.asOf).toLocaleTimeString()}</small>}
    {!settings && status && <div className="cc-shortcuts">{shortcuts}</div>}
    <Button variant="ghost" size="icon" className="shrink-0" aria-label={"关闭" + title}
      disabled={c.saving} onClick={close}><X size={16} /></Button>
  </div>;
  function tab(key: CenterPage) {
    const [label, Icon] = tabs[key];
    return <button key={key} aria-pressed={key === page} disabled={c.saving} onClick={() => c.open(key)}>
      <Icon size={16} />{label}
    </button>;
  }
  const body = () => {
    if (!status) return <>
      <p role="status" className="cc-note">正在等待账户快照。需要授权时可先解锁。</p>
      <Authorization />
    </>;
    switch (page) {
      case "overview": return <RiskDesk center={c} risk={risk} />;
      case "worker": return pair && <div className="risk-screen cc-supervision"><WorkerDesk /></div>;
      case "drills": return <div className="risk-screen cc-supervision"><Drills /></div>;
      case "access": return <Authorization key={status.accountRevision ?? status.execMode} onOpenAccounts={onOpenAccounts} />;
      case "notifications": return status.feedMode === "offline"
        ? <p className="cc-note">离线演练不连接外部渠道。请在交易终端中配置消息通知。</p>
        : <Notifications key={status.accountRevision ?? status.execMode} status={status} onAuthorize={() => c.open("access")} />;
      case "appearance": return <section className="cc-box">
        <div className="cc-box-title"><div><h3 className="cc-section">界面外观</h3><p>修改即时生效，仅保存在本浏览器。</p></div></div>
        <div className="p-4"><ThemeSettingsPanel /></div>
      </section>;
      default: return page && <SettingsEditor center={c} page={page} liveCount={liveCount} />;
    }
  };
  const draftPage = c.draft?.page;
  return <ModalSurface title={title} className="control-workspace w-[1040px] h-[680px] overflow-hidden" onDismiss={close}>
    <div className="cc-shell">
      {heading}
      <div ref={ref} className={"cc-scroll" + (status ? " cc-layout" : "")}>
        {status && <nav className="cc-nav" aria-label={title + "导航"}>
          {settings ? <>
            <small>安全与权限</small>{tab("access")}
            <small>全账户共享</small>{tab("market")}{tab("scanner")}{tab("subscriptions")}{tab("radar")}
            <small>当前账户</small>{tab("notifications")}
            <small>本机偏好</small>{tab("appearance")}
          </> : <>
            <small>当前账户</small>
            {pair && tab("worker")}
            {tab("overview")}{tab("limits")}{tab("manual")}{tab("execution")}
            <small>辅助</small>
            {tab("drills")}
          </>}
          <p>{settings ? "监控池、行情统计、行情订阅和异动雷达全账户共享。消息通知只对当前账户生效。" : "风控与执行参数仅影响当前账户。其他账户的限额和仓位独立管理。"}</p>
        </nav>}
        <div className="cc-body">
          {c.dirty && draftPage && !["limits", "manual", "execution", "market", "scanner", "radar", "subscriptions"].includes(page) &&
            <div className="cc-alert">还有未保存的修改<button onClick={() => c.open(draftPage, c.draft?.lastKey)}>返回草稿</button></div>}
          {body()}
        </div>
      </div>
    </div>
  </ModalSurface>;
}
