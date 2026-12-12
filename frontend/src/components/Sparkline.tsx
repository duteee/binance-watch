// 迷你走势图（火花线）：把最近的价格/净值序列归一化画成折线，<2 个有效点不渲染。
// 颜色由调用方按涨跌方向传入；悬停说明由调用方用 Tooltip 包裹提供。

export default function Sparkline({
  data,
  width = 56,
  height = 16,
  color
}: {
  data: number[];
  width?: number;
  height?: number;
  color: string;
}) {
  const pts = data.filter((v) => isFinite(v));
  if (pts.length < 2) return null;
  // 全程平直时折线退化为一条横线、与进度条混淆，不渲染（调用方槽位留空即可）。
  if (Math.max(...pts) === Math.min(...pts)) return null;
  const min = Math.min(...pts);
  const max = Math.max(...pts);
  const range = max - min;
  const padY = 1.5;
  const coords = pts.map((v, i) => {
    const x = pts.length === 1 ? width / 2 : (i / (pts.length - 1)) * (width - 2) + 1;
    const y = range === 0 ? height / 2 : height - padY - ((v - min) / range) * (height - padY * 2);
    return `${x.toFixed(1)},${y.toFixed(1)}`;
  });
  const lastY = range === 0 ? height / 2 : height - padY - ((pts[pts.length - 1] - min) / range) * (height - padY * 2);
  return (
    <svg width={width} height={height} viewBox={`0 0 ${width} ${height}`} className="shrink-0" aria-hidden="true">
      <polyline points={coords.join(" ")} fill="none" stroke={color} strokeWidth="1.2" strokeLinejoin="round" strokeLinecap="round" />
      <circle cx={width - 1} cy={lastY} r="1.4" fill={color} />
    </svg>
  );
}
