import { useState } from "react";
import type { ExecutionReport, WorkflowTraceItem } from "../lib/types";
import { fmtTaipeiFull } from "../lib/format";
import { Button } from "./ui/button";

function actionName(row: WorkflowTraceItem) {
  switch (row.action) {
    case "activate": return "激活";
    case "move": return "切换";
    case "exit": return "全平成交";
    case "entry": return row.side === "SHORT" ? "开空成交" : "开多成交";
  }
}

export function WorkflowTrace({ report }: { report: ExecutionReport }) {
  const [open, setOpen] = useState(false);
  const [limit, setLimit] = useState(30);
  const rows = report.workflowTrace;
  if (!rows?.length) return null;
  return <details className="border border-line bg-base text-[11px] min-w-0"
    onToggle={e => setOpen(e.currentTarget.open)}>
    <summary className="cursor-pointer text-accent px-2.5 py-1.5">
      编排执行记录 · {rows.length + (report.workflowTraceOmitted ?? 0)} 次
      <span className="text-muted ml-2">激活、状态切换和模拟成交</span>
    </summary>
    {open && <div className="px-2.5 pb-2 max-h-52 overflow-auto">
      <p className="text-faint mb-1">UTC+8 · 同一时间按执行顺序显示。期末估值不算策略主动平仓。</p>
      {!!report.workflowTraceOmitted && <p className="text-warn">仅保留前 {rows.length} 条，另有 {report.workflowTraceOmitted} 条未展示。</p>}
      <ol className="divide-y divide-line">
        {rows.slice(0, limit).map((row, index) => (
          <li key={index} className="flex flex-wrap items-baseline gap-x-3 gap-y-0.5 py-1.5 [overflow-wrap:anywhere]">
            <time className="tabular-nums text-muted">{fmtTaipeiFull(Math.floor(row.timeMs / 1000))}.{String(row.timeMs % 1000).padStart(3,"0")}</time>
            <span className="text-body">{row.symbol}</span>
            <span className={row.side === "LONG" ? "text-up" : row.side === "SHORT" ? "text-down" : "text-accent"}>{actionName(row)}</span>
            <span>{row.from || "未激活"} <span className="text-faint">→</span> {row.to}</span>
            <span className="ml-auto text-faint">{row.strategyId}{row.ruleId && " / " + row.ruleId}</span>
          </li>
        ))}
      </ol>
      {rows.length > limit && <Button variant="outline" size="xs" onClick={() => setLimit(limit + 30)}>再显示 {Math.min(30, rows.length - limit)} 条</Button>}
    </div>}
  </details>;
}
