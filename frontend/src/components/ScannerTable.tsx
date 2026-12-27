import { useEffect, useMemo, useRef, useState } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { ArrowDownWideNarrow, ArrowUpNarrowWide, Crosshair, Pause, Play, Search } from "lucide-react";
import { api } from "../lib/api";
import { fmtPct, fmtPriceTick, fmtSymbol, fmtTaipeiTime, fmtVol } from "../lib/format";
import type { Snapshot } from "../lib/types";
import { useStore } from "../lib/store";
import { useLayoutStore } from "../lib/layoutStore";
import { Badge } from "./ui/badge";
import { Button } from "./ui/button";
import { Card, CardHeader, CardTitle } from "./ui/card";
import { Input } from "./ui/input";
import { cn } from "../lib/utils";
import ConfirmDialog from "./ConfirmDialog";
import Sparkline from "./Sparkline";
import { Tooltip } from "./ui/tooltip";
import { useThemeStore } from "../lib/theme";

type SortKey = string; // 固定列键 或 `chg:<秒>`（可配置窗口列）

const DEFAULT_WINDOWS = [60, 300, 900];

/** 窗口秒 → 列标签短名：60→1m、3600→1h、其余 → Ns。 */
function fmtWin(sec: number): string {
  if (sec >= 3600 && sec % 3600 === 0) return `${sec / 3600}h`;
  if (sec % 60 === 0) return `${sec / 60}m`;
  return `${sec}s`;
}

/** 取某窗口涨跌幅：优先新口径 changes[]，缺失时回退旧固定字段（60/300/900）。 */
function changeFor(s: Snapshot, sec: number): number {
  const hit = s.changes?.find((c) => c.windowSec === sec);
  if (hit) return hit.pct;
  if (sec === 60) return s.change1mPct;
  if (sec === 300) return s.change5mPct;
  if (sec === 900) return s.change15mPct;
  return 0;
}

function valFor(s: Snapshot, key: SortKey): number {
  if (key.startsWith("chg:")) return changeFor(s, Number(key.slice(4)));
  const v = (s as unknown as Record<string, unknown>)[key];
  return typeof v === "number" ? v : 0;
}

function cooldownText(sec: number): string {
  const s = Math.max(0, Math.ceil(sec));
  return s < 60 ? `冷却 ${s}s` : `冷却 ${Math.ceil(s / 60)}m`;
}

function pctCell(v: number) {
  if (v === 0) return <span className="text-faint">0.00%</span>;
  return (
    <span className={v > 0 ? "text-up font-medium" : "text-down font-medium"}>
      {fmtPct(v)}
    </span>
  );
}

