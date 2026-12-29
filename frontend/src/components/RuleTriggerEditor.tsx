import { createContext, useRef } from "react";
import type { RuleTrigger, SignalTrigger } from "../lib/types";
import { defaultEdge, eventValues, isTick, triggerFor, triggerLabels, type TriggerType } from "../lib/eventRules";
import { strategyIntervals } from "../lib/timeframes";
import { useStore } from "../lib/store";
import { Input } from "./ui/input";
import { Switch } from "./ui/switch";

export const TriggerContext = createContext<RuleTrigger | undefined>(undefined);

const selectStyle = "bg-input border border-line text-[11px] px-1.5 py-1 text-body cursor-pointer";
export function RuleTriggerEditor({ value, onChange, exit, timeframe }: {
  value?: SignalTrigger;
  onChange: (next?: SignalTrigger) => void;
  exit?: boolean;
  timeframe: string;
}) {
  const current = value ?? { type: "barClose" };
  const { type, model, everySec, edge = defaultEdge(type), profitOnly } = current;
  const previous = useRef<Partial<Record<TriggerType, RuleTrigger>>>({});
  const universe = useStore(state => state.status?.universe);
  const derivatives = universe === "futures" || universe === "coinm";
  const unavailable = type === "mark" && !derivatives && universe !== "options" || type === "funding" && !derivatives;
  const patch = (fields: Partial<SignalTrigger>) => {
    const next = { ...current, ...fields };
    onChange(next);
  };
  function switchEvent(next: TriggerType | "") {
    if (value) previous.current[type] = current;
    if (!next) {
      onChange(undefined);
      return;
    }
    const trigger = { ...(previous.current[next] ?? triggerFor(next)), profitOnly };
    onChange(trigger);
  }
  const label = exit ? "离场" : "入场";
  return <div className="space-y-1.5 border-l-2 border-accent bg-panel2/60 py-2 px-2.5">
    <div className="flex items-center gap-x-3 gap-y-2 flex-wrap text-muted">
      <label className="inline-flex items-center gap-1.5">
        {label}触发
        <select className={selectStyle} aria-label={label + "触发事件"} value={value?.type ?? ""}
          onChange={e => switchEvent(e.target.value as TriggerType | "")}>
          <option value="" disabled={profitOnly}>主周期收盘 · 默认</option>
          {Object.entries(triggerLabels).map(([id, title]) => <option key={id} value={id}>{title}</option>)}
        </select>
      </label>
      {value && type === "barClose" && <label className="inline-flex items-center gap-1.5">
        周期
        <select className={selectStyle} aria-label={label + "收盘周期"} value={current.timeframe ?? ""}
          onChange={e => patch({ timeframe: e.target.value || undefined })}>
          <option value="">跟随主周期 · {timeframe}</option>
          {strategyIntervals.map(tf => <option key={tf} value={tf}>{tf}</option>)}
        </select>
      </label>}
      {type === "timer" && <label className="inline-flex items-center gap-1.5">
        每 <Input className="w-20 h-6 text-[11px]" type="number" min={1} max={86400}
          aria-label={label + "定时间隔"} value={everySec || ""} onChange={e => patch({ everySec: Number(e.target.value) })} /> 秒
      </label>}
      {type === "external" && <label className="inline-flex items-center gap-1.5">
        模型名
        <Input className="w-28 h-6 text-[11px]" value={model ?? ""} maxLength={32}
          aria-label={label + "模型名"} onChange={e => patch({ model: e.target.value })} />
      </label>}
      {value && <label className="inline-flex items-center gap-1.5">
        触发方式
        <select className={selectStyle} aria-label={label + "触发方式"} value={edge}
          onChange={e => patch({ edge: e.target.value as RuleTrigger["edge"] })}>
          <option value="rising">首次达到 · 由假变真</option>
          <option value="level">每次满足</option>
        </select>
      </label>}
      {exit && <label className="inline-flex items-center gap-1.5 text-body">
        <Switch aria-label="仅浮盈时平仓" checked={!!profitOnly} onChange={checked => patch({ profitOnly: checked || undefined })} />
        仅浮盈时平仓
      </label>}
    </div>
    <p className="text-faint leading-relaxed">
      {!value && "按主周期 " + timeframe + " 收盘判断，每次满足都触发。使用事件公式或指定周期请选择「K 线收盘」。"}
      {!value && exit && "开启仅浮盈时平仓将切换到 K 线收盘事件。"}
      {value && type === "barClose" && "按交易所确认收盘的 " + (current.timeframe || timeframe) + " K 线计算指标，事件价格为该根收盘价。"}
      {type === "mark" && "仅 U 本位、币本位合约和期权提供标记价。"}
      {type === "funding" && "仅 U 本位或币本位永续合约提供资金费率，0.01 表示 0.01%。"}
      {universe && unavailable && <span className="text-warn">当前市场不提供该事件，请核对市场或更换触发事件。</span>}
      {isTick(type) && "每次收到价格更新即判断，不等 K 线收盘。"}
      {type === "external" && "保存后在「Python 模型」中授权，选择模型字段作为条件。"}
      {type === "timer" && "按 1–86400 秒间隔检查条件。"}
      {eventValues[type] && "事件数值为" + eventValues[type] + "。"}
      {edge === "rising" && "先观察到条件不满足，再满足才触发。持续满足不重复触发。"}
      {isTick(type) && edge === "level" && !exit && <span className="text-warn">启动时满足条件也会触发，平仓后可能再次入场。</span>}
      {exit && (profitOnly ? "浮盈率大于 0 才触发平仓，不计手续费和资金费。错过的交叉不会补发。" : "信号命中即触发平仓，亏损时也会触发。")}
    </p>
  </div>;
}
