import { useEffect, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Crosshair, Palette, ShieldAlert, SlidersHorizontal, X } from "lucide-react";
import { api } from "../lib/api";
import { clientLog } from "../lib/logger";
import type { AppConfig } from "../lib/types";
import { Button } from "./ui/button";
import { Input, Label } from "./ui/input";
import { Switch } from "./ui/switch";
import { ThemeSettingsPanel } from "./ThemeSettings";
import { cn } from "../lib/utils";

function parseList(s: string): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const part of s.split(/[\s,，;|]+/)) {
    const v = part.trim().toUpperCase();
    if (v && !seen.has(v)) {
      seen.add(v);
      out.push(v);
    }
  }
  return out;
}

function num(v: string): number {
  const n = parseFloat(v);
  return isNaN(n) ? 0 : n;
}

// 保存前校验：必填阈值必须为正、计数为整数下限、区间下限<上限；空输入在草稿中为 0，会在此被拦下而非静默保存。
function validateConfig(d: AppConfig): string[] {
  const errs: string[] = [];
  const r = d.risk;
  const m = d.market;
  const sc = d.scanner;
  if (!(r.maxOrderUsdt > 0)) errs.push("单笔下单金额必须 > 0（清空输入视为未填）");
  if (!(r.maxOpenPositions >= 1)) errs.push("最大同时持仓必须 ≥ 1");
  if (!(r.dailyLossLimitUsdt >= 0)) errs.push("当日亏损熔断不能为负");
  if ((r.dailyLossLimitPct ?? 0) < 0 || (r.dailyLossLimitPct ?? 0) > 100) errs.push("当日回撤比例熔断须在 0~100% 之间");
  if ((r.maxSpreadPct ?? 0) < 0) errs.push("异常价差上限不能为负");
  if ([r.maxGrossPct??0,r.maxDrawdownPct??0].some(x=>!(x>=0&&x<=100))) errs.push("总敞口和回撤上限须在 0 至 100% 之间");
  if (d.execution.orderType === "LIMIT_IOC" && !(Number(d.execution.maxSlippageBps) > 0)) errs.push("限价 IOC 必须明确填写正的滑点基点");
  if ((d.execution.maxSlippageBps ?? 0) < 0 || (d.execution.maxSlippageBps ?? 0) > 1000) errs.push("滑点上限须在 0~1000 bps");
  if (!(r.takeProfitPct >= 0)) errs.push("止盈不能为负（0 = 关闭）");
  if (!(r.stopLossPct >= 0)) errs.push("止损不能为负（0 = 关闭）");
  if (!(r.trailingStopPct >= 0)) errs.push("移动止损不能为负（0 = 关闭）");
  if (!(r.capitalUsdt > 0)) errs.push("初始资金必须 > 0");
  if (sc && (sc.volumeSurgeWindowMin ?? 60) < 1) errs.push("量比统计窗口必须 ≥ 1 分钟");
  if (sc && ((sc.alertChange1mPct ?? 0) < 0 || (sc.alertDrop5mPct ?? 0) < 0 || (sc.alertVolumeRatio ?? 0) < 0 || (sc.alertSpreadPct ?? 0) < 0)) {
    errs.push("雷达高亮阈值不能为负");
  }
  if (!(m.minQuoteVolume24h >= 0) || !(m.maxQuoteVolume24h >= 0)) errs.push("24h 成交额上下限不能为负");
  if (m.minQuoteVolume24h > 0 && m.maxQuoteVolume24h > 0 && m.minQuoteVolume24h >= m.maxQuoteVolume24h) {
    errs.push("24h 成交额下限必须小于上限");
  }
  if (!(m.maxSymbols >= 0)) errs.push("最大监控币种数不能为负");
  return errs;
}

// 设置中心：单一居中窗口，左侧分类导航——风控与执行 / 行情池 / 显示与扫描 / 界面外观（实盘策略统一归策略库管理）。
type Cat = "risk" | "market" | "display" | "appearance";

