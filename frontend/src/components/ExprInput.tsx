import { createContext, useContext, useRef, useState } from "react";
import { BookOpen, ChevronDown, ChevronUp } from "lucide-react";
import { formulaGroups, type FormulaSource } from "../lib/formulas";
import { cn } from "../lib/utils";
import { Button } from "./ui/button";

export const FormulaContext = createContext<FormulaSource>({ metas: [], scaleOutCount: 0 });

// Inline help remains usable in the scrollable editor, with a keyboard or on a touch screen.
export function ExprInput({
  value, onChange, placeholder, className, ariaLabel, exit = false, variable, market,
}: {
  value: string;
  onChange: (v: string) => void;
  placeholder?: string;
  className?: string;
  ariaLabel?: string;
  exit?: boolean;
  variable?: string;
  market?: "source" | "ranking";
}) {
  const source = useContext(FormulaContext);
  const input = useRef<HTMLTextAreaElement>(null);
  const [open, setOpen] = useState(false);
  const insert = (code: string) => {
    const el = input.current;
    if (!el) return;
    const { selectionStart: start, selectionEnd: end } = el;
    onChange(value.slice(0, start) + code + value.slice(end));
    requestAnimationFrame(() => {
      el.focus();
      el.setSelectionRange(start + code.length, start + code.length);
    });
  };
  return (
    <div className="min-w-0 space-y-1" onKeyDown={(e) => { if (e.key === "Escape" && open) { e.stopPropagation(); setOpen(false); } }}>
      <textarea
        ref={input} spellCheck={false}
        aria-label={ariaLabel}
        className={cn("block w-full min-w-0 resize-y bg-input border border-line2 text-xs p-1.5 font-mono text-body outline-none focus:border-accent", className)}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder={placeholder}
      />
      <div className="flex flex-wrap items-center gap-2">
        <Button size="xs" variant={open ? "secondary" : "ghost"} className="text-accent" aria-expanded={open}
          onClick={() => setOpen(!open)}>
          <BookOpen size={12} /> 表达式速查 {open ? <ChevronUp size={11} /> : <ChevronDown size={11} />}
        </Button>
        <span className="text-[10px] text-faint">{market === "ranking" ? "评分须返回数值"
          : market || variable !== undefined ? "可返回数值或布尔值" : "条件须返回布尔值"}
          {exit ? " · 可引用只读持仓数据" : ""}</span>
      </div>
      {open && (
        <div className="border border-line bg-panel p-2 text-[11px] space-y-2">
          <p className="text-muted">点击插入光标处或替换选区。用 $ 引用参数。{market
            ? "仅可使用本周期已收盘的 K 线、指标和函数。"
            : "公式、行情与排名可直接用名称引用。交叉、平滑和回看可用 S 序列或仅依赖 K 线的命名数值公式。"}
          </p>
          <div className="max-h-56 overflow-y-auto space-y-2">
            {formulaGroups(source, exit, variable, !!market).map(([title, items]) => (
              <div key={title} className="flex flex-wrap items-center gap-1">
                <span className="text-faint mr-1">{title}</span>
                {items.map(([code, label]) => (
                  <Button key={code} size="xs" variant="outline" className="max-w-full h-auto min-h-6 whitespace-normal" title={label} onClick={() => insert(code)}>
                    <code className="text-body break-all">{code}</code><span className="text-muted">{label}</span>
                  </Button>
                ))}
              </div>
            ))}
          </div>
          <p className="text-faint">访问历史值前请检查 idx 和指标预热期。{!market && "回测缺少实时快照数据。"}
            {exit ? "分批止盈档位按声明顺序从 1 开始编号，配置后可引用 scaledOut(档位)。" : ""}</p>
        </div>
      )}
    </div>
  );
}
