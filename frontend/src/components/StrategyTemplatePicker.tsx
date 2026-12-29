import { ArrowLeftRight, ChartNoAxesColumn, ChevronRight, FilePlus2, Layers, Repeat2, TrendingUp, Upload } from "lucide-react";
import {
  hotPoolMaStrategy, linkedStrategy, permanentReversalStrategy, rollingStrategy, stagedStrategy, templateStrategy,
} from "../lib/strategyTemplates";
import type { StrategyDef } from "../lib/types";
import { Button } from "./ui/button";
import { Dialog } from "./ui/dialog";

// Keep factories here, not drafts. IDs and editable fields belong to each new selection.
const groups = [
  {
    title: "单向做多",
    items: [
      {
        label: "实时涨幅 · 均线平仓", icon: TrendingUp, clock: "实时",
        summary: "滚动 1 小时涨幅达到 20% 时开多，5 分钟 MA5 下穿 MA20 时平仓。",
        create: rollingStrategy, section: "entryRules",
      },
      {
        label: "多阶段 · 突破回踩", icon: Layers, clock: "5m",
        summary: "放量突破前 20 根高点后，等价格回踩并重新站上快线再开多。",
        create: stagedStrategy, section: "entryRules",
      },
      {
        label: "联动排名 · 强度选币", icon: ChartNoAxesColumn, clock: "多周期",
        summary: "结合 BTC 趋势和标的走势，从 BTC、ETH、SOL 中筛选小时涨幅前两名。",
        create: linkedStrategy, section: "market",
      },
    ],
  },
  {
    title: "多空反手",
    items: [
      {
        label: "永久激活 · 双向循环", icon: Repeat2, clock: "5m",
        summary: "单根收盘涨幅达到 20% 后永久激活，首次只开多，随后按 MA5 与 MA20 交叉反手。",
        create: permanentReversalStrategy, section: "workflow",
      },
      {
        label: "异动激活 · 均线反手", icon: ArrowLeftRight, clock: "5m",
        summary: "异动后激活 4 小时，按 MA5 与 MA10 交叉反手，过期后只平仓。",
        create: hotPoolMaStrategy, section: "activation",
      },
    ],
  },
] as const;

export function StrategyTemplatePicker({ onClose, onChoose, onImport }: {
  onClose: () => void;
  onChoose: (draft: StrategyDef, section: string) => void;
  onImport: () => void;
}) {
  return <Dialog open title="新建策略" onClose={onClose} widthClass="w-[540px]" scrollBody>
    <div className="grid grid-cols-2 gap-2">
      <Button variant="outline" onClick={() => onChoose(templateStrategy(), "basic")}>
        <FilePlus2 size={14} /> 基础策略
      </Button>
      <Button variant="outline" onClick={onImport}>
        <Upload size={14} /> 导入 JSON
      </Button>
    </div>
    {groups.map(group => (
      <section key={group.title} className="mt-4">
        <h3 className="mb-1.5 flex items-center gap-2 text-[11px] font-semibold text-body">
          <span className="h-3 w-1 bg-accent" />{group.title}
        </h3>
        <div className="divide-y divide-line border border-line">
          {group.items.map(({ label, icon: Icon, clock, summary, create, section }) => (
            <button key={label} type="button" aria-label={label} aria-description={summary}
              className="group flex w-full cursor-pointer items-center gap-2.5 px-2.5 py-2.5 text-left hover:bg-panel2 focus-visible:outline-1 focus-visible:-outline-offset-1 focus-visible:outline-accent"
              onClick={() => onChoose(create(), section)}>
              <Icon size={16} className="shrink-0 text-muted group-hover:text-accent" />
              <span className="min-w-0 flex-1">
                <span className="flex flex-wrap items-center justify-between gap-x-2">
                  <span className="text-xs font-semibold text-primary">{label}</span>
                  <span className="text-[10px] text-muted">{clock}</span>
                </span>
                <span className="mt-1 block text-[11px] leading-relaxed text-muted">{summary}</span>
              </span>
              <ChevronRight size={13} className="shrink-0 text-faint group-hover:text-accent" />
            </button>
          ))}
        </div>
      </section>
    ))}
    <p className="mt-3 text-[11px] text-muted">新策略默认停用。保存并手动启用后才会开始扫描。</p>
  </Dialog>;
}
