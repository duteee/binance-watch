import { createContext, useContext, useId, useRef, useState } from "react";
import { BookOpen, ChevronDown, ChevronUp, Plus, Search, X } from "lucide-react";
import { findFormulas, formulaExamples, formulaGroups, type FormulaSource } from "../lib/formulas";
import { cn } from "../lib/utils";
import { Button } from "./ui/button";
import { TriggerContext } from "./RuleTriggerEditor";

export const FormulaContext = createContext<FormulaSource>({ metas: [], scaleOutCount: 0 });

const hints: Record<string, string> = {
  "常用条件": "选择完整条件，再按需要修改周期和阈值。K 线数据取最近已收盘的值。",
  "常用数值": "选择数值公式，再按需要修改计算周期。涨跌幅按前后收盘价计算。",
  "当前触发事件": "price 取本次事件价格，close 取已收盘 K 线的收盘价。",
  "参数": "用 $ 引用当前策略的数值参数。",
  "参数与公式": "用 $ 引用参数，命名公式直接用名称。",
  "行情引用": "直接插入已配置的行情名称，数据按对应标的与周期计算。",
  "横截面排名": "直接插入排名名称。第 1 名取决于评分的升降序设置。",
  "持仓（仅离场）": "持仓数据只读。分批止盈按声明顺序从 1 编号，成交后才算完成。",
  "当前 K 线": "价格和成交量来自已收盘的 K 线。idx 从 0 开始。",
  "运算与示例": "用 && 表示同时满足，用 || 表示任一满足。注意给复合条件加括号。",
  "指标": "插入当前数值。括号内为参数默认值，周期按 K 线根数计算。",
  "序列": "后缀 S 表示序列，可用于交叉、平滑和回看。回看前需检查 idx 和预热期。",
  "实时快照": "历史回测缺少实时快照数据。",
};

