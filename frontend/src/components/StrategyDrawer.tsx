import { useEffect, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Crosshair, Layers, Palette, ShieldAlert, SlidersHorizontal, X } from "lucide-react";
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
  const s = d.strategy;
  const r = d.risk;
  const m = d.market;
  if (!(s.priceChange1mPct > 0)) errs.push("1分钟涨幅触发必须 > 0");
  if (!(s.priceDrop5mPct > 0)) errs.push("5分钟跌幅触发必须 > 0");
  if (!(s.volumeSurgeRatio > 0)) errs.push("量比触发倍数必须 > 0");
  if (!(s.volumeSurgeWindowMin >= 1)) errs.push("量比统计窗口必须 ≥ 1 分钟");
  if (!(s.spreadExpandPct >= 0)) errs.push("价差异动触发不能为负");
  if (!(s.cooldownMin >= 0)) errs.push("同币种冷却不能为负");
  if (!(r.maxOrderUsdt > 0)) errs.push("单笔下单金额必须 > 0（清空输入视为未填）");
  if (!(r.maxOpenPositions >= 1)) errs.push("最大同时持仓必须 ≥ 1");
  if (!(r.dailyLossLimitUsdt > 0)) errs.push("当日亏损熔断必须 > 0");
  if (!(r.takeProfitPct > 0)) errs.push("止盈必须 > 0");
  if (!(r.stopLossPct > 0)) errs.push("止损必须 > 0");
  if (!(r.trailingStopPct >= 0)) errs.push("移动止损不能为负（0 = 关闭）");
  if (!(r.capitalUsdt > 0)) errs.push("初始资金必须 > 0");
  if (!(m.minQuoteVolume24h >= 0) || !(m.maxQuoteVolume24h >= 0)) errs.push("24h 成交额上下限不能为负");
  if (m.minQuoteVolume24h > 0 && m.maxQuoteVolume24h > 0 && m.minQuoteVolume24h >= m.maxQuoteVolume24h) {
    errs.push("24h 成交额下限必须小于上限");
  }
  if (!(m.maxSymbols >= 0)) errs.push("最大监控币种数不能为负");
  return errs;
}

// 设置中心：单一居中窗口，左侧分类导航——策略 / 风控与执行 / 行情池 / 显示与扫描 / 界面外观。
// 配置类分类共用一份草稿与保存按钮（热更新）；界面外观为本地即时生效项，无保存动作。
type Cat = "strategy" | "risk" | "market" | "display" | "appearance";

const CATS: { key: Cat; label: string; desc: string; icon: React.ReactNode }[] = [
  { key: "strategy", label: "策略", desc: "策略库与内置策略", icon: <Layers className="w-4 h-4" /> },
  { key: "risk", label: "风控与执行", desc: "资金与止盈止损", icon: <ShieldAlert className="w-4 h-4" /> },
  { key: "market", label: "行情池", desc: "监控币种过滤", icon: <Crosshair className="w-4 h-4" /> },
  { key: "display", label: "显示与扫描", desc: "指标窗口与列", icon: <SlidersHorizontal className="w-4 h-4" /> },
  { key: "appearance", label: "界面外观", desc: "主题与缩放", icon: <Palette className="w-4 h-4" /> },
];

