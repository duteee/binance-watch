import { useEffect, useRef } from "react";
import { useQuery } from "@tanstack/react-query";
import { createChart, type IChartApi, type ISeriesApi, type UTCTimestamp } from "lightweight-charts";
import { api, fmtPct, fmtPrice } from "../lib/api";
import { useStore } from "../lib/store";
import { Badge } from "./ui/badge";
import { Card, CardHeader, CardTitle } from "./ui/card";

export default function ChartPanel() {
  const selected = useStore((s) => s.selected);
  const snap = useStore((s) => s.symbols.find((x) => x.symbol === s.selected));
  const hostRef = useRef<HTMLDivElement>(null);
  const chartRef = useRef<IChartApi | null>(null);
  const candleRef = useRef<ISeriesApi<"Candlestick"> | null>(null);
  const volRef = useRef<ISeriesApi<"Histogram"> | null>(null);

  const candlesQ = useQuery({
    queryKey: ["candles", selected],
    queryFn: () => api.candles(selected, 90),
    refetchInterval: 2000
  });

  useEffect(() => {
    const el = hostRef.current;
    if (!el) return;
    const chart = createChart(el, {
      width: el.clientWidth,
      height: el.clientHeight || 230,
      layout: {
        background: { color: "transparent" },
        textColor: "#5e6673",
        fontSize: 11
      },
      grid: {
        vertLines: { color: "#1c2129" },
        horzLines: { color: "#1c2129" }
      },
      timeScale: { timeVisible: true, secondsVisible: false },
      rightPriceScale: { borderColor: "#21262e" }
    });
    const candles = chart.addCandlestickSeries({
      upColor: "#0ecb81",
      downColor: "#f6465d",
      borderVisible: false,
      wickUpColor: "#0ecb81",
      wickDownColor: "#f6465d"
    });
    const vols = chart.addHistogramSeries({
      priceFormat: { type: "volume" },
      priceScaleId: "",
      color: "#2b3139"
    });
    chart.priceScale("").applyOptions({ scaleMargins: { top: 0.82, bottom: 0 } });
    chartRef.current = chart;
    candleRef.current = candles;
    volRef.current = vols;

    const ro = new ResizeObserver(() => {
      if (hostRef.current && chartRef.current) {
        chartRef.current.resize(hostRef.current.clientWidth, hostRef.current.clientHeight || 230);
      }
    });
    ro.observe(el);
    return () => {
      ro.disconnect();
      chart.remove();
      chartRef.current = null;
      candleRef.current = null;
      volRef.current = null;
    };
  }, []);

  useEffect(() => {
    const data = candlesQ.data;
    if (!data || !candleRef.current || !volRef.current) return;
    const mapped = data.map((c) => ({
      time: c.ts as UTCTimestamp,
      open: c.open,
      high: c.high,
      low: c.low,
      close: c.close
    }));
    const vmap = data.map((c) => ({
      time: c.ts as UTCTimestamp,
      value: c.volume,
      color: c.close >= c.open ? "rgba(14,203,129,0.4]" : "rgba(246,70,93,0.4]"
    }));
    candleRef.current.setData(mapped);
    volRef.current.setData(vmap);
    if (mapped.length > 0) {
      chartRef.current?.timeScale().scrollToRealTime();
    }
  }, [candlesQ.data, selected]);

  return (
    <Card className="shrink-0">
      <CardHeader>
        <div className="flex items-center gap-2">
          <CardTitle>{selected.replace("USDT", "/USDT")} · 1m</CardTitle>
          {snap ? (
            <>
              <span className="text-sm font-semibold tabular-nums">{fmtPrice(snap.price)}</span>
              <Badge tone={snap.change1mPct >= 0 ? "up" : "down"}>{fmtPct(snap.change1mPct)} 1m</Badge>
              <span className="text-[11px] text-slate-500">量比 {snap.volumeRatio.toFixed(2)}x · 价差 {snap.spreadPct.toFixed(2)}%</span>
            </>
          ) : (
            <span className="text-[11px] text-slate-500">在左侧点击币种切换图表</span>
          )}
        </div>
        <span className="text-[11px] text-slate-500">{candlesQ.isFetching ? "刷新中…" : "1分钟 K 线 · 窗口聚合"}</span>
      </CardHeader>
      <div ref={hostRef} className="h-[230px] w-full" />
    </Card>
  );
}
