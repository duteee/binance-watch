import { useRef, useState } from "react";
import type { ExecutionReport, ReplayExecution } from "../lib/types";
import { parseExecutionHistory } from "../lib/eventReplay";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Switch } from "./ui/switch";

export function ReplaySettings({ value, onChange }: {
  value?: ReplayExecution;
  onChange: (v?: ReplayExecution) => void;
}) {
  const file = useRef<HTMLInputElement>(null);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const { margin, participationPct, orderBooks, funding } = value ?? {};
  function update(next: ReplayExecution) {
    onChange(next.margin || next.participationPct || next.orderBooks?.length || next.funding?.length ? next : undefined);
  }
  async function load(f: File) {
    setError("");
    setLoading(true);
    try {
      if (f.size > 64 * 1024 ** 2) throw new Error("单次回测请求最多 64 MiB，请分段导入");
      update({ margin, participationPct, ...parseExecutionHistory(await f.text()) });
    } catch (e) {
      setError("导入失败，保留原设置。" + (e as Error).message);
    } finally {
      setLoading(false);
    }
  }
  const cls = "inline-flex w-20 h-6 text-[11px] ml-1";
  return <details className="space-y-1 text-muted">
    <summary className="cursor-pointer">成交与资金模拟 · 单币和组合共用{value && <span className="text-accent"> · 已启用</span>}</summary>
    <fieldset disabled={loading} className="flex flex-wrap items-center gap-2">
      <label>参与率 %<Input className={cls} type="number" min="0" max="100" step="0.1" placeholder="不限"
        value={participationPct ?? ""} onChange={e => update({ ...value, participationPct: Number(e.target.value) || undefined })} /></label>
      <Switch aria-label="模拟逐仓强平" checked={!!margin} onChange={v => update({ ...value,
        margin: v ? { leverage: 1, maintenancePct: 0.5 } : undefined })} /> 模拟线性逐仓强平
      {margin && ([["leverage", "杠杆倍数"], ["maintenancePct", "维持保证金 %"], ["liquidationFeePct", "强平费 %"]] as const)
        .map(([k, name]) => <label key={k}>{name}<Input className={cls} type="number" step="any" min={k === "leverage" ? 1 : 0}
          value={margin[k] ?? 0} onChange={e => update({ ...value, margin: { ...margin, [k]: Number(e.target.value) } })} /></label>)}
      <input type="file" ref={file} accept=".json" aria-label="盘口和资金费文件" className="hidden"
        onChange={e => { const f = e.target.files?.[0]; e.target.value = ""; if (f) void load(f); }} />
      <Button size="xs" variant="outline" onClick={() => file.current?.click()}>{loading ? "读取中…" : "导入盘口或资金费"}</Button>
      {(orderBooks || funding) && <span>盘口 {orderBooks?.length ?? 0} 条 · 资金费 {funding?.length ?? 0} 条</span>}
      {value && <Button size="xs" variant="ghost" onClick={() => { onChange(); setError(""); }}>清除模拟设置</Button>}
    </fieldset>
    {error && <p role="alert" className="text-danger">{error}</p>}
    <p>参与率限制可用盘口深度，未导入盘口时按逐笔或前一根成交量估算。逐仓按可见价格检查，可能漏掉盘中强平。这些设置仅用于回测。</p>
    <details className="text-faint"><summary className="cursor-pointer">历史数据 JSON 示例</summary>
      <code className="block break-all">{'{"maxBookAgeMs":1000,"orderBooks":[{"symbol":"BTCUSDT","timeMs":1767225600000,"bids":[{"price":89999,"qty":1}],"asks":[{"price":90001,"qty":1}]}],"funding":[{"symbol":"BTCUSDT","timeMs":1767225600000,"ratePct":0.01,"markPrice":90000}]}'}</code>
      <p>两个数组可单独导入，按 Unix 毫秒升序。费率单位为百分比。盘口过期或深度不足时可能无法全部成交。</p>
    </details>
  </details>;
}

export function ExecutionSummary({ result: r }: { result: ExecutionReport }) {
  if (![r.totalFundingUsdt, r.liquidations, r.partialFills, r.unfilledOrders].some(Boolean)) return null;
  return <span className="text-warn">净资金费 {(r.totalFundingUsdt ?? 0).toFixed(4)} USDT · 强平 {r.liquidations ?? 0} 次 · 部分成交 {r.partialFills ?? 0} 笔 · 未成交 {r.unfilledOrders ?? 0} 笔</span>;
}
