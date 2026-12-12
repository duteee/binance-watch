import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { CircleAlert } from "lucide-react";
import { cn } from "../lib/utils";

// 表达式速查表数据：与后端 internal/strategyx/expr.go 的函数注册表保持一致（标量版 + S 序列版）。
// 新增表达式函数时同步更新这里与后端注册。
const LOOKUP_SECTIONS: { title: string; rows: [string, string][] }[] = [
  {
    title: "变量（当前 K 线）",
    rows: [
      ["idx / i", "当前 bar 下标（取历史值用，配合序列索引）"],
      ["open / high / low / close / volume", "当前根的开/高/低/收/成交量"],
      ["prevClose", "前一根收盘价"],
      ["spreadPct / quoteVolume24h / change24hPct", "仅实盘快照变量（回测中无值，条件恒假）"],
    ],
  },
  {
    title: "指标函数（标量版，取当前根值）",
    rows: [
      ["ma(n) / sma(n)", "简单均线，如 ma(10)"],
      ["ema(n)", "指数均线"],
      ["rsi(n)", "RSI，如 rsi(14)"],
      ["atr(n)", "平均真实波幅，如 atr(14)"],
      ["macdDif(f,s,sig) / macdDea / macdHist", "MACD 三线，默认 (12,26,9)"],
      ["kdjK(n) / kdjD / kdjJ", "KDJ 三线，如 kdjK(9)"],
      ["bollUpper(n,mult) / bollMid / bollLower", "布林带，如 bollMid(20,2)"],
      ["changePct(w)", "近 w 根涨跌幅 %，如 changePct(1)"],
      ["highest(w) / lowest(w)", "近 w 根最高 / 最低价"],
      ["volatility(w)", "近 w 根区间波动率 %"],
      ["volumeRatio(w)", "量比（当前量 / 窗口均量），如 volumeRatio(60)"],
      ["volMA(n)", "成交量均线（参数省略默认 20）"],
    ],
  },
  {
    title: "序列函数（名 + S 后缀，返回整列）",
    rows: [
      ["maS(n) / emaS(n) / rsiS(n) …", "所有指标的序列版，供 crossUp 与 [idx] 索引"],
      ["maS(10)[idx-1]", "取历史值：前一根的 MA10"],
      ["volumeS() / volMAS(n)", "成交量序列 / 量均线序列"],
      ["smaOnS(序列,n) / emaOnS(序列,n)", "对序列再算均线，如 emaOnS(atrS(14), 5)"],
    ],
  },
  {
    title: "交叉与嵌套",
    rows: [
      ["crossUp(aS, bS) / crossDown(aS, bS)", "序列在当前根上穿 / 下穿另一序列（吃序列）"],
      ["smaOn(序列,n) / emaOn(序列,n)", "嵌套均线的标量版（当前根值）"],
    ],
  },
  {
    title: "运算符",
    rows: [
      ["&&  ||  !", "与 / 或 / 非"],
      [">  >=  <  <=  ==  !=", "比较"],
      ["+  -  *  /  %", "算术（如 ma(5)-ma(10) > 0.3*atr(14))"],
    ],
  },
];

const LOOKUP_EXAMPLES: [string, string][] = [
  ["金叉开多", "crossUp(maS(5), maS(20))"],
  ["量价齐升", "changePct(1) >= 3 && volumeRatio(60) > 2"],
  ["MA10 连续 3 根降低", "idx >= 12 && maS(10)[idx] < maS(10)[idx-1] && maS(10)[idx-1] < maS(10)[idx-2] && maS(10)[idx-2] < maS(10)[idx-3]"],
  ["跌破均线离场", "close < ma(20)"],
];

const LOOKUP_NOTES = [
  "表达式必须返回 bool（比较 / crossUp 的结果）。",
  "指标预热期为 NaN，比较恒为假；序列索引需保证 idx-n ≥ 0 且 ≥ 周期-1。",
  "crossUp/crossDown 吃序列（maS），普通比较用标量（ma）。",
];

const SHEET_WIDTH = 400;

interface SheetPos { top: number; left: number; }

/**
 * 表达式速查提示：感叹号图标，hover / 键盘聚焦时弹出 lookup sheet。
 * 编辑区是滚动容器，普通绝对定位会被裁剪，故用 portal + fixed 定位，
 * 并在打开时按视口边缘翻转/夹紧，滚动或缩放时关闭避免与图标脱位。
 */
