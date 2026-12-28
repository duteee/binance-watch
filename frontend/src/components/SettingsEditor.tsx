import { useEffect } from "react";
import { fields, initialValue, scopeOf, type EditorPage, type SettingKey } from "../lib/settings";
import { useStore } from "../lib/store";
import { modeLabels } from "../lib/trading";
import { Dialog } from "./ui/dialog";
import { Button } from "./ui/button";
import { Label } from "./ui/input";
import { Switch } from "./ui/switch";
import type { ControlCenter } from "./useControlCenter";

const groups: Record<EditorPage, [string, string, SettingKey?][]> = {
  limits: [
    ["开仓限制", "同一账户的手动与策略开仓共用限额。"],
    ["亏损与回撤", "日亏按 UTC 日计算。峰值回撤跨日保留。", "dailyLossLimitUsdt"],
  ],
  manual: [["手动仓保护", "填 0 可关闭对应保护。策略仓仍按开仓时冻结的退出规则执行。"]],
  execution: [["委托执行", "多市场策略按此方式自动下单，手动委托以交易表单为准。自动期权委托始终使用限价 IOC。"]],
  market: [["监控池过滤", "影响所有运行账户。已有仓位仍可能以仅跟踪方式保留。"]],
  scanner: [
    ["扫描窗口", "窗口调整会影响所有账户的行情统计。"],
    ["异动提醒", "提醒由后端持续记录，不会下单。填 0 关闭对应提醒。", "alertChange1mPct"],
  ],
};

const display = (s: string) => ({ true: "开启", false: "关闭", MARKET: "市价单", LIMIT_IOC: "滑点限价 IOC" }[s] ?? (s || "空名单"));

