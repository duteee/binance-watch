import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { ChevronDown } from "lucide-react";
import { api } from "../lib/api";
import { bookImpact, bookModes, bookReasons, formatBytes, sourceName, subscriptionConfig, subscriptionIntervals } from "../lib/subscriptions";
import type { AppConfig, MarketSubscriptions, Status, SubscriptionConfig, TrafficStats } from "../lib/types";
import type { ControlCenter } from "./useControlCenter";
import { Switch } from "./ui/switch";
import "./subscriptionSettings.css";

const periods = { Minute: "近 1 分钟", Hour: "近 1 小时", Today: "今天" };
const modes = Object.keys(bookModes) as SubscriptionConfig["mode"][];
const modeHints = {
  realtime: "全部标的实时更新",
  balanced: "普通标的定时更新",
  economy: "暂停普通标的盘口",
};
const bookLabels = { realtime: "实时", snapshot: "快照", paused: "暂停" };

function Traffic({ traffic }: { traffic: MarketSubscriptions["traffic"] }) {
  const [period, setPeriod] = useState<keyof typeof periods>("Today");
  const [details, setDetails] = useState(false);
  const sources = traffic.sources ?? [];
  const top = sources.reduce<typeof sources[number] | undefined>((max, s) => s.rxBps > (max?.rxBps ?? 0) ? s : max, undefined);
  const total = (s: TrafficStats) => formatBytes(s[`rx${period}`] + s[`tx${period}`]);
  const requests = traffic.restRequests;
  return <section className="cc-box sub-traffic">
    <div className="cc-box-title">
      <h3 className="cc-section">后台行情流量</h3>
      <div className="sub-period" role="group" aria-label="累计流量时段">
        {(Object.keys(periods) as (keyof typeof periods)[]).map(p =>
          <button type="button" key={p} aria-pressed={period === p} onClick={() => setPeriod(p)}>{periods[p]}</button>)}
      </div>
    </div>
    <div className="cc-numbers">
      <div>下载<strong>{formatBytes(traffic.rxBps)}/s</strong></div>
      <div>上传<strong>{formatBytes(traffic.txBps)}/s</strong></div>
      <div>{periods[period]}收发合计<strong>{total(traffic)}</strong></div>
      <div>行情连接<strong>{traffic.connections}</strong></div>
    </div>
    <div className="sub-row">
      <span className="cc-note">{top ? <>当前下载最多　{sourceName(top.source)} · {formatBytes(top.rxBps)}/s（{Math.round(100 * top.rxBps / traffic.rxBps)}%）</> : "等待行情数据…"}</span>
      <button type="button" className="cc-link" aria-expanded={details} onClick={() => setDetails(!details)}>
        流量明细<ChevronDown size={14} />
      </button>
    </div>
    {details && <div className="sub-detail">
      <div className="sub-table"><table aria-label="后台行情流量明细">
        <thead><tr><th>来源</th><th>下载 / 秒</th><th>上传 / 秒</th><th>{periods[period]}合计</th><th>连接</th></tr></thead>
        <tbody>{sources.map(s => <tr key={s.source}>
          <td>{sourceName(s.source)}</td><td>{formatBytes(s.rxBps)}</td><td>{formatBytes(s.txBps)}</td>
          <td>{total(s)}</td><td>{s.connections}</td>
        </tr>)}</tbody>
      </table></div>
      <p className="cc-note">{periods[period]}合计　下载 {formatBytes(traffic[`rx${period}`])} · 上传 {formatBytes(traffic[`tx${period}`])}</p>
      <p className="cc-note">速率取近 5 秒平均。仅统计后台公共行情连接收发的字节，含握手和加密开销。交易、账户与网页流量不在统计范围内。</p>
      <p className="cc-note">从后台启动{traffic.since ? "（" + new Date(traffic.since).toLocaleString() + "）" : ""}开始统计，今天按服务器本地零点起算。</p>
      {requests && <p className="cc-note">启动以来的行情查询　盘口 {requests.book} 次 · 历史 {requests.history} 次 · 其他 {requests.other} 次</p>}
    </div>}
  </section>;
}

