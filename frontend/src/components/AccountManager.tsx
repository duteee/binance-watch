import { useRef, useState } from "react";
import { useQueryClient, type UseQueryResult } from "@tanstack/react-query";
import { ArrowRight, DatabaseBackup, KeyRound, Pause, Pencil, Plus, RefreshCw, ShieldCheck, Wallet } from "lucide-react";
import { accountApi, availability, hasExposure, modeRestriction, switchBlocked, type AccountList, type AccountMode, type AccountProfile } from "../lib/accounts";
import { hasControlToken } from "../lib/api";
import { useStore } from "../lib/store";
import { modeLabels } from "../lib/trading";
import { cn } from "../lib/utils";
import { Badge } from "./ui/badge";
import { Button } from "./ui/button";
import { Dialog } from "./ui/dialog";
import { Input } from "./ui/input";
import { pauseNotice } from "./useRiskActions";

type Action = "rename" | "archive" | "activate" | "backgroundOn" | "backgroundOff" | "pause";
type Page = { kind: "create" } | { kind: Action; profile: AccountProfile };
type Feedback = { error: boolean; text: string };
type Run = (task: () => Promise<{ message?: string; ok: boolean }>, text: string) => void;

export default function AccountManager({ list, onClose, onAuthorize, editing }: {
  list: UseQueryResult<AccountList>;
  editing: boolean;
  onClose: () => void;
  onAuthorize: () => void;
}) {
  const qc = useQueryClient();
  const revision = useStore(s => s.status?.accountRevision);
  const openPositions = useStore(s => s.status?.openPositions ?? 0);
  const [page, setPage] = useState<Page | null>(null);
  const [pending, setPending] = useState(false);
  const [feedback, setFeedback] = useState<Feedback>();
  const data = list.data;
  const current = data?.accounts.find(p => p.id === data.activeId);
  const blockedSwitch = switchBlocked(current, openPositions);
  const locked = !!data?.controlled && !hasControlToken();
  const changePage = (next: Page | null) => {
    setFeedback(undefined);
    setPage(next);
  };

  // 不缓存命令或重试。密钥仅由创建表单直接交给 API，不放入查询或 mutation 状态。
  const run: Run = async (task, text) => {
    if (pending || locked) return;
    setPending(true);
    setFeedback(undefined);
    try {
      const reply = await task();
      if (page?.kind === "activate") {
        useStore.getState().reloadAccount();
        return;
      }
      setPage(null);
      setFeedback({ text: reply.message || text, error: false });
      await list.refetch();
    } catch (err) {
      setFeedback({ text: err instanceof Error ? err.message : "操作失败，请核对账户状态。", error: true });
      await list.refetch();
    } finally {
      if (page?.kind === "pause") void qc.invalidateQueries({ queryKey: ["risk"] });
      setPending(false);
    }
  };

  return (
    <Dialog open title="账户管理" widthClass="w-[800px] whitespace-normal" onClose={() => !pending && onClose()}>
      <div className="space-y-3 text-xs leading-relaxed text-body [overflow-wrap:anywhere]">
        {list.isPending && <p role="status" className="py-6 text-muted">正在读取账户…</p>}
        {list.error && <div role="alert" className="flex flex-wrap items-center gap-3 text-danger">
          {list.error.message}
          <Button size="sm" variant="outline" onClick={() => void list.refetch()}>重新加载</Button>
          <Button size="sm" variant="outline" onClick={onAuthorize}>操作授权</Button>
        </div>}
        {data && !list.error && data.revision !== revision && (
          <div role="alert">当前账户已更改，请刷新页面后重新确认。
            <Button size="sm" onClick={useStore.getState().reloadAccount}>刷新页面</Button>
          </div>
        )}
        {data && !list.error && data.revision === revision && <>
          {!page && <div className="flex flex-wrap items-center gap-2">
            <Button size="sm" disabled={pending || locked} onClick={() => changePage({ kind: "create" })}>
              <Plus size={14} /> 添加账户
            </Button>
            <Button size="sm" variant="outline" disabled={pending || locked}
              onClick={() => run(accountApi.backup, "数据库备份已保存至后端。")}>
              <DatabaseBackup size={14} /> 备份数据库
            </Button>
            <Button size="sm" variant="ghost" className="ml-auto" disabled={pending || list.isFetching}
              onClick={() => { setFeedback(undefined); void list.refetch(); }}>
              <RefreshCw size={13} className={list.isFetching ? "animate-spin" : ""} /> 刷新
            </Button>
          </div>}
          {!page && <div className={cn("flex flex-wrap gap-2 items-center bg-panel2 py-1.5 px-3", locked ? "text-warn" : "text-muted")}>
            <ShieldCheck size={14} />
            {!data.controlled ? "本地模拟可直接使用。添加币安账户前请先设置控制口令。" : locked ? "请先解锁本页，再管理账户。" : "本页已解锁，可管理实盘准入与交易权限。"}
            <Button size="sm" className="ml-auto" variant="outline" disabled={pending} onClick={onAuthorize}>操作授权</Button>
          </div>}
          {feedback && <p role={feedback.error ? "alert" : "status"} className={cn("p-2 bg-panel2", feedback.error ? "text-danger" : "text-ok")}>{feedback.text}</p>}
          {page ? (
            <div className="max-w-[500px] mx-auto py-1.5">
              {page.kind === "create"
                ? <CreateAccount data={data} pending={pending} back={() => changePage(null)} run={run} onAuthorize={onAuthorize} />
                : <ManageProfile data={data} page={page} blockedSwitch={blockedSwitch} pending={pending} back={() => changePage(null)} run={run} />}
            </div>
          ) : (
            <ProfileList data={data} editing={editing} blocked={pending || locked} blockedSwitch={blockedSwitch} changePage={changePage} run={run} />
          )}
          {pending && <p role="status" className="text-accent">正在处理，请稍候…</p>}
        </>}
      </div>
    </Dialog>
  );
}