const CATS: { key: Cat; label: string; desc: string; icon: React.ReactNode }[] = [
  { key: "risk", label: "风控与执行", desc: "资金与止盈止损", icon: <ShieldAlert className="w-4 h-4" /> },
  { key: "market", label: "行情池", desc: "监控币种过滤", icon: <Crosshair className="w-4 h-4" /> },
  { key: "display", label: "显示与扫描", desc: "窗口与雷达高亮", icon: <SlidersHorizontal className="w-4 h-4" /> },
  { key: "appearance", label: "界面外观", desc: "主题与缩放", icon: <Palette className="w-4 h-4" /> },
];

export default function StrategyDrawer({
  open, onClose,
}: {
  open: boolean;
  onClose: () => void;
}) {
  const qc = useQueryClient();
  const cfgQ = useQuery({ queryKey: ["config"], queryFn: api.config, enabled: open });
  const [draft, setDraft] = useState<AppConfig | null>(null);
  const [errMsg, setErrMsg] = useState("");
  const [exText, setExText] = useState("");
  const [inText, setInText] = useState("");
  const [winText, setWinText] = useState("");
  const [cat, setCat] = useState<Cat>("risk");

  // 只在抽屉打开瞬间初始化草稿一次：共享的 ["config"] 查询由页头每 5s 轮询刷新，
  // 若随 data 变化反复初始化，用户刚输入的窗口/阈值会被重置回服务器值（改了没生效的元凶）。
  const initedRef = useRef(false);
  useEffect(() => {
    if (!open) {
      initedRef.current = false;
      return;
    }
    if (!initedRef.current && cfgQ.data) {
      initedRef.current = true;
      setDraft(JSON.parse(JSON.stringify(cfgQ.data)) as AppConfig);
      setErrMsg("");
      setExText((cfgQ.data.market.excludeSymbols ?? []).join(", "));
      setInText((cfgQ.data.market.includeSymbols ?? []).join(", "));
      setWinText((cfgQ.data.scanner?.changeWindowsSec ?? [60, 300, 900]).join(", "));
    }
  }, [open, cfgQ.data]);

  const saveMut = useMutation({
    mutationFn: (cfg: AppConfig) => api.putConfig(cfg),
    onSuccess: () => {
      clientLog("INFO", "config", "策略/风控配置已保存并热更新");
      qc.invalidateQueries({ queryKey: ["config"] });
      onClose();
    },
    onError: (e) => setErrMsg(e instanceof Error ? e.message : String(e))
  });

  if (!open) return null;
  const d = draft;
  // 扫描器窗口文本解析与校验（秒，10~86400，上限 12 个；后端归一化升序去重）。
  const parsedWindows = winText.split(/[\s,，;|]+/).filter(Boolean).map((x) => parseInt(x, 10));
  const winErr =
    parsedWindows.length === 0 || parsedWindows.some((x) => !isFinite(x))
      ? "涨跌幅窗口不能为空且必须为整数秒"
      : parsedWindows.some((x) => x < 10 || x > 86400)
        ? "涨跌幅窗口每项须在 10~86400 秒之间（最长 24h）"
        : parsedWindows.length > 12
          ? "涨跌幅窗口最多 12 个"
          : "";
  const volWinErr =
    d?.scanner?.volatilityWindowSec != null &&
    (d.scanner.volatilityWindowSec < 10 || d.scanner.volatilityWindowSec > 86400)
      ? "波动率窗口须在 10~86400 秒之间（最长 24h）"
      : "";
  const validationErrors = d
    ? [...validateConfig(d), ...(winErr ? [winErr] : []), ...(volWinErr ? [volWinErr] : [])]
    : [];
  const rrRatio = d && d.risk.stopLossPct > 0 ? d.risk.takeProfitPct / d.risk.stopLossPct : 0;
  const backendTooOld = !!cfgQ.data && !cfgQ.data.scanner;

  const setR = (patch: Partial<AppConfig["risk"]>) =>
    setDraft((cur) => (cur ? { ...cur, risk: { ...cur.risk, ...patch } } : cur));
  const setE = (patch: Partial<AppConfig["execution"]>) =>
    setDraft((cur) => (cur ? { ...cur, execution: { ...cur.execution, ...patch } } : cur));
  const setM = (patch: Partial<AppConfig["market"]>) =>
    setDraft((cur) => (cur ? { ...cur, market: { ...cur.market, ...patch } } : cur));
  const setScanner = (patch: Partial<NonNullable<AppConfig["scanner"]>>) =>
    setDraft((cur) =>
      cur
        ? {
            ...cur,
            scanner: {
              changeWindowsSec: cur.scanner?.changeWindowsSec ?? [60, 300, 900],
              volatilityWindowSec: cur.scanner?.volatilityWindowSec ?? 900,
              volumeSurgeWindowMin: cur.scanner?.volumeSurgeWindowMin ?? 60,
              alertChange1mPct: cur.scanner?.alertChange1mPct ?? 3,
              alertDrop5mPct: cur.scanner?.alertDrop5mPct ?? 4,
              alertVolumeRatio: cur.scanner?.alertVolumeRatio ?? 5,
              alertSpreadPct: cur.scanner?.alertSpreadPct ?? 1.5,
              ...patch,
            },
          }
        : cur
    );

  const activeCat = CATS.find((c) => c.key === cat) ?? CATS[0];

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center p-4">
      <div className="absolute inset-0 bg-black/60" onClick={onClose} />
      <aside className="relative w-[1040px] max-w-[96vw] h-[92vh] bg-panel border border-line flex shadow-2xl">
        {/* 左侧分类导航 */}
        <nav className="w-44 shrink-0 border-r border-line flex flex-col bg-input/40">
          <div className="px-4 h-12 border-b border-line flex items-center shrink-0">
            <span className="font-bold text-[11px] tracking-[0.14em] uppercase">设置</span>
          </div>
          <div className="p-2 space-y-1">
            {CATS.map((c) => (
              <button key={c.key} type="button" onClick={() => setCat(c.key)}
                className={cn(
                  "w-full text-left px-2.5 py-2 border cursor-pointer transition-colors",
                  cat === c.key ? "border-accent bg-panel2 text-body" : "border-transparent text-muted hover:bg-panel2 hover:text-body"
                )}>
                <span className="flex items-center gap-2 text-[12px] font-semibold">
                  <span className={cat === c.key ? "text-accent" : "text-faint"}>{c.icon}</span>
                  {c.label}
                </span>
                <span className="block text-[10px] text-faint mt-0.5 ml-6">{c.desc}</span>
              </button>
            ))}
          </div>
          <div className="mt-auto p-3 text-[10px] text-faint leading-relaxed border-t border-line">
            配置类修改点「保存并热更新」后立即生效；界面外观即时生效并保存在本浏览器。
          </div>
        </nav>

        {/* 右侧分类内容 */}
        <div className="flex-1 min-w-0 flex flex-col min-h-0">
          <div className="flex items-center justify-between px-4 h-12 border-b border-line shrink-0 gap-3">
            <div className="leading-tight min-w-0">
              <div className="font-bold text-[11px] tracking-[0.14em] uppercase truncate">{activeCat.label}</div>
              <div className="text-[10px] text-faint">
                {cat === "appearance" ? "主题 / 强调色 / 配色 / 缩放，即时生效" : "保存后热更新生效，无需重启后端"}
              </div>
            </div>
            <Button variant="ghost" size="icon" onClick={onClose} className="shrink-0">
              <X className="w-4 h-4" />
            </Button>
          </div>

          {cat === "appearance" ? (
            <div className="flex-1 overflow-auto min-h-0 px-5 py-4">
              <ThemeSettingsPanel />
            </div>
          ) : !d ? (
            <div className="p-4 text-xs text-muted">{cfgQ.isLoading ? "加载配置中…" : "配置加载失败"}</div>
          ) : (
            <>
              <div className="flex-1 overflow-auto min-h-0 px-5 py-4 space-y-5">
                {cat === "risk" ? (
                  <Section title="风控与执行">
                    <NumRow label="单笔名义额上限 (USDT)" value={d.risk.maxOrderUsdt} onChange={(v) => setR({ maxOrderUsdt: v })} step="100" />
                    <NumRow label="最大同时持仓 (个)" value={d.risk.maxOpenPositions} onChange={(v) => setR({ maxOpenPositions: Math.round(v) })} step="1" />
                    <NumRow label="组合总敞口上限 (%)" value={d.risk.maxGrossPct ?? 0} onChange={v=>setR({maxGrossPct:v})} step="1" hint="单市场下单前合计多空名义额，按权益限制，0 关闭" />
                    <NumRow label="峰值回撤停开 (%)" value={d.risk.maxDrawdownPct ?? 0} onChange={v=>setR({maxDrawdownPct:v})} step="0.5" hint="跨日保留。单市场账户平仓并暂停后才能人工重置，0 关闭" />
                    <NumRow label="当日亏损熔断 (USDT)" value={d.risk.dailyLossLimitUsdt} onChange={(v) => setR({ dailyLossLimitUsdt: v })} step="100" hint="0 = 关闭固定金额熔断" />
                    <NumRow label="日初权益亏损熔断 (%)" value={d.risk.dailyLossLimitPct ?? 0} onChange={(v) => setR({ dailyLossLimitPct: v })} step="0.5" hint="按 UTC 日初影子权益计算，金额和比例取更严格的限制" />
                    <NumRow label="异常插针价差上限 (%)" value={d.risk.maxSpreadPct ?? 0} onChange={(v) => setR({ maxSpreadPct: v })} step="0.2" hint="0 = 关闭；盘口买卖价差超限则一票否决开仓" />
                    <NumRow label="止盈 (%)" value={d.risk.takeProfitPct} onChange={(v) => setR({ takeProfitPct: v })} step="0.5" hint="仅适用于手动单，策略仓由原策略负责退出" />
                    <NumRow label="止损 (%)" value={d.risk.stopLossPct} onChange={(v) => setR({ stopLossPct: v })} step="0.5" hint="仅适用于手动单，策略仓由原策略负责退出" />
                    <NumRow label="移动止损 (%)" value={d.risk.trailingStopPct} onChange={(v) => setR({ trailingStopPct: v })} step="0.5" hint="0 = 关闭；峰值浮盈达阈值后回撤同幅度即离场" />
                    {rrRatio > 0 ? (
                      <p className="text-[10px] leading-relaxed text-faint">
                        当前盈亏比（止盈÷止损）<span className="text-body font-semibold">{rrRatio.toFixed(2)} : 1</span>
                        {rrRatio < 1 ? " — 止损幅度大于止盈幅度，胜率需高于 " + (100 / (1 + rrRatio)).toFixed(0) + "% 才不亏（未计手续费/滑点）" : ""}
                      </p>
                    ) : null}
                    <NumRow label="初始资金 (USDT)" value={d.risk.capitalUsdt} onChange={(v) => setR({ capitalUsdt: v })} step="1000" hint="仅新建账本生效，已有状态优先恢复上次余额" />
                    <Row label="订单执行方式" hint="LIMIT_IOC 按参考价±滑点上限挂 IOC 限价单防小盘滑点">
                      <select
                        className="w-[128px] h-7 bg-input border border-line text-xs px-1.5 text-body cursor-pointer"
                        value={d.execution.orderType || "MARKET"}
                        onChange={(e) => setE({ orderType: e.target.value })}
                      >
                        <option value="MARKET">市价单 MARKET</option>
                        <option value="LIMIT_IOC">滑点限价 IOC</option>
                      </select>
                    </Row>
                    {d.execution.orderType === "LIMIT_IOC" ? (
                      <NumRow label="最大滑点保护 (bps)" value={d.execution.maxSlippageBps ?? 0} onChange={(v) => setE({ maxSlippageBps: Math.round(v) })} step="10" hint="100 bps = 1%；如 50 表示最多承受 0.5% 滑点" />
                    ) : null}
                    <div>
                      <Label>执行通道</Label>
                      <div className="flex gap-2 text-[11px] leading-relaxed text-warn bg-warn/10 border border-warn/30 px-2.5 py-2">
                        <ShieldAlert className="w-4 h-4 shrink-0 mt-px" />
                        <span>
                          实盘需要配置交易凭据、控制令牌和 liveTrading。配置修改后请核对通道状态。
                        </span>
                      </div>
                    </div>
                  </Section>
                ) : null}

                {cat === "market" ? (
                  <Section title="小盘监控池过滤">
                    <NumRow label="24h 成交额上限 (USDT)" value={d.market.maxQuoteVolume24h} onChange={(v) => setM({ maxQuoteVolume24h: v })} step="500000" hint="0 = 不限；超过此值剔除" />
                    <NumRow label="24h 成交额下限 (USDT)" value={d.market.minQuoteVolume24h} onChange={(v) => setM({ minQuoteVolume24h: v })} step="50000" hint="0 = 不限" />
                    <NumRow label="最大监控币种数" value={d.market.maxSymbols} onChange={(v) => setM({ maxSymbols: Math.round(v) })} step="10" hint="0 = 不限（全部符合过滤的币种）" />
                    <ListRow label="排除币种（黑名单）" hint="如 PEPE, DOGE, SHIB；优先级最高，白名单内也会被排除" placeholder="币种代码或交易对，逗号分隔" value={exText} onChange={setExText} />
                    <ListRow label="只监控（白名单）" hint="填写后只监控名单内币种，并绕过上方成交额粗筛；留空 = 按阈值筛选" placeholder="如 WLFI, ENA, ONDO" value={inText} onChange={setInText} />
                    <Row label="排除稳定币与杠杆代币">
                      <Switch checked={d.market.excludeStable} onChange={(v) => setM({ excludeStable: v })} />
                    </Row>
                    <p className="pt-1 text-[10px] leading-relaxed text-faint">
                      池过滤在保存后按新阈值立即重建；市场类型在页头切换，切换后自动重连并重建监控池。
                    </p>
                  </Section>
                ) : null}

                {cat === "display" ? (
                  <>
                    <Section title="扫描器指标窗口">
                      {backendTooOld ? (
                        <div className="border border-warn/40 bg-warn/10 px-2.5 py-2 text-[11px] leading-relaxed text-warn">
                          后端未返回扫描器配置（疑似仍在运行旧版本后端）：窗口修改将不生效。
                          请先构建并重启后端（make kill 后重新启动），重启后生效。
                        </div>
                      ) : null}
                      <ListRow label="涨跌幅窗口（秒）"
                        hint="扫描器按这些窗口逐列显示涨跌幅，如 60, 300, 86400 = 1m% / 5m% / 24h%；每项 10~86400（最长 24h），最多 12 个，保存后自动升序去重"
                        placeholder="如 60, 300, 900, 86400" value={winText} onChange={setWinText} />
                      <NumRow label="波动率窗口 (秒)"
                        value={d.scanner?.volatilityWindowSec ?? 900}
                        onChange={(v) => setScanner({ volatilityWindowSec: Math.round(v) })}
                        step="60" hint="波动% 列的统计窗口，默认 900（15m 振幅）；范围 10~86400（最长 24h）" />
                      <NumRow label="量比统计窗口 (分钟)"
                        value={d.scanner?.volumeSurgeWindowMin ?? 60}
                        onChange={(v) => setScanner({ volumeSurgeWindowMin: Math.round(v) })}
                        step="1" hint="当前1分钟量 / 过去窗口分钟均量" />
                    </Section>
                    <Section title="雷达视觉高亮阈值（不影响实盘策略下单）">
                      <p className="text-[10px] leading-relaxed text-faint">
                        以下阈值仅用于「币种监控表」与「活跃目标池 → 实时异动」的视觉高亮提醒；实盘自动交易策略请统一前往页头「策略库」配置。
                      </p>
                      <NumRow label="1分钟急涨高亮 (%)" value={d.scanner?.alertChange1mPct ?? 3} onChange={(v) => setScanner({ alertChange1mPct: v })} step="0.1" />
                      <NumRow label="5分钟急跌高亮 (%)" value={d.scanner?.alertDrop5mPct ?? 4} onChange={(v) => setScanner({ alertDrop5mPct: v })} step="0.1" />
                      <NumRow label="量比高亮倍数" value={d.scanner?.alertVolumeRatio ?? 5} onChange={(v) => setScanner({ alertVolumeRatio: v })} step="0.5" />
                      <NumRow label="价差异动高亮 (%)" value={d.scanner?.alertSpreadPct ?? 1.5} onChange={(v) => setScanner({ alertSpreadPct: v })} step="0.1" />
                    </Section>
                  </>
                ) : null}

                {validationErrors.length > 0 ? (
                  <div className="border border-danger/40 bg-danger/10 px-2.5 py-2 text-[11px] leading-relaxed text-danger">
                    <div className="font-semibold mb-1">保存前需修正以下输入：</div>
                    <ul className="list-disc pl-4 space-y-0.5">
                      {validationErrors.map((e) => (
                        <li key={e}>{e}</li>
                      ))}
                    </ul>
                  </div>
                ) : null}

                {errMsg ? (
                  <div className="border border-danger/40 bg-danger/10 px-2.5 py-2 text-[11px] leading-relaxed text-danger">{errMsg}</div>
                ) : null}
              </div>
              <div className="px-4 py-3 border-t border-line flex gap-2 shrink-0">
                <Button variant="outline" className="flex-1" onClick={onClose}>
                  取消
                </Button>
                <Button
                  className="flex-1"
                  disabled={saveMut.isPending || validationErrors.length > 0}
                  onClick={() => {
                    if (validationErrors.length > 0) return;
                    saveMut.mutate({
                      ...d,
                      market: { ...d.market, excludeSymbols: parseList(exText), includeSymbols: parseList(inText) },
                      scanner: {
                        changeWindowsSec: parsedWindows,
                        volatilityWindowSec: d.scanner?.volatilityWindowSec ?? 900,
                        volumeSurgeWindowMin: d.scanner?.volumeSurgeWindowMin ?? 60,
                        alertChange1mPct: d.scanner?.alertChange1mPct ?? 3,
                        alertDrop5mPct: d.scanner?.alertDrop5mPct ?? 4,
                        alertVolumeRatio: d.scanner?.alertVolumeRatio ?? 5,
                        alertSpreadPct: d.scanner?.alertSpreadPct ?? 1.5,
                      },
                    });
                  }}
                >
                  {saveMut.isPending ? "保存中…" : "保存并热更新"}
                </Button>
              </div>
            </>
          )}
        </div>
      </aside>
    </div>
  );
}

