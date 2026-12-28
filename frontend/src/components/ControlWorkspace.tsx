import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import {
  Activity, ArrowLeft, ArrowLeftRight, Globe2, LayoutDashboard, Monitor, Radar,
  Shield, SlidersHorizontal, Unplug, UserRound, Wrench, type LucideIcon,
} from "lucide-react";
import { hasControlToken, setControlToken } from "../lib/api";
import { useStore } from "../lib/store";
import { modeLabels } from "../lib/trading";
import { isSettings, type CenterPage, type ControlCenter } from "./useControlCenter";
import type { RiskActions } from "./useRiskActions";
import { ThemeSettingsPanel } from "./ThemeSettings";
import { Drills, WorkerDesk } from "./Supervision";
import SettingsEditor from "./SettingsEditor";
import RiskDesk from "./RiskDesk";
import "./riskDesk.css";
import "./controlWorkspace.css";

const tabs: Record<CenterPage, [string, LucideIcon]> = {
  overview: ["风险概览", LayoutDashboard],
  limits: ["风险限额", SlidersHorizontal],
  manual: ["手动仓保护", Shield],
  execution: ["委托执行", ArrowLeftRight],
  tools: ["更多工具", Wrench],
  drills: ["故障演练", Unplug],
  worker: ["存量退出", Activity],
  market: ["监控池", Globe2],
  scanner: ["扫描与提醒", Radar],
  appearance: ["界面外观", Monitor],
};

function Authorization() {
  const qc = useQueryClient();
  const [credential, setCredential] = useState("");
  const [ready, setReady] = useState(hasControlToken);
  function apply(value: string) {
    setControlToken(value);
    setReady(!!value);
    setCredential("");
    void qc.invalidateQueries();
  }
  return <section className="cc-box">
    <div className="cc-box-title"><div><h3>操作授权</h3>
      <p>用于访问受保护的服务。令牌仅保留在本页内存中，刷新或切换账户后需重新载入。</p></div></div>
    <details className="risk-screen p-4">
      <summary>控制令牌　{ready ? "已在本页载入" : "未载入"}</summary>
      <div className="rd-line rd-left">
        <input aria-label="控制令牌" autoComplete="off" value={credential} type="password" placeholder="BT_CONTROL_TOKEN"
          onChange={e => setCredential(e.target.value)} />
        <button disabled={!credential.trim()} onClick={() => apply(credential)}>仅本页使用</button>
        <button onClick={() => apply("")}>清除</button>
      </div>
    </details>
  </section>;
}

export default function ControlWorkspace({ center: c, risk, liveCount }: {
  center: ControlCenter; risk: RiskActions; liveCount?: number;
}) {
  const status = useStore(s => s.status);
  const { page } = c;
  const ref = useRef<HTMLElement>(null);
  const settings = isSettings(page);
  const title = settings ? "设置" : "风控中心";
  const pair = status?.pairMode === "live";
  useLayoutEffect(() => {
    if (ref.current) ref.current.scrollTop = 0;
  }, [page, risk.receipt]);
  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !e.defaultPrevented && !document.querySelector("dialog[open], [role=dialog]:not(.control-workspace), [role=menu]"))
        c.open(null);
    };
    window.addEventListener("keydown", key);
    return () => window.removeEventListener("keydown", key);
  }, [c.open]);
  if (!page) return null;
  if (!status) return <section className="control-workspace" role="dialog" aria-label={title}>
    <div className="cc-shell">
      <div className="cc-title"><h1>{title}</h1>
        <button aria-label={"关闭" + title} onClick={() => c.open(null)}><ArrowLeft size={15} />返回行情</button>
      </div>
      <p role="status" className="cc-note mb-3">正在等待账户快照。如果服务需要授权，可先载入控制令牌。</p>
      <Authorization />
    </div>
  </section>;
  function tab(key: CenterPage) {
    const [label, Icon] = tabs[key];
    return <button key={key} aria-pressed={key === page} disabled={c.saving} onClick={() => c.open(key)}>
      <Icon size={16} />{label}
    </button>;
  }
  function body() {
    switch (page) {
      case "overview": return <RiskDesk center={c} risk={risk} />;
      case "worker": return pair && <div className="risk-screen cc-supervision"><WorkerDesk /></div>;
      case "drills": return <div className="risk-screen cc-supervision"><Drills /></div>;
      case "tools": return <Authorization />;
      case "appearance": return <section className="cc-box">
        <div className="cc-box-title"><div><h3>界面外观</h3><p>修改即时生效，仅保存在本浏览器。</p></div></div>
        <div className="p-5"><ThemeSettingsPanel /></div>
      </section>;
      default: return page && <SettingsEditor center={c} page={page} liveCount={liveCount} />;
    }
  }
  const account = status.accountName || "当前账户";
  const draftPage = c.draft?.page;
  return <section ref={ref} className="control-workspace" role="dialog" aria-label={title}>
    <div className="cc-shell">
      <div className="cc-title">
        <h1>{title}</h1>
        {!settings && <div className="cc-account"><UserRound size={14} /><b title={account}>{account}</b>
          <span className={"terminal-mode " + status.execMode}>{modeLabels[status.execMode]}</span></div>}
        {page === "overview" && risk.data && <small>快照　{new Date(risk.data.asOf).toLocaleTimeString()}</small>}
        <button aria-label={"关闭" + title} onClick={() => c.open(null)}><ArrowLeft size={15} />返回行情</button>
      </div>
      <div className="cc-layout">
        <nav className="cc-nav" aria-label={title + "导航"}>
          {settings ? <>
            <small>全账户共享</small>
            {tab("market")}{tab("scanner")}
            <small>本机偏好</small>{tab("appearance")}
          </> : <>
            <small>当前账户</small>
            {pair && tab("worker")}
            {tab("overview")}{tab("limits")}{tab("manual")}{tab("execution")}
            <small>辅助</small>
            {tab("tools")}{tab("drills")}
          </>}
          <p>{settings ? "监控池和扫描规则对所有运行账户生效。" : "风控与执行参数仅影响当前账户。其他账户的限额和仓位独立管理。"}</p>
        </nav>
        <div className="cc-body">
          {c.dirty && draftPage && !["limits", "manual", "execution", "market", "scanner"].includes(page) &&
            <div className="cc-alert">还有未保存的修改<button onClick={() => c.open(draftPage)}>返回草稿</button></div>}
          {body()}
        </div>
      </div>
    </div>
  </section>;
}