function ModeLabel({ mode }: { mode: AccountMode }) {
  return <span className={cn("font-semibold", mode === "live" ? "text-danger" : mode === "demo" ? "text-info" : "text-muted")}>
    {modeLabels[mode]}
  </span>;
}

function AccountActivity({ profile }: { profile: AccountProfile }) {
  return (
    <div className="flex items-center flex-wrap gap-x-3 gap-y-1 text-[11px] text-muted tabular-nums">
      <span>已启用策略 <b className="text-body">{profile.activeStrategies}</b></span>
      <span>持仓 <b className={profile.openPositions ? "text-primary" : "text-body"}>{profile.openPositions}</b></span>
      <span>未决委托 <b className={profile.pendingOrders ? "text-warn" : "text-body"}>{profile.pendingOrders}</b></span>
      {profile.emergencyHalted && <Badge tone="down">紧急退出停开，需核对后恢复</Badge>}
      {profile.manuallyPaused ? <Badge tone="warn">已暂停开仓</Badge>
        : profile.halted && !profile.emergencyHalted && !profile.identityIssue && <Badge tone="warn">风控停开，可能自动恢复</Badge>}
      {profile.identityIssue && <span className="basis-full text-warn">禁止新开仓 · {profile.identityIssue}</span>}
    </div>
  );
}

function AutoTradeNote({ enabled }: { enabled: boolean }) {
  return (
    <p className="text-muted">
      此账户的策略自动开仓
      <strong className={enabled ? "text-warn" : "text-body"}>{enabled ? "已开启" : "未开启"}</strong>
      。在「设置 → 操作授权」管理当前账户的交易权限。
    </p>
  );
}

