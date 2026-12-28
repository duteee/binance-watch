import { useState } from "react";
import { Plus, Trash2 } from "lucide-react";
import { nextFormulaName, parseSymbols, renameField } from "../lib/strategyDraft";
import { marketError, MAX_MARKET_ALIASES, MAX_RANK_SYMBOLS } from "../lib/strategyMarket";
import { strategyIntervals } from "../lib/timeframes";
import type { StrategyDef, StrategyRanking, StrategySource } from "../lib/types";
import { selCls } from "./ConditionEditor";
import { ExprInput } from "./ExprInput";
import { Button } from "./ui/button";
import { Input, Label } from "./ui/input";

export function SymbolList({ label, symbols, onChange, placeholder, className }: {
  label: string;
  symbols?: string[];
  onChange: (symbols: string[]) => void;
  placeholder?: string;
  className?: string;
}) {
  // Keep trailing separators while typing. Only normalized codes go into the strategy.
  const [editing, setEditing] = useState<string>();
  return (
    <Input className={className ?? "w-48 h-6 text-[11px]"} aria-label={label} placeholder={placeholder ?? "BTCUSDT, ETHUSDT"}
      value={editing ?? (symbols ?? []).join(", ")} onBlur={() => setEditing(undefined)}
      onChange={(e) => { setEditing(e.target.value); onChange(parseSymbols(e.target.value)); }} />
  );
}

export function StrategyMarketInputs({ draft, patch }: {
  draft: StrategyDef;
  patch: (p: Partial<StrategyDef>) => void;
}) {
  const [duplicate, setDuplicate] = useState("");
  const count = Object.keys(draft.sources ?? {}).length + Object.keys(draft.rankings ?? {}).length;
  const full = count >= MAX_MARKET_ALIASES;
  const issue = duplicate ? "名称 " + duplicate + " 已被使用，原值已保留。" : marketError(draft);
  const scope = draft.scope.type === "symbol" ? "策略指定标的" : "监控池";
  const update = (patches: Partial<StrategyDef>) => {
    setDuplicate("");
    patch(patches);
  };
  const add = (group: "sources" | "rankings") => {
    const prefix = group === "rankings" ? "rank" : "source";
    const name = nextFormulaName(draft, prefix);
    if (group === "rankings") {
      update({ rankings: { ...draft.rankings, [name]: { expr: "changePct(1)" } } });
    } else {
      update({ sources: { ...draft.sources, [name]: { timeframe: "1h", expr: "close > open" } } });
    }
    requestAnimationFrame(() => {
      const card = document.getElementById("strategy-" + group + "-" + name);
      card?.scrollIntoView({ block: "nearest" });
      card?.querySelector("input")?.select();
    });
  };
  return (
    <section id="strategy-market" className="space-y-2 border-t border-line pt-2.5">
      <div className="flex flex-wrap items-center gap-2 [&_button]:h-6 [&_button]:text-[11px] max-sm:[&_button]:h-7">
        <h4 className="font-semibold">联动与排名</h4>
        <span className="text-faint tabular-nums">{count} / {MAX_MARKET_ALIASES}</span>
        <Button size="xs" variant="outline" className="ml-auto" disabled={full} onClick={() => add("sources")}>
          <Plus size={12} /> 添加行情
        </Button>
        <Button size="xs" variant="outline" disabled={full} onClick={() => add("rankings")}>
          <Plus size={12} /> 添加排名
        </Button>
      </div>
      <p className="text-muted leading-relaxed">
        主周期收盘时，可引用其他周期或交易对最近已收盘的 K 线，也可比较多个标的的得分。
        {count > 0 && "下方表达式仅支持对应 K 线、指标、函数和 $参数。在命名公式或条件中直接使用名称，可从「表达式速查」插入。"}
      </p>
      {issue && <div className="text-warn break-all" role="alert">{issue}</div>}
      {(["sources", "rankings"] as const).map((group) => {
        const fields: Record<string, MarketValue> = draft[group] ?? {};
        const ranking = group === "rankings";
        const title = ranking ? "横截面排名" : "行情引用";
        const entries = Object.entries(fields);
        if (!entries.length) return null;
        return (
          <div id={"strategy-" + group} key={group} className="space-y-2">
            <div className="flex flex-wrap gap-x-2">
              <h5 className="font-medium text-accent">{title}</h5>
              <span className="text-faint">{ranking
                ? "名次从 1 开始，同分按交易对名称升序。未参评的标的没有名次。"
                : "交易对留空时，跟随当前标的。"}</span>
            </div>
            {entries.map(([name, value], i) => (
              <MarketEntry key={i} group={group} name={name} value={value} mainPeriod={draft.timeframe} scope={scope}
                onRename={(alias) => {
                  const next = renameField(fields, name, alias, [draft.params, draft.variables, draft.sources, draft.rankings]);
                  if (next) update({ [group]: next });
                  else setDuplicate(alias);
                }}
                onRemove={() => {
                  const next = { ...fields };
                  delete next[name];
                  update({ [group]: Object.keys(next).length ? next : undefined });
                }}
                change={(diff) => update({ [group]: { ...fields, [name]: { ...value, ...diff } } })} />
            ))}
          </div>
        );
      })}
    </section>
  );
}

