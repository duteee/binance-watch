import { useMemo, useState } from "react";
import { useMutation } from "@tanstack/react-query";
import { ArrowDownWideNarrow, ArrowUpNarrowWide, Crosshair, Search } from "lucide-react";
import { api, fmtPct, fmtPrice, fmtVol } from "../lib/api";
import { useStore } from "../lib/store";
import { Badge } from "./ui/badge";
import { Button } from "./ui/button";
import { Card, CardHeader, CardTitle } from "./ui/card";
import { Input } from "./ui/input";
import { cn } from "../lib/utils";

type SortKey = "change1mPct" | "change5mPct" | "change15mPct" | "quoteVolume24h" | "volatilityPct" | "volumeRatio";

const COLUMNS: { key: SortKey | null; label: string; title: string }[] = [
  { key: null, label: "币种", title: "" },
  { key: null, label: "价格", title: "" },
  { key: "change1mPct", label: "1m%", title: "近1分钟涨跌幅" },
  { key: "change5mPct", label: "5m%", title: "近5分钟涨跌幅" },
  { key: "change15mPct", label: "15m%", title: "近15分钟涨跌幅" },
  { key: "volatilityPct", label: "波动%", title: "近15分钟振幅" },
  { key: "volumeRatio", label: "量比", title: "近1分钟量 / 过去1小时分钟均量" },
  { key: null, label: "价差%", title: "买卖一价差率" },
  { key: "quoteVolume24h", label: "24h额", title: "24小时成交额 USDT" },
  { key: null, label: "操作", title: "" }
];

function pctCell(v: number) {
  if (v === 0) return <span className="text-slate-500">0.00%</span>;
  return (
    <span className={v > 0 ? "text-[#0ecb81] font-medium" : "text-[#f6465d] font-medium"}>
      {fmtPct(v)}
    </span>
  );
}