export default function StrategyDrawer({
  open, onClose, onOpenStrategies,
}: {
  open: boolean;
  onClose: () => void;
  onOpenStrategies: () => void;
}) {
  const qc = useQueryClient();
  const cfgQ = useQuery({ queryKey: ["config"], queryFn: api.config, enabled: open });
  const [draft, setDraft] = useState<AppConfig | null>(null);
  const [errMsg, setErrMsg] = useState("");
  const [exText, setExText] = useState("");
  const [inText, setInText] = useState("");
  const [winText, setWinText] = useState("");
  const [cat, setCat] = useState<Cat>("strategy");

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

  const setS = (patch: Partial<AppConfig["strategy"]>) =>
    setDraft((cur) => (cur ? { ...cur, strategy: { ...cur.strategy, ...patch } } : cur));
  const setR = (patch: Partial<AppConfig["risk"]>) =>
    setDraft((cur) => (cur ? { ...cur, risk: { ...cur.risk, ...patch } } : cur));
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
              showChange24h: cur.scanner?.showChange24h ?? true,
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
                {cat === "strategy" ? (
                  <>
                    <div className="border border-line bg-panel2/60 px-3.5 py-3 flex items-center gap-3">
                      <Layers className="w-5 h-5 text-accent shrink-0" />
                      <div className="flex-1 min-w-0">
                        <div className="text-[12px] font-semibold text-body">策略库</div>
                        <div className="text-[10px] text-faint leading-relaxed">
                          策略定义（入场/退出条件、参数、脚本）保存在策略库中，可新建、复制、启停与导入导出；
                          启用的策略参与实盘信号扫描。
                        </div>
                      </div>
                      <Button size="sm" onClick={onOpenStrategies}>打开策略库</Button>
                    </div>
                    <Section title="内置默认策略（标量阈值）">
                      <p className="text-[10px] leading-relaxed text-faint">
                        下方标量规则在首次启动时被迁移为策略库中的「内置默认策略」，其启停与此页「启用策略」开关联动；
                        日常调策略请使用策略库，此处修改仅影响内置策略的阈值基线。
                      </p>
                      <Row label="启用策略">
                        <Switch checked={d.strategy.enabled} onChange={(v) => setS({ enabled: v })} />
                      </Row>
                      <NumRow label="1分钟涨幅触发 (%)" value={d.strategy.priceChange1mPct} onChange={(v) => setS({ priceChange1mPct: v })} step="0.1" />
                      <NumRow label="5分钟跌幅触发 (%)" value={d.strategy.priceDrop5mPct} onChange={(v) => setS({ priceDrop5mPct: v })} step="0.1" />
                      <NumRow label="量比触发倍数" value={d.strategy.volumeSurgeRatio} onChange={(v) => setS({ volumeSurgeRatio: v })} step="0.5" hint="当前1分钟量 / 过去窗口分钟均量" />
                      <NumRow label="量比统计窗口 (分钟)" value={d.strategy.volumeSurgeWindowMin} onChange={(v) => setS({ volumeSurgeWindowMin: Math.round(v) })} step="1" />
                      <NumRow label="价差异动触发 (%)" value={d.strategy.spreadExpandPct} onChange={(v) => setS({ spreadExpandPct: v })} step="0.1" />
                      <NumRow label="同币种冷却 (分钟)" value={d.strategy.cooldownMin} onChange={(v) => setS({ cooldownMin: Math.round(v) })} step="1" />
                    </Section>
                  </>
                ) : null}

                {cat === "risk" ? (
                  <Section title="风控与执行">
                    <NumRow label="单笔下单金额 (USDT)" value={d.risk.maxOrderUsdt} onChange={(v) => setR({ maxOrderUsdt: v })} step="100" />
                    <NumRow label="最大同时持仓 (个)" value={d.risk.maxOpenPositions} onChange={(v) => setR({ maxOpenPositions: Math.round(v) })} step="1" />
                    <NumRow label="当日亏损熔断 (USDT)" value={d.risk.dailyLossLimitUsdt} onChange={(v) => setR({ dailyLossLimitUsdt: v })} step="100" />
                    <NumRow label="止盈 (%)" value={d.risk.takeProfitPct} onChange={(v) => setR({ takeProfitPct: v })} step="0.5" hint="对无策略退出规则的仓位（手动单等）生效" />
                    <NumRow label="止损 (%)" value={d.risk.stopLossPct} onChange={(v) => setR({ stopLossPct: v })} step="0.5" hint="对无策略退出规则的仓位（手动单等）生效" />
                    <NumRow label="移动止损 (%)" value={d.risk.trailingStopPct} onChange={(v) => setR({ trailingStopPct: v })} step="0.5" hint="0 = 关闭；峰值浮盈达阈值后回撤同幅度即离场" />
                    {rrRatio > 0 ? (
                      <p className="text-[10px] leading-relaxed text-faint">
                        当前盈亏比（止盈÷止损）<span className="text-body font-semibold">{rrRatio.toFixed(2)} : 1</span>
                        {rrRatio < 1 ? " — 止损幅度大于止盈幅度，胜率需高于 " + (100 / (1 + rrRatio)).toFixed(0) + "% 才不亏（未计手续费/滑点）" : ""}
                      </p>
                    ) : null}
                    <NumRow label="初始资金 (USDT)" value={d.risk.capitalUsdt} onChange={(v) => setR({ capitalUsdt: v })} step="1000" hint="权益影子基线，重启后生效" />
                    <div>
                      <Label>执行通道</Label>
                      <div className="flex gap-2 text-[11px] leading-relaxed text-warn bg-warn/10 border border-warn/30 px-2.5 py-2">
                        <ShieldAlert className="w-4 h-4 shrink-0 mt-px" />
                        <span>
                          恒为实盘通道：后端 liveTrading=true 且环境变量配有币安密钥（仅交易权限、禁用提现、绑定 IP 白名单）时真实下单；
                          未启用时只记录信号、不下单。密钥不会出现在本页面。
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
                    <p className="pt-1 text-[10px] leading-relaxed text-faint">
                      24h 窗口（86400）取交易所 24h 成交数据；超过实时序列跨度（约 70 分钟）的其他窗口由 1m K 线缓冲计算。
                    </p>
                  </Section>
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
                        // 不再发送 showChange24h：24h 只认窗口列表中的 86400（后端归一化见 config.NormalizeScanner）。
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
