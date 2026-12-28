import { AlertTriangle, ArrowUpRight, ShieldAlert, ShieldCheck, X } from "lucide-react";
import { useStore } from "../lib/store";
import { money, signed } from "../lib/riskFormat";
import { marketLabels, modeLabels, useTradePanel } from "../lib/trading";
import { AccountControls } from "./Supervision";
import type { RiskActions } from "./useRiskActions";
import type { ControlCenter } from "./useControlCenter";
import type { SettingKey } from "../lib/settings";

const protections: Record<string, string> = {
  none: "未保护",
  local: "本地规则",
  strategy: "策略退出",
  unconfirmed: "保护待确认",
  submitted: "已提交，待复核",
  verified: "对账时有效",
};

function Usage({ name, used, limit, unit, hint, onClick }: {
  name: string; used: number; limit?: number; unit: string; hint: string; onClick: () => void;
}) {
  const ratio = limit && limit > 0 ? Math.min(100, Math.max(0, 100 * used / limit)) : 0;
  return <button className="cc-usage" onClick={onClick} aria-label={"调整" + name}>
    <span>{name}<ArrowUpRight size={15} /></span>
    <div><b>{money(used)}</b> <small>{limit === undefined ? " / 限额待核对" :
      limit > 0 ? " / " + money(limit) + " " + unit : unit + " · 未设限"}</small></div>
    <div className="cc-track"><i style={{ width: ratio + "%" }} data-level={ratio >= 100 ? "stop" : ratio >= 80 ? "warn" : "ok"} /></div>
    <small>{hint}</small>
  </button>;
}