function ProfileList({ data, blocked, blockedSwitch, changePage, run, editing }: {
  editing: boolean;
  data: AccountList;
  blocked: boolean;
  blockedSwitch: boolean;
  changePage: (page: Page) => void;
  run: Run;
}) {
  const archived = data.accounts.filter(p => p.archived);
  const order = (p: AccountProfile) => p.id === data.activeId ? 0 : p.background ? 1 : 2;
  const profiles = data.accounts.filter(p => !p.archived).sort((a, b) => order(a) - order(b));
  return (
    <>
      <div className="space-y-1 text-[11px]">
        {profiles[0]?.mode !== "paper" && <AutoTradeNote enabled={data.autoTrade} />}
        {editing && <p className="text-warn">请先保存或放弃设置草稿，再切换账户。</p>}
        <p className={blockedSwitch ? "text-warn" : "text-muted"}>
          {blockedSwitch ? "当前账户有持仓或未决委托，请先结清或开启后台运行后再切换。" :
            "当前账户始终运行。开启后台后，切走仍会执行策略并管理持仓。关闭网页不影响运行。"}
        </p>
      </div>
      <div className="divide-y divide-line border border-line">
        {profiles.map(profile => {
          const active = profile.id === data.activeId;
          const reason = availability(profile, data);
          const busy = hasExposure(profile);
          const stopBlocked = !active && profile.background && busy;
          const action = (kind: Action) => changePage({ kind, profile });
          return (
            <article key={profile.id} aria-label={profile.name}
              className={cn("flex items-center max-md:items-stretch max-md:flex-col gap-2 px-3 py-3", active && "bg-panel2 border-l-2 border-l-accent")}>
              <div className="min-w-0 flex-1 space-y-1">
                <div className="flex items-center flex-wrap gap-x-2 gap-y-1">
                  <strong className="text-[13px] text-primary">{profile.name}</strong>
                  <Button size="icon" variant="ghost" className="h-5 w-5 text-muted" aria-label="重命名" title="重命名"
                    disabled={blocked} onClick={() => action("rename")}><Pencil size={12} /></Button>
                  {active && <Badge tone="accent">当前账户</Badge>}
                  {profile.background && !active && (!profile.running || !profile.available)
                    ? <Badge tone="down">后台异常</Badge>
                    : <Badge tone={profile.running ? "up" : "muted"}>
                        {!profile.running ? "未运行" : !active ? "后台运行中" : profile.background ? "切走后继续" : "前台运行中"}
                      </Badge>}
                </div>
                <div className="text-[11px] text-muted flex flex-wrap gap-x-2">
                  <ModeLabel mode={profile.mode} />
                  {profile.default && <span>默认账户</span>}
                  {profile.mode !== "paper" && profile.available && profile.autoTrade && <span className="text-warn">允许自动开仓</span>}
                  {profile.capital > 0 && <span>初始资金 {profile.capital.toLocaleString("en-US", { maximumFractionDigits: 8 })} USDT</span>}
                </div>
                <AccountActivity profile={profile} />
                {reason && <p className="text-[11px] text-warn">{reason}</p>}
                {stopBlocked && <p className="text-[11px] text-warn">请切换到此账户结清持仓和委托，再停止后台运行。</p>}
              </div>
              <div className="flex flex-col items-end max-md:items-start gap-1">
                <div className="flex gap-1.5 flex-wrap">
                  {profile.running && <Button size="sm" variant="outline" className="text-warn"
                    title={profile.manuallyPaused ? "切换至此账户后在风控中心核对并恢复" : "立即暂停新开仓，已有持仓继续管理"}
                    disabled={blocked || profile.manuallyPaused}
                    onClick={() => action("pause")}>
                    <Pause size={12} /> 暂停开仓
                  </Button>}
                  <Button size="sm" variant="outline" disabled={blocked || stopBlocked || (!profile.background && !!reason)}
                    onClick={() => action(profile.background ? "backgroundOff" : "backgroundOn")}>
                    {profile.background ? "关闭后台" : "开启后台"}
                  </Button>
                  {!active && <Button size="sm" variant={profile.mode === "live" ? "outline" : "secondary"}
                    className={profile.mode === "live" ? "text-danger" : undefined}
                    disabled={editing || blocked || !!reason || blockedSwitch} onClick={() => action("activate")}>
                    切换 <ArrowRight size={12} />
                  </Button>}
                </div>
                <div className="flex flex-wrap gap-1">
                  <Button size="sm" variant="ghost" className="text-muted" disabled={blocked || !!reason}
                    onClick={() => run(() => accountApi.test(profile.id), profile.name + " · 检查通过")}>
                    {profile.mode === "paper" ? "检查数据库" : "测试连接"}
                  </Button>
                  {!profile.default && !active && <Button size="sm" variant="ghost" className="text-muted"
                    disabled={blocked || busy || profile.running || profile.background} onClick={() => action("archive")}>归档</Button>}
                </div>
              </div>
            </article>
          );
        })}
      </div>
      {archived.length > 0 && <details className="text-muted">
        <summary className="cursor-pointer">已归档账户（{archived.length}）</summary>
        {archived.map(p => <div key={p.id} className="mt-2"><ModeLabel mode={p.mode} />　{p.name}</div>)}
      </details>}
      <p className="text-muted text-[11px]">暂停会尝试撤销该账户的策略开仓余单。手动挂单仍有效，持仓继续管理。恢复前请切到该账户，在风控中心核对。</p>
    </>
  );
}

