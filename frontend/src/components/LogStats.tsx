import { useEffect, useMemo, useState } from "react";
import { fmtSymbol, fmtTaipeiDate, fmtUsdt } from "../lib/format";
import { countRate, realizedCurve, summarizeActivity, summarizeStrategies } from "../lib/logStats";
import { useStore } from "../lib/store";
import { summarizeTrades, tradeTime } from "../lib/tradeMetrics";
import type { Order, Signal, TradeRecord } from "../lib/types";
import { ValueCurve } from "./ValueCurve";
import "./logStats.css";

function pnlColor(value: number) {
  return value > 0 ? "text-up" : value < 0 ? "text-down" : "text-primary";
}

function Metric({ label, value, note, color = "text-primary" }: {
  label: string; value: number | string; note: string; color?: string;
}) {
  return <div>
    <dt>{label}</dt>
    <dd><strong className={color}>{value}</strong><span>{note}</span></dd>
  </div>;
}

function Strategies({ trades }: { trades: TradeRecord[] }) {
  const rows = useMemo(() => summarizeStrategies(trades), [trades]);
  return <table className="stats-strategies" aria-label="按策略统计平仓表现">
    <thead><tr>
      <th scope="col">策略表现</th><th scope="col">平仓</th><th scope="col">胜率</th>
      <th scope="col" aria-sort="descending">净盈亏 · USDT ↓</th>
    </tr></thead>
    <tbody>{rows.length ? rows.map(r => (
      <tr key={r.key}>
        <th scope="row" className="truncate" title={r.id && r.id !== r.label ? r.label + " · " + r.id : r.label}>{r.label}</th>
        <td>{r.count}</td>
        <td title={r.wins + " 盈 · " + r.losses + " 亏 · " + (r.count - r.wins - r.losses) + " 平"}>
          {countRate(r.wins, r.count)}
        </td>
        <td className={pnlColor(r.net)}>{fmtUsdt(r.net)}</td>
      </tr>
    )) : <tr><td colSpan={4} className="text-muted text-left">暂无匹配的平仓记录</td></tr>}</tbody>
  </table>;
}

function RealizedPnl({ trades }: { trades: TradeRecord[] }) {
  const { ordered, values, drawdown } = useMemo(() => realizedCurve(trades), [trades]);
  const [cursor, setCursor] = useState<number>();
  const i = Math.min(cursor ?? ordered.length, ordered.length);
  const row = ordered[i - 1];
  const label = row ? `${tradeTime(row.exitTs)} · ${fmtSymbol(row.symbol)} · 本笔 ${fmtUsdt(row.netPnlUsdt)} · 累计 ${fmtUsdt(values[i])}` : "起点 · 0 USDT";
  return <section className="mt-2 py-2 border-y border-line space-y-1.5">
    <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
      <h3 className="font-semibold text-primary">累计净盈亏 · USDT</h3>
      <span className="text-accent-hover">{label}</span>
      <span className="ml-auto text-muted" title="当前筛选范围内，从累计已实现盈亏峰值至后续低点的最大下降金额，不含未平仓浮盈亏">
        已平仓最大回撤 <b className="text-body">{drawdown.toFixed(2)} U</b>
      </span>
    </div>
    <ValueCurve data={values} baseline={0} index={i} select={setCursor} format={fmtUsdt} label={label}
      ariaLabel="按平仓顺序查看累计净盈亏" heightClass="h-24" />
    <div className="flex items-center justify-between text-[10px] text-muted">
      <span>按平仓顺序 · 第 {i} / {ordered.length} 笔</span>
      <button type="button" className="cursor-pointer hover:text-primary" onClick={() => setCursor(undefined)}>回到最新</button>
    </div>
  </section>;
}

function taipeiToday() {
  return fmtTaipeiDate(Date.now() / 1000);
}

export function LogStats({ trades, signals, orders }: { trades: TradeRecord[]; signals: Signal[]; orders: Order[] }) {
  const select = useStore(s => s.select);
  const [today, setToday] = useState(taipeiToday);
  // Refresh the daily count even if no new signal arrives at midnight UTC+8.
  useEffect(() => {
    const day = 86400000;
    const timer = window.setTimeout(() => setToday(taipeiToday()), day - (Date.now() + 8 * 3600000) % day);
    return () => window.clearTimeout(timer);
  }, [today]);

  const s = useMemo(() => summarizeActivity(signals, orders, today), [signals, orders, today]);
  const { net, wins, losses } = useMemo(() => summarizeTrades(trades), [trades]);
  const flat = trades.length - wins - losses;
  return <section className="log-stats text-[11px] text-body tabular-nums" aria-label="复盘统计">
    <p className="text-[10px] text-muted">统计已加载且符合搜索条件的记录 · 策略多选仅影响台账 · 今日按 UTC+8 计算</p>
    <dl className="stats-summary">
      <Metric label="净盈亏 · USDT" value={trades.length ? fmtUsdt(net) : "—"} color={pnlColor(net)} note={trades.length + " 笔平仓"} />
      <Metric label="胜率" value={countRate(wins, trades.length)} note={wins + " 盈 · " + losses + " 亏" + (flat ? " · " + flat + " 平" : "")} />
      <Metric label="信号" value={signals.length} note={"今日 " + s.todaySignals} />
      <Metric label="订单" value={orders.length} note={"实盘 " + s.live} />
      <Metric label="完全成交" value={s.filled} note={"成交率 " + countRate(s.filled, orders.length)} />
      <Metric label="已拒绝" value={s.rejected} color={s.rejected ? "text-danger" : undefined} note={"拒绝率 " + countRate(s.rejected, orders.length)} />
    </dl>
    {trades.length > 1 && <RealizedPnl trades={trades} />}
    <div className="stats-breakdown">
      <Strategies trades={trades} />
      <div className="stats-signals">
        <section>
          <h3 className="stats-type"><b>信号类型</b><span>次数</span><span>多</span><span>空</span></h3>
          {s.byType.map(([type, row]) => (
            <div key={type} className="stats-type">
              <span className="truncate" title={type}>{type}</span>
              <span className="stats-bar" aria-hidden="true">
                <i className="bg-up" style={{ width: row.long * 100 / signals.length + "%" }} />
                <i className="bg-down" style={{ width: row.short * 100 / signals.length + "%" }} />
                <i className="bg-muted" style={{ width: (row.count - row.long - row.short) * 100 / signals.length + "%" }} />
              </span>
              <b>{row.count}</b><span className="text-up">{row.long}</span><span className="text-down">{row.short}</span>
            </div>
          ))}
          {!signals.length && <p className="py-1 text-muted">暂无匹配的信号</p>}
        </section>
        {signals.length > 0 && <section>
          <h3 className="flex justify-between"><b>高频信号标的</b><span>前 6 · 点击看图</span></h3>
          {s.topSymbols.map(([sym, count]) => (
            <div key={sym} className="stats-symbol">
              <button type="button" onClick={() => select(sym)} title={fmtSymbol(sym)}
                className="truncate text-left text-accent-hover hover:underline cursor-pointer">{fmtSymbol(sym)}</button>
              <span className="stats-bar" aria-hidden="true">
                <i className="bg-info" style={{ width: count * 100 / s.topSymbols[0][1] + "%" }} />
              </span>
              <span>{count} 次</span>
            </div>
          ))}
        </section>}
      </div>
    </div>
  </section>;
}