type MarketValue = StrategySource & StrategyRanking;

function MarketEntry({ group, name, value, mainPeriod, scope, onRename, onRemove, change }: {
  group: "sources" | "rankings";
  name: string;
  value: MarketValue;
  mainPeriod: string;
  scope: string;
  onRename: (name: string) => void;
  onRemove: () => void;
  change: (patch: Partial<MarketValue>) => void;
}) {
  const ranking = group === "rankings";
  const kind = ranking ? "排名" : "行情";
  return (
    <div id={"strategy-" + group + "-" + name} className="space-y-2 bg-panel2/40 border border-line2 p-2.5 [&_label]:normal-case">
      <div className="grid grid-cols-[minmax(0,1fr)_auto_auto] sm:grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)_auto] gap-2 items-end">
        <Label>{kind}名称
          <Input className="mt-1 font-mono" spellCheck={false} aria-label={kind + "名称"} value={name}
            onChange={(e) => onRename(e.target.value)} />
        </Label>
        <Label>{kind}周期
          <select className={selCls + " block h-7 mt-1"} value={value.timeframe ?? ""} aria-label={kind + "周期"}
            onChange={(e) => change({ timeframe: e.target.value || undefined })}>
            <option value="">主周期 · {mainPeriod}</option>
            {strategyIntervals.map((tf) => <option key={tf} value={tf}>{tf}</option>)}
          </select>
        </Label>
        <Label className="max-sm:row-start-2 max-sm:col-span-full">
          {ranking ? <>排序方式
            <select className={selCls + " block w-full mt-1 h-7"} aria-label="排序方式" value={value.order ?? "desc"}
              onChange={(e) => change({ order: e.target.value as StrategyRanking["order"] })}>
              <option value="desc">降序 · 高分优先</option>
              <option value="asc">升序 · 低分优先</option>
            </select>
          </> : <>引用交易对
            <Input className="mt-1" aria-label="引用交易对" placeholder="当前标的" value={value.symbol ?? ""}
              onChange={(e) => change({ symbol: e.target.value.toUpperCase().trim() || undefined })} />
          </>}
        </Label>
        <Button size="icon" variant="ghost" title={"删除" + kind + " " + name} onClick={onRemove}><Trash2 size={14} /></Button>
      </div>
      {ranking && <>
        <div className="grid grid-cols-[minmax(0,1fr)_6rem] gap-2 items-end">
          <Label>比较标的 · 逗号分隔，最多 {MAX_RANK_SYMBOLS} 个
            <SymbolList className="mt-1" label="比较标的" placeholder={"留空使用" + scope}
              symbols={value.symbols} onChange={(symbols) => change({ symbols: symbols.length ? symbols : undefined })} />
          </Label>
          <Label>最少有效数
            <Input className="mt-1" type="number" min={0} step={1} placeholder="0" aria-label="最少有效数"
              value={value.minMembers ?? ""} onChange={(e) =>
                change({ minMembers: e.target.value === "" ? undefined : Number(e.target.value) })} />
          </Label>
        </div>
        <p className="text-faint">{value.symbols?.length ? "已指定 " + value.symbols.length + " 个标的" : "使用" + scope}
          {" · "}{value.minMembers
            ? "至少 " + value.minMembers + " 个标的取得有效分数时才排名，允许其余标的缺失。"
            : "留空或填 0 时，所有符合条件的标的都必须有分数。"}
        </p>
      </>}
      <ExprInput className="h-10" ariaLabel={name + (ranking ? " 的评分表达式" : " 的行情表达式")}
        market={ranking ? "ranking" : "source"} placeholder={ranking ? "changePct(1)" : "close > ma(20)"}
        value={value.expr} onChange={(expr) => change({ expr })} />
    </div>
  );
}
