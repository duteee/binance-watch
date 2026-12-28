import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { LockKeyhole, ShieldCheck } from "lucide-react";
import { req, APIError, setControlToken } from "../lib/api";
import { useStore } from "../lib/store";
import { modeLabels } from "../lib/trading";
import ConfirmDialog from "./ConfirmDialog";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Switch } from "./ui/switch";

const options = {
  autoTrade: ["策略自动开仓", "允许已启用的策略发出开仓委托。关闭后核查策略开仓余单，已有仓位继续受退出规则管理。"],
  borrow: ["杠杆借币", "允许杠杆交易借入资产，可能产生利息。"],
  leverage: ["调整合约杠杆", "允许手动修改合约杠杆倍数。"],
  optionShort: ["期权卖方开仓", "允许卖出开仓，承担期权履约风险。"],
  p2pAgent: ["P2P 代理操作", "仅适用于具备对应权限的实盘账户。关闭时同时关闭商家操作。"],
  p2pMerchant: ["P2P 商家操作", "仅限有商家资格的账户，具体操作仍需逐次确认。"],
};
type Permission = keyof typeof options;
type Access = {
  version: number; configured: boolean; authorized: boolean; local: boolean;
  account: string; mode: string; multi: boolean; live: boolean; proxy?: string;
  permissions: Record<Permission, boolean>;
};
type Review = { name: Permission | "live"; enabled: boolean; base: Access };

