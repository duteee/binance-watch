import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { KeyRound } from "lucide-react";
import { api } from "../lib/api";
import { modelNames } from "../lib/eventRules";
import { validSymbol } from "../lib/strategyMarket";
import { useStore } from "../lib/store";
import { marketLabels } from "../lib/trading";
import type { ModelGrant, StrategyDef } from "../lib/types";
import { Button } from "./ui/button";
import { Dialog } from "./ui/dialog";
import ConfirmDialog from "./ConfirmDialog";
import { Input } from "./ui/input";
import { selCls } from "./ConditionEditor";

export function ModelAccess({ strategies, selectedId }: { strategies: StrategyDef[]; selectedId: string }) {
  const [open, setOpen] = useState(false);
  const scope = useStore(s => JSON.stringify([s.status?.accountId, s.status?.accountRevision, s.status?.universe]));
  return <>
    <Button size="sm" variant="ghost" aria-haspopup="dialog" onClick={() => setOpen(true)}>
      <KeyRound size={13} /> Python 模型
    </Button>
    <Dialog title="Python 模型" open={open} onClose={() => setOpen(false)} widthClass="w-[720px]" scrollBody>
      <ModelGrants key={scope} strategies={strategies} selectedId={selectedId} />
    </Dialog>
  </>;
}