export default function ScannerTable({ embedded = false }: { embedded?: boolean } = {}) {
  const symbols = useStore((s) => s.symbols);
  const priceHistory = useStore((s) => s.priceHistory);
  const selected = useStore((s) => s.selected);
  const select = useStore((s) => s.select);
  const [search, setSearch] = useState("");
  const [sortKey, setSortKey] = useState<SortKey>("change1mPct");
  const [sortDesc, setSortDesc] = useState(true);
  const [errMsg, setErrMsg] = useState("");
  const [frozen, setFrozen] = useState<Snapshot[] | null>(null);
  const [frozenAt, setFrozenAt] = useState("");
  const universe = useStore((s) => s.status?.universe);
  const [pending, setPending] = useState<Parameters<typeof api.manualOrder>[0] | null>(null);
  useEffect(() => {
    setFrozen(null);
    setFrozenAt("");
    setPending(null);
  }, [universe]);
  const searchRef = useRef<HTMLInputElement>(null);
  const setWatchlistMode = useLayoutStore((s) => s.setWatchlistMode);

  // 雷达高亮阈值取 scanner 配置（兼容旧后端回退 strategy 字段）
  const cfgQ = useQuery({ queryKey: ["config"], queryFn: api.config, refetchInterval: 5000 });
  const sc = cfgQ.data?.scanner;
  const legacyThr = cfgQ.data?.strategy;
  const thr = sc?.alertChange1mPct != null
    ? {
        priceChange1mPct: sc.alertChange1mPct,
        priceDrop5mPct: sc.alertDrop5mPct ?? 4,
        volumeSurgeRatio: sc.alertVolumeRatio ?? 5,
        spreadExpandPct: sc.alertSpreadPct ?? 1.5,
      }
    : legacyThr;
  const scheme = useThemeStore((s) => s.scheme);
  const sparkUp = scheme === "red-up" ? "#f6465d" : "#0ecb81";
  const sparkDown = scheme === "red-up" ? "#0ecb81" : "#f6465d";
  const maxOrderUsdt = cfgQ.data?.risk.maxOrderUsdt ?? 0;
  // 可配置扫描器窗口：以快照数据本身的 changes 为准（后端实际算出的窗口），
  // 配置仅作数据未到时的回退——保证列与数据永远一致，不会「改了配置列不动」。
  const snapWindows = (frozen ?? symbols).find((s) => s.changes?.length)?.changes?.map((c) => c.windowSec);
  const windows = snapWindows?.length
    ? snapWindows
    : cfgQ.data?.scanner?.changeWindowsSec?.length
      ? cfgQ.data.scanner.changeWindowsSec
      : DEFAULT_WINDOWS;
  const uniqueWindows = [...new Set(windows)];
  const volWinSec =
    (frozen ?? symbols).find((s) => s.volatilityWindowSec)?.volatilityWindowSec ??
    cfgQ.data?.scanner?.volatilityWindowSec ??
    900;
  // 24h 列已并入窗口列表（86400 窗口由后端以交易所数据填充），不再单独开关。
  const columns = useMemo(() => {
    const cols: { key: SortKey | null; label: string; title: string }[] = [
      { key: null, label: "币种", title: "" },
      { key: null, label: "价格", title: "" },
      { key: null, label: "走势", title: "最近约24秒价格轨迹（快照序列）" },
      ...uniqueWindows.map((w) => ({
        key: `chg:${w}` as SortKey,
        label: `${fmtWin(w)}%`,
        title: `近${fmtWin(w)}涨跌幅`,
      })),
      // 24h 不再单独成列：它只是窗口列表里 86400 的一项（数据由后端 changes 给出）。
      {
        key: "volatilityPct",
        label: volWinSec === 900 ? "波动%" : `${fmtWin(volWinSec)}波动%`,
        title: `近${fmtWin(volWinSec)}振幅`,
      },
      { key: "volumeRatio", label: "量比", title: "近1分钟量 / 过去窗口分钟均量" },
      { key: null, label: "价差%", title: "买卖一价差率" },
      { key: "quoteVolume24h", label: "24h额", title: "24小时成交额 USDT" },
      { key: null, label: "操作", title: "" },
    ];
    return cols;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [uniqueWindows.join(","), volWinSec]);
  const isTriggered = (s: Snapshot): boolean =>
    !!thr &&
    (changeFor(s, 60) >= thr.priceChange1mPct ||
      changeFor(s, 300) <= -thr.priceDrop5mPct ||
      (s.volumeRatio >= thr.volumeSurgeRatio && changeFor(s, 60) > 0) ||
      s.spreadPct >= thr.spreadExpandPct);

  // 键盘快捷键：按 / 快速聚焦搜索（输入框内不拦截）。
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const t = e.target as HTMLElement | null;
      const typing = t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.tagName === "SELECT");
      if (e.key === "/" && !typing) {
        e.preventDefault();
        searchRef.current?.focus();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  const manualMut = useMutation({
    mutationFn: api.manualOrder,
    onError: (e) => setErrMsg(e instanceof Error ? e.message : String(e))
  });

  const rows = useMemo(() => {
    let list = frozen ?? symbols;
    const q = search.trim().toUpperCase();
    if (q) list = list.filter((s) => s.symbol.includes(q));
    const copy = [...list];
    // 按所选列带符号数值严格排序（涨幅列：降序=涨幅最大在前，升序=跌幅最大在前）；
    // 并列时以 1m 窗口绝对涨幅、再以币种名兜底，保证顺序稳定不跳动。
    copy.sort((a, b) => {
      const d = sortDesc ? valFor(b, sortKey) - valFor(a, sortKey) : valFor(a, sortKey) - valFor(b, sortKey);
      if (d !== 0) return d;
      const byAbs = Math.abs(changeFor(b, 60)) - Math.abs(changeFor(a, 60));
      if (byAbs !== 0) return byAbs;
      return a.symbol.localeCompare(b.symbol);
    });
    return copy;
  }, [symbols, frozen, search, sortKey, sortDesc]);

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
    <Card className={embedded ? "flex flex-col min-h-0 flex-1 border-0 bg-transparent" : "flex flex-col min-h-0 flex-1"}>
      <CardHeader className={embedded ? "flex-wrap gap-x-2 gap-y-1" : undefined}>
        <div className="flex items-center gap-2">
          {embedded ? null : (<><Crosshair className="w-4 h-4 text-accent" /><CardTitle>小盘异动雷达</CardTitle></>)}
          <Badge tone="muted">{rows.length} 个币种</Badge>
          {errMsg ? <span className="text-xs text-danger">{errMsg}</span> : null}
          {frozen ? <Badge tone="warn">已冻结 {frozenAt}</Badge> : null}
        </div>
        <Tooltip placement="bottom" label={frozen ? "恢复实时刷新" : "冻结当前快照，便于在行情跳动时阅读/点选（按 / 搜索）"}>
          <Button
            variant="outline"
            size="xs"
            onClick={() => {
              if (frozen) {
                setFrozen(null);
              } else {
                setFrozenAt(fmtTaipeiTime(Date.now() / 1000));
                setFrozen([...symbols]);
              }
            }}
          >
            {frozen ? <Play className="w-3 h-3" /> : <Pause className="w-3 h-3" />}
            {frozen ? "恢复实时" : "冻结"}
          </Button>
        </Tooltip>
        {embedded ? (
          <Tooltip placement="bottom" label="切换为紧凑币种条（只显示币种 + 最新价 + 走势缩略图）">
            <button
              type="button"
              onClick={() => setWatchlistMode("compact")}
              className="shrink-0 border border-line2 px-1.5 h-6 text-[10px] font-semibold text-muted hover:bg-panel2 hover:text-body cursor-pointer"
            >
              紧凑
            </button>
          </Tooltip>
        ) : null}
        <div className="relative w-44 shrink-0">
          <Search className="w-3.5 h-3.5 absolute left-2 top-[7px] text-faint" />
          <Input
            ref={searchRef}
            className="pl-7 text-[11px]"
            placeholder="搜索交易对，如 PEPE（/）"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
          />
        </div>
      </CardHeader>
      <div className="overflow-auto flex-1 min-h-0">
        <table className="w-full text-xs">
          <thead className="sticky top-0 bg-panel z-10">
            <tr className="border-b border-line text-faint text-[11px]">
              {columns.map((c) => {
                const labelSpan = (
                  <span className="inline-flex items-center gap-1 justify-end">
                    {c.key === sortKey ? (sortDesc ? <ArrowDownWideNarrow className="w-3 h-3" /> : <ArrowUpNarrowWide className="w-3 h-3" />) : null}
                    {c.label}
                  </span>
                );
                return (
                  <th
                    key={c.label}
                    onClick={() => onSort(c.key)}
                    className={cn(
                      "px-2 py-1.5 text-right font-semibold uppercase tracking-wider whitespace-nowrap",
                      c.key ? "cursor-pointer hover:text-body select-none" : "",
                      (c.key === null && c.label === "币种") ? "text-left" : ""
                    )}
                  >
                    {c.title ? (
                      <Tooltip placement="bottom" label={c.title}>{labelSpan}</Tooltip>
                    ) : (
                      labelSpan
                    )}
                  </th>
                );
              })}
            </tr>
          </thead>
          <tbody>
            {rows.map((s) => {
              const triggered = isTriggered(s);
              return (
                <tr
                  key={s.symbol}
                  onClick={() => select(s.symbol)}
                  className={cn(
                    "border-b border-line cursor-pointer hover:bg-panel2",
                    s.symbol === selected ? "bg-panel2 border-l-2 border-l-accent" : "border-l-2 border-l-transparent",
                    triggered && !s.hasPosition ? "bg-accent/5" : ""
                  )}
                >
                  <td className="px-2 py-1 font-semibold whitespace-nowrap">
                    {fmtSymbol(s.symbol)}
                    {s.hasPosition ? <Badge tone="info" className="ml-2">持仓</Badge> : null}
                    {s.inCooldown ? (
                      <Badge tone="warn" className="ml-1.5">{cooldownText(s.cooldownRemainSec)}</Badge>
                    ) : null}
                    {triggered && s.signalType ? (
                      <Badge tone={s.change1mPct >= 0 ? "up" : "down"} className="ml-1.5">{s.signalType}</Badge>
                    ) : null}
                  </td>
                  <td className="px-2 py-1 text-right tabular-nums">{fmtPriceTick(s.price, s.tickSize)}</td>
                  <td className="px-2 py-1 text-right">
                    {(() => {
                      const hist = frozen ? undefined : priceHistory[s.symbol];
                      if (!hist || hist.length < 2) return <span className="text-faint">—</span>;
                      const upTrend = hist[hist.length - 1] >= hist[0];
                      return (
                        <Tooltip placement="bottom" label={"最近 " + hist.length + " 格价格（约 " + Math.round(hist.length / 2) + " 秒）"}>
                          <Sparkline data={hist} width={56} height={16} color={upTrend ? sparkUp : sparkDown} />
                        </Tooltip>
                      );
                    })()}
                  </td>
                  {uniqueWindows.map((w) => (
                    <td key={w} className="px-2 py-1 text-right tabular-nums">{pctCell(changeFor(s, w))}</td>
                  ))}
                  {/* 24h 已并入 changes 的 86400 窗口（见上方 uniqueWindows.map 单元格），此处不再单独成列。 */}
                  <td className="px-2 py-1 text-right tabular-nums text-body">{s.volatilityPct.toFixed(2)}%</td>
                  <td className={cn("px-2 py-1 text-right tabular-nums", thr && s.volumeRatio >= thr.volumeSurgeRatio ? "text-accent font-semibold" : "text-body")}>
                    {s.volumeRatio.toFixed(2)}x
                  </td>
                  <td className={cn("px-2 py-1 text-right tabular-nums", thr && s.spreadPct >= thr.spreadExpandPct ? "text-danger font-semibold" : "text-muted")}>
                    {s.spreadPct.toFixed(2)}%
                  </td>
                  <td className="px-2 py-1 text-right tabular-nums text-body">{fmtVol(s.quoteVolume24h)}</td>
                  <td className="px-2 py-1 text-right whitespace-nowrap">
                    <Button
                      size="xs"
                      variant="secondary"
                      disabled={!universe || universe !== cfgQ.data?.market.universe || s.exitOnly || s.hasPosition || manualMut.isPending || !(maxOrderUsdt > 0)}
                      onClick={(e) => {
                        e.stopPropagation();
                        setErrMsg("");
                        if (universe) setPending({ symbol: s.symbol, universe, side: "LONG", usdt: maxOrderUsdt });
                      }}
                    >
                      {s.exitOnly ? "仅退出" : "手动做多"}
                    </Button>
                  </td>
                </tr>
              );
            })}
            {rows.length === 0 ? (
              <tr>
                <td colSpan={columns.length} className="px-2 py-6 text-center text-faint">
                  等待行情接入…（检查后端状态与 WS 连接）
                </td>
              </tr>
            ) : null}
          </tbody>
        </table>
      </div>
      <ConfirmDialog
        open={pending !== null && pending.universe === universe}
        title="手动做多确认"
        description={
          <>
            将对 <b className="text-primary">{pending ? pending.universe + " · " + fmtSymbol(pending.symbol) : ""}</b> 以单笔金额{" "}
            <b className="text-primary">{pending?.usdt.toLocaleString("en-US")} USDT</b>{" "}
            手动做多。若实盘通道已启用，这会真实下单。确认执行？
          </>
        }
        confirmText="确认做多"
        danger
        loading={manualMut.isPending}
        onClose={() => setPending(null)}
        onConfirm={() => {
          if (pending && pending.universe === universe) manualMut.mutate(pending);
          setPending(null);
        }}
      />
    </Card>
  );
}