export default function Authorization({ onOpenAccounts }: { onOpenAccounts?: () => void }) {
  const qc = useQueryClient();
  const status = useStore(s => s.status);
  const access = useQuery({ queryKey: ["control", status?.accountRevision], retry: false, gcTime: 0,
    queryFn: ({ signal }) => req<Access>("/api/control", { signal }) });
  const [rotate, setRotate] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [review, setReview] = useState<Review>();
  const view = access.data;
  const ready = !!view?.authorized && !access.isError;
  const setup = view?.configured === false || rotate;
  const accountName = status?.accountName || view?.account;
  const canUnlock = access.error instanceof APIError && access.error.status === 403;
  const signed = view?.mode === "demo" || view?.mode === "live";

  async function applySession(value: string) {
    setControlToken(value);
    setRotate(false);
    qc.removeQueries({ queryKey: ["notifications"] });
    await qc.invalidateQueries({ queryKey: ["control"] });
    void qc.invalidateQueries({ predicate: q => q.queryKey[0] !== "control" });
  }

  async function run(task: () => Promise<void>) {
    if (busy) return;
    setBusy(true); setError(""); setNotice("");
    try { await task(); }
    catch (e) {
      setError(e instanceof Error ? e.message : "保存失败，请重试");
      if (e instanceof APIError && [403, 412].includes(e.status)) {
        setReview(undefined);
        setRotate(false);
        await access.refetch();
      }
    } finally { setBusy(false); }
  }

  async function submit(form: HTMLFormElement) {
    // Keep the password out of query data, mutation caches, persisted state and logs.
    const fields = new FormData(form);
    const password = fields.get("password");
    if (setup && password !== fields.get("again")) { setError("两次输入的口令不一致"); return; }
    await run(async () => {
      const reply = await req<{ session: string }>("/api/control/" + (setup ? "password" : "unlock"), {
        method: "POST", body: JSON.stringify(setup ? { password, version: view?.version } : { password }),
      });
      if (!reply.session) throw Error("未收到解锁凭据，请重新操作");
      form.reset();
      await applySession(reply.session);
      setNotice(setup ? "控制口令已保存，本页已解锁。" : "本页已解锁。");
    });
  }

  function ask(name: Review["name"], enabled: boolean) {
    if (!view || !ready || busy) return;
    setNotice(""); setError(""); setReview({ base: view, name, enabled });
  }
  function save(change: Review) {
    const { base, name, enabled } = change;
    void run(async () => {
      const live = name === "live";
      const body = live ? { version: base.version, enabled, confirm: "live-access", proxy: enabled ? base.proxy ?? "" : "" }
        : { version: base.version, enabled, name, confirm: [base.mode, base.account, name].join(":") };
      await req("/api/control/" + (live ? "live" : "permission"), { method: "PUT", body: JSON.stringify(body) });
      setReview(undefined);
      setNotice((live ? "实盘准入" : options[name][0]) + (enabled ? "已开启" : "已关闭") + "，后端已生效。");
      await access.refetch();
      void qc.invalidateQueries({ predicate: q => q.queryKey[0] !== "control" });
    });
  }

  if (access.isPending) return <p role="status" className="cc-note">正在读取操作授权…</p>;
  if (status?.feedMode === "offline" && access.error instanceof APIError && access.error.status === 404)
    return <p className="cc-note">离线演练无需解锁。请在交易终端中管理操作授权。</p>;
  if ((!view || access.isError) && !canUnlock) return <p role="alert" className="cc-alert negative">
    {access.error?.message || "无法读取授权设置"}<button onClick={() => void access.refetch()}>重新读取</button></p>;
  const reviewLive = review?.name === "live";
  const target = review && (review.name === "live" ? "实盘准入" : options[review.name][0]);
  return <>
    <section className="cc-box">
      <div className="cc-box-title">
        <div><h3 className="cc-section flex gap-2 items-center">
          {ready ? <ShieldCheck size={15} className="text-ok" /> : <LockKeyhole size={15} />}
          {rotate ? "修改控制口令" : setup ? "设置控制口令" : ready ? "本页已解锁" : "解锁操作"}
        </h3>
        <p>{setup ? "口令用于保护所有账户的写操作。请妥善保管，后端不保存明文。"
          : "刷新、切换账户或重启后需重新解锁。锁定页面不影响后端运行。"}</p></div>
        {ready && !rotate && <div className="flex flex-wrap gap-2">
          {view?.local && <Button size="sm" variant="outline" disabled={busy} onClick={() => { setError(""); setNotice(""); setRotate(true); }}>修改口令</Button>}
          <Button size="sm" variant="outline" disabled={busy} onClick={() => void run(() => applySession(""))}>锁定本页</Button>
        </div>}
      </div>
      {(!ready || rotate) && (setup && !view?.local
        ? <p className="cc-note p-4">首次设置需在运行后端的电脑上，用 localhost 或 127.0.0.1 打开终端。</p>
        : <form key={String(setup)} className="flex flex-wrap items-end gap-3 p-4 text-xs" onSubmit={e => { e.preventDefault(); void submit(e.currentTarget); }}>
          <label className="grid gap-1.5 flex-1 min-w-[160px]">{setup ? "新口令" : "控制口令"}
            <Input name="password" type="password" autoComplete={setup ? "new-password" : "current-password"}
              placeholder={setup ? "至少 12 个字符" : "输入口令或原控制令牌"} required minLength={setup ? 12 : 1} disabled={busy} /></label>
          {setup && <label className="grid gap-1.5 flex-1 min-w-[160px]">确认口令
            <Input name="again" type="password" autoComplete="new-password" placeholder="再次输入" required disabled={busy} /></label>}
          {rotate && <Button type="button" variant="outline" size="sm" disabled={busy} onClick={() => { setError(""); setRotate(false); }}>取消</Button>}
          <Button size="sm" type="submit" disabled={busy}>{busy ? "正在验证…" : setup ? "保存并解锁" : "解锁本页"}</Button>
        </form>)}
      {!ready && <p className="cc-note px-4 pb-4">{setup
        ? "仅查看行情或使用本地模拟可以跳过。添加币安账户前请先设置口令。"
        : "解锁后可以管理实盘准入、当前账户的自动开仓和其他交易权限。"}</p>}
    </section>
    {!review && error && <p role="alert" className="cc-alert negative">{error}</p>}
    {notice && <p role="status" className="cc-alert">{notice}</p>}
    {view && ready && !rotate && <>
      {view.multi && <section className="cc-box">
        <div className="cc-box-title">
          <div><h3 className="cc-section">实盘准入 <span className="text-muted text-[11px] ml-2">全终端</span></h3>
            <p>允许添加、切换和运行实盘账户。自动开仓需在对应账户单独授权。</p></div>
          <Switch aria-label="实盘准入" checked={view.live} disabled={busy} onChange={v => ask("live", v)} />
        </div>
      </section>}
      <section className="cc-box">
        <div className="cc-box-title">
          <div><h3 className="cc-section">账户交易权限</h3>
            <p>{accountName}　·　{modeLabels[view.mode] || view.mode}　·　仅影响当前账户</p></div>
          {onOpenAccounts && status?.accountId && <Button size="sm" variant="outline" onClick={onOpenAccounts} disabled={busy}>管理账户</Button>}
        </div>
        {signed ? <div className="divide-y divide-line">{(Object.keys(options) as Permission[]).map(name => {
          if (view.account === "legacy" && name !== "autoTrade" || name.startsWith("p2p") && view.mode !== "live") return null;
          const [label, detail] = options[name];
          return <div key={name} className="flex items-center justify-between px-4 py-2 gap-4 text-xs">
            <div><strong>{label}</strong><p className="text-muted text-[11px] mt-1">{detail}</p></div>
            <Switch aria-label={label} checked={view.permissions[name]} disabled={busy || name === "p2pMerchant" && !view.permissions.p2pAgent}
              onChange={enabled => ask(name, enabled)} />
          </div>;
        })}</div> : <p className="cc-note p-4">{view.mode === "paper"
          ? "本地模拟允许策略自动开仓，只使用虚拟资金。请先在账户管理中添加或切换到币安账户，再设置该账户的交易权限。"
          : "当前通道未启用交易。"}</p>}
      </section>
    </>}
    {review && <ConfirmDialog open title={(review.enabled ? "开启" : "关闭") + target + "？"}
      danger={review.enabled && (reviewLive || review.base.mode === "live")} loading={busy}
      disabled={!ready || review.base.version !== view?.version}
      confirmText={review.enabled ? "确认开启" : "确认关闭"} onClose={() => !busy && setReview(undefined)} onConfirm={() => save(review)}
      description={<>
        {review.name === "live" ? <>
          {review.enabled ? "此操作允许使用真实资产。保存不会切换账户或发起下单。" : "请先切离实盘并停止所有实盘后台账户。"}
          {review.enabled && review.base.proxy && <span className="block mt-2 text-warn">实盘私有连接也将通过当前代理 {review.base.proxy}。请确认信任此代理。</span>}
        </> : <>
          <strong>{accountName} · {modeLabels[review.base.mode]}</strong>
          <span className="block mt-2">{options[review.name][1]}</span>
          {review.enabled && review.base.mode === "live" && <span className="block mt-2 text-danger">该权限立即生效，实盘操作涉及真实资金。</span>}
        </>}
        {error && <span role="alert" className="block mt-2 text-danger">{error}</span>}
      </>} />}
  </>;
}