type FormProps = { data: AccountList; pending: boolean; back: () => void; run: Run };

function CreateAccount({ data, pending, back, run, onAuthorize }: FormProps & { onAuthorize: () => void }) {
  const [mode, setMode] = useState<AccountMode>("paper");
  const [name, setName] = useState("");
  const [capital, setCapital] = useState("100");
  const [confirmed, setConfirmed] = useState(false);
  const key = useRef<HTMLInputElement>(null);
  const secret = useRef<HTMLInputElement>(null);
  const signed = mode !== "paper";
  const blocked = modeRestriction(mode, data) || (signed && !window.isSecureContext
    ? "请通过本机地址或 HTTPS 访问后再配置 API 密钥。" : "");

  function submit() {
    if (blocked || pending) return;
    run(() => {
      const request = accountApi.create({
        name, mode, capital: Number(capital), apiKey: key.current?.value, apiSecret: secret.current?.value, confirmLive: confirmed,
      });
      if (key.current) key.current.value = "";
      if (secret.current) secret.current.value = "";
      return request;
    }, "账户已添加，当前交易账户保持不变。");
  }

  return (
    <div className="space-y-4">
      <h3 className="font-semibold text-sm text-primary flex items-center gap-2"><Wallet size={16} /> 添加账户</h3>
      <div role="group" aria-label="交易环境" className="grid grid-cols-3 border border-line2 divide-x divide-line2">
        {(["paper", "demo", "live"] as const).map(m => <button key={m} type="button" disabled={pending}
          aria-pressed={m === mode} onClick={() => { setMode(m); setConfirmed(false); }}
          className={cn("py-2 border-b-2 cursor-pointer text-muted hover:bg-panel2", m === mode
            ? m === "live" ? "text-danger border-danger bg-danger/5" : "text-accent border-accent bg-panel2"
            : "border-transparent")}>{modeLabels[m]}</button>)}
      </div>
      {blocked ? <div role="alert" className="flex flex-wrap items-center gap-2 p-3 bg-panel2 text-warn">{blocked}
        <Button variant="outline" size="sm" className="ml-auto" disabled={pending} onClick={onAuthorize}>前往操作授权</Button>
      </div> : <>
        <div className="grid sm:grid-cols-2 gap-3">
          <label>账户名称<Input className="mt-1 h-9" value={name} autoComplete="off" disabled={pending}
            placeholder="输入易于区分的名称" onChange={e => setName(e.target.value)} /></label>
          <label>初始资金（USDT）<Input className="mt-1 h-9" value={capital} type="number" step="any" min="0"
            disabled={pending} onChange={e => setCapital(e.target.value)} /></label>
        </div>
        <p className="text-muted">
          {signed ? "初始资金用于本地账本核算，添加账户不会向交易所转入资金。" : "本地模拟使用虚拟资金，无需 API 密钥。"}
          新账户的策略扫描默认关闭。
        </p>
        {signed && <div key={mode} className="space-y-3 p-3 bg-panel2">
          <div className="flex gap-2 items-center text-primary"><KeyRound size={14} /><ModeLabel mode={mode} /> HMAC 密钥</div>
          <label className="block">API Key<Input ref={key} className="mt-1 h-9" disabled={pending}
            type="password" autoComplete="off" spellCheck={false} autoCapitalize="off" /></label>
          <label className="block">API Secret<Input ref={secret} className="mt-1 h-9" disabled={pending}
            type="password" autoComplete="off" spellCheck={false} autoCapitalize="off" /></label>
          <p className="text-muted text-[11px]">密钥由后端加密保存。请允许读取现货账户，勿开启提现权限。每个币安账户或子账户在同一环境只能绑定一个账本。</p>
          {mode === "live" && <label className="text-danger flex items-start gap-2">
            <input type="checkbox" className="mt-1" checked={confirmed} disabled={pending} onChange={e => setConfirmed(e.target.checked)} />
            我确认保存实盘密钥，切换至此账户后的交易将使用真实资产。
          </label>}
        </div>}
      </>}
      <div className="flex gap-2 justify-end">
        <Button variant="outline" disabled={pending} onClick={back}>取消</Button>
        <Button variant={mode === "live" ? "destructive" : "default"}
          disabled={!!blocked || pending || !name.trim() || (mode === "live" && !confirmed)} onClick={submit}>
          {mode === "live" ? "确认添加实盘账户" : "保存账户"}
        </Button>
      </div>
    </div>
  );
}