function SubscriptionPlan({ plan }: { plan: MarketSubscriptions }) {
  const [expanded, setExpanded] = useState(false);
  const [query, setQuery] = useState("");
  const [limit, setLimit] = useState(20);
  const items = plan.items ?? [];
  const term = query.trim().toUpperCase().replaceAll("/", "");
  const matches = expanded ? items.filter(i => i.symbol.includes(term)) : [];
  return <section className="cc-box sub-plan">
    <div className="sub-row">
      <span>当前计划 · 实时盘口 {plan.realtime} / {plan.total}　<span className="text-muted">其中自动保护 {plan.protected} 个</span></span>
      <button type="button" className="cc-link" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
        查看订阅原因<ChevronDown size={14} />
      </button>
    </div>
    {plan.universe === "futures" && plan.total > 0 && plan.protected === plan.total &&
      <p className="cc-note px-3.5 pb-2">所有标的都需要实时保护。切换模式暂时无法减少盘口订阅。</p>}
    {expanded && <div className="sub-detail">
      <div className="sub-row">
        <label className="cc-field"><input type="search" placeholder="搜索标的，如 BTC" aria-label="搜索订阅标的"
          value={query} onChange={e => { setQuery(e.target.value); setLimit(20); }} /></label>
        <span className="cc-note">当前账户策略订阅　成交 {items.filter(i => i.trade).length} 个 · 标记价格 {items.filter(i => i.mark).length} 个</span>
      </div>
      <div className="sub-table"><table aria-label="标的订阅计划">
        <thead><tr><th>标的</th><th>盘口</th><th>盘口订阅原因</th><th>当前账户策略订阅</th></tr></thead>
        <tbody>{matches.slice(0, limit).map(item => <tr key={item.symbol}>
          <td>{item.symbol}</td><td>{bookLabels[item.book]}</td><td>{bookReasons(item)}</td>
          <td>{[item.trade && "成交", item.mark && "标记价格"].filter(Boolean).join("、") || "—"}</td>
        </tr>)}</tbody>
      </table></div>
      {!matches.length && <p className="cc-note">{items.length ? "没有匹配的标的" : "等待监控池数据…"}</p>}
      {limit < matches.length && <button type="button" className="cc-link" onClick={() => setLimit(limit + 20)}>显示更多（{limit} / {matches.length}）</button>}
      <p className="cc-note">盘口计划合并所有运行账户的需要，其他账户的原因统一显示为「交易保护」。连接恢复或数据过期时，报价可能暂不可用。</p>
    </div>}
  </section>;
}

function BookSettings({ center: c, config }: { center: ControlCenter; config: AppConfig }) {
  const sub = subscriptionConfig(config.scanner);
  const disabled = c.saving || c.stale;
  return <section className="cc-box sub-mode">
    <div className="cc-box-title">
      <h3 className="cc-section">U 本位盘口模式</h3>
      <small>全账户共享 · {config.market.universe === "futures" ? "其他市场保持原有订阅" : "切换到 U 本位时生效"}</small>
    </div>
    <div className="cc-fields">
      <div className="sub-choices" role="group" aria-label="U 本位盘口模式">
        {modes.map(mode => <button type="button" key={mode} aria-pressed={sub.mode === mode} disabled={disabled}
          id={sub.mode === mode ? "setting-mode" : undefined} onClick={() => c.change("subscriptions", "mode", mode)}>
          <b>{bookModes[mode]}{mode === "realtime" && "（默认）"}</b>
          <span>{modeHints[mode]}</span>
        </button>)}
      </div>
      {sub.mode === "balanced" && <div className="cc-row">
        <label htmlFor="setting-intervalSec">盘口快照间隔</label>
        <select id="setting-intervalSec" disabled={disabled} value={sub.intervalSec}
          onChange={e => c.change("subscriptions", "intervalSec", e.target.value)}>
          {subscriptionIntervals.map(s => <option key={s} value={s}>{s} 秒</option>)}
        </select>
      </div>}
      {sub.mode !== "realtime" && <div className="cc-row">
        <label htmlFor="setting-followSelection">选中标的时保留实时盘口</label>
        <Switch id="setting-followSelection" aria-label="选中标的时保留实时盘口" checked={sub.followSelection}
          disabled={disabled} onChange={v => c.change("subscriptions", "followSelection", String(v))} />
      </div>}
      {sub.mode !== "realtime" && <p className="sub-warning">{bookImpact(sub)}</p>}
      <p className="cc-note">只调整买卖一报价。策略、交易和风控所需行情始终保留实时订阅，网页关闭后仍由后台运行。</p>
    </div>
  </section>;
}

export default function SubscriptionSettings({ center, config, status }: {
  center: ControlCenter; config: AppConfig; status: Status;
}) {
  const { universe, accountId, accountRevision } = status;
  const offline = status.feedMode === "offline";
  const [preset, setPreset] = useState(center.draft?.page === "subscriptions");
  const stats = useQuery({
    queryKey: ["market-subscriptions", universe, accountId, accountRevision],
    queryFn: ({ signal }) => api.subscriptions(AbortSignal.any([signal, AbortSignal.timeout(9000)])),
    enabled: !offline, retry: false, refetchInterval: 2500, refetchOnMount: "always",
  });
  const data = !stats.isError && !offline && stats.data?.universe === universe ? stats.data : undefined;
  return <>
    {offline ? <p className="cc-note">离线演练不连接外部行情。</p>
      : stats.isError ? <p role="alert" className="cc-alert">暂时无法读取行情流量与订阅计划，正在重试。</p>
      : data?.traffic ? <Traffic traffic={data.traffic} /> : <p role="status" className="cc-note">正在读取行情流量…</p>}
    {universe !== "futures" && <div className="cc-box sub-row">
      <span>当前市场沿用原有行情订阅。</span>
      <button type="button" className="cc-link" aria-expanded={preset} onClick={() => setPreset(!preset)}>
        预设 U 本位盘口<ChevronDown size={14} />
      </button>
    </div>}
    {(universe === "futures" || preset) && <BookSettings center={center} config={config} />}
    {data && <SubscriptionPlan plan={data} />}
  </>;
}