export default function ScannerTable() {
  const symbols = useStore((s) => s.symbols);
  const flash = useStore((s) => s.flash);
  const selected = useStore((s) => s.selected);
  const select = useStore((s) => s.select);
  const [search, setSearch] = useState("");
  const [sortKey, setSortKey] = useState<SortKey>("change1mPct");
  const [sortDesc, setSortDesc] = useState(true);
  const [errMsg, setErrMsg] = useState("");

  const manualMut = useMutation({
    mutationFn: (symbol: string) => api.manualOrder(symbol, "LONG", 0),
    onError: (e) => setErrMsg(e instanceof Error ? e.message : String(e))
  });

  const rows = useMemo(() => {
    let list = symbols;
    const q = search.trim().toUpperCase();
    if (q) list = list.filter((s) => s.symbol.includes(q));
    const copy = [...list];
    // 按所选列带符号数值严格排序（涨幅列：降序=涨幅最大在前，升序=跌幅最大在前）；
    // 并列时以 1m 绝对波动、再以币种名兜底，保证顺序稳定不跳动。
    copy.sort((a, b) => {
      const d = sortDesc ? b[sortKey] - a[sortKey] : a[sortKey] - b[sortKey];
      if (d !== 0) return d;
      const byAbs = Math.abs(b.change1mPct) - Math.abs(a.change1mPct);
      if (byAbs !== 0) return byAbs;
      return a.symbol.localeCompare(b.symbol);
    });
    return copy;
  }, [symbols, search, sortKey, sortDesc]);

  const onSort = (key: SortKey | null) => {
    if (!key) return;
    if (sortKey === key) {
      setSortDesc(!sortDesc);
    } else {
      setSortKey(key);
      setSortDesc(true);
    }
  };

  return (
    <Card className="flex flex-col min-h-0 flex-1">
      <CardHeader>
        <div className="flex items-center gap-2">
          <Crosshair className="w-4 h-4 text-[#f0b90b]" />
          <CardTitle>小盘异动雷达</CardTitle>
          <Badge tone="muted">{rows.length} 个币种</Badge>
          {errMsg ? <span className="text-xs text-[#f6465d]">{errMsg}</span> : null}
        </div>
        <div className="relative w-44 shrink-0">
          <Search className="w-3.5 h-3.5 absolute left-2 top-[7px] text-slate-500" />
          <Input
            className="pl-7 text-[11px]"
            placeholder="搜索交易对，如 PEPE"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
          />
        </div>
      </CardHeader>
      <div className="overflow-auto flex-1 min-h-0">
        <table className="w-full text-xs">
          <thead className="sticky top-0 bg-[#12161c] z-10">
            <tr className="border-b border-[#21262e] text-slate-500 text-[11px]">
              {COLUMNS.map((c) => (
                <th
                  key={c.label}
                  title={c.title}
                  onClick={() => onSort(c.key)}
                  className={cn(
                    "px-2 py-1.5 text-right font-semibold uppercase tracking-wider whitespace-nowrap",
                    c.key ? "cursor-pointer hover:text-slate-200 select-none" : "",
                    (c.key === null && c.label === "币种") ? "text-left" : ""
                  )}
                >
                  <span className="inline-flex items-center gap-1 justify-end">
                    {c.key === sortKey ? (sortDesc ? <ArrowDownWideNarrow className="w-3 h-3" /> : <ArrowUpNarrowWide className="w-3 h-3" />) : null}
                    {c.label}
                  </span>
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {rows.map((s) => {
              const fl = flash[s.symbol];
              const triggered = Math.abs(s.change1mPct) >= 2 || Math.abs(s.change5mPct) >= 3;
              return (
                <tr
                  key={s.symbol}
                  onClick={() => select(s.symbol)}
                  className={cn(
                    "border-b border-[#1c2129] cursor-pointer hover:bg-[#1a1e24]",
                    s.symbol === selected ? "bg-[#1a1e24] border-l-2 border-l-[#f0b90b]" : "border-l-2 border-l-transparent",
                    triggered && !s.hasPosition ? "bg-[#f0b90b]/5" : ""
                  )}
                >
                  <td className="px-2 py-1 font-semibold whitespace-nowrap">
                    {s.symbol.replace("USDT", "/USDT")}
                    {s.hasPosition ? <Badge tone="accent" className="ml-2">持仓</Badge> : null}
                    {s.inCooldown ? (
                      <Badge tone="warn" className="ml-1.5">冷却 {Math.ceil(s.cooldownRemainSec / 60)}m</Badge>
                    ) : null}
                    {triggered && s.signalType ? (
                      <Badge tone={s.change1mPct >= 0 ? "up" : "down"} className="ml-1.5">{s.signalType}</Badge>
                    ) : null}
                  </td>
                  <td className="px-2 py-1 text-right tabular-nums">
                    <span
                      key={String(s.price)}
                      className={cn("inline-block px-1 rounded", fl === "up" ? "flash-up" : fl === "down" ? "flash-down" : "")}
                    >
                      {fmtPrice(s.price)}
                    </span>
                  </td>
                  <td className="px-2 py-1 text-right tabular-nums">{pctCell(s.change1mPct)}</td>
                  <td className="px-2 py-1 text-right tabular-nums">{pctCell(s.change5mPct)}</td>
                  <td className="px-2 py-1 text-right tabular-nums">{pctCell(s.change15mPct)}</td>
                  <td className="px-2 py-1 text-right tabular-nums text-slate-300">{s.volatilityPct.toFixed(2)}%</td>
                  <td className={cn("px-2 py-1 text-right tabular-nums", s.volumeRatio >= 3 ? "text-[#f0b90b] font-semibold" : "text-slate-300")}>
                    {s.volumeRatio.toFixed(2)}x
                  </td>
                  <td className="px-2 py-1 text-right tabular-nums text-slate-400">{s.spreadPct.toFixed(2)}%</td>
                  <td className="px-2 py-1 text-right tabular-nums text-slate-300">{fmtVol(s.quoteVolume24h)}</td>
                  <td className="px-2 py-1 text-right whitespace-nowrap">
                    <Button
                      size="xs"
                      variant="secondary"
                      disabled={s.hasPosition || manualMut.isPending}
                      onClick={(e) => {
                        e.stopPropagation();
                        setErrMsg("");
                        manualMut.mutate(s.symbol);
                      }}
                    >
                      手动做多
                    </Button>
                  </td>
                </tr>
              );
            })}
            {rows.length === 0 ? (
              <tr>
                <td colSpan={10} className="px-2 py-6 text-center text-slate-500">
                  等待行情接入…（检查后端状态与 WS 连接）
                </td>
              </tr>
            ) : null}
          </tbody>
        </table>
      </div>
    </Card>
  );
}