export default function RiskDesk({ center, risk }: { center: ControlCenter; risk: RiskActions }) {
  const status = useStore(s => s.status);
  const { data: r, error, stale, receipt } = risk;
  const result = receipt && <div className={"cc-alert" + (receipt.problem ? " negative" : "")} role={receipt.problem ? "alert" : "status"}>
    <span>{receipt.text}</span><button onClick={risk.dismiss} aria-label="关闭回执"><X size={16} /></button>
  </div>;
  if (!r || !status || r.mode !== status.execMode) return <>
    {result}
    <div className="cc-alert" role={error ? "alert" : "status"}>{error?.message || (r ? "账户环境不一致，等待重新核对…" : "正在读取账户快照…")}
      {error && <button onClick={() => center.open("access")}>前往操作授权</button>}</div>
  </>;

  const available = !stale && status.balanceSource === "exchange_available" && status.universe === r.universe &&
    Math.abs(Date.now() - Date.parse(status.ts)) < 20000 ? status.balanceUsdt : null;
  const config = !center.error && !center.stale && center.base?.execution?.mode === r.mode ? center.base.risk : undefined;
  const used = Math.max(0, -r.dailyPnL);
  const limit = r.dailyLimit;
  const warnings = Object.entries(r.locks).filter(([key]) => key !== "manual" && key !== "emergency");
  const manual = !!r.locks.manual;
  const emergency = !!r.locks.emergency;
  const edit = (key: SettingKey) => center.open("limits", key);
  const title = stale ? "数据已过期" : emergency ? "紧急退出停开" : r.halted ? (manual ? "人工暂停开仓" : "风控停开") :
    r.mode === "off" ? "仅监控" : "当前未限制开仓";
  const help = stale ? "快照暂时无法核对，已禁用恢复。请检查连接和原委托。"
    : emergency ? "禁止新增风险。请核对残仓、未决单与外部负债，完成后需手动恢复。" + (manual ? "人工暂停也在生效。" : "")
    : r.halted ? "禁止新增风险。" + (manual ? "已有持仓继续管理，手动挂单仍可能成交。" : "限制解除后可能自动恢复，需持续停开时请手动暂停。")
    : r.mode === "off" ? "当前通道不会执行交易。" : "提交委托时，仍需核对账户、盘口和交易规则。";
  return <>
    {result}
    {error && <p className="cc-alert" role="alert">{error.message}</p>}
    <section className={"cc-hero" + (stale || r.halted ? " stopped" : "")}>
      <div className="cc-headline">
        <span className="cc-shield">{stale || r.halted ? <ShieldAlert /> : <ShieldCheck />}</span>
        <div><h2>{title}</h2><p>{help}</p></div>
        {manual || emergency || r.canResume ? <button className="cc-link" disabled={risk.pending || !r.canResume || stale} onClick={() => risk.ask("resume")}>核对后恢复</button>
          : <button className="cc-link" onClick={() => center.open("limits")}>调整限额 <ArrowUpRight size={14} /></button>}
      </div>
      <div className="cc-numbers">
        <div>影子权益<strong>{stale ? "—" : money(r.equity)} <small>USDT</small></strong>本地现金 {stale ? "—" : money(r.cash)}</div>
        <div>今日盈亏 · UTC<strong className={signed(r.dailyPnL)}>{stale ? "—" : money(r.dailyPnL)} <small>USDT</small></strong>日初权益 {stale ? "—" : money(r.dayStart)}</div>
        <div>持仓数量<strong>{stale ? "—" : r.positions.length} <small>/ {config?.maxOpenPositions ?? "—"} 个</small></strong>{modeLabels[r.mode]} · {status.multiMarket ? "全市场" : marketLabels[r.universe]}</div>
        <div>在途开仓预留<strong>{stale ? "—" : money(r.reserved)} <small>USDT</small></strong>未决 {stale ? "—" : r.pending.length} 单</div>
      </div>
    </section>
    {r.mode === "live" && !status.multiMarket &&
      <div className="cc-note">交易所可用余额　{available === null ? "未知" : money(available) + " USDT"}　余额缓存 15 秒，开仓前重新查询。</div>}
    {r.budgetWarning && <p className="cc-alert">{r.budgetWarning}</p>}
    {status.pairMode === "live" && <p className="cc-alert">请在「存量退出」核对历史配对实盘账本的未决指令、持仓与借还记录。</p>}
    {warnings.map(([key, why]) => <div key={key} className="cc-alert negative">
      <AlertTriangle size={15} /><span>{why}　<small>{key}</small></span></div>)}
    {r.pending.map(o => <div className="cc-alert" key={o.clientOrderId}>
      <span>{marketLabels[o.universe ?? ""]} {o.symbol} · {o.side} {o.qty}　待核对 {o.clientOrderId} · {new Date(o.ts).toLocaleString()}</span>
      {status.multiMarket && o.universe && <button onClick={() => useTradePanel.getState().open(o.universe!, o.symbol)}>核对原委托 ↗</button>}
    </div>)}
    {!stale && <section className="cc-box">
      <div className="cc-box-title"><h3>限额使用情况</h3><small>点指标可调整对应限额</small></div>
      <div className="cc-metrics">
        <Usage name="当日亏损" used={used} unit="USDT" limit={limit}
          hint={limit > 0 ? "距停开 " + money(Math.max(0, limit + r.dailyPnL)) + " USDT" : "未设置日亏限制"} onClick={() => edit("dailyLossLimitUsdt")} />
        <Usage name="距峰值回撤" used={r.drawdownPct} unit="%" limit={config?.maxDrawdownPct}
          hint={"历史峰值 " + money(r.peak) + " USDT"} onClick={() => edit("maxDrawdownPct")} />
        <Usage name="总名义敞口" used={r.gross} unit="USDT"
          limit={config?.maxGrossPct === undefined || r.equity <= 0 ? undefined : r.equity * config.maxGrossPct / 100}
          hint={"净敞口 " + money(r.net) + " USDT"} onClick={() => edit("maxGrossPct")} />
      </div>
    </section>}
    <section className="cc-box">
      <div className="cc-box-title"><h3>{stale ? "上次快照 · " : ""}在仓风险　<small>{r.positions.length} 仓</small></h3>
        <small>上次对账　{r.lastReconcile.startsWith("0001") ? "尚无记录" : new Date(r.lastReconcile).toLocaleString()}</small>
      </div>
      <div className="rd-table">
        <table>
          <thead>
            <tr>
              <th>标的</th>
              <th>归属</th>
              <th>方向</th>
              <th>剩余数量</th>
              <th>名义额 · USDT</th>
              <th>保护状态</th>
            </tr>
          </thead>
          <tbody>
            {r.positions.map((x) => (
              <tr key={x.entryClientId || x.symbol}>
                <td>{marketLabels[x.universe ?? ""]} {x.symbol}</td>
                <td>{x.strategyId || "手动"}</td>
                <td>{x.side === "LONG" ? "多" : x.side === "SHORT" ? "空" : x.side}</td>
                <td>{x.qty}</td>
                <td>{money(x.exposureUsdt ?? x.currentPrice * x.qty)}</td>
                <td>{protections[x.protection || ""] || "未知"}
                  {!x.strategyId && <button className="cc-link ml-2" onClick={() => center.open("manual")}>手动仓保护 ↗</button>}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {!r.positions.length && <div className="rd-empty">当前无本地持仓</div>}
      </div>
    </section>
    {Object.entries(r.spotDust ?? {}).map(([symbol, dust]) => <div className="cc-alert" key={symbol}>
      {symbol} 现货零头 {dust.qty}，按成本 {money(dust.costUsdt)} USDT 计入权益，不计入可平仓数量或现金。
    </div>)}
    <div className="risk-screen cc-supervision"><AccountControls r={r} stale={stale} /></div>
    <p className="cc-note">影子账本没有覆盖交易所全部费用和负债。手动仓采用账户保护参数，策略仓沿用开仓时的冻结退出规则。</p>
  </>;
}
