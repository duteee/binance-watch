import { Check } from "lucide-react";
import { useThemeStore, type AccentName, type SchemeName, type ThemeName } from "../lib/theme";
import { Button } from "./ui/button";
import { Segmented } from "./ui/segmented";
import { Tooltip } from "./ui/tooltip";
import { Dialog } from "./ui/dialog";
import { cn } from "../lib/utils";

// 界面设置面板：主题/强调色/涨跌配色/缩放即时生效并持久化（localStorage）。
// 预览色块为固定展示色（与各主题变量取值一致），不随当前主题变化。

const THEMES: { value: ThemeName; label: string; base: string; panel: string; line: string }[] = [
  { value: "obsidian", label: "Obsidian 黑金", base: "#0b0e11", panel: "#12161c", line: "#2b3139" },
  { value: "midnight", label: "Midnight 蓝灰", base: "#0a0e1a", panel: "#101626", line: "#2b3d5f" },
  { value: "graphite", label: "Graphite 暖灰", base: "#100e0c", panel: "#171412", line: "#3d352a" },
  { value: "light", label: "Light 浅色", base: "#f2f4f7", panel: "#ffffff", line: "#bfc9d6" }
];

const ACCENTS: { value: AccentName; label: string; color: string }[] = [
  { value: "gold", label: "金", color: "#f0b90b" },
  { value: "blue", label: "蓝", color: "#4da3ff" },
  { value: "teal", label: "青", color: "#2dd4bf" },
  { value: "pink", label: "粉", color: "#ff7ab8" }
];

const SCHEMES: { value: SchemeName; label: string; desc: string }[] = [
  { value: "green-up", label: "绿涨红跌", desc: "欧美/台股习惯" },
  { value: "red-up", label: "红涨绿跌", desc: "大陆行情习惯" }
];

const SCALES = [90, 100, 110];

export function ThemeSettingsPanel() {
  const theme = useThemeStore((s) => s.theme);
  const accent = useThemeStore((s) => s.accent);
  const scheme = useThemeStore((s) => s.scheme);
  const scale = useThemeStore((s) => s.scale);
  const setTheme = useThemeStore((s) => s.setTheme);
  const setAccent = useThemeStore((s) => s.setAccent);
  const setScheme = useThemeStore((s) => s.setScheme);
  const setScale = useThemeStore((s) => s.setScale);
  const reset = useThemeStore((s) => s.reset);

  return (
      <div className="space-y-5">
        <section>
          <SectionLabel>外观主题</SectionLabel>
          <div className="grid grid-cols-4 gap-2">
            {THEMES.map((t) => (
              <button
                key={t.value}
                type="button"
                onClick={() => setTheme(t.value)}
                className={cn(
                  "border p-2 text-left cursor-pointer transition-colors",
                  theme === t.value ? "border-accent bg-panel2" : "border-line2 bg-panel hover:bg-panel2"
                )}
              >
                <span className="flex gap-1 mb-2">
                  <span className="h-5 flex-1 border border-line2" style={{ background: t.base }} />
                  <span className="h-5 flex-1 border" style={{ background: t.panel, borderColor: t.line }} />
                </span>
                <span className="flex items-center gap-1 text-[11px] font-semibold text-body">
                  {t.label}
                  {theme === t.value ? <Check className="w-3 h-3 text-accent" /> : null}
                </span>
              </button>
            ))}
          </div>
        </section>

        <section>
          <SectionLabel>强调色</SectionLabel>
          <div className="flex items-center gap-2">
            {ACCENTS.map((a) => (
              <Tooltip key={a.value} label={a.label}>
                <button
                  type="button"
                  aria-label={"强调色 " + a.label}
                  onClick={() => setAccent(a.value)}
                  className={cn(
                    "w-8 h-8 border flex items-center justify-center cursor-pointer transition-transform hover:scale-105",
                    accent === a.value ? "border-primary" : "border-line2"
                  )}
                  style={{ background: a.color }}
                >
                  {accent === a.value ? <Check className="w-4 h-4 text-black" /> : null}
                </button>
              </Tooltip>
            ))}
            <span className="text-[11px] text-muted ml-1">选中/高亮/十字光标等强调元素</span>
          </div>
        </section>

        <section>
          <SectionLabel>涨跌配色</SectionLabel>
          <div className="grid grid-cols-2 gap-2">
            {SCHEMES.map((s) => (
              <button
                key={s.value}
                type="button"
                onClick={() => setScheme(s.value)}
                className={cn(
                  "border px-3 py-2 text-left cursor-pointer transition-colors",
                  scheme === s.value ? "border-accent bg-panel2" : "border-line2 bg-panel hover:bg-panel2"
                )}
              >
                <span className="block text-[11px] font-bold">
                  <span style={{ color: s.value === "green-up" ? "#0ecb81" : "#f6465d" }}>▲ 涨</span>{" "}
                  <span style={{ color: s.value === "green-up" ? "#f6465d" : "#0ecb81" }}>▼ 跌</span>{" "}
                  <span className="text-body">{s.label}</span>
                </span>
                <span className="block text-[10px] text-faint mt-0.5">{s.desc}（表格/图表/盈亏同步切换）</span>
              </button>
            ))}
          </div>
        </section>

        <section>
          <SectionLabel>界面缩放</SectionLabel>
          <div className="flex items-center gap-2">
            <Segmented
              variant="primary"
              ariaLabel="界面缩放"
              options={SCALES.map((v) => ({ value: String(v), label: `${v}%` }))}
              value={String(scale)}
              onChange={(v) => setScale(Number(v))}
            />
            <span className="text-[11px] text-muted">大屏可放大，拥挤时可缩小</span>
          </div>
        </section>

        <div className="flex items-center justify-between border-t border-line pt-3">
          <span className="text-[10px] text-faint">设置保存在本浏览器，刷新后仍生效</span>
          <Button variant="outline" size="sm" onClick={reset}>
            恢复默认
          </Button>
        </div>
      </div>
  );
}

export default function ThemeSettings({ open, onClose }: { open: boolean; onClose: () => void }) {
  return (
    <Dialog open={open} onClose={onClose} title="界面设置" widthClass="w-[460px]">
      <ThemeSettingsPanel />
    </Dialog>
  );
}

function SectionLabel({ children }: { children: React.ReactNode }) {
  return <div className="text-[11px] font-bold tracking-[0.14em] uppercase text-body mb-2">{children}</div>;
}
