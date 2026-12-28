import { fmtTaipeiFull } from "../lib/format";
import { rankedRows } from "../lib/strategyMarket";
import type { MarketSnapshot, RankingSnapshot } from "../lib/types";
import { cn } from "../lib/utils";

function closedAt(seconds: number) {
  return seconds > 0 ? fmtTaipeiFull(seconds) : "—";
}

function formatValue(value?: number | boolean) {
  if (typeof value === "boolean") return value ? "true" : "false";
  if (value === undefined || !Number.isFinite(value)) return "无数据";
  return String(Number(value.toPrecision(9)));
}

function RankingTable({ group, symbol }: { group: RankingSnapshot; symbol: string }) {
  const rows = rankedRows(group);
  const target = rows.find((row) => row.symbol === symbol);
  return (
    <div className="space-y-1">
      <div className="flex flex-wrap items-center gap-x-2 text-muted">
        <code className="text-body font-semibold">{group.name}</code>
        <span>{group.timeframe} · {group.order === "asc" ? "升序" : "降序"}</span>
        <span>收盘 {closedAt(group.closedAt)}</span>
        {rows.length > 0 && <span className={target ? "text-accent" : "text-warn"}>
          {symbol} {target ? "第 " + target.rank + " 名 / " + rows.length : "无名次"}
        </span>}
      </div>
      {rows.length > 0 ? (
        <table className="w-full text-left table-fixed" aria-label={group.name + " 横截面排名"}>
          <thead className="text-faint bg-panel2">
            <tr><th className="px-2 w-14">名次</th><th className="px-2">交易对</th><th className="px-2 text-right">得分</th></tr>
          </thead>
          <tbody>{rows.map((row) => (
            <tr key={row.symbol} aria-current={row.symbol === symbol ? "true" : undefined}
              className={cn("border-t border-line", row.symbol === symbol && "bg-accent/10 text-accent font-semibold")}>
              <td className="px-2 py-0.5">{row.rank}</td>
              <td className="px-2">{row.symbol}{row.symbol === symbol && <span className="ml-1 text-[10px]">当前</span>}</td>
              <td className="px-2 text-right" title={String(row.score)}>{formatValue(row.score)}</td>
            </tr>
          ))}</tbody>
        </table>
      ) : <div className="text-warn">暂无排名{group.error && " · " + group.error}</div>}
      {!!group.missing?.length && <div className="text-warn">缺少分数 · {group.missing.join("、")}</div>}
      {!!group.excluded?.length && <div className="text-muted">未参评 · {group.excluded.join("、")}</div>}
    </div>
  );
}

export function MarketSnapshotPanel({ snapshot, symbol }: { snapshot?: MarketSnapshot; symbol: string }) {
  if (!snapshot || (!snapshot.sources?.length && !snapshot.rankings?.length)) return null;
  return (
    <details className="my-1 text-[11px] tabular-nums leading-relaxed [overflow-wrap:anywhere]">
      <summary className="text-accent cursor-pointer">
        联动快照 <span className="text-muted">· 主周期收盘 {closedAt(snapshot.asOf)}（UTC+8）</span>
      </summary>
      <div className="mt-1 max-h-[22vh] overflow-auto space-y-2 bg-panel border border-line p-2">
        {snapshot.sources?.map((source) => (
          <div key={source.name} className="flex flex-wrap items-center gap-x-2 text-muted">
            <code className="text-body font-semibold">{source.name}</code>
            <span>{source.symbol} · {source.timeframe}</span>
            <span>收盘 {closedAt(source.closedAt)}</span>
            {source.error || source.value == null
              ? <span className="text-warn">无数据{source.error && " · " + source.error}</span>
              : <code className="text-accent" title={String(source.value)}>{formatValue(source.value)}</code>}
          </div>
        ))}
        {snapshot.rankings?.map((group) => <RankingTable key={group.name} group={group} symbol={symbol} />)}
      </div>
    </details>
  );
}