function ExprLookupHint() {
  const btnRef = useRef<HTMLButtonElement>(null);
  const sheetRef = useRef<HTMLDivElement>(null);
  const openTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const [open, setOpen] = useState(false);
  const [pos, setPos] = useState<SheetPos>({ top: 0, left: 0 });

  const place = () => {
    const btn = btnRef.current;
    if (!btn) return;
    const r = btn.getBoundingClientRect();
    const vw = window.innerWidth;
    const left = Math.max(8, Math.min(r.right - SHEET_WIDTH, vw - SHEET_WIDTH - 8));
    setPos({ top: r.bottom, left });
  };

  const openNow = () => {
    if (openTimer.current) { clearTimeout(openTimer.current); openTimer.current = null; }
    place();
    setOpen(true);
  };
  const scheduleOpen = () => {
    if (openTimer.current) return;
    openTimer.current = setTimeout(openNow, 150);
  };
  const close = () => {
    if (openTimer.current) { clearTimeout(openTimer.current); openTimer.current = null; }
    setOpen(false);
  };
  useEffect(() => () => {
    if (openTimer.current) clearTimeout(openTimer.current);
  }, []);

  // 打开后按实际高度翻转：下方空间不足时改到图标上方；同时夹紧左右边缘。
  useLayoutEffect(() => {
    if (!open) return;
    const sheet = sheetRef.current;
    const btn = btnRef.current;
    if (!sheet || !btn) return;
    const r = btn.getBoundingClientRect();
    const sr = sheet.getBoundingClientRect();
    let top = pos.top;
    let left = pos.left;
    if (sr.bottom > window.innerHeight - 8 && r.top - sr.height - 6 >= 8) {
      top = r.top - sr.height - 6;
    }
    if (sr.right > window.innerWidth - 8) left = Math.max(8, window.innerWidth - sr.width - 8);
    if (sr.left < 8) left = 8;
    if (top !== pos.top || left !== pos.left) setPos({ top, left });
  }, [open, pos.top, pos.left]);

  // 滚动（抽屉滚动区）/ 缩放时图标位置失效，直接关闭。
  useEffectOnOpen(open, close);

  return (
    <span
      className="inline-flex shrink-0"
      onMouseEnter={scheduleOpen}
      onMouseLeave={close}
      onFocus={openNow}
      onBlur={(e) => { if (!e.currentTarget.contains(e.relatedTarget as Node | null)) close(); }}
    >
      <button
        ref={btnRef}
        type="button"
        tabIndex={0}
        aria-label="表达式速查"
        title="表达式速查"
        className="inline-flex h-5 w-5 items-center justify-center text-faint hover:text-accent focus-visible:text-accent outline-none cursor-help"
        onClick={(e) => e.preventDefault()}
        onKeyDown={(e) => { if (e.key === "Escape") close(); }}
      >
        <CircleAlert className="w-3.5 h-3.5" />
      </button>
      {open ? createPortal(
        <div
          ref={sheetRef}
          className="fixed z-[80]"
          style={{ top: pos.top, left: pos.left, width: SHEET_WIDTH }}
          role="tooltip"
          onMouseEnter={openNow}
          onMouseLeave={close}
        >
          {/* pt-1.5 为透明桥接区：鼠标从图标移入速查表时不脱离 hover */}
          <div className="pt-1.5">
            <div className="max-h-[70vh] overflow-auto border border-line2 bg-raised shadow-2xl px-3 py-2.5">
              <div className="text-[11px] font-bold text-body mb-2">表达式速查 <span className="text-faint font-normal">（与后端 expr 引擎注册表一致）</span></div>
              <div className="space-y-2.5">
                {LOOKUP_SECTIONS.map((sec) => (
                  <div key={sec.title}>
                    <div className="text-[10px] font-semibold tracking-wider text-accent mb-1">{sec.title}</div>
                    <div className="space-y-0.5">
                      {sec.rows.map(([term, desc]) => (
                        <div key={term} className="flex gap-2 text-[11px] leading-relaxed">
                          <span className="font-mono text-body shrink-0">{term}</span>
                          <span className="text-faint">{desc}</span>
                        </div>
                      ))}
                    </div>
                  </div>
                ))}
                <div>
                  <div className="text-[10px] font-semibold tracking-wider text-accent mb-1">示例</div>
                  <div className="space-y-0.5">
                    {LOOKUP_EXAMPLES.map(([label, expr]) => (
                      <div key={label} className="text-[11px] leading-relaxed">
                        <span className="text-faint">{label}：</span>
                        <span className="font-mono text-body break-all">{expr}</span>
                      </div>
                    ))}
                  </div>
                </div>
                <div className="border-t border-line pt-1.5 space-y-0.5">
                  {LOOKUP_NOTES.map((n) => (
                    <div key={n} className="text-[10px] text-faint leading-relaxed">· {n}</div>
                  ))}
                </div>
              </div>
            </div>
          </div>
        </div>,
        document.body,
      ) : null}
    </span>
  );
}

// 打开期间监听滚动/缩放并关闭（经 ref 读取最新 close，避免重渲染反复解绑绑定）。
function useEffectOnOpen(open: boolean, close: () => void) {
  const closeRef = useRef(close);
  closeRef.current = close;
  useLayoutEffect(() => {
    if (!open) return;
    const onScrollOrResize = () => closeRef.current();
    window.addEventListener("resize", onScrollOrResize);
    window.addEventListener("scroll", onScrollOrResize, true);
    return () => {
      window.removeEventListener("resize", onScrollOrResize);
      window.removeEventListener("scroll", onScrollOrResize, true);
    };
  }, [open]);
}

/**
 * 表达式输入框：文本域 + 右侧速查图标（覆盖全部表达式输入点，保持外观一致）。
 */
export function ExprInput({
  value, onChange, placeholder, className, ariaLabel,
}: {
  value: string;
  onChange: (v: string) => void;
  placeholder?: string;
  className?: string;
  ariaLabel?: string;
}) {
  return (
    <div className="flex items-start gap-1">
      <textarea
        aria-label={ariaLabel}
        className={cn("flex-1 min-w-0 bg-input border border-line text-[11px] p-1.5 font-mono text-body", className)}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder={placeholder}
      />
      <ExprLookupHint />
    </div>
  );
}
