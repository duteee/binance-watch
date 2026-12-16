import { useEffect, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { createPortal } from "react-dom";
import {
  AlertTriangle,
  Activity,
  BookOpen,
  Unplug,
  ShieldCheck,
  X,
} from "lucide-react";
import { api, hasControlToken, setControlToken } from "../lib/api";
import type { RiskSnapshot } from "../lib/risk";
import { useStore } from "../lib/store";
import { money, signed } from "../lib/riskFormat";
import { AccountControls, Drills, WorkerDesk } from "./Supervision";
import "./riskDesk.css";

const protections: Record<string, string> = {
  none: "未保护",
  local: "本地规则",
  strategy: "策略退出",
  unconfirmed: "保护待确认",
  submitted: "已提交，待复核",
  verified: "对账时有效",
};

function Account({ risk: r, stale }: { risk: RiskSnapshot; stale: boolean }) {
  const qc = useQueryClient();
  const status = useStore((s) => s.status);
  const available =
    !stale &&
    status?.balanceSource === "exchange_available" &&
    status.universe === r.universe &&
    Math.abs(Date.now() - Date.parse(status.ts)) < 20000
      ? status.balanceUsdt
      : null;
  const [confirm, setConfirm] = useState<"halt" | "resume" | "close" | null>(null);
  const [receipt, setReceipt] = useState("");
  const action = useMutation({
    mutationFn: async (kind: "halt" | "resume" | "close") => {
      if (kind === "close") {
        const result = await api.closeAll();
        qc.setQueryData(["risk"], result.risk);
        return (
          "紧急退出已停开 · 完整平仓 " +
          result.closed +
          " 笔 · 剩余 " +
          result.risk.positions.length +
          " 仓 · 未决 " +
          result.risk.pending.length +
          " 单"
        );
      }
      const status = await api.killswitch(kind === "halt");
      return status.halted ? "当前禁止新增风险" : "已解除人工暂停";
    },
    onSuccess: setReceipt,
    onSettled: () => {
      setConfirm(null);
      void qc.invalidateQueries({ queryKey: ["risk"] });
    },
  });
  const config = useQuery({ queryKey: ["config"], queryFn: api.config });
  const limit = r.dailyLimit;
  const used = Math.max(0, -r.dailyPnL);
  const warnings = Object.entries(r.locks);
  const unsafe = !!(
    r.pending.length ||
    Object.keys(r.locks).some((k) => !["manual", "review", "emergency"].includes(k)) ||
    (r.locks.emergency && r.positions.length)
  );
  return (
    <>
      <div className="rd-head">
        <div>
          <strong>{r.mode === "live" ? "单市场实盘通道" : "单市场实盘关闭"}</strong>　{r.universe}　·　
          {new Date(r.asOf).toLocaleTimeString()} 快照
        </div>
        <span className={stale || r.halted ? "rd-bad" : "rd-ok"}>
          {stale ? "数据已过期" : r.halted ? "禁止新增风险" : r.mode === "live" ? "未触发停开" : "仅监控"}
        </span>
      </div>
      {r.mode === "live" && (
        <div className="rd-line">
          <span className={available === null ? "rd-bad" : ""}>
            交易所可用余额　{available === null ? "未知" : money(available) + " USDT"}
          </span>
          <small>余额缓存 15 秒，开仓前重新查询</small>
        </div>
      )}
      <div className="rd-metrics">
        <div>
          影子权益 <b>{money(r.equity)}</b>
          <small>本地现金 {money(r.cash)}</small>
        </div>
        <div>
          今日损益 · UTC<b className={signed(r.dailyPnL)}>{money(r.dailyPnL)}</b>
          <small>日初 {money(r.dayStart)}</small>
        </div>
        <div>
          距峰值回撤<b>{money(r.drawdownPct)}%</b>
          <small>历史峰值 {money(r.peak)}</small>
        </div>
        <div>
          总名义敞口<b>{money(r.gross)}</b>
          <small>净敞口 {money(r.net)}</small>
        </div>
        <div>
          在途开仓预留<b>{money(r.reserved)}</b>
          <small>未决 {r.pending.length} 单</small>
        </div>
      </div>
      <div className="rd-box">
        <div className="rd-line">
          <b>日亏预算</b>
          <span>{limit > 0 ? money(used) + " / " + money(limit) + " USDT" : "未设置"}</span>
        </div>
        {limit > 0 && (
          <div className="rd-track">
            <i style={{ width: Math.min(100, (used / limit) * 100) + "%" }} />
          </div>
        )}
        <div className="rd-line">
          <small>基于影子账本估算，未包含交易所全部费用及资产负债。</small>
          <small>
            上次持仓对账　
            {r.lastReconcile.startsWith("0001") ? "尚无记录" : new Date(r.lastReconcile).toLocaleString()}
          </small>
        </div>
        {config.data &&
          r.dayStart > 0 &&
          (limit > r.dayStart || config.data.risk.maxOrderUsdt > r.dayStart) && (
            <div className="rd-notice">
              <AlertTriangle size={15} />
              单笔上限或日亏限额超过日初权益，请检查资金口径。
            </div>
          )}
      </div>
      {status?.pairMode === "live" && (
        <div className="rd-notice rd-bad">已载入历史配对实盘账本。请在「存量退出」核对未决指令、持仓与借还记录。</div>
      )}
      <AccountControls r={r} />
      {warnings.map(([key, why]) => (
        <div className="rd-notice rd-bad" key={key}>
          <AlertTriangle size={15} />
          {why} <small>{key}</small>
        </div>
      ))}
      {r.pending.map((o) => (
        <div className="rd-notice" key={o.clientOrderId}>
          {o.symbol} · {o.side} {o.qty}　待核对 {o.clientOrderId} · {new Date(o.ts).toLocaleString()}
        </div>
      ))}
      <h3>
        在仓风险 <small> {r.positions.length} 仓</small>
      </h3>
      <div className="rd-table">
        <table>
          <thead>
            <tr>
              <th>标的</th>
              <th>归属</th>
              <th>方向</th>
              <th>剩余数量</th>
              <th>名义额</th>
              <th>保护状态</th>
            </tr>
          </thead>
          <tbody>
            {r.positions.map((x) => (
              <tr key={x.symbol}>
                <td>{x.symbol}</td>
                <td>{x.strategyId || "手动"}</td>
                <td>{x.side}</td>
                <td>{x.qty}</td>
                <td>{money(x.currentPrice * x.qty)}</td>
                <td>{protections[x.protection || ""] || "未知"}</td>
              </tr>
            ))}
          </tbody>
        </table>
        {!r.positions.length && <div className="rd-empty">当前无本地持仓</div>}
      </div>
      <h3>账户控制</h3>
      <div className="rd-line rd-left">
        <button disabled={action.isPending || !!r.locks.manual} onClick={() => setConfirm("halt")}>
          暂停新仓
        </button>
        <button
          disabled={action.isPending || !r.halted || unsafe || stale}
          onClick={() => setConfirm("resume")}
        >
          核对后恢复
        </button>
        <button
          className="rd-danger"
          disabled={action.isPending || !r.positions.length || r.mode !== "live"}
          onClick={() => setConfirm("close")}
        >
          停开并紧急退出
        </button>
      </div>
      {confirm && (
        <div className="rd-box">
          <b>
            {confirm === "resume"
              ? "确认账户状态和风险已核对，解除人工锁？"
              : confirm === "halt"
                ? "暂停后继续管理已有仓位，跨日保持暂停。"
                : "将向交易所发出真实平仓请求。系统先停止新增风险，成交后仍需核对残仓。"}
          </b>
          <div className="rd-line rd-left">
            <button
              disabled={action.isPending || (confirm === "resume" && (unsafe || stale))}
              onClick={() => {
                setReceipt("");
                action.mutate(confirm);
              }}
            >
              确认操作
            </button>
            <button onClick={() => setConfirm(null)} disabled={action.isPending}>
              取消
            </button>
          </div>
        </div>
      )}
      {action.error && (
        <div className="rd-bad" role="alert">
          {action.error.message}
        </div>
      )}
      {receipt && <div role="status">{receipt}</div>}
    </>
  );
}

export default function RiskDesk({ onClose }: { onClose: () => void }) {
  const [credential, setCredential] = useState("");
  const [ready, setReady] = useState(hasControlToken());
  const qc = useQueryClient();
  const modal = useRef<HTMLDialogElement>(null);
  const pairMode = useStore((s) => s.status?.pairMode);
  const [tab, setTab] = useState<"risk" | "worker" | "drills">(
    pairMode === "live" ? "worker" : "risk",
  );
  const q = useQuery({ queryKey: ["risk"], queryFn: api.risk, refetchInterval: 2000, retry: false });
  const [now, setNow] = useState(Date.now());
  useEffect(() => {
    const el = modal.current;
    el?.showModal();
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => {
      clearInterval(timer);
      el?.close();
    };
  }, []);
  const stale = q.isError || now - q.dataUpdatedAt > 8000;
  return createPortal(
    <dialog ref={modal} className="risk-screen" aria-label="风控中心" onCancel={onClose}>
      <div className="rd-bar">
        <ShieldCheck size={19} />
        <h2>风控中心</h2>
        <button className="rd-close" onClick={onClose} aria-label="关闭风控中心">
          <X size={18} />
        </button>
      </div>
      <nav>
        <button aria-pressed={tab === "risk"} onClick={() => setTab("risk")}>
          <BookOpen size={15} />
          账户与风控
        </button>
        <button aria-pressed={tab === "drills"} onClick={() => setTab("drills")}>
          <Unplug size={15} />
          故障演练
        </button>
        {pairMode === "live" && (
          <button aria-pressed={tab === "worker"} onClick={() => setTab("worker")}>
            <Activity size={15} />
            存量退出
          </button>
        )}
      </nav>
      <section className="rd-body" key={tab}>
        {tab === "risk" ? (
          <>
            {q.isError && (
              <div className="rd-notice rd-bad" role="alert">
                {q.error.message}
              </div>
            )}
            {q.data ? <Account risk={q.data} stale={stale} /> : !q.isError && <p>读取账户快照…</p>}
          </>
        ) : tab === "drills" ? (
          <Drills />
        ) : (
          <WorkerDesk />
        )}
        {(tab === "risk" || tab === "worker") && (
          <details>
            <summary>控制令牌　{ready ? "已在本页载入" : "未载入"}</summary>
            <div className="rd-line rd-left">
              <input
                aria-label="控制令牌"
                autoComplete="off"
                value={credential}
                type="password"
                placeholder="BT_CONTROL_TOKEN"
                onChange={(e) => setCredential(e.target.value)}
              />
              <button
                disabled={!credential}
                onClick={() => {
                  setControlToken(credential);
                  setCredential("");
                  setReady(true);
                  void qc.invalidateQueries();
                }}
              >
                仅本页使用
              </button>
              <button
                onClick={() => {
                  setControlToken("");
                  setCredential("");
                  setReady(false);
                  void qc.invalidateQueries();
                }}
              >
                清除
              </button>
            </div>
          </details>
        )}
      </section>
    </dialog>,
    document.body,
  );
}
