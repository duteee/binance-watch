import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { trading, type P2PRequest, type Portfolio, type P2PAd } from "../lib/trading";
import { Button } from "./ui/button";

type Props = {
  d: Portfolio;
  requestConfirm: (args: { text: string; run: () => Promise<string> }) => void;
};
const format = (n: number) => n.toLocaleString("zh-CN", { maximumFractionDigits: 10 });
const id = () =>
  Array.from(crypto.getRandomValues(new Uint8Array(12)), (n) => n.toString(16).padStart(2, "0")).join("");
const stateNames: Record<string, string> = {
  UNPAID: "待付款",
  PAID: "待确认收款",
  APPEALING: "申诉中",
  COMPLETED: "已完成",
  CANCELED: "已取消",
  CANCELLED: "已取消",
  SYSTEM_CANCELED: "系统取消",
  EXPIRED: "已超时",
  PENDING: "进行中",
  IN_APPEAL: "申诉中",
  TRADING: "进行中",
};
const statuses: Record<number, string> = { 1: "在线", 3: "已下线", 4: "已关闭" };
const sideName = (v: string) => (v === "BUY" ? "买入" : "卖出");
const hasPaymentIds = (a: P2PAd) =>
  !!a.methodIds?.length && a.methodIds.length === a.methods.length && a.methodIds.every(Boolean);
const official = "https://p2p.binance.com/";
function Num({ name, value, set }: { name: string; value: string; set: (s: string) => void }) {
  return (
    <label>
      {name}
      <input required type="number" step="any" min="0" value={value} onChange={(e) => set(e.target.value)} />
    </label>
  );
}

