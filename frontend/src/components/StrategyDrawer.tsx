import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ShieldAlert, X } from "lucide-react";
import { api } from "../lib/api";
import type { AppConfig } from "../lib/types";
import { Button } from "./ui/button";
import { Input, Label } from "./ui/input";
import { Switch } from "./ui/switch";

function num(v: string): number {
  const n = parseFloat(v);
  return isNaN(n) ? 0 : n;
}

export default function StrategyDrawer({ open, onClose }: { open: boolean; onClose: () => void }) {
  const qc = useQueryClient();
  const cfgQ = useQuery({ queryKey: ["config"], queryFn: api.config, enabled: open });
  const [draft, setDraft] = useState<AppConfig | null>(null);
  const [errMsg, setErrMsg] = useState("");

  useEffect(() => {
    if (open && cfgQ.data) {
      setDraft(JSON.parse(JSON.stringify(cfgQ.data)) as AppConfig);
      setErrMsg("");
    }
  }, [open, cfgQ.data]);

  const saveMut = useMutation({
    mutationFn: (cfg: AppConfig) => api.putConfig(cfg),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["config"] });
      onClose();
    },
    onError: (e) => setErrMsg(e instanceof Error ? e.message : String(e))
  });

  if (!open) return null;
  const d = draft;

  const setS = (patch: Partial<AppConfig["strategy"]>) =>
    setDraft((cur) => (cur ? { ...cur, strategy: { ...cur.strategy, ...patch } } : cur));
  const setR = (patch: Partial<AppConfig["risk"]>) =>
    setDraft((cur) => (cur ? { ...cur, risk: { ...cur.risk, ...patch } } : cur));
  const setM = (patch: Partial<AppConfig["market"]>) =>
    setDraft((cur) => (cur ? { ...cur, market: { ...cur.market, ...patch } } : cur));

  return (
    <div className="fixed inset-0 z-50">
      <div className="absolute inset-0 bg-black/60" onClick={onClose} />
      <aside className="absolute right-0 top-0 h-full w-[400px] max-w-[92vw] bg-[#12161c] border-l border-[#21262e] flex flex-col shadow-2xl">
        <div className="flex items-center justify-between px-3 h-11 border-b border-[#21262e] shrink-0">
          <div>
            <div className="font-bold text-[11px] tracking-[0.14em] uppercase">策略与风控配置</div>
            <div className="text-[11px] text-slate-500">保存后热更新生效，无需重启后端</div>
          </div>
          <Button variant="ghost" size="icon" onClick={onClose}>
            <X className="w-4 h-4" />
          </Button>
        </div>

        {!d ? (
          <div className="p-6 text-sm text-slate-400">{cfgQ.isLoading ? "加载配置中…" : "配置加载失败"}</div>
        ) : (
          <>
            <div className="overflow-auto flex-1 min-h-0 px-3 py-3 space-y-4">
              <Section title="策略引擎">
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

              <Section title="风控与执行">
                <NumRow label="单笔下单金额 (USDT)" value={d.risk.maxOrderUsdt} onChange={(v) => setR({ maxOrderUsdt: v })} step="100" />
                <NumRow label="最大同时持仓 (个)" value={d.risk.maxOpenPositions} onChange={(v) => setR({ maxOpenPositions: Math.round(v) })} step="1" />
                <NumRow label="当日亏损熔断 (USDT)" value={d.risk.dailyLossLimitUsdt} onChange={(v) => setR({ dailyLossLimitUsdt: v })} step="100" />
                <NumRow label="止盈 (%)" value={d.risk.takeProfitPct} onChange={(v) => setR({ takeProfitPct: v })} step="0.5" />
                <NumRow label="止损 (%)" value={d.risk.stopLossPct} onChange={(v) => setR({ stopLossPct: v })} step="0.5" />
                <NumRow label="移动止损 (%)" value={d.risk.trailingStopPct} onChange={(v) => setR({ trailingStopPct: v })} step="0.5" hint="0 = 关闭；峰值浮盈达阈值后回撤同幅度即离场" />
                <NumRow label="初始资金 (USDT)" value={d.risk.capitalUsdt} onChange={(v) => setR({ capitalUsdt: v })} step="1000" hint="权益影子基线，重启后生效" />
                <div>
                  <Label>执行通道</Label>
                  <div className="flex gap-2 text-[11px] text-[#f0b90b] bg-[#f0b90b]/10 border border-[#f0b90b]/30 px-2.5 py-2">
                    <ShieldAlert className="w-4 h-4 shrink-0" />
                    <span>
                      恒为实盘通道：后端 liveTrading=true 且环境变量配有币安密钥（仅交易权限、禁用提现、绑定 IP 白名单）时真实下单；
                      未启用时只记录信号、不下单。密钥不会出现在本页面。
                    </span>
                  </div>
                </div>
              </Section>

              <Section title="小盘监控池过滤">
                <NumRow label="24h 成交额上限 (USDT)" value={d.market.maxQuoteVolume24h} onChange={(v) => setM({ maxQuoteVolume24h: v })} step="500000" hint="超过此值视为非小盘，剔除" />
                <NumRow label="24h 成交额下限 (USDT)" value={d.market.minQuoteVolume24h} onChange={(v) => setM({ minQuoteVolume24h: v })} step="50000" />
                <NumRow label="最大监控币种数" value={d.market.maxSymbols} onChange={(v) => setM({ maxSymbols: Math.round(v) })} step="10" />
                <Row label="排除稳定币与杠杆代币">
                  <Switch checked={d.market.excludeStable} onChange={(v) => setM({ excludeStable: v })} />
                </Row>
                <div className="text-[11px] text-slate-500">
                  池过滤在保存后按新阈值立即重建；行情源（币安 USDS-M 合约 / 现货）由后端启动配置决定。
                </div>
              </Section>

              {errMsg ? <div className="text-xs text-[#f6465d]">{errMsg}</div> : null}
            </div>
            <div className="px-3 py-2 border-t border-[#21262e] flex gap-2 shrink-0">
              <Button variant="outline" className="flex-1" onClick={onClose}>
                取消
              </Button>
              <Button
                className="flex-1"
                disabled={saveMut.isPending}
                onClick={() => {
                  saveMut.mutate(d);
                }}
              >
                {saveMut.isPending ? "保存中…" : "保存并热更新"}
              </Button>
            </div>
          </>
        )}
      </aside>
    </div>
  );
}

function Section({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section>
      <h4 className="text-[11px] font-bold tracking-[0.14em] text-slate-300 mb-2 uppercase"><span className="inline-block w-1.5 h-3 bg-[#f0b90b] mr-2 align-[-2px]"></span>{title}</h4>
      <div className="space-y-2">{children}</div>
    </section>
  );
}

function Row({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex items-center justify-between">
      <span className="text-xs text-slate-400">{label}</span>
      {children}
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
    <div>
      <div className="flex items-center justify-between gap-3">
        <Label className="mb-0">{label}</Label>
        <Input
          type="number"
          step={step ?? "any"}
          className="h-7 w-32 text-right text-xs tabular-nums"
          value={String(value)}
          onChange={(e) => onChange(num(e.target.value))}
        />
      </div>
      {hint ? <div className="text-[10px] text-slate-600 mt-0.5">{hint}</div> : null}
    </div>
  );
}
