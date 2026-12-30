import type {
  IChartApi, IPrimitivePaneRenderer, IPrimitivePaneView, ISeriesApi, ISeriesPrimitive,
  Time, UTCTimestamp
} from "lightweight-charts";
import type { TradePoint } from "./chartData";
import { chartColors, useThemeStore } from "./theme.ts";

export function tradePins(
  chart: IChartApi, series: ISeriesApi<"Candlestick">, points: TradePoint[], focused: boolean
): ISeriesPrimitive<Time> {
  const scale = chart.timeScale();
  const w = focused ? 52 : 17, h = focused ? 20 : 16, gap = focused ? 11 : 9;
  // The owning effect replaces the primitive when candles, fills or the theme change.
  const pins = points.flatMap(p => {
    if (![p.time, p.price, p.high, p.low].every(Number.isFinite) || p.price <= 0) return [];
    const index = scale.timeToIndex(p.time as UTCTimestamp, false);
    return index === null ? [] : [{ ...p, index }];
  }).reverse();
  const colors = chartColors();
  const ink = useThemeStore.getState().theme === "light" ? "#fff" : "#0b0e11";
  const renderer: IPrimitivePaneRenderer = {
    draw(target) {
      target.useMediaCoordinateSpace(({ context: ctx, mediaSize: { width, height } }) => {
        if (!pins.length || width < 1 || height < 1) return;
        ctx.save();
        ctx.beginPath();
        ctx.rect(0, 0, width, height);
        ctx.clip();
        ctx.font = `700 ${focused ? 11.5 : 10.5}px Inter, "Microsoft YaHei", sans-serif`;
        ctx.textAlign = "center";
        ctx.textBaseline = "middle";
        const visible = pins.flatMap(p => {
          const x = scale.timeToCoordinate(p.time as UTCTimestamp);
          if (x === null || !Number.isFinite(x) || x < 0 || x >= width) return [];
          const y = series.priceToCoordinate(p.price);
          return y === null || !Number.isFinite(y) || y < 0 || y >= height ? [] : [{ p, x, y }];
        });

        if (focused && visible.length === 2) {
          const [a, b] = visible;
          ctx.beginPath();
          ctx.moveTo(a.x, a.y);
          ctx.lineTo(b.x, b.y);
          ctx.setLineDash([4, 3]);
          ctx.lineWidth = 1.4;
          ctx.strokeStyle = colors.accent;
          ctx.stroke();
          ctx.setLineDash([]);
        }

        // 同侧密集时为最近一笔保留标签，较早的只画锚点。买卖分开避让。
        const lastBadge = { B: Infinity, S: Infinity }, lastDot = { ...lastBadge };
        for (const { p, x, y } of visible) {
          const buy = p.side === "B", color = buy ? colors.up : colors.down;
          if (lastDot[p.side] - x < 4) continue;
          lastDot[p.side] = x;
          const left = Math.max(2, Math.min(width - w - 2, Math.round(x - w / 2)));
          let labeled = false;
          if (width >= w + 4 && lastBadge[p.side] - left >= w + 3) {
            // 标签横跨数根 K 线时，避开整个覆盖范围的影线，圆点始终指向成交均价。
            let edge = buy ? Math.min(p.price, p.low) : Math.max(p.price, p.high);
            const start = scale.coordinateToLogical(left - 1) ?? p.index;
            const end = scale.coordinateToLogical(left + w + 1) ?? p.index;
            for (let i = Math.max(0, start); i <= end; i++) {
              const bar = series.dataByIndex(i);
              if (bar && "high" in bar) edge = buy ? Math.min(edge, bar.low) : Math.max(edge, bar.high);
            }
            const wick = series.priceToCoordinate(edge);
            const top = wick === null ? NaN : Math.round(wick + (buy ? gap : -gap - h));
            if (top >= 2 && top + h <= height - 2) {
              lastBadge[p.side] = left;
              labeled = true;
              const tipX = Math.max(left + 6, Math.min(left + w - 6, x));
              const base = buy ? top : top + h, tipY = base + (buy ? -4 : 4);
              ctx.strokeStyle = color;
              ctx.lineWidth = 1;
              ctx.beginPath();
              ctx.moveTo(x, y);
              ctx.lineTo(tipX, tipY);
              ctx.stroke();
              ctx.fillStyle = color;
              ctx.beginPath();
              ctx.roundRect(left, top, w, h, 4);
              ctx.moveTo(tipX - 3, base);
              ctx.lineTo(tipX, tipY);
              ctx.lineTo(tipX + 3, base);
              ctx.fill();
              const leg = p.leg === "entry" ? (buy ? "开多" : "开空") : (buy ? "平空" : "平多");
              ctx.fillStyle = ink;
              ctx.fillText(focused ? `${p.side}  ${leg}` : p.side, left + w / 2, top + h / 2 + 0.5);
            }
          }
          ctx.beginPath();
          ctx.arc(x, y, focused ? 3.6 : labeled ? 2.7 : 1.8, 0, Math.PI * 2);
          ctx.fillStyle = color;
          ctx.fill();
          ctx.strokeStyle = ink;
          ctx.lineWidth = focused ? 1.6 : 1;
          ctx.stroke();
        }
        ctx.restore();
      });
    }
  };
  const views: IPrimitivePaneView[] = [{ zOrder: () => "top", renderer: () => renderer }];
  return {
    paneViews: () => views,
    autoscaleInfo(from, to) {
      let minValue = Infinity, maxValue = -Infinity, above = 0, below = 0;
      const pad = Math.min(h + gap + 4, chart.paneSize().height * 0.3);
      for (const p of pins) {
        if (p.index < from || p.index > to) continue;
        minValue = Math.min(minValue, p.price);
        maxValue = Math.max(maxValue, p.price);
        if (p.side === "B") below = pad;
        else above = pad;
      }
      return minValue > maxValue ? null : { priceRange: { minValue, maxValue }, margins: { above, below } };
    }
  };
}