export default function SettingsEditor({ center: c, page, liveCount }: {
  center: ControlCenter; page: EditorPage; liveCount?: number;
}) {
  const status = useStore(s => s.status);
  const { base, prepared, draft } = c;
  const shared = scopeOf(page) === "shared";
  useEffect(() => {
    if (!c.route.focus || !base) return;
    const el = document.getElementById("setting-" + c.route.focus);
    el?.scrollIntoView({ block: "center" });
    el?.focus({ preventScroll: true });
  }, [c.route, !!base]);
  if (!status || c.loading) return <p role="status">正在读取设置…</p>;
  if (!base || !base.scanner || !base.market || !base.risk || !base.execution || !base.settingsETag ||
    base.execution.mode !== status.execMode || (!draft && c.error)) return (
    <div className="cc-alert" role="alert">{c.error?.message || "配置不完整、版本缺失或交易环境已改变，请重新读取。"}
      <button onClick={() => void c.refresh()}>重新读取</button>
    </div>
  );

  const selected = fields.filter(f => f.page === page);
  const config = prepared?.next ?? base;
  const affected = shared
    ? "全部运行账户" + (status.execMode === "live" ? " · 含当前实盘" : "") +
      (liveCount === undefined ? status.accountRevision ? " · 后台账户状态未知" : "" : " · 后台实盘 " + liveCount)
    : (status.accountName ?? "当前账户") + " · " + modeLabels[status.execMode];
  const canSave = !!prepared?.valid && c.dirty && !c.stale && !c.saving;
  const errors = fields.filter(f => prepared?.errors[f.key]);
  const ratio = config.risk.stopLossPct > 0 ? config.risk.takeProfitPct / config.risk.stopLossPct : 0;
  return <>
    {shared && <p className="cc-alert">全账户共享 · {affected}。修改前请确认后台账户的监控范围。</p>}
    {groups[page].map(([name, description, from], index, rows) => {
      const end = rows[index + 1]?.[2];
      return <section className="cc-box" key={name}>
        <div className="cc-box-title"><div><h3 className="cc-section">{name}</h3><p>{description}</p></div></div>
        <div className="cc-fields">
          {selected.slice(from ? selected.findIndex(f => f.key === from) : 0, end ? selected.findIndex(f => f.key === end) : undefined).map(f => {
            const value = draft?.inputs[f.key] ?? initialValue(base, f);
            const change = (raw: string) => c.change(page, f.key, raw);
            const error = prepared?.errors[f.key];
            const id = "setting-" + f.key;
            const label = f.label + (f.unit ? " (" + f.unit + ")" : "");
            return <div key={f.key} className={"cc-row " + (f.kind === "symbols" || f.kind === "windows" ? "cc-wide" : "")}>
              <div><Label className="mb-0" htmlFor={id}>{f.label}</Label><p id={id + "-hint"}>{f.key === "trailingStopPct" && !status.multiMarket
                ? "单市场需峰值浮盈先达到阈值后才启用移动止损。" : f.key === "maxSlippageBps" && config.execution.orderType !== "LIMIT_IOC"
                ? "不限制市价单。多市场自动期权委托仍使用该值，填 0 时默认 50 bps。" : f.hint}</p>
                {error && <p className="cc-negative">{error}</p>}
              </div>
              {f.kind === "toggle" ? <Switch id={id} checked={value === "true"} onChange={on => change(String(on))} disabled={c.saving || c.stale} aria-label={label} /> :
                f.kind === "order" ? <select id={id} value={value} disabled={c.saving || c.stale} onChange={e => change(e.target.value)}>
                  <option value="MARKET">市价单 MARKET</option><option value="LIMIT_IOC">滑点限价 IOC</option>
                </select> :
                <div className="cc-field"><input type={f.kind ? "text" : "number"} id={id} aria-label={label}
                  aria-describedby={id + "-hint"} aria-invalid={!!error} autoComplete="off"
                  step={f.integer ? 1 : "any"} value={value} disabled={c.saving || c.stale}
                  onChange={e => change(e.target.value)} placeholder={f.kind === "symbols" ? "币种代码或交易对，逗号分隔" : undefined} />
                  {f.unit && <span>{f.unit}</span>}
                </div>}
            </div>;
          })}
          {page === "manual" && ratio > 0 && <p className="cc-note">止盈与止损比例 {ratio.toFixed(2)} : 1，未考虑费用和滑点。</p>}
        </div>
      </section>;
    })}
    {c.stale && <div className="cc-alert" role="alert">配置已变更或暂时无法核对。当前草稿已保留，不会自动覆盖新版本。
      <button onClick={() => { c.discard(); void c.refresh(); }}>放弃草稿并重读</button>
      {c.latest && !c.error && c.latest.settingsETag !== base.settingsETag && prepared?.changes.map(({ field, before, after }) =>
        <div className="w-full" key={field.key}>{field.label}　原值 {display(before)}　当前值 {display(initialValue(c.latest!, field))}　草稿 {display(after)}</div>)}
    </div>}
    {c.saveError && <p role="alert" className="cc-alert">{c.saveError.message}
      {c.needsToken && <button onClick={() => c.open("access")}>前往操作授权</button>}</p>}
    {errors.length > 0 && <div className="cc-alert" role="alert">保存前需修正
      {errors.map(f => <button key={f.key} onClick={() => c.open(f.page, f.key)}>{f.label}</button>)}</div>}
    <div className="cc-bottom">
      <div><strong role="status">{c.dirty ? "待核对 " + (prepared?.changes.length ?? 0) + " 项变更" : c.message || "没有待保存的修改"}</strong><p>{affected}</p></div>
      <div className="cc-buttons">
        <Button variant="outline" disabled={!draft || c.saving} onClick={c.discard}>放弃修改</Button>
        <Button disabled={!canSave} onClick={() => c.setReview(true)}>核对并保存</Button>
      </div>
    </div>
    <Dialog open={c.review} onClose={() => !c.saving && c.setReview(false)} title="核对变更" widthClass="w-[520px]"
      footer={<><Button variant="outline" disabled={c.saving} onClick={() => c.setReview(false)}>取消</Button>
        <Button disabled={!canSave} onClick={c.submit}>{c.saving ? "正在保存…" : "保存并热更新"}</Button></>}>
      <strong className="text-sm text-warn break-all">{affected}</strong>
      {prepared?.changes.map(({ field, before, after }) => <div key={field.key} className="cc-diff">
        <b>{field.label} {field.unit}</b><span>{display(before)} → {display(after)}</span>
      </div>)}
      <p className="cc-note">{c.stale ? "版本变化，请取消后重新核对。" : shared
        ? "将更新所有账户共用的监控池或扫描设置。" : "仅修改当前账户的风控与执行设置，共享行情设置保持不变。"}</p>
    </Dialog>
  </>;
}