function FormulaLookup({ groups, numeric, onInsert, id }: {
  groups: ReturnType<typeof formulaGroups>;
  numeric: boolean;
  onInsert: (code: string) => void;
  id: string;
}) {
  const [category, setCategory] = useState("");
  const [filter, setFilter] = useState("");
  const search = useRef<HTMLInputElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const categories = [formulaExamples(groups, numeric), ...groups];
  const current = categories.find(([title]) => title === category) ?? categories[0];
  const query = filter.trim();
  const results = query ? findFormulas(groups, query) : [current];
  const count = results.reduce((total, [, items]) => total + items.length, 0);
  const clear = () => {
    setFilter("");
    search.current?.focus();
  };
  return (
    <div id={id} className="@container border border-line2 bg-panel text-[11px]">
      <div className="flex items-center gap-2 border-b border-line p-2">
        <div className="flex min-w-0 flex-1 items-center gap-2 border border-line2 bg-input pl-2 focus-within:border-accent">
          <Search size={14} className="shrink-0 text-muted" aria-hidden />
          <input ref={search} type="text" role="searchbox" className="w-full min-w-0 h-8 text-xs text-body focus-visible:outline-none!"
            placeholder="搜全部分类，如金叉、放量、RSI" aria-label="搜索表达式速查"
            value={filter} onChange={e => setFilter(e.target.value)}
            onKeyDown={e => {
              if (e.nativeEvent.isComposing) return;
              if (e.key === "ArrowDown") {
                e.preventDefault();
                list.current?.querySelector("button")?.focus();
              }
              if (e.key === "Enter" && query && count === 1) {
                e.preventDefault();
                onInsert(results[0][1][0][0]);
              }
            }} />
          {filter && <Button size="icon" variant="ghost" className="shrink-0 text-muted" aria-label="清空速查搜索" onClick={clear}>
            <X size={14} />
          </Button>}
        </div>
        <span className="hidden @lg:block text-muted pr-1">点击插入光标处或替换选区</span>
      </div>
      <div className="flex flex-col @md:flex-row">
        {!query && <>
          <div role="group" aria-label="速查分类" className="hidden @md:flex w-32 flex-col shrink-0 max-h-72 overflow-y-auto bg-base border-r border-line py-1">
            {categories.map(([title, items]) => (
              <button key={title} type="button" aria-pressed={title === current[0]} onClick={() => setCategory(title)}
                className={cn("flex shrink-0 items-center justify-between border-l-2 h-8 px-2.5 cursor-pointer",
                  title === current[0] ? "bg-raised border-accent text-accent" : "border-transparent text-body hover:bg-panel2")}>
                {title}<span aria-hidden className="text-[10px] text-faint tabular-nums">{items.length}</span>
              </button>
            ))}
          </div>
          <select aria-label="选择速查分类" className="@md:hidden mx-2 mt-2 h-8 border border-line2 bg-input text-body px-2"
            value={current[0]} onChange={e => setCategory(e.target.value)}>
            {categories.map(([title, items]) => <option key={title} value={title}>{title} · {items.length}</option>)}
          </select>
        </>}
        <div className="min-w-0 flex-1">
          <p role="status" className="px-3 py-2 text-muted leading-relaxed border-b border-line">
            {query ? "全部分类 · 找到 " + count + " 项" : hints[current[0]]}
          </p>
          <div ref={list} key={query || current[0]} className="max-h-[13.5rem] @2xl:max-h-[16.5rem] overflow-y-auto"
            onKeyDown={e => {
              if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
              e.preventDefault();
              const rows = Array.from(e.currentTarget.querySelectorAll("button"));
              const next = rows.indexOf(e.target as HTMLButtonElement) + (e.key === "ArrowDown" ? 1 : -1);
              if (next < 0) search.current?.focus();
              else rows[next]?.focus();
            }}>
            {!count && <div className="p-4 text-center text-muted">
              当前表达式没有匹配项。试试更短的关键词，或
              <button type="button" className="cursor-pointer text-accent" onClick={clear}>返回分类</button>。
            </div>}
            {results.map(([title, items]) => (
              <div key={title}>
                {query && <div className="px-3 py-1 text-muted bg-panel2">{title}</div>}
                {items.map(([code, label]) => (
                  <button key={code} type="button" onClick={() => onInsert(code)}
                    className="group flex w-full items-center gap-2 min-h-11 px-3 py-2 text-left cursor-pointer border-b border-line last:border-0 hover:bg-panel2 focus-visible:bg-panel2">
                    <span className="min-w-0 flex-1 grid gap-1 @2xl:grid-cols-[minmax(0,2fr)_minmax(0,3fr)] @2xl:items-center @2xl:gap-3">
                      <span className="text-body break-all">{label}</span>
                      <code className="break-all text-muted group-hover:text-primary group-focus-visible:text-primary">{code}</code>
                    </span>
                    <span className="inline-flex items-center gap-0.5 text-muted group-hover:text-accent group-focus-visible:text-accent">
                      <Plus size={12} aria-hidden />插入
                    </span>
                  </button>
                ))}
              </div>
            ))}
          </div>
        </div>
      </div>
    </div>
  );
}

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
  const trigger = useContext(TriggerContext);
  const input = useRef<HTMLTextAreaElement>(null);
  const toggle = useRef<HTMLButtonElement>(null);
  const lookupId = useId();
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
    <div className="min-w-0 space-y-1" onKeyDown={e => {
      if (e.key === "Escape" && open && !e.nativeEvent.isComposing) {
        e.preventDefault();
        e.stopPropagation();
        setOpen(false);
        toggle.current?.focus();
      }
    }}>
      <textarea
        ref={input} spellCheck={false}
        aria-label={ariaLabel}
        className={cn("block w-full min-w-0 resize-y bg-input border border-line2 text-xs p-1.5 font-mono text-body outline-none focus:border-accent", className)}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder={placeholder}
      />
      <div className="flex flex-wrap items-center gap-2">
        <Button ref={toggle} size="xs" variant={open ? "secondary" : "ghost"} className="text-accent" aria-expanded={open}
          aria-controls={open ? lookupId : undefined}
          onClick={() => setOpen(!open)}>
          <BookOpen size={12} /> 表达式速查 {open ? <ChevronUp size={11} /> : <ChevronDown size={11} />}
        </Button>
        <span className="text-[10px] text-faint">{market === "ranking" ? "评分须返回数值"
          : market || variable !== undefined ? "可返回数值或布尔值" : "条件须返回布尔值"}
          {exit ? " · 可引用只读持仓数据" : ""}</span>
      </div>
      {open && <FormulaLookup id={lookupId} groups={formulaGroups(source, exit, variable, !!market, trigger)}
        numeric={market === "ranking" || variable !== undefined} onInsert={insert} />}
    </div>
  );
}
