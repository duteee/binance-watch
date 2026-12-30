import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowLeftRight, RefreshCw } from "lucide-react";
import { Dialog } from "./ui/dialog";
import { Button } from "./ui/button";
import ConfirmDialog from "./ConfirmDialog";
import P2PPanel from "./P2PPanel";
import {
  marketLabels,
  modeLabels,
  orderLabels,
  trading,
  type Portfolio,
  type Quote,
  type Target,
  type Ticket,
} from "../lib/trading";
import type { Order, Position } from "../lib/types";
import { useStore } from "../lib/store";
import { cn } from "../lib/utils";
import "./trading.css";

type Confirmation = { text: string; run: () => Promise<string> };
type Confirm = (c: Confirmation) => void;
const fmt = (n: number) => n.toLocaleString("en-US", { maximumFractionDigits: 10 });
const money = (n: number) =>
  n.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 });
const outcome = (o: Order) =>
  o.symbol +
  " · " +
  o.status +
  " · 已成交 " +
  fmt(o.filledQty) +
  " / " +
  fmt(o.qty) +
  (o.filledQty ? " · 均价 " + fmt(o.filledPrice) : "");
const sideLabel = (s: string) => (s === "SHORT" ? "空" : "多");
const kinds = Object.keys(orderLabels);
const defaults: Record<string, string> = {
  spot: "BTCUSDT",
  margin: "BTCUSDT",
  futures: "BTCUSDT",
  coinm: "BTCUSD_PERP",
  options: "",
  convert: "",
  p2p: "",
};
const requestId = () =>
  Array.from(crypto.getRandomValues(new Uint8Array(12)), (n) => n.toString(16).padStart(2, "0")).join("");

