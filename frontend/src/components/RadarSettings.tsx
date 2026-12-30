import { useState } from "react";
import { ArrowLeftRight, ChartNoAxesCombined, ChevronDown, TrendingDown, TrendingUp } from "lucide-react";
import { initialValue, radarConfig, radarRules, radarCondition } from "../lib/settings";
import { radarFeedNote, radarPeriod } from "../lib/radar";
import type { AppConfig } from "../lib/types";
import type { ControlCenter } from "./useControlCenter";
import { Label } from "./ui/input";
import { Switch } from "./ui/switch";
import "./radarSettings.css";

const icons = {
  riseEnabled: TrendingUp, dropEnabled: TrendingDown,
  volumeEnabled: ChartNoAxesCombined, spreadEnabled: ArrowLeftRight,
};

export default function RadarSettings({ center: c, base }: { center: ControlCenter; base: AppConfig }) {
  const { route, prepared, draft } = c;
  const disabled = c.stale || c.saving;
  // Derive legacy switches and baseline from the original response only.
  const next = prepared?.next ?? base;
  const radar = next.scanner.radar ?? radarConfig(base.scanner);
  const config = { ...next, scanner: { ...next.scanner, radar } };
  const count = radarRules.filter(rule => radar[rule.enabled]).length;
  const feedNote = radarFeedNote(config.market.universe, radar, config.scanner.subscriptions);
  // A new route (tag, invalid field or resumed draft) opens its row before
  // SettingsEditor focuses the requested field, even if this tab is active.
  const [selection, setSelection] = useState<{ route: typeof route; key?: keyof typeof icons }>();
  const openKey = selection?.route === route ? selection.key :
    radarRules.find(rule => rule.enabled === route.focus || rule.fields.some(f => f.key === route.focus))?.enabled;

  return <section className="cc-box radar-settings">
    <div className="cc-box-title">
      <div>
        <h3 className="cc-section">异动雷达</h3>
        <p>仅标记和记录异动，不会下单。关闭总开关后保留各项设置。</p>
      </div>
      <div className="flex items-center gap-3 text-xs">
        <span className={radar.enabled && count ? "text-accent" : "text-muted"}>
          {radar.enabled ? "已开启 " + count + " / " + radarRules.length + " 条" : "雷达已关闭"}
        </span>
        <Switch id="setting-enabled" aria-label="异动雷达总开关" checked={radar.enabled} disabled={disabled}
          onChange={on => c.change("radar", "enabled", String(on))} />
      </div>
    </div>
    {feedNote && <div className="radar-note">{feedNote}</div>}
    {radarRules.map(rule => {
      const Icon = icons[rule.enabled];
      const open = openKey === rule.enabled;
      const panel = "rule-" + rule.enabled;
      const error = rule.fields.some(f => prepared?.errors[f.key]);
      const condition = radarCondition(rule, config.scanner);
      const cooldown = radar[rule.cooldown];
      const preset = !config.scanner[rule.threshold];
      return <div className="radar-rule" key={rule.enabled} data-open={open}>
        <div className="radar-heading">
          <button type="button" aria-label={rule.name} aria-expanded={open} aria-controls={panel}
            aria-describedby={panel + "-summary"} onClick={() => setSelection({ route, key: open ? undefined : rule.enabled })}>
            <span className="radar-name"><Icon size={15} />{rule.name}</span>
            <span id={panel + "-summary"} className={error ? "text-danger" : "text-muted"}>
              {error ? (open ? "请修正下方参数" : "参数有误，请展开修正") : (preset ? "开启后 " : "") + condition}
            </span>
            <span className="radar-cooldown">{cooldown ? "冷却 " + radarPeriod(cooldown) : "无冷却"}</span>
            <ChevronDown size={14} className="radar-caret" />
          </button>
          <Switch id={"setting-" + rule.enabled} aria-label={rule.name} checked={radar[rule.enabled]} disabled={disabled}
            onChange={on => c.change("radar", rule.enabled, String(on))} />
        </div>
        <div id={panel} hidden={!open} className="radar-params">
          <div className="radar-fields">
            {rule.fields.map(f => {
              const id = "setting-" + f.key;
              const issue = prepared?.errors[f.key];
              return <div key={f.key} title={f.hint}>
                <Label htmlFor={id}>{f.label}</Label>
                <div className="cc-field">
                  <input id={id} type="number" aria-label={rule.name + " " + f.label + " (" + f.unit + ")"}
                    min={f.min ?? 0} max={f.max} step={f.integer ? 1 : "any"} autoComplete="off"
                    value={draft?.inputs[f.key] ?? initialValue(config, f)} disabled={disabled}
                    aria-invalid={!!issue} aria-describedby={id + "-hint"}
                    onChange={e => c.change("radar", f.key, e.target.value)} />
                  <span>{f.unit}</span>
                </div>
                <p id={id + "-hint"} className={issue ? "text-danger text-[11px] mt-1" : "sr-only"}>{issue || f.hint}</p>
              </div>;
            })}
          </div>
          {rule.enabled === "volumeEnabled" && <p>量比 = 最近 1 分钟成交量 ÷ 基准期每分钟均量。涨幅下限填 0 时，价格须上涨。</p>}
          {rule.enabled === "volumeEnabled" && config.scanner.alertVolumeRatio > radar.volumeBaselineMin &&
            <p className="text-accent!" role="status">基准期包含最近 1 分钟，量比最高为 {radar.volumeBaselineMin} 倍。请降低量比下限或延长基准期。</p>}
          {rule.enabled === "spreadEnabled" && <p>按最新买卖价差占中间价的比例判断，与开仓价差限制无关。</p>}
        </div>
      </div>;
    })}
    <p className="radar-note">同一市场、币种和规则在冷却期内再次命中时，仍显示实时标记，历史记录不重复写入。填 0 不冷却。</p>
  </section>;
}
