import { useMemo, useState } from "react";
import { Search } from "lucide-react";
import { fmtPriceTick, fmtSymbol } from "../lib/format";
import { useStore } from "../lib/store";
import { useLayoutStore } from "../lib/layoutStore";
import { Input } from "./ui/input";
import Sparkline from "./Sparkline";
import { cn } from "../lib/utils";
import { useThemeStore } from "../lib/theme";

/**
 * 紧凑币种条（大屏预设的左侧窗口模式）：刻意只显示三件事——币种、最新价格、走势缩略图。
 * 全字段（涨跌窗口/量比/价差/24h额/排序/手动下单）留在全表模式，这个模式的定位是大屏左侧的常驻视野，
 * 宽度下限约 150px、高密度可塞数十个币种；其余信息在选中后由主图标题栏与全表模式承担。
 */
export default function WatchlistPanel() {
  const symbols = useStore((s) => s.symbols);
  const priceHistory = useStore((s) => s.priceHistory);
  const selected = useStore((s) => s.selected);
  const select = useStore((s) => s.select);
  const setMode = useLayoutStore((s) => s.setWatchlistMode);
  const scheme = useThemeStore((s) => s.scheme);
  const sparkUp = scheme === "red-up" ? "#f6465d" : "#0ecb81";
  const sparkDown = scheme === "red-up" ? "#0ecb81" : "#f6465d";
  const [search, setSearch] = useState("");

  const rows = useMemo(() => {
    const q = search.trim().toUpperCase();
    const list = q ? symbols.filter((s) => s.symbol.includes(q)) : [...symbols];
    // 紧凑模式不暴露列排序，固定按 1m 涨幅绝对值降序（异动在前），与全表默认口径一致。
    list.sort((a, b) => Math.abs(b.change1mPct) - Math.abs(a.change1mPct) || a.symbol.localeCompare(b.symbol));
    return list;
  }, [symbols, search]);

  return (
    <div className="flex h-full min-h-0 flex-col bg-panel">
      <div className="flex shrink-0 items-center gap-1.5 border-b border-line px-2 py-1.5">
        <div className="relative min-w-0 flex-1">
          <Search className="w-3.5 h-3.5 absolute left-2 top-[7px] text-faint" />
          <Input className="pl-7 text-[11px]" placeholder="搜币种（/）" value={search} onChange={(e) => setSearch(e.target.value)} />
        </div>
        <button
          type="button"
          onClick={() => setMode("full")}
          title="切换到全字段表"
          className="shrink-0 border border-line2 px-1.5 h-6 text-[10px] font-semibold text-muted hover:bg-panel2 hover:text-body cursor-pointer"
        >
          全表
        </button>
      </div>
      <div className="min-h-0 flex-1 overflow-auto">
        {rows.map((s) => {
          const hist = priceHistory[s.symbol];
          const isSel = s.symbol === selected;
          const upTrend = hist && hist.length >= 2 ? hist[hist.length - 1] >= hist[0] : s.change1mPct >= 0;
          return (
            <button
              key={s.symbol}
              type="button"
              onClick={() => select(s.symbol)}
              className={cn(
                "flex w-full flex-col gap-0.5 border-b border-l-2 px-2 py-1 text-left cursor-pointer hover:bg-panel2",
                isSel ? "border-l-accent bg-panel2" : "border-l-transparent border-b-line"
              )}
            >
              <span className="flex items-baseline justify-between gap-2">
                <span className="flex min-w-0 items-center gap-1.5">
                  <span className="truncate text-[12px] font-semibold">{fmtSymbol(s.symbol)}</span>
                  {s.hasPosition ? <span className="h-1.5 w-1.5 shrink-0 bg-accent" title="持仓中" /> : null}
                </span>
                <span className="shrink-0 text-[12px] tabular-nums text-body">{fmtPriceTick(s.price, s.tickSize)}</span>
              </span>
              <span className="block h-[18px] w-full [&>svg]:block [&>svg]:h-full [&>svg]:w-full">
                {hist && hist.length >= 2 ? (
                  <Sparkline data={hist} width={180} height={18} color={upTrend ? sparkUp : sparkDown} />
                ) : (
                  <span className="mt-[9px] block h-px w-full bg-line2 opacity-60" title="走势积累中" />
                )}
              </span>
            </button>
          );
        })}
        {rows.length === 0 ? (
          <div className="px-3 py-4 text-center text-[11px] text-faint">等待行情接入…</div>
        ) : null}
      </div>
    </div>
  );
}
