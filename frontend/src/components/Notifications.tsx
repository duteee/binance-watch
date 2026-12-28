import { useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowDown, ArrowUp, Plus, Send } from "lucide-react";
import { api, APIError } from "../lib/api";
import { useStore } from "../lib/store";
import type { Status } from "../lib/types";
import { marketLabels, modeLabels } from "../lib/trading";
import { eventGroups, formatRuleIds, notifications, parseRuleIds, preset, reasons, states, toggle, words,
  type Channel, type NotificationsView, type Subscription } from "../lib/notifications";
import ConfirmDialog from "./ConfirmDialog";
import ChannelEditor from "./ChannelEditor";
import { Button } from "./ui/button";
import { Dialog } from "./ui/dialog";
import { Input, Label } from "./ui/input";
import { Switch } from "./ui/switch";

type Operation =
  | { kind: "channel"; channel?: Channel }
  | { kind: "edit"; base: NotificationsView; index: number }
  | { kind: "remove"; base: NotificationsView; index: number }
  | { kind: "test"; channel: Channel };
type Change = { version: number; rules: Subscription[] } | { channel: string };

const sideNames: Record<string, string> = { BUY: "买入", SELL: "卖出", LONG: "多", SHORT: "空" };
const actionNames: Record<string, string> = { OPEN: "开仓", CLOSE: "退出" };
const fieldNames: Record<string, string> = {
  title: "事件标题", event: "事件代码", time: "时间", account: "账户编号", mode: "环境", market: "市场", symbol: "标的",
  strategy: "策略名称", strategyId: "策略 ID", rule: "规则 ID", side: "方向", action: "开平", price: "价格",
  qty: "数量", filled: "累计成交", pnl: "盈亏", status: "状态", reason: "说明", clientId: "委托编号",
};

