import { modeLabels } from "../lib/trading";
import { Badge } from "./ui/badge";

// 实盘提示使用固定的危险色，不随行情涨跌配色翻转。
export function AccountModeBadge({ mode, label }: { mode: string; label?: string }) {
  return <Badge className="terminal-mode shrink-0 whitespace-nowrap"
    tone={mode === "live" ? "danger" : mode === "demo" ? "info" : "muted"}>
    {label ?? modeLabels[mode]}
  </Badge>;
}