export default function TradingDesk({
  mode,
  start,
  onClose,
}: {
  mode: string;
  start: Target;
  onClose: () => void;
}) {
  const qc = useQueryClient();
  const accountName = useStore(s => s.status?.accountName);
  const [target, select] = useState(start);
  const [close, setClose] = useState<Position | null>(null);
  const [confirm, ask] = useState<Confirmation | null>(null);
  const [receipt, show] = useState("");
  const [tab, setTab] = useState("当前委托");
  const query = useQuery({
    queryKey: ["trading", mode],
    queryFn: trading.view,
    refetchInterval: 2500,
    retry: false,
  });
  const action = useMutation({
    mutationFn: (c: Confirmation) => c.run(),
    onSuccess: (text) => {
      show(text);
      setClose(null);
    },
    onSettled: () => {
      ask(null);
      void qc.invalidateQueries({ queryKey: ["trading"] });
      void qc.invalidateQueries({ queryKey: ["risk"] });
    },
  });
  const d = query.data;
  // 账本查询失效时丢弃待确认交易，重连后不得重新弹出旧交易的确认框。
  useEffect(() => {
    if (query.isError || d?.mode !== mode) ask(null);
  }, [query.isError, d?.mode, mode]);
  const open = (u: string, symbol = defaults[u], p: Position | null = null) => {
    if (action.isPending) return;
    select({ universe: u, symbol });
    setClose(p);
    show("");
    action.reset();
  };
  const u = target.universe;
  const confirmAction: Confirm = (c) => {
    if (action.isPending) return;
    show("");
    action.reset();
    ask(c);
  };
  return (
    <Dialog
      open
      title={"交易中心　/　" + modeLabels[mode]}
      widthClass="w-[1040px]"
      scrollBody
      onClose={() => {
        if (!action.isPending) onClose();
      }}
    >
      {!d || d.mode !== mode || query.isError ? (
        <div className="p-6 text-warn text-xs">
          {query.error?.message || (d ? "交易环境已更改，请重新打开" : "正在读取交易账本…")}
        </div>
      ) : (
        <div className="td-wrap">
          {accountName && <div className="text-muted break-all">当前账户　<strong className="text-primary">{accountName}</strong></div>}
          {u !== "p2p" && (
            <div className="td-overview">
              <div>
                <span>策略可用 · USDT</span>
                <strong>{money(d.risk.cash - d.risk.reserved)}</strong>
              </div>
              <div>
                <span>账本权益</span>
                <strong>{money(d.risk.equity)}</strong>
              </div>
              <div>
                <span>总敞口</span>
                <strong>{money(d.risk.gross)}</strong>
              </div>
              <div>
                <span>今日损益</span>
                <strong className={d.risk.dailyPnL >= 0 ? "text-up" : "text-down"}>
                  {money(d.risk.dailyPnL)}
                </strong>
              </div>
              <div>
                <span>策略委托</span>
                <strong className={d.auto ? "text-accent" : "text-muted"}>
                  {d.auto ? "已授权" : "仅信号"}
                </strong>
              </div>
            </div>
          )}
          {mode === "live" && (
            <p className="text-danger">
              实盘操作会使用真实资产。金额与盈亏按本地账本估算，交易所实际成交及费用请在账户核对。
            </p>
          )}
          {u !== "p2p" && d.portfolio && (
            <div className="td-exposure">
              <b>组合保证金 · {mode === "paper" ? "模拟共用抵押" : d.portfolio.status || "核对中"}</b>
              <span>权益 {money(d.portfolio.equity)} USD</span>
              <span>
                {d.portfolio.estimated ? "估算" : ""}可用 {money(d.portfolio.available)}
              </span>
              <span>初始保证金 {money(d.portfolio.initial)}</span>
              {mode === "live" && (
                <>
                  <span>维持保证金 {money(d.portfolio.maintenance)}</span>
                  <span>uniMMR {fmt(d.portfolio.uniMMR)}</span>
                </>
              )}
            </div>
          )}
          {d.risk.halted && (
            <p className="text-warn">已暂停新增风险 · {Object.values(d.risk.locks).join(" / ")}</p>
          )}
          <div className="td-tabs" aria-label="交易品种">
            {Object.entries(marketLabels).map(([k, label]) => (
              <button
                key={k}
                type="button"
                disabled={!d.markets.includes(k)}
                aria-pressed={k === u}
                title={d.markets.includes(k) ? label : "官方模拟暂不可用，请使用本地模拟"}
                onClick={() => open(k)}
              >
                {label}
              </button>
            ))}
          </div>
          {u === "p2p" && d.markets.includes(u) ? (
            <P2PPanel d={d} requestConfirm={confirmAction} />
          ) : (
            <div className="td-layout">
              {!d.markets.includes(u) ? (
                <p className="text-warn">当前环境不提供此品种，请选择其他市场。</p>
              ) : u === "convert" ? (
                <ConvertPanel d={d} requestConfirm={confirmAction} />
              ) : (
                <Form
                  key={u + target.symbol + (close?.entryClientId ?? "")}
                  d={d}
                  start={target}
                  closing={close}
                  reset={() => open(u, target.symbol)}
                  requestConfirm={confirmAction}
                />
              )}
              <div className="min-w-0">
                <div className="td-tabs">
                  {["当前委托", "持仓", "最近订单", "闪兑记录", "交割记录"].map((v, i) => (
                    <button key={v} aria-pressed={tab === v} onClick={() => setTab(v)}>
                      {v}
                      {i === 0 ? " " + d.pending.length : i === 1 ? " " + d.risk.positions.length : ""}
                    </button>
                  ))}
                  <button aria-label="刷新账本" className="ml-auto" onClick={() => void query.refetch()}>
                    <RefreshCw size={13} />
                  </button>
                </div>
                <div className="td-table">
                  {tab === "持仓" ? (
                    <table>
                      <thead>
                        <tr>
                          <th>市场 / 合约</th>
                          <th>持仓量</th>
                          <th>入场价</th>
                          <th>浮动盈亏</th>
                          <th />
                        </tr>
                      </thead>
                      <tbody>
                        {d.risk.positions.map((p) => (
                          <tr key={p.entryClientId}>
                            <td>
                              {p.symbol}
                              <small>
                                {marketLabels[p.universe!]} · {sideLabel(p.side)}{" "}
                                {p.marginMode === "isolated"
                                  ? "逐仓"
                                  : p.marginMode === "cross"
                                    ? "全仓"
                                    : ""}{" "}
                                {p.leverage && p.leverage > 1 ? p.leverage + "×" : ""}
                              </small>
                              {d.expiries[p.entryClientId!] && (
                                <small>到期 {new Date(d.expiries[p.entryClientId!]).toLocaleString()}</small>
                              )}
                            </td>
                            <td>{fmt(p.qty)}</td>
                            <td>{fmt(p.entryPrice)}</td>
                            <td className={p.unrealizedPnlUsdt >= 0 ? "text-up" : "text-down"}>
                              {fmt(p.unrealizedPnlUsdt)}
                            </td>
                            <td>
                              {d.expiries[p.entryClientId!] <= Date.now() ? (
                                <span className="text-warn">等待结算</span>
                              ) : (
                                <button onClick={() => open(p.universe!, p.symbol, p)}>平仓 / 保护</button>
                              )}
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  ) : tab === "交割记录" ? (
                    <table>
                      <thead>
                        <tr>
                          <th>合约 / 到期时间</th>
                          <th>结算方式</th>
                          <th>数量</th>
                          <th>交割价 / 每单位赔付</th>
                          <th>净盈亏 · USDT</th>
                        </tr>
                      </thead>
                      <tbody>
                        {d.settlements.map((s) => (
                          <tr key={s.entryClientId}>
                            <td>
                              {s.symbol}
                              <small>{new Date(s.expiry).toLocaleString()}</small>
                            </td>
                            <td>
                              {s.kind}
                              <small title={s.reference}>{marketLabels[s.universe]}</small>
                            </td>
                            <td>{fmt(s.qty)}</td>
                            <td>
                              {fmt(s.price)}
                              {s.index != null && <small>指数 {fmt(s.index)}</small>}
                            </td>
                            <td className={s.netUsdt >= 0 ? "text-up" : "text-down"}>
                              {fmt(s.netUsdt)}
                              <small>结算费 {fmt(s.feesUsdt)}</small>
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  ) : tab === "闪兑记录" ? (
                    <table>
                      <thead>
                        <tr>
                          <th>支付</th>
                          <th>收到</th>
                          <th>状态</th>
                        </tr>
                      </thead>
                      <tbody>
                        {d.quotes.map((q) => (
                          <tr key={q.quoteId}>
                            <td>
                              {fmt(q.fromAmount)} {q.fromAsset}
                            </td>
                            <td>
                              {fmt(q.toAmount)} {q.toAsset}
                            </td>
                            <td>{q.status}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  ) : (
                    <table>
                      <thead>
                        <tr>
                          <th>市场 / 时间</th>
                          <th>委托</th>
                          <th>成交 / 数量</th>
                          <th>状态</th>
                          <th />
                        </tr>
                      </thead>
                      <tbody>
                        {(tab === "当前委托" ? d.pending.map((p) => p.order) : d.recent).map((o, i) => {
                          const pending = tab === "当前委托" ? d.pending[i] : undefined;
                          const id = o.clientOrderId!;
                          return (
                            <tr key={id}>
                              <td>
                                {o.symbol}
                                <small>
                                  {marketLabels[o.universe!]} · {new Date(o.ts).toLocaleTimeString()}
                                </small>
                              </td>
                              <td className={o.side === "BUY" ? "text-up" : "text-down"}>
                                {o.side === "BUY" ? "买入" : "卖出"}
                                <small>
                                  {orderLabels[o.type]}
                                  {o.price ? " " + fmt(o.price) : ""}
                                  {pending?.ticket.trigger ? " / " + pending.ticket.trigger : ""}
                                </small>
                              </td>
                              <td>
                                {fmt(o.filledQty)} / {fmt(o.qty)}
                                <small>{o.filledPrice ? fmt(o.filledPrice) : "—"}</small>
                              </td>
                              <td title={o.error || id}>
                                {o.status}
                                <small>{pending?.local ? "本地触发" : id.slice(-8)}</small>
                              </td>
                              <td>
                                {pending && (
                                  <>
                                    <button
                                      disabled={action.isPending}
                                      onClick={() =>
                                        action.mutate({
                                          text: "",
                                          run: async () => outcome(await trading.query(mode, id)),
                                        })
                                      }
                                    >
                                      查单
                                    </button>
                                    {pending.canReview && (
                                      <button
                                        onClick={() =>
                                          confirmAction({
                                            text:
                                              "已在币安核对 " +
                                              o.symbol +
                                              " 原委托 " +
                                              id +
                                              "，确认没有挂单、成交或相关资金变动？系统会只读复查，符合条件时释放该笔预留并保持暂停。不会重新发单。",
                                            run: async () => {
                                              await trading.reconcile(mode, id);
                                              return "已记录未送达，账户仍暂停。请核对余额和持仓后再手动恢复。";
                                            },
                                          })
                                        }
                                      >
                                        核对未送达
                                      </button>
                                    )}
                                    <button
                                      onClick={() =>
                                        confirmAction({
                                          text:
                                            "撤销 " +
                                            marketLabels[o.universe!] +
                                            " " +
                                            o.symbol +
                                            " 剩余委托 " +
                                            id +
                                            "？已成交部分将保留。",
                                          run: async () => outcome(await trading.cancel(mode, id)),
                                        })
                                      }
                                    >
                                      撤单
                                    </button>
                                  </>
                                )}
                              </td>
                            </tr>
                          );
                        })}
                      </tbody>
                    </table>
                  )}
                </div>
                <div className="td-exposure">
                  <b>分市场敞口 · USDT</b>
                  {Object.entries(d.exposure).map(([k, v]) => (
                    <span key={k}>
                      {marketLabels[k]}　{money(v)}
                    </span>
                  ))}
                  {!Object.keys(d.exposure).length && <span>当前无持仓或在途开仓</span>}
                </div>
                {Object.keys(d.dust ?? {}).length > 0 && (
                  <div className="td-exposure">
                    <b>不足一手的余额 · 按成本计入权益</b>
                    {Object.entries(d.dust ?? {}).map(([key, item]) => (
                      <span key={key} title={key}>
                        {marketLabels[item.universe]} {item.symbol}　{item.qty} {item.asset} ·{" "}
                        {money(item.costUsdt)} USDT
                        {item.borrow ? " · 请在币安核对借款和还款" : ""}
                      </span>
                    ))}
                  </div>
                )}
                <div
                  role="status"
                  className={cn("td-receipt", action.isError ? "text-danger" : "text-accent")}
                >
                  {action.error?.message || (action.isPending ? "正在核对交易回报…" : receipt)}
                </div>
                <p className="text-faint">
                  {mode === "paper"
                    ? "本地模拟使用公开盘口和虚拟资金，手续费按单边 0.1% 估算。"
                    : "操作前请在「设置 → 操作授权」解锁。"}{" "}
                  切换行情市场后，其他市场的持仓仍会继续核对。
                </p>
              </div>
            </div>
          )}
          {u === "p2p" && (
            <div role="status" className={cn("td-receipt", action.isError ? "text-danger" : "text-accent")}>
              {action.error?.message || (action.isPending ? "正在核对回报…" : receipt)}
            </div>
          )}
          <ConfirmDialog
            open={!!confirm}
            title={modeLabels[mode] + " · 确认操作"}
            description={<>{accountName && <strong className="block mb-1.5">{accountName}</strong>}{confirm?.text}</>}
            danger={mode === "live"}
            onClose={() => {
              if (!action.isPending) ask(null);
            }}
            loading={action.isPending}
            onConfirm={() => {
              if (confirm && !action.isPending) action.mutate(confirm);
            }}
            confirmText={mode === "live" ? "确认实盘操作" : "确认模拟操作"}
          />
        </div>
      )}
    </Dialog>
  );
}

type PanelProps = { d: Portfolio; requestConfirm: Confirm };
function Form({
  d,
  requestConfirm,
  start,
  closing,
  reset,
}: PanelProps & { start: Target; closing: Position | null; reset: () => void }) {
  const u = start.universe;
  const options = u === "options",
    futures = u === "futures" || u === "coinm";
  const portfolio = !!d.portfolio && (futures || u === "margin");
  const [symbol, setSymbol] = useState(start.symbol || defaults[u]);
  const [side, setSide] = useState(closing?.side || "LONG");
  const [marginMode, setMargin] = useState(closing?.marginMode || "cross");
  const [borrow, setBorrow] = useState(false);
  const [type, setType] = useState(options ? "LIMIT" : "MARKET");
  const [tif, setTif] = useState("GTC");
  const [size, setSize] = useState(closing ? String(closing.qty) : "");
  const [byQty, setQty] = useState(!!closing || options || u === "coinm");
  const [price, setPrice] = useState("");
  const [trigger, setTrigger] = useState("");
  const [trail, setTrail] = useState("1");
  const [lev, setLev] = useState("1");
  const [lookup, setLookup] = useState(symbol);
  useEffect(() => {
    const id = setTimeout(() => setLookup(symbol), 400);
    return () => clearTimeout(id);
  }, [symbol]);
  const q = useQuery({
    queryKey: ["orderbook", d.mode, u, lookup],
    queryFn: () => trading.book(u, lookup),
    enabled: !!lookup,
    retry: false,
    refetchInterval: 7000,
  });
  const book = !q.isError && lookup === symbol && q.data?.mode === d.mode ? q.data : undefined;
  const symbols = useStore((s) => s.symbols);
  const current = useStore((s) => s.status?.universe);
  const limit = type.includes("LIMIT"),
    oco = type === "OCO",
    trailing = type === "TRAILING_STOP";
  const triggered = oco || type.startsWith("STOP") || type.startsWith("TAKE");
  const local = (oco && (futures || d.mode === "paper")) || (trailing && !futures);
  const canShort = u !== "spot" && (!options || d.optionShort) && (u !== "margin" || d.borrow);
  const isBuy = closing ? side === "SHORT" : side === "LONG";
  const missing =
    closing &&
    !d.risk.positions.some((p) => p.entryClientId === closing.entryClientId && p.qty === closing.qty);
  const submit = () => {
    const t: Ticket = {
      mode: d.mode,
      portfolio,
      requestId: requestId(),
      universe: u,
      symbol,
      side,
      action: closing ? "CLOSE" : "OPEN",
      type,
      ...(byQty ? { qty: Number(size) } : { usdt: Number(size) }),
      ...(closing ? { entryClientId: closing.entryClientId, expectedQty: closing.qty } : {}),
      ...(u === "margin" ? { marginMode, borrow } : {}),
      ...(limit ? { timeInForce: tif } : {}),
      ...(limit || oco ? { price: Number(price) } : {}),
      ...(triggered ? { trigger: Number(trigger) } : {}),
      ...(trailing ? { trailPct: Number(trail) } : {}),
    };
    const detail = [
      marketLabels[u],
      portfolio ? "组合保证金" : "",
      u === "margin" ? (marginMode === "cross" ? "全仓" : "逐仓") : "",
      symbol,
      (closing ? "平" : "开") + sideLabel(side),
      orderLabels[type],
      limit ? tif : "",
      size + " " + (byQty ? (u === "coinm" ? "张" : "单位") : "USDT"),
      limit || oco ? "价格 " + price : "",
      triggered ? "触发 " + trigger : "",
      trailing ? "回调 " + trail + "%" : "",
      borrow ? "允许自动借币并产生利息" : "",
      local ? "由本机监控触发，服务停止期间无法执行" : "",
    ].filter(Boolean);
    requestConfirm({ text: detail.join(" · "), run: async () => outcome(await trading.submit(t)) });
  };
  return (
    <form
      className="td-form"
      onSubmit={(e) => {
        e.preventDefault();
        submit();
      }}
    >
      {closing && (
        <div className="flex justify-between items-center">
          <b>
            平{sideLabel(side)} · 可平 {fmt(closing.qty)}
          </b>
          <button type="button" onClick={reset}>
            返回开仓
          </button>
        </div>
      )}
      <label>
        交易对 / 合约代码
        <input
          required
          list="td-symbols"
          disabled={!!closing}
          placeholder={options ? "输入完整期权合约代码" : "输入交易对"}
          value={symbol}
          onChange={(e) => setSymbol(e.target.value.trim().toUpperCase())}
        />
      </label>
      <datalist id="td-symbols">
        {u === current && symbols.map((s) => <option key={s.symbol} value={s.symbol} />)}
      </datalist>
      {book ? (
        <div className="td-book">
          <button type="button" onClick={() => setPrice(String(book.bid))}>
            买一 <b className="text-up">{fmt(book.bid)}</b>
          </button>
          <button type="button" onClick={() => setPrice(String(book.ask))}>
            卖一 <b className="text-down">{fmt(book.ask)}</b>
          </button>
          <small>
            价格步长 {book.tick} · 数量步长 {book.step} · 最小数量 {book.minQty}
            {book.minValue > 0 ? " · 最小名义额 " + fmt(book.minValue) + " " + book.quote : ""}
            {u === "coinm" ? " · 面值 " + book.unit + " USD" : options ? " · 单位 " + book.unit : ""}
            {book.expiry > 0 && <span> · 到期 {new Date(book.expiry).toLocaleString()}</span>}
          </small>
        </div>
      ) : (
        <p className="text-warn">
          {q.error?.message || (symbol ? "正在核对交易规则…" : "从期权雷达点「交易」可带入合约")}
        </p>
      )}
      {!closing && (
        <div className="td-sides">
          <button type="button" aria-pressed={side === "LONG"} onClick={() => setSide("LONG")}>
            {u === "spot" ? "买入" : "开多"}
          </button>
          {u !== "spot" && (
            <button
              type="button"
              aria-pressed={side === "SHORT"}
              disabled={!canShort}
              onClick={() => setSide("SHORT")}
            >
              开空{!canShort ? " · 未授权" : ""}
            </button>
          )}
        </div>
      )}
      {u === "margin" && !closing && (
        <>
          <label>
            保证金模式
            <select value={marginMode} onChange={(e) => setMargin(e.target.value)}>
              <option value="cross">全仓</option>
              {!portfolio && <option value="isolated">逐仓</option>}
            </select>
          </label>
          <label className="td-check">
            <input
              type="checkbox"
              disabled={!d.borrow}
              checked={borrow}
              onChange={(e) => setBorrow(e.target.checked)}
            />
            允许按需借币，平仓时自动还款{d.borrow ? "" : "（未授权）"}
          </label>
        </>
      )}
      {futures && !closing && d.leverage && (
        <div className="td-row">
          <label>
            目标杠杆倍数
            <input type="number" min="1" max="125" value={lev} onChange={(e) => setLev(e.target.value)} />
          </label>
          <Button
            type="button"
            variant="outline"
            disabled={!book || Number(lev) < 1}
            onClick={() =>
              requestConfirm({
                text: "调整 " + symbol + " 合约杠杆至 " + lev + " 倍，可能影响整个合约的保证金要求。",
                run: async () => {
                  await trading.leverage(d.mode, u, symbol, Number(lev), portfolio);
                  return symbol + " 已调整为 " + lev + " 倍";
                },
              })
            }
          >
            单独调整
          </Button>
        </div>
      )}
      <div className="td-row">
        <label>
          委托类型
          <select value={type} onChange={(e) => setType(e.target.value)}>
            {kinds
              .filter((k) => (options ? k === "LIMIT" : k !== "OCO" || closing))
              .map((k) => (
                <option value={k} key={k}>
                  {orderLabels[k]}
                </option>
              ))}
          </select>
        </label>
        {limit && (
          <label>
            有效方式
            <select value={tif} onChange={(e) => setTif(e.target.value)}>
              {["GTC", "IOC", "FOK"].map((v) => (
                <option key={v}>{v}</option>
              ))}
            </select>
          </label>
        )}
      </div>
      {triggered && <Field name={oco ? "止损触发价" : "触发价"} value={trigger} set={setTrigger} />}
      {(limit || oco) && <Field name={oco ? "止盈触发价" : "限价"} value={price} set={setPrice} />}
      {trailing && <Field name="回调比例（%）" value={trail} set={setTrail} />}
      <div className="td-row">
        <Field
          name={byQty ? (u === "coinm" ? "数量（张）" : "委托数量") : "名义金额（USDT）"}
          value={size}
          set={setSize}
        />
        {!closing && (
          <Button
            type="button"
            variant="outline"
            onClick={() => {
              setQty(!byQty);
              setSize("");
            }}
          >
            <ArrowLeftRight size={13} />
            {byQty ? "按金额" : "按数量"}
          </Button>
        )}
      </div>
      {local && <p className="text-warn">本地监控，任一条件满足后提交市价单。进程停止或断网期间无法触发。</p>}
      {missing && <p className="text-danger">原持仓已变化，请重新选择。</p>}
      <Button
        type="submit"
        disabled={
          !book ||
          !!missing ||
          (!closing && d.risk.halted) ||
          Number(size) <= 0 ||
          (!closing && u === "margin" && side === "SHORT" && !borrow)
        }
        className={cn("w-full mt-1 text-black", isBuy ? "bg-up" : "bg-down")}
      >
        {modeLabels[d.mode]} · {closing ? "平仓" : isBuy ? "买入开仓" : "卖出开仓"}
      </Button>
    </form>
  );
}

function Field({ name, value, set }: { name: string; value: string; set: (s: string) => void }) {
  return (
    <label>
      {name}
      <input
        type="number"
        required
        min="0.000000000001"
        step="any"
        inputMode="decimal"
        value={value}
        onChange={(e) => set(e.target.value)}
      />
    </label>
  );
}

function ConvertPanel({ d, requestConfirm }: PanelProps) {
  const [from, setFrom] = useState("USDT"),
    [to, setTo] = useState("BTC"),
    [amount, setAmount] = useState("");
  const [now, tick] = useState(Date.now);
  const [q, setQuote] = useState<Quote | null>(null);
  const blocked = d.risk.halted && !(to === "USDT" && d.assets[from] >= Number(amount));
  const quote = useMutation({
    mutationFn: () => trading.quote(d.mode, from, to, Number(amount)),
    onSuccess: setQuote,
  });
  useEffect(() => {
    const id = setInterval(() => tick(Date.now()), 500);
    return () => clearInterval(id);
  }, []);
  const time = q ? Math.ceil((q.validTimestamp - now) / 1000) : 0;
  return (
    <form
      className="td-form"
      onChange={() => setQuote(null)}
      onSubmit={(e) => {
        e.preventDefault();
        setQuote(null);
        quote.mutate();
      }}
    >
      <div className="td-row">
        <label>
          支付币种
          <input required value={from} onChange={(e) => setFrom(e.target.value.trim().toUpperCase())} />
        </label>
        <label>
          接收币种
          <input required value={to} onChange={(e) => setTo(e.target.value.trim().toUpperCase())} />
        </label>
      </div>
      <Field name="支付数量" value={amount} set={setAmount} />
      <Button disabled={quote.isPending || from === to || blocked} type="submit" variant="outline">
        获取报价
      </Button>
      {quote.error && <p className="text-danger">{quote.error.message}</p>}
      {q && q.fromAsset === from && q.toAsset === to && q.fromAmount === Number(amount) && (
        <>
          <strong>
            可得 {fmt(q.toAmount)} {to}
          </strong>
          <Button
            type="button"
            disabled={time <= 0 || blocked}
            onClick={() =>
              requestConfirm({
                text: "使用 " + q.fromAmount + " " + from + " 兑换 " + q.toAmount + " " + to,
                run: async () => {
                  setQuote(null);
                  const v = await trading.accept(d.mode, q.quoteId);
                  return "兑换状态 · " + v.status;
                },
              })
            }
          >
            {time > 0 ? "确认兑换 · " + time + " 秒" : "报价已过期"}
          </Button>
        </>
      )}
      <p className="text-muted">
        {d.mode === "paper" ? "虚拟闪兑钱包" : "本账本闪兑余额"}　
        {Object.entries(d.assets)
          .map(([k, v]) => fmt(v) + " " + k)
          .join(" · ") || "暂无非 USDT 资产"}
      </p>
    </form>
  );
}