export default function Notifications({ status, onAuthorize }: { status: Status; onAuthorize: () => void }) {
  const account = status.accountId ?? "legacy";
  const qc = useQueryClient();
  const key = ["notifications", account, status.accountRevision, status.execMode];
  const query = useQuery({ queryKey: key, queryFn: ({ signal }) => notifications.read(signal),
    gcTime: 0, retry: false, refetchInterval: 5000 });
  const [op, setOp] = useState<Operation>();
  const list = useQuery({ queryKey: ["strategies"], queryFn: api.strategies, retry: false,
    enabled: op?.kind === "edit" || !!query.data?.rules.some(r => r.strategies?.length) });
  const strategyNames = new Map((list.data || []).map(s => [s.id, s.name]));
  const [notice, setNotice] = useState("");
  const change = useMutation({
    gcTime: 0,
    retry: false,
    mutationFn: async (input: Change) => {
      const current = useStore.getState();
      if (current.accountChanging || !current.status || current.status.accountId !== status.accountId ||
        current.status.accountRevision !== status.accountRevision ||
        current.status.execMode !== status.execMode || query.data?.account !== account) throw Error("账户已切换，请重新核对。");
      if ("channel" in input) return notifications.test(input.channel);
      return notifications.save(input.version, input.rules);
    },
    onSuccess: async (_, input) => {
      setOp(undefined);
      setNotice("channel" in input ? "测试消息已排队，请查看下方投递记录。" : "订阅已保存，后端将按新规则处理后续事件。");
      await qc.invalidateQueries({ queryKey: key });
    },
    onError: () => { void qc.invalidateQueries({ queryKey: key }); },
  });
  const view = query.data;
  const error = change.error || query.error;
  const busy = change.isPending;
  const dismiss = () => { if (!busy) { setOp(undefined); change.reset(); } };
  const open = (next: Operation) => { setNotice(""); change.reset(); setOp(next); };
  const problem = error && <div className="cc-alert negative" role="alert">{error.message}
    {error instanceof APIError && error.status === 403 &&
      <button onClick={() => { dismiss(); onAuthorize(); }}>前往操作授权</button>}</div>;
  if (!view || view.account !== account || query.error instanceof APIError && query.error.status === 403) {
    return problem || <p className="cc-note" role="status">正在读取当前账户订阅…</p>;
  }
  const channelName = (id: string) => view.channels.find(c => c.id === id)?.name ?? "渠道不可用";
  const eventName = (id: string) => view.events.find(e => e.kind === id)?.title ?? id;
  const update = (base: NotificationsView, rules: Subscription[]) => {
    setNotice("");
    change.mutate({ version: base.version, rules });
  };
  const move = (i: number, d: number) => {
    const next = [...view.rules];
    [next[i + d], next[i]] = [next[i], next[i + d]];
    update(view, next);
  };
  return <>
    <section className="cc-box">
      <div className="cc-box-title"><div><h3 className="cc-section">采风渠道</h3>
        <p>当前账户 {account}　·　关闭网页后，后端仍会发送通知。</p></div>
        <div className="flex flex-wrap gap-2">
          <Button size="sm" variant={view.channels.length ? "outline" : "default"} disabled={busy} onClick={() => open({ kind: "channel" })}>
            <Plus size={14} />添加渠道</Button>
          <Button size="sm" disabled={busy || !view.channels.length} onClick={() => open({ kind: "edit", base: view, index: -1 })}>
            <Plus size={14} />新建订阅</Button>
        </div></div>
      {view.warning && <p className="cc-alert negative" role="alert">{view.warning}</p>}
      {!query.isError && view.reliability?.degraded && <p className="cc-alert negative" role="alert">
        通知存储或恢复异常，消息可能延迟或丢失。请核对交易流水，检查磁盘和后端日志。
      </p>}
      {!view.channels.length && <div className="p-4 space-y-2 text-xs text-body">
        <strong>此账户还没有可用渠道</strong>
        <p>在采风复制渠道编号和发送令牌，点「添加渠道」粘贴。保存后可发送测试，再新建事件订阅。</p>
        <p className="text-muted">每个账户单独设置，保存渠道不会自动发送消息。</p>
      </div>}
      <div className="divide-y divide-line">{view.channels.map(ch => <div key={ch.id} className="flex flex-wrap items-center gap-3 px-3 py-2">
        <strong className="text-xs">{ch.name}</strong>
        <span className="text-[11px] text-muted">{view.rules.filter(r => r.enabled && r.channels.includes(ch.id)).length} 条启用</span>
        <Button size="sm" className="ml-auto" variant="outline" disabled={busy} onClick={() => open({ kind: "test", channel: ch })}>
          <Send size={12} />发送测试</Button>
        {ch.managed ? <Button size="sm" variant="outline" disabled={busy} onClick={() => open({ kind: "channel", channel: ch })}>管理渠道</Button>
          : <span className="text-[11px] text-muted">预设渠道</span>}
      </div>)}</div>
    </section>
    {notice && <p role="status" className="cc-alert">{notice}</p>}
    {!op && problem}
    <section className="cc-box">
      <div className="cc-box-title"><div><h3 className="cc-section">事件订阅</h3>
        <p>同一事件在每个渠道只采用从上到下首条匹配的订阅。冷却期间不会改用下一条。</p></div></div>
      {!view.rules.length && <div className="p-4 text-xs text-muted">尚未订阅。可从入场提醒、开始卖出或异常提醒创建规则。</div>}
      <div className="divide-y divide-line">{view.rules.map((r, i) =>
        <div key={r.name} className="flex flex-wrap gap-3 items-center px-3 py-3">
          <Switch aria-label={"启用 " + r.name} checked={r.enabled} disabled={busy}
            onChange={enabled => update(view, view.rules.map((item, j) => j === i ? { ...item, enabled } : item))} />
          <div className="flex-1 min-w-[140px]">
            <strong className="text-xs">{r.name}</strong>
            <span className="ml-2 text-[11px] text-accent">{r.channels.map(channelName).join("、")}</span>
            <p className="text-[11px] text-muted">{r.events.map(eventName).join("、")}</p>
            <p className="text-[11px] text-muted">{[...(r.symbols || []), ...(r.strategies || []).map(id => strategyNames.get(id) || id),
              formatRuleIds(r.ruleIds), ...(r.markets || []).map(k => marketLabels[k] || k), ...(r.modes || []).map(k => modeLabels[k] || k),
              ...(r.sides || []).map(k => sideNames[k] || k), ...(r.actions || []).map(k => actionNames[k] || k),
              r.cooldownSeconds ? "冷却 " + r.cooldownSeconds + " 秒" : ""].filter(Boolean).join(" · ") || "无额外筛选"}</p>
          </div>
          <div className="flex gap-1 ml-auto">
            <Button variant="ghost" size="icon" aria-label={"上移 " + r.name} disabled={busy || i === 0} onClick={() => move(i, -1)}><ArrowUp size={13} /></Button>
            <Button variant="ghost" size="icon" aria-label={"下移 " + r.name} disabled={busy || i === view.rules.length - 1} onClick={() => move(i, 1)}><ArrowDown size={13} /></Button>
            <Button variant="outline" size="sm" disabled={busy} onClick={() => open({ kind: "edit", base: view, index: i })}>编辑</Button>
            <Button variant="ghost" size="sm" className="text-danger" disabled={busy} onClick={() => open({ kind: "remove", base: view, index: i })}>删除</Button>
          </div>
        </div>)}</div>
    </section>
    <section className="cc-box">
      <div className="cc-box-title"><div><h3 className="cc-section">投递记录</h3>
        <p>最近 50 条，每 5 秒刷新。已受理的消息由采风继续投递。</p></div>
        <Button variant="outline" size="sm" disabled={query.isFetching} onClick={() => void query.refetch()}>刷新记录</Button></div>
      {query.isError
        ? <p role="alert" className="cc-alert">当前队列状态未知，以下为上次读取的记录。</p>
        : <DeliveryStatus view={view} />}
      {!view.recent.length && <p className="p-4 text-muted text-xs">暂无投递记录</p>}
      <div className="divide-y divide-line">{view.recent.map(row => <details key={row.id} className="px-3 py-2 text-xs">
        <summary className="cursor-pointer">
          <span className="text-muted">{new Date(row.createdAt).toLocaleString()}　{row.channel}</span>
          <span>　{row.kind === "test" ? "渠道测试" : eventName(row.kind)}　</span>
          <b className={row.state === "sent" ? "text-ok" : ["failed", "expired", "cancelled"].includes(row.state) ? "text-danger" : "text-warn"}>
            {states[row.state] || row.state}</b>
          {row.code && <span className="text-muted">　{reasons[row.code] || row.code}</span>}
        </summary>
        <p className="mt-2 text-[11px] text-muted">更新于 {new Date(row.updatedAt).toLocaleString()}　请求 {row.attempts} 次　{row.receipt && "回执 " + row.receipt}</p>
        {row.message && <p className="mt-2 whitespace-pre-wrap p-2 bg-input text-body">{row.message}</p>}
      </details>)}</div>
    </section>
    {op?.kind === "channel" && <ChannelEditor channel={op.channel} account={status.accountName || account}
      onClose={dismiss} onSaved={text => { dismiss(); setNotice(text); void qc.invalidateQueries({ queryKey: key }); }} />}
    {op?.kind === "test" && <ConfirmDialog open title="测试外部渠道" onClose={dismiss} loading={busy} confirmText="确认发送测试"
      description={<>将把当前账户编号和环境发送到「{op.channel.name}」。这会真实发送一条测试消息，不会下单。{error && <span className="block text-danger">{error.message}</span>}</>}
      onConfirm={() => change.mutate({ channel: op.channel.id })} />}
    {op?.kind === "remove" && <ConfirmDialog open title="删除订阅" onClose={dismiss} danger loading={busy} confirmText="确认删除"
      description={<>删除「{op.base.rules[op.index].name}」后停止匹配新事件。已提交给采风的消息无法撤回。{error && <span className="block text-danger">{error.message}</span>}</>}
      onConfirm={() => update(op.base, op.base.rules.filter((_, i) => i !== op.index))} />}
    {op?.kind === "edit" && <RuleEditor base={op.base} index={op.index} busy={busy} problem={problem}
      strategyNames={strategyNames} strategyError={list.isError}
      stale={op.base.version !== view.version} onClose={dismiss} save={rules => update(op.base, rules)} />}
  </>;
}