export default function P2PPanel({ d, requestConfirm }: Props) {
  const paper = d.mode === "paper";
  const qc = useQueryClient();
  const [query, setQuery] = useState<P2PRequest>({ action: "HISTORY", page: 1 });
  const [side, changeSide] = useState("BUY");
  const [asset, setAsset] = useState("USDT");
  const [fiat, setFiat] = useState("CNY");
  const [amount, setAmount] = useState(paper ? "10" : "");
  const [price, setPrice] = useState("");
  const [minimum, setMinimum] = useState("");
  const [maximum, setMaximum] = useState("");
  const [method, setMethod] = useState("");
  const [creating, create] = useState(false);
  const [editing, edit] = useState<P2PAd | null>(null);
  const [nextPrice, setNextPrice] = useState("");
  const [orderID, setOrderID] = useState("");
  const page = query.page ?? 1;
  const data = useQuery({
    queryKey: ["p2p", d.mode, query],
    queryFn: () => trading.p2p(d.mode, query),
    retry: false,
    gcTime: 0,
    refetchOnWindowFocus: !paper && ["ORDERS", "HISTORY"].includes(query.action) ? "always" : false,
    refetchInterval: paper ? 5000 : false,
  });
  const methods = useQuery({
    queryKey: ["p2p-methods", d.mode, side],
    enabled: creating && d.p2pMerchant,
    queryFn: () => trading.p2p(d.mode, { action: "METHODS", side }),
    retry: false,
    gcTime: 0,
  });
  const v = data.data;
  const active = paper && v?.orders.find((o) => ["UNPAID", "PAID"].includes(o.status));
  const ad = v?.ads.find((a) => a.side === side);
  // Match the paper wallet's rounding to cents, including half-cent ties.
  const paperTotal =
    ad && paper
      ? (Math.round((Math.round(Number(amount) * 10000) * Math.round(ad.price * 100)) / 10000) / 100).toFixed(
          2,
        )
      : "";
  const change = (next: P2PRequest) => {
    edit(null);
    if (JSON.stringify(query) === JSON.stringify(next)) void data.refetch();
    else setQuery(next);
  };
  const command = (q: P2PRequest, text: string) => {
    const request = { ...q, requestId: id(), ...(!paper ? { confirm: "live-" + q.action } : {}) };
    requestConfirm({
      text,
      run: async () => {
        const response = await trading.p2p(d.mode, request);
        if (creating) create(false);
        edit(null);
        const action = paper ? "HISTORY" : "MY_ADS";
        await qc.invalidateQueries({ queryKey: ["p2p", d.mode] });
        setQuery({ action, page: 1 });
        return response.message || "操作已受理，请核对结果";
      },
    });
  };
  const advertise = (a: P2PAd, action: string, label: string, newPrice?: number) => {
    command(
      {
        action,
        id: a.id,
        page,
        price: a.price,
        newPrice,
        methods: a.methods,
        methodIds: a.methodIds,
        minimum: a.minimum,
        maximum: a.maximum,
        asset: a.asset,
        fiat: a.fiat,
        amount: a.available,
        side: a.side,
      },
      label +
        "实盘广告 " +
        a.id +
        " · " +
        sideName(a.side) +
        " " +
        format(a.available) +
        " " +
        a.asset +
        " · 单价 " +
        format(a.price) +
        (newPrice ? " → " + format(newPrice) : "") +
        " " +
        a.fiat +
        " · 单笔 " +
        a.minimum +
        "–" +
        a.maximum +
        " " +
        a.fiat +
        " · 支付方式 " +
        (a.methods.join("、") || "未显示") +
        (newPrice ? "，改价后保持下线。" : "") +
        (action === "ONLINE" ? "，上线后可被真实用户接单。" : ""),
    );
  };
  const submit = () => {
    if (paper) {
      if (!ad) return;
      command(
        { action: "PLACE", id: ad.id, side, asset, fiat, price: ad.price, amount: Number(amount) },
        "模拟" +
          sideName(side) +
          " " +
          amount +
          " USDT，单价 " +
          ad.price +
          " CNY，合计 " +
          paperTotal +
          " CNY。",
      );
    } else if (creating) {
      command(
        {
          action: "CREATE_AD",
          asset,
          fiat,
          side,
          price: Number(price),
          minimum: Number(minimum),
          maximum: Number(maximum),
          amount: Number(amount),
          method,
        },
        "创建固定价实盘广告，申请初始下线。" +
          sideName(side) +
          " " +
          amount +
          " " +
          asset +
          "，单价 " +
          price +
          " " +
          fiat +
          "，单笔 " +
          minimum +
          "–" +
          maximum +
          " " +
          fiat +
          "，支付方式 " +
          method +
          "。请在币安核实广告状态。",
      );
    } else change({ action: "SEARCH", side, asset, fiat, amount: Number(amount), page: 1 });
  };
  const formVisible = paper || d.p2pAgent;
  const merchantView = !paper && query.action === "MY_ADS";
  const adsView = merchantView || query.action === "SEARCH";
  const tabs = [
    ["HISTORY", "交易历史"],
    ...(d.p2pAgent
      ? [
          ["ORDERS", "进行中"],
          ["MY_ADS", "我的广告"],
        ]
      : []),
  ];
  return (
    <div className="td-layout td-p2p">
      <div className="td-form">
        {paper ? (
          <>
            <b>独立模拟钱包</b>
            <div className="td-book">
              {["CNY", "USDT"].map((k) => (
                <div key={k}>
                  {k}　<b>{v?.wallet ? format(v.wallet[k]) : "—"}</b>
                  <small>已冻结 {format(v?.locked?.[k] ?? 0)}</small>
                </div>
              ))}
            </div>
            <small>固定模拟报价，虚拟转账及放币。余额与其他交易账本分开。</small>
          </>
        ) : (
          <>
            <b>币安 P2P · 资金钱包</b>
            <p className="text-warn">请在币安完成下单、付款、核实到账与放币。此处不会代付或自动确认收款。</p>
            <a className="text-accent" href={official} target="_blank" rel="noopener noreferrer">
              打开币安 P2P ↗
            </a>
            {!d.p2pAgent && <small>当前可查交易历史。搜索和商家功能需单独授权 P2P Agent。</small>}
            {d.p2pMerchant && (
              <div className="td-tabs">
                <button
                  aria-pressed={!creating}
                  onClick={() => {
                    create(false);
                    setAmount("");
                  }}
                >
                  搜索广告
                </button>
                <button
                  aria-pressed={creating}
                  onClick={() => {
                    create(true);
                    setAmount("");
                    setMethod("");
                  }}
                >
                  新建广告
                </button>
              </div>
            )}
          </>
        )}
        {active && (
          <div className="td-book">
            <strong>
              {stateNames[active.status]} · {sideName(active.side)} {active.amount} USDT
            </strong>
            {active.status === "UNPAID" ? (
              <>
                <Button
                  onClick={() =>
                    command(
                      { action: "PAY", id: active.id },
                      "模拟买方支付 " + active.total + " CNY，付款后不能直接取消。",
                    )
                  }
                >
                  {active.side === "BUY" ? "模拟付款" : "模拟对方付款"}
                </Button>
                <Button
                  variant="outline"
                  onClick={() => command({ action: "CANCEL", id: active.id }, "取消这笔模拟订单并解除冻结？")}
                >
                  取消模拟订单
                </Button>
              </>
            ) : (
              <Button
                onClick={() =>
                  command(
                    { action: "RELEASE", id: active.id },
                    "确认模拟收款 " + active.total + " CNY，释放 " + active.amount + " USDT？",
                  )
                }
              >
                {active.side === "BUY" ? "模拟对方放币" : "模拟确认收款并放币"}
              </Button>
            )}
          </div>
        )}
        {formVisible && (
          <form
            className="td-form"
            onSubmit={(e) => {
              e.preventDefault();
              submit();
            }}
          >
            <div className="td-sides">
              {["BUY", "SELL"].map((k) => (
                <button
                  key={k}
                  type="button"
                  aria-pressed={side === k}
                  onClick={() => {
                    changeSide(k);
                    setMethod("");
                  }}
                >
                  {sideName(k)}
                </button>
              ))}
            </div>
            {!paper && (
              <div className="td-row">
                <label>
                  数字币
                  <input
                    required
                    value={asset}
                    onChange={(e) => setAsset(e.target.value.trim().toUpperCase())}
                  />
                </label>
                <label>
                  法币
                  <input
                    required
                    value={fiat}
                    onChange={(e) => setFiat(e.target.value.trim().toUpperCase())}
                  />
                </label>
              </div>
            )}
            {paper && ad && (
              <div className="td-book">
                每 USDT <b>{ad.price} CNY</b>
                <small>
                  限额 {ad.minimum}–{ad.maximum} CNY · 付款时限 15 分钟
                </small>
              </div>
            )}
            {creating || paper ? (
              <Num name={"数量（" + asset + "）"} value={amount} set={setAmount} />
            ) : (
              <label>
                法币金额（选填）
                <input
                  type="number"
                  step="any"
                  min="0"
                  value={amount}
                  onChange={(e) => setAmount(e.target.value)}
                />
              </label>
            )}
            {creating && (
              <>
                <Num name={"固定单价（" + fiat + "）"} value={price} set={setPrice} />
                <div className="td-row">
                  <Num name="单笔最低" value={minimum} set={setMinimum} />
                  <Num name="单笔最高" value={maximum} set={setMaximum} />
                </div>
                <label>
                  支付方式
                  <select required value={method} onChange={(e) => setMethod(e.target.value)}>
                    <option value="">选择方式</option>
                    {methods.data?.methods?.map((m) => (
                      <option value={m.id} key={m.id}>
                        {m.name} · {m.id}
                      </option>
                    ))}
                  </select>
                </label>
                {methods.error && <p className="text-danger">{methods.error.message}</p>}
              </>
            )}
            {paper && ad && (
              <div>
                合计 <b>{paperTotal} CNY</b>
              </div>
            )}
            <Button
              type="submit"
              disabled={
                paper
                  ? !ad || !!active || Number(amount) <= 0 || d.risk.halted
                  : creating && (!method || d.risk.halted)
              }
            >
              {paper ? "模拟" + sideName(side) + " USDT" : creating ? "确认广告信息" : "查询广告"}
            </Button>
          </form>
        )}
        {d.p2pAgent && (
          <form
            className="td-row"
            onSubmit={(e) => {
              e.preventDefault();
              change({ action: "DETAIL", id: orderID });
            }}
          >
            <label>
              订单号
              <input
                required
                inputMode="numeric"
                value={orderID}
                onChange={(e) => setOrderID(e.target.value.trim())}
              />
            </label>
            <Button type="submit" variant="outline">
              查单
            </Button>
          </form>
        )}
      </div>
      <div className="min-w-0">
        <div className="td-tabs">
          {tabs.map(([k, label]) => (
            <button key={k} aria-pressed={query.action === k} onClick={() => change({ action: k, page: 1 })}>
              {label}
            </button>
          ))}
          {query.action === "SEARCH" && (
            <button aria-pressed="true">
              {query.asset} / {query.fiat} · 广告
            </button>
          )}
          {query.action === "DETAIL" && <button aria-pressed="true">订单详情</button>}
          <button className="ml-auto" disabled={data.isFetching} onClick={() => void data.refetch()}>
            刷新
          </button>
        </div>
        {data.isFetching && <small>正在读取…</small>}
        {data.error && (
          <p className="text-danger">{data.error.message}。请在「设置 → 操作授权」解锁本页并核对当前账户的 P2P 权限。</p>
        )}
        {d.p2pUnknown && (
          <div className="td-book text-warn">
            请核对币安广告和待确认操作 {d.p2pUnknown}
            {merchantView && v && d.p2pMerchant && (
              <Button
                variant="outline"
                onClick={() =>
                  command(
                    { action: "REVIEW", id: d.p2pUnknown },
                    "已在币安核实广告状态，解除此次操作的停开限制？此操作不会重发请求。",
                  )
                }
              >
                已人工核对
              </Button>
            )}
          </div>
        )}
        {merchantView && d.p2pMerchant && editing && (
          <form
            className="td-book td-form"
            onSubmit={(e) => {
              e.preventDefault();
              advertise(editing, "REPRICE", "改价", Number(nextPrice));
            }}
          >
            <strong>
              下线广告 {editing.id} · {sideName(editing.side)} {editing.asset}
            </strong>
            <div className="td-row">
              <Num
                name={"原价 " + editing.price + " " + editing.fiat + " · 新单价"}
                value={nextPrice}
                set={setNextPrice}
              />
              <Button
                type="submit"
                disabled={d.risk.halted || Number(nextPrice) <= 0 || Number(nextPrice) === editing.price}
              >
                确认改价
              </Button>
              <Button type="button" variant="outline" onClick={() => edit(null)}>
                取消
              </Button>
            </div>
          </form>
        )}
        <div className="td-table">
          {adsView ? (
            <table>
              <thead>
                <tr>
                  <th>广告 / 方向</th>
                  <th>单价</th>
                  <th>可用 / 限额</th>
                  <th>付款方式</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                {v?.ads.map((a) => (
                  <tr key={a.id}>
                    <td>
                      {sideName(a.side)} {a.asset}
                      <small>{a.id}</small>
                    </td>
                    <td>
                      {format(a.price)} {a.fiat}
                    </td>
                    <td>
                      {format(a.available)} {a.asset}
                      <small>
                        {a.minimum}–{a.maximum} {a.fiat}
                      </small>
                    </td>
                    <td>{a.methods.join("、")}</td>
                    <td>
                      {merchantView ? (
                        <>
                          {statuses[a.status ?? 0] || "未知"}
                          {d.p2pMerchant && a.status !== 4 && (
                            <div>
                              {a.status === 1 && (
                                <button onClick={() => advertise(a, "OFFLINE", "下线")}>下线</button>
                              )}
                              {a.status === 3 && a.fixed && !hasPaymentIds(a) && (
                                <small>缺少付款方式标识，请在币安核实</small>
                              )}
                              {a.status === 3 && a.fixed && hasPaymentIds(a) && (
                                <>
                                  <button
                                    disabled={d.risk.halted}
                                    onClick={() => {
                                      edit(a);
                                      setNextPrice("");
                                    }}
                                  >
                                    改价
                                  </button>
                                  <button
                                    disabled={d.risk.halted}
                                    onClick={() => advertise(a, "ONLINE", "上线")}
                                  >
                                    上线
                                  </button>
                                </>
                              )}
                              <button onClick={() => advertise(a, "CLOSE_AD", "永久关闭")}>关闭</button>
                            </div>
                          )}
                        </>
                      ) : (
                        <a
                          className="text-accent"
                          href={"https://c2c.binance.com/en/adv?code=" + encodeURIComponent(a.id)}
                          onClick={() => change({ action: d.p2pAgent ? "ORDERS" : "HISTORY", page: 1 })}
                          target="_blank"
                          rel="noopener noreferrer"
                        >
                          去币安交易 ↗
                        </a>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : (
            <table>
              <thead>
                <tr>
                  <th>订单 / 时间</th>
                  <th>数量 / 单价</th>
                  <th>总额</th>
                  <th>状态</th>
                </tr>
              </thead>
              <tbody>
                {v?.orders.map((o) => (
                  <tr key={o.id}>
                    <td>
                      {sideName(o.side)} {o.asset}
                      <small>{o.id}</small>
                      <small>{o.at ? new Date(o.at).toLocaleString() : ""}</small>
                    </td>
                    <td>
                      {format(o.amount)} {o.asset}
                      <small>
                        {format(o.price)} {o.fiat}
                      </small>
                    </td>
                    <td>
                      {format(o.total)} {o.fiat}
                    </td>
                    <td>
                      {stateNames[o.status] ?? o.status}
                      {(o.status === "UNPAID" || (!paper && o.status === "PAID")) &&
                        o.deadline != null &&
                        o.deadline > 0 && (
                          <small>
                            {o.status === "PAID" ? "放币" : "付款"}期限{" "}
                            {new Date(o.deadline).toLocaleTimeString()}
                          </small>
                        )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
        {(page > 1 || v?.more) && (
          <div className="td-row">
            <Button
              variant="outline"
              disabled={page === 1}
              onClick={() => change({ ...query, page: page - 1 })}
            >
              上一页
            </Button>
            第 {page} 页
            <Button
              variant="outline"
              disabled={!v?.more}
              onClick={() => change({ ...query, page: page + 1 })}
            >
              下一页
            </Button>
          </div>
        )}
      </div>
    </div>
  );
}