function ModelGrants({ strategies, selectedId }: { strategies: StrategyDef[]; selectedId: string }) {
  const status = useStore(s => s.status);
  const selected = useStore(s => s.selected);
  const universe = status?.universe ?? "";
  const choices = strategies.filter(d => modelNames(d).length);
  const [id, setId] = useState(choices.find(d => d.id === selectedId)?.id ?? choices[0]?.id);
  const draft = choices.find(d => d.id === id);
  const names = draft ? modelNames(draft) : [];
  const [model, setModel] = useState("");
  const selectedModel = names.includes(model) ? model : names[0];
  const [input, setInput] = useState<string>();
  const symbol = input ?? (draft?.scope.type === "symbol" ? draft.scope.symbols?.[0] : selected) ?? "";
  const [pending, setPending] = useState(false);
  const [revoking, setRevoking] = useState<ModelGrant>();
  const [error, setError] = useState("");
  // Keep the one-time secret out of query caches, strategy definitions and exports.
  const [issued, setIssued] = useState<{ grant: ModelGrant; token: string }>();
  const grants = useQuery({
    queryKey: ["modelGrants", status?.accountRevision, status?.accountId], queryFn: api.modelGrants, retry: false, gcTime: 0,
  });
  async function update(revoke?: ModelGrant) {
    if (pending || (!revoke && !draft)) return;
    setPending(true);
    setError("");
    try {
      if (revoke) {
        await api.revokeModel(revoke.id);
        if (issued?.grant.id === revoke.id) setIssued(undefined);
      } else if (draft && selectedModel) {
        setIssued(await api.grantModel({ strategyId: draft.id, version: draft.version, model: selectedModel, universe, symbol }));
      }
      await grants.refetch();
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setRevoking(undefined);
      setPending(false);
    }
  }
  return <div className="text-xs text-body leading-relaxed space-y-3 [overflow-wrap:anywhere]">
    <p><strong>{status?.accountName || "当前账户"} · {marketLabels[universe] || universe}</strong>　使用本机直连或 HTTPS，在「设置」解锁本页。
      模型仅能读取授权标的已收盘的分钟线并提交数值。策略启用后，模型信号可能触发下单，仍受账户权限和风控约束。</p>
    {choices.length ? <fieldset disabled={pending || !!issued} className="space-y-2 min-w-0 border border-line2 p-2.5 bg-panel2/50">
      <label className="flex gap-2 items-center">已保存策略
        <select className={selCls + " flex-1 min-w-0"} value={id ?? ""} onChange={e => {
          setId(e.target.value);
          setInput(undefined);
          setModel("");
        }}>
          {!draft && <option value="">请选择策略</option>}
          {choices.map(d => <option value={d.id} key={d.id}>{d.name} · {d.id} v{d.version}{!d.enabled && "（停用）"}</option>)}
        </select>
      </label>
      <div className="flex flex-wrap gap-2 items-center">
        <label className="inline-flex items-center gap-1">模型名
          <select className={selCls + " max-w-40"} value={selectedModel || ""} onChange={e => setModel(e.target.value)}>
            {names.map(name => <option key={name}>{name}</option>)}
          </select>
        </label>
        <label className="inline-flex items-center gap-1">监控池标的
          <Input value={symbol} className="w-32 h-7 text-xs" onChange={e => setInput(e.target.value.trim().toUpperCase())} />
        </label>
        <Button className="ml-auto" size="sm" disabled={!universe || !draft || !validSymbol(symbol) || !grants.isSuccess}
          onClick={() => void update()}>生成限权令牌</Button>
      </div>
      <p className="text-muted text-[11px]">令牌绑定当前账户、策略版本、模型、市场与标的，30 天有效。新版策略需重新授权。</p>
    </fieldset> : <p className="border border-line2 p-2 text-accent">先在入场或信号离场中选择「外部模型信号」，设置模型名与字段条件，保存策略后再来授权。</p>}
    {issued && <div className="border border-warn/60 p-2.5 space-y-2">
      <div>{issued.grant.strategyId} v{issued.grant.version} · {issued.grant.model} · {issued.grant.symbol}</div>
      <p className="text-warn">令牌仅显示一次。请复制并妥善保存，运行示例时按提示粘贴。请勿写入代码、策略或日志。</p>
      <div className="flex items-center gap-2">
        <Input aria-label="一次性显示的模型令牌" readOnly autoComplete="off" spellCheck={false} className="min-w-0 text-xs font-mono"
          value={issued.token} onFocus={e => e.target.select()} />
        <Button className="shrink-0" size="sm" variant="outline" onClick={() => setIssued(undefined)}>已保存，隐藏</Button>
      </div>
    </div>}
    {(error || grants.error) && <p role="alert" className="text-danger">{error || grants.error?.message}</p>}
    <div className="space-y-2">
      <div className="flex justify-between items-center">
        <strong>账户授权</strong>
        <Button size="xs" variant="outline" disabled={grants.isFetching || pending} onClick={() => void grants.refetch()}>刷新</Button>
      </div>
      <p className="text-faint text-[11px]">策略改版、停用或切换市场后，旧授权仅可按匹配的原持仓规则触发退出。令牌过期或撤销后停止接收该模型信号。</p>
      {grants.isSuccess && !grants.data?.length && <p className="text-muted">暂无授权</p>}
      {grants.data?.map(g => <div key={g.id} className="border-t border-line pt-2 flex gap-2">
        <div className="flex-1 min-w-0">
          <div>{g.strategyId} v{g.version} · {g.model} · {marketLabels[g.universe] || g.universe} · {g.symbol}
            {!choices.some(d => d.id === g.strategyId && d.version === g.version) && <span className="text-warn">　旧版，仅限匹配的原持仓退出</span>}
          </div>
          <div className="text-muted text-[11px]">到期 {new Date(g.expiresAt * 1000).toLocaleString()}　{g.lastAt ? "最近提交 " + new Date(g.lastAt * 1000).toLocaleString() : "尚无提交"}</div>
          {g.values && <code className="text-accent">{JSON.stringify(g.values)}</code>}
        </div>
        <Button size="xs" variant="outline" className="text-danger shrink-0" disabled={pending}
          aria-haspopup="dialog" onClick={() => setRevoking(g)}>撤销</Button>
      </div>)}
    </div>
    {revoking && <ConfirmDialog open danger title="撤销模型令牌" confirmText="确认撤销" loading={pending}
      subject={<>{revoking.model} · {marketLabels[revoking.universe] || revoking.universe} · {revoking.symbol}
        <span className="block font-normal text-muted">{revoking.strategyId} v{revoking.version}</span></>}
      description="撤销后，该令牌将立即失效，模型无法再用它提交信号。"
      onClose={() => { if (!pending) setRevoking(undefined); }} onConfirm={() => void update(revoking)} />}
    <div className="border-t border-line pt-2 space-y-1 text-muted text-[11px]">
      <strong className="text-body">本地 Python 接入</strong>
      <p>在项目目录运行 <code>python python/model_example.py --preview</code>，核对本机地址后粘贴令牌。输入时会隐藏字符，预览只读取行情。</p>
      <p>用 <code>--watch</code> 持续预览。确认账户和策略无误后才使用 <code>--submit</code> 上报，满足条件时可能触发委托。</p>
      <p>用 Bearer 令牌访问 GET /api/model/input，向 POST /api/model/output 提交最新 Unix 秒时间戳和 1–32 个数值字段。用 <code>feature("score")</code> 读取 score。详见 docs/PYTHON_MODELS.md。</p>
    </div>
  </div>;
}