function DeliveryStatus({ view }: { view: NotificationsView }) {
  const { reliability, suppressed, dropped } = view;
  const row = "flex flex-wrap gap-x-4 gap-y-1";
  return <div role="group" aria-label="通知队列" className="border-b border-line bg-panel2 px-3 py-2 text-xs text-body tabular-nums">
    <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1.5">
      {reliability && <>
        <dt className="font-semibold text-muted">当前队列</dt>
        <dd className={row}>
          <span>内存待写 {reliability.buffered} 条</span>
          <span>已暂存 {reliability.staged} 条</span>
        </dd>
      </>}
      <dt className="font-semibold text-muted">本次运行</dt>
      <dd className={row}>
        {reliability && <>
          <span>转入后备缓冲 {reliability.overflow} 条</span>
          <span>写入重试 {reliability.retries} 次</span>
          <span>从交易流水补建 {reliability.recovered} 条</span>
        </>}
        <span>冷却跳过 {suppressed} 条</span>
        <span className={dropped ? "text-danger" : undefined} role={dropped ? "alert" : undefined}>未能保留 {dropped} 条</span>
      </dd>
    </dl>
    {reliability && <p className="mt-1.5 text-[11px] text-muted">
      后备缓冲中的事件仍会排队，暂存后再转入发件箱。若写入前断电，只能凭交易流水尝试补建。
    </p>}
  </div>;
}