function ListRow({
  label,
  hint,
  value,
  onChange,
  placeholder
}: {
  label: string;
  hint?: string;
  value: string;
  onChange: (v: string) => void;
  placeholder?: string;
}) {
  return (
    <div>
      <Label>{label}</Label>
      <Input value={value} onChange={(e) => onChange(e.target.value)} placeholder={placeholder} className="text-xs tracking-wide" />
      {hint ? <div className="mt-1 text-[10px] leading-snug text-faint">{hint}</div> : null}
    </div>
  );
}

function Section({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section>
      <h4 className="text-[11px] font-bold tracking-[0.14em] text-body mb-2.5 uppercase"><span className="inline-block w-1.5 h-3 bg-accent mr-2 align-[-2px]"></span>{title}</h4>
      <div className="space-y-2.5">{children}</div>
    </section>
  );
}

// 每行统一栅格：标签弹性列（可换行不挤压控件） + 128px 定宽控制列，开关与输入框右缘对齐。
function Row({ label, hint, children }: { label: string; hint?: string; children: React.ReactNode }) {
  return (
    <div className="flex items-center gap-3">
      <div className="flex-1 min-w-0">
        <Label className="mb-0">{label}</Label>
        {hint ? <div className="mt-0.5 text-[10px] leading-snug text-faint">{hint}</div> : null}
      </div>
      <div className="flex w-[128px] shrink-0 items-center justify-end">{children}</div>
    </div>
  );
}

function NumRow({
  label,
  value,
  onChange,
  step,
  hint
}: {
  label: string;
  value: number;
  onChange: (v: number) => void;
  step?: string;
  hint?: string;
}) {
  return (
    <div className="flex items-start gap-3">
      <div className="flex-1 min-w-0 pt-[3px]">
        <Label className="mb-0">{label}</Label>
        {hint ? <div className="mt-0.5 text-[10px] leading-snug text-faint">{hint}</div> : null}
      </div>
      <Input
        type="number"
        step={step ?? "any"}
        className="w-[128px] shrink-0 text-right text-xs tabular-nums"
        value={String(value)}
        onChange={(e) => onChange(num(e.target.value))}
      />
    </div>
  );
}
