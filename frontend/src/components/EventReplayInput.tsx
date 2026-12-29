import { useRef, useState } from "react";
import { Upload } from "lucide-react";
import { canSample, parseReplay } from "../lib/eventReplay";
import type { EventReplay, StrategyDef } from "../lib/types";
import { Button } from "./ui/button";

export function EventReplayInput({ draft, value, onChange, additional = [] }: {
  draft: StrategyDef;
  additional?: StrategyDef[];
  value?: EventReplay;
  onChange: (value?: EventReplay) => void;
}) {
  const chooser = useRef<HTMLInputElement>(null);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const sample = canSample(draft) && additional.every(canSample);
  async function load(file: File) {
    setError("");
    onChange(undefined);
    setLoading(true);
    try {
      if (file.size > 64 * 1024 * 1024) throw new Error("事件文件过大，请分段导入。单次请求上限 64 MiB");
      onChange(parseReplay(await file.text()));
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setLoading(false);
    }
  }
  return <div className="space-y-1">
    <div className="flex flex-wrap gap-1.5 items-center">
      <span className="font-semibold">事件回放</span>
      <Button size="xs" variant={value?.mode === "events" ? "default" : "outline"} disabled={loading}
        onClick={() => chooser.current?.click()}><Upload size={11} /> {loading ? "读取中…" : "导入事件文件"}</Button>
      <input ref={chooser} type="file" accept=".json,.ndjson,.jsonl" className="hidden" aria-label="回放事件文件"
        onChange={e => {
          const file = e.target.files?.[0];
          e.target.value = "";
          if (file) void load(file);
        }} />
      {sample && <Button size="xs" variant={value?.mode === "sampled" ? "default" : "outline"} disabled={loading}
        aria-pressed={value?.mode === "sampled"} onClick={() => {
          setError("");
          onChange({ mode: "sampled" });
        }}>1 分钟收盘价近似</Button>}
      {value && <Button size="xs" variant="ghost" onClick={() => onChange(undefined)}>清除</Button>}
      {value?.mode === "events" && <span className="text-accent">共 {value.events.length.toLocaleString()} 条 · 按文件时间回放</span>}
      {sample && value?.mode !== "events" && <span className="text-warn">近似回放会漏掉分钟内的涨跌和交叉，无法还原逐笔时点。</span>}
      {!sample && <span className="text-warn">本策略需要事件文件。</span>}
    </div>
    {error && <p role="alert" className="text-danger">{error}</p>}
    <details className="text-faint text-[10px]">
      <summary className="cursor-pointer">文件格式与回测精度 · 单标的、组合共用</summary>
      <div className="mt-1 space-y-1">
        <p>按时间先后排列的 JSON 数组或每行一条的 NDJSON，最多 250,000 条。选择后仅在本页读取，运行回测时提交到终端。收盘事件由 K 线生成。逐笔示例</p>
        <code className="block break-all text-body">{'{"timeMs":1767225610000,"symbol":"BTCUSDT","type":"trade","price":90000,"volume":0.1,"id":"t1"}'}</code>
        <p>timeMs 使用 Unix 毫秒。同一毫秒的事件请附唯一 id 或递增 sequence。模型事件需附 model 和 features，事件值使用 value。回放只覆盖文件中的事件，不能推断缺失时段的价格路径。</p>
        <p>仅当主周期为 1m 且盘中触发仅含最新价或整分钟定时，才可选择近似回放。</p>
      </div>
    </details>
  </div>;
}