type Option = [string, string];
function Choices({ title, options, values = [], change }: {
  title: string; options: Option[]; values?: string[]; change: (values: string[]) => void;
}) {
  return <fieldset className="min-w-0">
    <legend className="text-[11px] font-semibold text-muted mb-1">{title}</legend>
    <div className="flex flex-wrap gap-1.5">
      {options.map(([id, label]) => <button key={id} type="button" aria-pressed={values.includes(id)} title={id}
        onClick={() => change(toggle(values, id))} className={"border px-2 py-1.5 text-[11px] cursor-pointer " +
        (values.includes(id) ? "text-accent border-accent bg-panel2" : "text-body border-line2 hover:bg-panel2")}>
        {label}</button>)}
    </div>
  </fieldset>;
}

function RuleEditor({ base, index, onClose, save, busy, stale, problem, strategyNames, strategyError }: {
  base: NotificationsView; index: number; onClose: () => void; save: (rules: Subscription[]) => void;
  strategyNames: Map<string, string>; strategyError: boolean;
  busy: boolean; stale: boolean; problem: React.ReactNode;
}) {
  const first = base.channels.length === 1 ? base.channels[0].id : undefined;
  const [r, set] = useState(() => base.rules[index] || preset(0, first));
  const [symbols, setSymbols] = useState(r.symbols?.join(", ") || "");
  const [ruleIds, setRuleIds] = useState(() => formatRuleIds(r.ruleIds));
  const parsedRuleIds = parseRuleIds(ruleIds);
  const [cool, setCool] = useState(String(r.cooldownSeconds ?? 0));
  const template = useRef<HTMLTextAreaElement>(null);
  const strategies = new Map(strategyNames);
  for (const id of r.strategies ?? []) if (!strategies.has(id)) strategies.set(id, "已移除 · " + id);
  const targets = new Map(base.channels.map(ch => [ch.id, ch.name]));
  for (const id of r.channels) if (!targets.has(id)) targets.set(id, "不可用 · " + id);
  const patch = (part: Partial<Subscription>) => set(old => ({ ...old, ...part }));
  const insertField = (field: string) => {
    const input = template.current;
    if (!input) return;
    input.setRangeText("{" + field + "}", input.selectionStart, input.selectionEnd, "end");
    patch({ template: input.value });
    input.focus();
  };
  const invalid = !r.name.trim() || !r.channels.length || !r.events.length || !parsedRuleIds || !/^\d+$/.test(cool) || +cool > 86400;
  const submit = () => {
    if (!parsedRuleIds) return;
    const rules = [...base.rules];
    rules[index < 0 ? rules.length : index] = { ...r, name: r.name.trim(), cooldownSeconds: +cool,
      symbols: words(symbols.toUpperCase()), ruleIds: parsedRuleIds };
    save(rules);
  };
  return <Dialog open title={index < 0 ? "新建消息订阅" : "编辑消息订阅"} onClose={() => !busy && onClose()}
    widthClass="w-[1060px]" scrollBody footer={<>
      <span className="mr-auto self-center text-[11px] text-muted max-sm:hidden">当前账户 {base.account}　·　{r.events.length} 个事件　→　{r.channels.length} 个渠道</span>
      <Button variant="outline" disabled={busy} onClick={onClose}>取消</Button>
      <Button disabled={busy || invalid || stale} onClick={submit}>{busy ? "保存中…" : "保存订阅"}</Button>
    </>}>
    <div className="grid lg:grid-cols-2 gap-5 text-xs">
      <div className="min-w-0 space-y-3">
        {index < 0 && <div className="flex flex-wrap gap-2 items-center">
          <span className="text-muted">快速选择</span>
          {["入场提醒", "开始卖出", "委托与风控异常"].map((title, i) =>
            <Button key={title} variant="outline" size="sm" onClick={() => {
              const p = preset(i);
              patch({ name: p.name, events: p.events, sides: p.sides, actions: [] });
            }}>{title}</Button>)}
        </div>}
        <div className="flex gap-3 items-center">
          <Input aria-label="订阅名称" className="min-w-0 flex-1" placeholder="订阅名称" maxLength={48} value={r.name} onChange={e => patch({ name: e.target.value })} />
          <Switch aria-label="启用订阅" checked={r.enabled} onChange={enabled => patch({ enabled })} /><span>启用</span>
        </div>
        <Choices title="发送到 · 可多选" options={[...targets]} values={r.channels} change={channels => patch({ channels })} />
        <div className="border-t border-line pt-3 space-y-2">
          {eventGroups.map(([group, title]) => <Choices key={group} title={title} values={r.events}
            options={base.events.filter(e => e.kind.startsWith(group + ".")).map(e => [e.kind, e.title])}
            change={events => patch({ events })} />)}
        </div>
      </div>
      <div className="min-w-0 space-y-3 lg:border-l lg:border-line lg:pl-5">
        <div><h4 className="font-bold text-[11px] tracking-[0.14em] text-body">筛选条件</h4>
          <p className="mt-1 text-[11px] text-muted">留空不限。同组满足一项即可，不同组必须同时满足。委托按买卖筛选，策略信号按多空筛选。仅关注卖出平多时，选择卖出和退出。</p></div>
        <Choices title="策略" options={[...strategies]} values={r.strategies} change={values => patch({ strategies: values })} />
        {strategyError && <p className="text-warn">策略列表读取失败，请稍后重试。</p>}
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div><Label htmlFor="notification-symbols">标的 · 逗号分隔</Label>
            <Input id="notification-symbols" value={symbols} placeholder="BTCUSDT, ETHUSDT" onChange={e => setSymbols(e.target.value)} /></div>
          <div><Label htmlFor="notification-ruleIds">策略规则 ID · 逗号分隔</Label>
            <Input id="notification-ruleIds" value={ruleIds} placeholder="不限" onChange={e => setRuleIds(e.target.value)}
              aria-invalid={!parsedRuleIds} aria-describedby="notification-ruleIds-help" />
            <p id="notification-ruleIds-help" className="mt-1 text-[11px] text-muted">ID 含逗号时用英文双引号括起，如 "a,b"。ID 内的双引号写成 ""。</p>
            {!parsedRuleIds && <p role="alert" className="text-danger">请检查规则 ID 是否为空或引号未配对。</p>}</div>
        </div>
        <Choices title="市场" options={Object.entries(marketLabels)} values={r.markets} change={markets => patch({ markets })} />
        <div className="flex flex-wrap gap-4">
          <Choices title="方向" options={Object.entries(sideNames)} values={r.sides} change={sides => patch({ sides })} />
          <Choices title="开平" options={Object.entries(actionNames)} values={r.actions} change={actions => patch({ actions })} />
          <div><Label htmlFor="notification-cooldown">冷却秒数 · 0 关闭</Label>
            <Input id="notification-cooldown" className="w-[120px]" type="number" min={0} max={86400} value={cool} onChange={e => setCool(e.target.value)} /></div>
        </div>
        <details open={!!r.modes?.length || undefined}>
          <summary className="text-[11px] text-muted cursor-pointer">交易环境筛选</summary>
          <Choices title="仅当前账户" options={Object.entries(modeLabels)} values={r.modes} change={modes => patch({ modes })} />
        </details>
        <div>
          <Label htmlFor="notification-template">自定义消息 · 留空使用完整默认文案</Label>
          <textarea id="notification-template" ref={template} value={r.template || ""} onChange={e => patch({ template: e.target.value })}
            placeholder="【{mode}】{title} · {strategy} · {symbol} {side} {price}" rows={3}
            className="w-full border border-line2 bg-input p-2 text-xs text-primary placeholder:text-faint" />
          <div className="mt-1 flex flex-wrap gap-x-3 text-[11px] leading-6 text-muted">
            <span>点击插入</span>
            {base.fields.map(f => <button type="button" key={f} title={"{" + f + "}"} aria-label={"插入" + (fieldNames[f] || f)}
              className="cursor-pointer text-body hover:text-accent hover:underline" onClick={() => insertField(f)}>
              {fieldNames[f] || f}
            </button>)}
          </div>
        </div>
        <p className="text-warn text-[11px]">保存后立即生效。已启用的订阅会向所选外部渠道发送当前账户数据，请核对接收范围。请勿填写密钥。</p>
      </div>
    </div>
    <div className="text-xs">
      {stale && <p role="alert" className="text-danger">其他页面已更新订阅，请取消后重新编辑。</p>}
      {problem}
    </div>
  </Dialog>;
}
