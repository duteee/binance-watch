import { useState } from "react";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import type { AccountState, JournalEvent, Worker, EntryRequest } from "../lib/supervision";
import type { RiskSnapshot } from "../lib/risk";
import { api } from "../lib/api";
import { money, signed } from "../lib/riskFormat";

const ts = (v?: string | number) =>
  !v || String(v).startsWith("0001")
    ? "未收到"
    : new Date(typeof v === "number" ? v * 1000 : v).toISOString().slice(5, 19).replace("T", " ");
const units = (v: number) => v.toLocaleString("en-US", { maximumFractionDigits: 12 });
const amounts = (a?: Record<string, number>) =>
  Object.entries(a ?? {})
    .map(([k, v]) => units(v) + " " + k)
    .join(" · ") || "—";
const legs: Record<string, string> = {
  BORROW: "借入现货",
  REPAY: "归还本息",
  MARGIN_SELL: "卖出现货",
  MARGIN_BUY: "买回现货",
  PERP_BUY: "做多永续",
  PERP_SELL: "永续减仓",
};
const actions: Record<string, string> = {
  emergency: "配对紧急退出",
  "ack-account": "核实账户流水",
  resolve: "按编号核账",
  retry: "重试退出",
  "reset-drawdown": "重置回撤基准",
  ack: "确认账户流水",
  "import-exit": "补记已成交退出",
};
const stages: Record<string, string> = {
  OPENING: "开仓中",
  OPEN: "已配平",
  EXITING: "退出中",
  CLOSED: "已核清",
};
const eventTypes: Record<string, string> = {
  INTENT: "已保存",
  CONFIRMED: "已确认",
  UNKNOWN: "未确认",
  RESOLVED: "查单终态",
  REJECT: "被拒绝",
  START: "启动",
  STOP: "终止",
  SKIP: "未入场",
  EXIT: "退出",
  CLOSED: "结清",
  HEDGED: "已配平",
  HALT: "冻结",
  DATA: "行情",
  PLAN: "定仓",
  EMERGENCY: "紧急退出",
  PAUSE: "暂停",
  RESET: "重置",
  RESUME: "恢复",
};
function Wallet({ v }: { v: AccountState }) {
  return (
    <div className="rd-box">
      <div className="rd-line">
        <b>U 本位交易所账户</b>
        <span className={v.blocked ? "rd-bad" : "rd-ok"}>
          {v.connected ? "用户流已连接" : "用户流离线"} · {v.blocked ? "停开" : "监控正常"}
        </span>
      </div>
      {v.reasons.map((why, i) => (
        <small key={i} className="rd-bad">
          {why}
        </small>
      ))}
      <div className="rd-metrics">
        <div>
          交易所权益<b>{v.asOf.startsWith("0001") ? "—" : money(v.equity)}</b>
          <small>可用 {money(v.available)}</small>
        </div>
        <div>
          初始保证金<b>{money(v.initialMargin)}</b>
          <small>维持 {money(v.maintenanceMargin)}</small>
        </div>
        <div>
          占权益比例<b>{money(v.marginPct)}%</b>
          <small>上限 {v.limits.maxMarginPct}%</small>
        </div>
        <div>
          最近强平距离
          <b>{v.positions.length && v.minLiquidationPct > 0 ? money(v.minLiquidationPct) + "%" : "—"}</b>
          <small>警戒 {v.limits.minLiquidationPct}%</small>
        </div>
      </div>
      <small>
        快照 {ts(v.asOf)} UTC　已核流水至 {ts(v.lastHistory)}　累计始于 {ts(v.since)}
      </small>
      <div className="rd-line">
        <span>累计手续费 {amounts(v.fees)}</span>
        <span>资金费净额 {amounts(v.funding)}</span>
      </div>
      {v.positions.length > 0 && (
        <div className="rd-table">
          <table>
            <thead>
              <tr>
                <th>标的</th>
                <th>数量</th>
                <th>标记价</th>
                <th>强平价</th>
                <th>距离</th>
                <th>未实现</th>
              </tr>
            </thead>
            <tbody>
              {v.positions.map((p) => (
                <tr key={p.symbol + p.side}>
                  <td>
                    {p.symbol} · {p.side}
                  </td>
                  <td>{units(p.qty)}</td>
                  <td>{units(p.markPrice)}</td>
                  <td>{p.liquidationPrice ? units(p.liquidationPrice) : "未知"}</td>
                  <td>{p.liquidationPrice ? money(p.liquidationPct) + "%" : "未知"}</td>
                  <td className={signed(p.unrealized)}>{money(p.unrealized)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <details>
        <summary>最近流水 · {v.recent.length} 条</summary>
        <div className="rd-table">
          <table>
            <thead>
              <tr>
                <th>UTC 时间</th>
                <th>类型</th>
                <th>标的</th>
                <th>订单编号</th>
                <th>数量</th>
                <th>成交价</th>
                <th>费用 / 变动</th>
              </tr>
            </thead>
            <tbody>
              {[...v.recent].reverse().map((e, i) => (
                <tr key={i}>
                  <td>{ts(e.ts)}</td>
                  <td>
                    {e.external ? "外部 · " : ""}
                    {e.kind}
                  </td>
                  <td>
                    {e.symbol ?? "—"} {e.side}
                  </td>
                  <td>{e.orderId ?? "—"}</td>
                  <td>{e.qty ? units(e.qty) : "—"}</td>
                  <td>{e.price ? units(e.price) : "—"}</td>
                  <td>
                    {units(e.fee ?? e.amount ?? 0)} {e.asset}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </details>
    </div>
  );
}
export function AccountControls({ r, stale }: { r: RiskSnapshot; stale: boolean }) {
  const qc = useQueryClient();
  const [action, set] = useState("");
  const [symbol, sym] = useState("");
  const [order, id] = useState("");
  const review = useMutation({
    mutationFn: () => api.accountControl(action, symbol, order),
    onSuccess: (data) => {
      qc.setQueryData(["risk"], data);
      set("");
      id("");
    },
  });
  const marks = r.positions.filter((p) => r.locks["discrepancy:" + p.symbol]);
  const busy = review.isPending || stale;
  const canReset = !!r.locks.drawdown && !!r.locks.manual && !r.positions.length && !r.pending.length;
  const canSubmit = action === "import-exit"
    ? !!r.account && !!order.trim() && marks.some(p => p.symbol === symbol)
    : action === "ack" ? r.account?.review && r.account.ready : canReset;
  if (!r.account && !r.locks.drawdown) return null;
  return (
    <>
      {r.account && (
        <>
          <Wallet v={r.account} />
          <small>
            交易所日初权益 {money(r.accountStart ?? 0)} · 峰值 {money(r.accountPeak ?? 0)} ·
            外部入金、出金也会影响权益限额
          </small>
        </>
      )}
      <div className="rd-line rd-left">
        {r.account?.review && (
          <button disabled={busy || !r.account.ready} onClick={() => set("ack")}>
            确认账户流水
          </button>
        )}
        {r.locks.drawdown && (
          <button disabled={busy || !canReset} onClick={() => set("reset-drawdown")}>
            重置回撤基准
          </button>
        )}
        {marks.length > 0 && r.account && (
          <button
            disabled={busy}
            onClick={() => {
              set("import-exit");
              sym(marks[0].symbol);
            }}
          >
            补记完整退出
          </button>
        )}
      </div>
      {action && (
        <div className="rd-box">
          <b>{actions[action]}</b>
          {action === "import-exit" ? (
            <>
              <small>
                只对单笔完整的交易所外部平仓补记账本。系统会核对逐笔明细、订单终态及空仓快照，影子账本费用仍为估算。
              </small>
              <div className="rd-line rd-left">
                <select value={symbol} onChange={(e) => sym(e.target.value)}>
                  {marks.map((p) => (
                    <option key={p.symbol}>{p.symbol}</option>
                  ))}
                </select>
                <input placeholder="交易所订单号" value={order} onChange={(e) => id(e.target.value)} />
              </div>
            </>
          ) : (
            <small>请确认已经核对交易所的持仓、订单和资金流水。此操作不会主动开仓。</small>
          )}
          <div className="rd-line rd-left">
            <button
              disabled={busy || !canSubmit}
              onClick={() => review.mutate()}
            >
              确认{actions[action]}
            </button>
            <button onClick={() => set("")}>取消</button>
          </div>
        </div>
      )}
      {review.isError && <div className="rd-notice rd-bad">{review.error.message}</div>}
    </>
  );
}
function Events({ rows }: { rows: JournalEvent[] }) {
  return (
    <div className="rd-table rv-events">
      <table>
        <thead>
          <tr>
            <th>步骤</th>
            <th>UTC</th>
            <th>标的</th>
            <th>指令</th>
            <th>状态</th>
            <th>数量</th>
            <th>价格</th>
            <th>说明</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((e, i) => (
            <tr key={i}>
              <td>{i + 1}</td>
              <td title={ts(e.at) + " UTC"}>{ts(e.at)}</td>
              <td>{e.symbol || "账户"}</td>
              <td title={e.request?.id}>{e.request ? legs[e.request.leg] : "—"}</td>
              <td
                className={
                  ["HALT", "REJECT", "UNKNOWN"].includes(e.type)
                    ? "rd-bad"
                    : e.type === "CONFIRMED"
                      ? "rd-ok"
                      : ""
                }
              >
                {eventTypes[e.type] ?? e.type}
              </td>
              <td>
                {e.result?.qty ? units(e.result.qty) : e.result ? "—" : e.request ? units(e.request.qty) : "—"}
              </td>
              <td>{e.result?.price ? units(e.result.price) : "—"}</td>
              <td title={e.result?.id}>{e.text}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
const scenarios = [
  ["normal", "正常退出"],
  ["thin-exit", "薄盘口分批退出"],
  ["reject-exit", "永续减仓被拒"],
  ["partial-perp", "永续减仓成交 40%"],
  ["unknown-perp", "减仓回报丢失"],
  ["unknown-buy", "回购回报丢失"],
  ["reject-buy", "回购失败"],
  ["unknown-repay", "还币回报丢失"],
];
export function Drills() {
  const [scenario, set] = useState("partial-perp");
  const q = useQuery({ queryKey: ["drill", scenario], queryFn: () => api.drill(scenario), retry: false });
  const r = q.data;
  return (
    <>
      <div className="rd-head">
        <b>存量退出故障演练</b>
        <span>预置双腿各 10 币 · 合成价格 · 不发送真实指令</span>
      </div>
      <div className="rd-line rd-left">
        {scenarios.map(([id, title]) => (
          <button key={id} aria-pressed={scenario === id} onClick={() => set(id)}>
            {title}
          </button>
        ))}
      </div>
      {q.isError ? (
        <div className="rd-notice rd-bad">{q.error.message}</div>
      ) : r ? (
        <>
          <div className="rd-metrics">
            <div>
              独立委托与借还<b>{r.submits}</b>
            </div>
            <div>
              剩余永续数量<b>{units(r.final.perpQty)}</b>
            </div>
            <div>
              剩余负债<b>{units(r.final.debt)}</b>
            </div>
            <div>
              自由现货余量<b>{units(r.final.freeBase)}</b>
            </div>
            <div>
              最终核查<b className={r.verified ? "rd-up" : "rd-down"}>{r.verified ? "通过" : "需核查"}</b>
            </div>
          </div>
          <div className="rd-box">
            <div className="rd-line">
              <b>{r.verified ? "已核清仓位和负债" : "存在未结风险"}</b>
              <span>{r.state.review}</span>
            </div>
            {r.state.completed.map((p) => (
              <small key={p.plan.symbol}>
                初始借入 {units(p.loan)} 币　初始已卖 {units(p.sold)} 币　回购 {units(p.bought)} 币　归还本息{" "}
                {units(p.repaid)} 币　费用 {amounts(p.fees)}
              </small>
            ))}
            <small>
              借币按小时向上计。多买的现货零头保留在余额中，不计作已实现收益。表格区分已保存的意图与实际成交回报。
            </small>
          </div>
          {r.atFailure && (
            <div className="rd-notice">
              故障时测试钱包仍有永续 {units(r.atFailure.perpQty)} 币，负债 {units(r.atFailure.debt)}{" "}
              币。下表按顺序展示核查与回收过程。
            </div>
          )}
          <Events rows={r.state.recent} />
        </>
      ) : (
        <p>运行独立场景…</p>
      )}
    </>
  );
}

function Limits({ w }: { w: Worker }) {
  const positions = Object.values(w.positions);
  const rows = positions.length ? positions : w.completed.slice(-1);
  return (
    <>
      {rows.map((p) => (
        <div key={p.plan.symbol} className="rd-box">
          <div className="rd-line">
            <b>
              {positions.length ? "持仓" : "最近结清"}　{p.plan.symbol} · {p.plan.strategy}　
              {money(p.plan.notional)} USDT
            </b>
            <span>
              限制项　{p.plan.binding}　·　情景亏损 {money(p.plan.stressLoss)} USDT
            </span>
          </div>
          <div className="rd-caps">
            {p.plan.caps?.map((c) => (
              <div key={c.name} className={p.plan.binding === c.name ? "binding" : ""}>
                <small>{c.name}</small>
                <b>{money(c.amount)}</b>
              </div>
            ))}
          </div>
          <small>
            历史入场基差 {money(p.plan.basis * 100)}%　中位数 {money(p.plan.median * 100)}%　已结算费率{" "}
            {p.plan.funding == null ? "—" : (p.plan.funding * 100).toFixed(4) + "%"}　等币数目标{" "}
            {units(p.plan.qty)}。上限按永续名义额折算。
          </small>
        </div>
      ))}
    </>
  );
}
function Positions({ w }: { w: Worker }) {
  const rows = Object.values(w.positions);
  return (
    <>
      <div className="rd-metrics">
        <div>
          配对账户权益<b>{money(w.equity)}</b>
          <small>日初 {money(w.dayStart)}</small>
        </div>
        <div>
          双腿名义敞口<b>{money(w.gross)}</b>
          <small>配对数 {rows.length}</small>
        </div>
        <div>
          峰值回撤<b>{money(w.peak ? 100 * (1 - w.equity / w.peak) : 0)}%</b>
          <small>峰值 {money(w.peak)}</small>
        </div>
        <div>
          未决指令<b>{Object.keys(w.waiting ?? {}).length + Number(Boolean(w.pending))}</b>
          <small>仅核对原编号，不重发</small>
        </div>
      </div>
      <div className="rd-table">
        <table>
          <thead>
            <tr>
              <th>标的</th>
              <th>状态</th>
              <th>开仓时间 UTC</th>
              <th>永续多头</th>
              <th>待还本息</th>
              <th>已买回</th>
              <th>原因</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((p) => (
              <tr key={p.plan.symbol}>
                <td>
                  {p.plan.strategy} · {p.plan.symbol}
                </td>
                <td>{stages[p.phase]}</td>
                <td>{ts(p.plan.ts)}</td>
                <td>{units(p.perp)}</td>
                <td>{units(p.debt)}</td>
                <td>{units(p.bought)}</td>
                <td>{p.reason || p.plan.binding}</td>
              </tr>
            ))}
          </tbody>
        </table>
        {!rows.length && <div className="rd-empty">当前无配对持仓</div>}
      </div>
    </>
  );
}
export function WorkerDesk() {
  const q = useQuery({ queryKey: ["worker"], queryFn: api.pairWorker, refetchInterval: 3000, retry: false });
  const [choice, choose] = useState<{ action: string; mode?: string; entry?: EntryRequest; sym?: string }>({
    action: "",
  });
  const [tx, setTx] = useState("");
  const w = q.data?.worker;
  const ctl = useMutation({
    mutationFn: () =>
      api.workerCommand(choice.mode!, choice.action, choice.entry?.symbol || choice.sym, tx, choice.entry?.id),
    onSuccess: () => {
      choose({ action: "" });
      setTx("");
    },
    onSettled: () => {
      void q.refetch();
    },
  });
  if (q.isError) return <div className="rd-notice rd-bad">{q.error.message}</div>;
  if (!q.data) return <p>载入任务状态…</p>;
  if (!w) return <p>未载入存量退出账本。</p>;
  if (!w.exitOnly || w.mode !== "live")
    return <p role="alert" className="rd-bad">服务未确认仅可退出。请核对服务版本和账本。</p>;
  const waiting = [...Object.values(w.waiting ?? {}), ...(w.pending ? [w.pending] : [])];
  const button = (action: string, disabled = false, entry?: EntryRequest, sym?: string) => (
    <button
      className={action === "emergency" ? "rd-danger" : ""}
      disabled={disabled || ctl.isPending}
      onClick={() => {
        choose({ action, entry, sym, mode: w.mode });
        setTx(entry?.txId ?? "");
      }}
    >
      {actions[action]}
    </button>
  );
  return (
    <>
      <div className="rd-head">
        <strong className="rd-bad">历史配对实盘 · 仅可退出</strong>
        <span>{ts(w.lastBar)} UTC 最近收盘</span>
      </div>
      {[
        w.review,
        w.problem,
        w.dailyStop && "日亏锁",
        w.drawdownStop && "回撤锁",
        w.emergency && (Object.keys(w.positions).length ? "紧急退出仍有仓位" : "紧急退出已清仓，保持停开"),
      ]
        .filter(Boolean)
        .map((r, i) => (
          <div className="rd-notice" key={i}>
            {r}
          </div>
        ))}
      <div className="rd-line rd-left">
        {button("emergency", Object.keys(w.positions).length === 0)}
        {q.data.account?.review && button("ack-account", !q.data.account.ready)}
      </div>
      {waiting.map((r) => (
        <div className="rd-line rd-notice" key={r.id}>
          <span>
            {r.symbol} · {legs[r.leg]} · {r.id}
          </span>
          {button("resolve", false, r)}
        </div>
      ))}
      {Object.values(w.positions)
        .filter((p) => p.phase === "EXITING")
        .map((p) => (
          <div key={p.plan.symbol} className="rd-line">
            {p.plan.symbol}
            {button(
              "retry",
              waiting.some((r) => r.symbol === p.plan.symbol),
              undefined,
              p.plan.symbol,
            )}
          </div>
        ))}
      {choice.action && choice.mode === w.mode && (
        <div className="rd-box">
          <b>
            将操作真实配对账户 · {actions[choice.action]}
          </b>
          <small>
            此操作可能触发减仓、回购及归还本息。未决单只按原编号核查。
          </small>
          {choice.entry && ["BORROW", "REPAY"].includes(choice.entry.leg) && (
            <input
              value={tx}
              placeholder="可填交易所已核实的借还流水号"
              onChange={(e) => setTx(e.target.value)}
            />
          )}
          <div className="rd-line rd-left">
            <button disabled={ctl.isPending} onClick={() => ctl.mutate()}>
              确认{actions[choice.action]}
            </button>
            <button onClick={() => choose({ action: "" })}>取消</button>
          </div>
        </div>
      )}
      {ctl.isError && (
        <div role="alert" className="rd-notice rd-bad">
          {ctl.error.message}
        </div>
      )}
      {ctl.isSuccess && !choice.action && <small>控制指令已处理，以下为最新核账状态。</small>}
      <Positions w={w} />
      <Limits w={w} />
      <div className="rd-line">
        <small>只管理原账本中的持仓。未决指令按整笔预留，无法启用新仓。</small>
      </div>
      {q.data.account && <Wallet v={q.data.account} />}
      {w.completed.length > 0 && (
        <details>
          <summary>已清仓配对 · 最近 {w.completed.length} 对</summary>
          <div className="rd-table">
            <table>
              <thead>
                <tr>
                  <th>策略 / 标的</th>
                  <th>开仓时间 UTC</th>
                  <th>定仓限制</th>
                  <th>名义额</th>
                  <th>归还本息</th>
                  <th>零头</th>
                  <th>手续费</th>
                  <th>退出原因</th>
                </tr>
              </thead>
              <tbody>
                {[...w.completed].reverse().map((p, i) => (
                  <tr key={i}>
                    <td>
                      {p.plan.strategy} · {p.plan.symbol}
                    </td>
                    <td>{ts(p.plan.ts)}</td>
                    <td>{p.plan.binding}</td>
                    <td>{money(p.plan.notional)}</td>
                    <td>{units(p.repaid)}</td>
                    <td>{units(p.dust)}</td>
                    <td>
                      {amounts(p.fees)}
                      {p.feesUnverified && " · 待核实"}
                    </td>
                    <td>{p.reason}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </details>
      )}
      <h3>最近配对记录</h3>
      <Events rows={w.recent} />
      <small>
        账户状态保存在独立账本。重启后只核查已有委托、持仓和负债，继续执行预设退出和应急处置。
      </small>
    </>
  );
}