const actions = {
  pause: ["暂停开仓", "确认暂停开仓"],
  rename: ["重命名账户", "保存名称"],
  archive: ["归档账户", "确认归档"],
  activate: ["切换账户", "确认切换"],
  backgroundOn: ["开启后台运行", "确认开启后台"],
  backgroundOff: ["关闭后台运行", "确认关闭后台"],
};

function ManageProfile({ data, page, pending, back, run, blockedSwitch }: FormProps & {
  page: Exclude<Page, { kind: "create" }>;
  blockedSwitch: boolean;
}) {
  const { kind } = page;
  const active = data.accounts.find(p => p.id === data.activeId);
  const target = data.accounts.find(p => p.id === page.profile.id);
  const profile = target ?? page.profile;
  const isCurrent = profile.id === data.activeId;
  const [name, setName] = useState(profile.name);
  const [confirmed, setConfirmed] = useState(false);
  const [source] = useState(active);
  const operating = kind === "activate" || kind === "backgroundOn" || kind === "backgroundOff";
  const live = operating && profile.mode === "live";
  const leavingLive = kind === "activate" && active?.mode === "live" && active.background;
  const requiresConsent = live || leavingLive;
  const [title, submitLabel] = actions[kind];
  // 目录会定期刷新。目标账户或切换后果变化时，之前的确认不再有效。
  const changed = !target || profile.archived || profile.name !== page.profile.name ||
    profile.mode !== page.profile.mode || profile.background !== page.profile.background ||
    (operating && (profile.running !== page.profile.running || profile.halted !== page.profile.halted ||
      profile.manuallyPaused !== page.profile.manuallyPaused || profile.emergencyHalted !== page.profile.emergencyHalted ||
      profile.openPositions !== page.profile.openPositions || profile.pendingOrders !== page.profile.pendingOrders ||
      profile.activeStrategies !== page.profile.activeStrategies || profile.autoTrade !== page.profile.autoTrade)) ||
    (kind === "activate" && (active?.id !== source?.id || active?.background !== source?.background ||
      active?.name !== source?.name || active?.mode !== source?.mode));
  const restriction = changed ? "账户状态已变化，请返回列表重新核对。"
    : kind === "pause" && (!profile.running || profile.manuallyPaused) ? "此账户已暂停开仓或未运行，请重新核对。"
    : kind === "activate" && blockedSwitch ? "当前账户有持仓或未决委托，请结清或开启后台运行。"
    : kind === "archive" && (profile.running || profile.background || hasExposure(profile)) ? "请先结清并停止此账户。"
    : kind === "backgroundOff" && !isCurrent && hasExposure(profile) ? "请先结清此账户的持仓与未决委托。"
    : kind === "activate" || kind === "backgroundOn" ? availability(profile, data) : "";
  const disabled = pending || !!restriction || (requiresConsent && !confirmed) ||
    (kind === "rename" && (!name.trim() || name.trim() === profile.name));
  const submit = () => {
    if (disabled) return;
    if (kind === "rename") run(() => accountApi.rename(profile.id, name), "已更新账户名称。");
    if (kind === "archive") run(() => accountApi.archive(profile.id), "账户已归档。");
    if (kind === "pause") run(() => accountApi.pause(profile, data.revision),
      profile.name + " 已暂停开仓。已有持仓继续管理，请在该账户的风控中心核对后恢复。");
    if (kind === "activate") run(() => accountApi.activate(profile, data.revision, leavingLive && confirmed), "账户已切换。");
    if (kind === "backgroundOn" || kind === "backgroundOff") {
      const enable = kind === "backgroundOn";
      run(() => accountApi.background(profile, data.revision, enable),
        profile.name + (enable ? " 已开启后台运行。" : isCurrent ? " 已关闭后台，切换前继续运行。" : " 已停止后台运行。"));
    }
  };
  return (
    <div className="space-y-4">
      <h3 className="text-primary font-semibold text-sm">{title}</h3>
      <div className="bg-panel2 p-3 space-y-1.5">
        {kind === "activate" && active && <p className="text-muted">当前　<ModeLabel mode={active.mode} />　{active.name}</p>}
        <p className="text-primary">{kind === "activate" ? "切至　" : ""}<ModeLabel mode={profile.mode} />　{profile.name}</p>
        {(operating || kind === "pause") && <AccountActivity profile={profile} />}
      </div>
      {kind === "pause" && <p>仅对上方账户生效，其他账户不受影响。{pauseNotice}</p>}
      {kind === "rename" && <label className="block">账户名称<Input className="h-9 mt-1" value={name} disabled={pending}
        onChange={e => setName(e.target.value)} /></label>}
      {kind === "archive" && <p>
        归档会保留账本和交易记录，移除此账户的切换入口。<strong className="text-warn">归档后无法恢复。
          {profile.mode !== "paper" && "该密钥和已绑定的币安账户 UID 将继续保留，无法再绑定新账本。"}
        </strong>
      </p>}
      {kind === "activate" && <>
        <p>{active?.background
          ? <strong className={active.mode === "live" ? "text-danger" : "text-warn"}>原账户切走后将继续在后台运行。</strong>
          : "原账户切走后停止运行。"}其他后台账户保持运行。</p>
        <p>切换会刷新连接此服务的所有页面。请先保存草稿。{data.controlled && "刷新后需重新解锁。"}</p>
      </>}
      {kind === "backgroundOn" && <p>
        {isCurrent ? "切走后此账户将继续管理持仓并执行已启用的策略。" : "此账户将立即在后台运行，管理持仓并执行已启用的策略，当前账户保持不变。"}
        关闭页面后仍会运行，服务重启时会按配置恢复。
      </p>}
      {kind === "backgroundOff" && <p>{isCurrent
        ? "仅关闭切走后的后台运行。当前账户会继续管理持仓并执行策略，需先结清持仓和未决委托才能切走。"
        : "此账户将停止后台运行和策略扫描，保留账本及策略开关。当前账户保持不变。"}</p>}
      {operating && <div className="space-y-1 text-[11px]">
        {profile.mode !== "paper" && <AutoTradeNote enabled={profile.autoTrade ?? data.autoTrade} />}
        <p className="text-muted">市场、行情池和异动雷达全局共享。风控、委托参数和策略开关按账户独立保存。修改其他账户已启用的策略版本前，请先复制另存。</p>
      </div>}
      {requiresConsent && <label className="flex gap-2 items-start text-danger">
        <input type="checkbox" className="mt-1" checked={confirmed} disabled={pending} onChange={e => setConfirmed(e.target.checked)} />
        <span>
          {live && <>我已核对实盘账户，确认{kind === "activate" ? "切换至实盘" : title}。</>}
          {leavingLive && "我确认原实盘账户切走后仍会在后台运行。"}实盘交易使用真实资产。
        </span>
      </label>}
      {restriction && <p role="alert" className="text-warn">{restriction}</p>}
      <div className="flex gap-2 justify-end">
        <Button variant="outline" disabled={pending} onClick={back}>取消</Button>
        <Button variant={requiresConsent || kind === "archive" ? "destructive" : "default"} disabled={disabled} onClick={submit}>
          {live && kind === "activate" ? "确认切换至实盘" : submitLabel}
        </Button>
      </div>
    </div>
  );
}
