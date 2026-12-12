import { create } from "zustand";

// 界面定制状态：主题（obsidian/midnight/graphite）× 强调色 × 涨跌配色 × 界面缩放。
// 全部以 CSS 变量实现（见 index.css [data-theme]/[data-accent]/[data-scheme]），
// 设置即时生效并持久化 localStorage；图表 Canvas 通过 chartColors() 读取同一批变量。
export type ThemeName = "obsidian" | "midnight" | "graphite" | "light";
export type AccentName = "gold" | "blue" | "teal" | "pink";
export type SchemeName = "green-up" | "red-up";

const THEME_DEFAULTS = { theme: "obsidian", accent: "gold", scheme: "green-up", scale: 100 } as const;

interface ThemeState {
  theme: ThemeName;
  accent: AccentName;
  scheme: SchemeName;
  /** 界面缩放百分比（90 / 100 / 110） */
  scale: number;
  setTheme: (theme: ThemeName) => void;
  setAccent: (accent: AccentName) => void;
  setScheme: (scheme: SchemeName) => void;
  setScale: (scale: number) => void;
  reset: () => void;
}

const KEYS = {
  theme: "bt-ui-theme",
  accent: "bt-ui-accent",
  scheme: "bt-ui-scheme",
  scale: "bt-ui-scale"
} as const;

function loadStr(key: string, allowed: readonly string[], def: string): string {
  try {
    const v = localStorage.getItem(key);
    if (v && allowed.includes(v)) return v;
  } catch { /* localStorage 不可用时用默认值 */ }
  return def;
}

function loadScale(): number {
  try {
    const v = parseInt(localStorage.getItem(KEYS.scale) ?? "", 10);
    if (v === 90 || v === 100 || v === 110) return v;
  } catch { /* ignore */ }
  return THEME_DEFAULTS.scale;
}

function persist(key: string, value: string) {
  try { localStorage.setItem(key, value); } catch { /* ignore */ }
}

type ThemeValues = Pick<ThemeState, "theme" | "accent" | "scheme">;

function applyToDocument(v: ThemeValues) {
  if (typeof document === "undefined") return;
  const root = document.documentElement;
  root.dataset.theme = v.theme;
  root.dataset.accent = v.accent;
  root.dataset.scheme = v.scheme;
}

function initialValues(): ThemeState {
  const values = {
    theme: loadStr(KEYS.theme, ["obsidian", "midnight", "graphite", "light"], THEME_DEFAULTS.theme) as ThemeName,
    accent: loadStr(KEYS.accent, ["gold", "blue", "teal", "pink"], THEME_DEFAULTS.accent) as AccentName,
    scheme: loadStr(KEYS.scheme, ["green-up", "red-up"], THEME_DEFAULTS.scheme) as SchemeName,
    scale: loadScale()
  };
  applyToDocument(values);
  return { ...values, setTheme, setAccent, setScheme, setScale, reset } as ThemeState;
}

function setTheme(theme: ThemeName) {
  persist(KEYS.theme, theme);
  useThemeStore.setState((s) => {
    applyToDocument({ theme, accent: s.accent, scheme: s.scheme });
    return { theme };
  });
}
function setAccent(accent: AccentName) {
  persist(KEYS.accent, accent);
  useThemeStore.setState((s) => {
    applyToDocument({ theme: s.theme, accent, scheme: s.scheme });
    return { accent };
  });
}
function setScheme(scheme: SchemeName) {
  persist(KEYS.scheme, scheme);
  useThemeStore.setState((s) => {
    applyToDocument({ theme: s.theme, accent: s.accent, scheme });
    return { scheme };
  });
}
function setScale(scale: number) {
  persist(KEYS.scale, String(scale));
  useThemeStore.setState({ scale });
}
function reset() {
  applyToDocument(THEME_DEFAULTS);
  persist(KEYS.theme, THEME_DEFAULTS.theme);
  persist(KEYS.accent, THEME_DEFAULTS.accent);
  persist(KEYS.scheme, THEME_DEFAULTS.scheme);
  persist(KEYS.scale, String(THEME_DEFAULTS.scale));
  useThemeStore.setState({ ...THEME_DEFAULTS });
}

export const useThemeStore = create<ThemeState>(() => initialValues());

/** 读取 CSS 变量当前生效值（供 Canvas/SVG 等非 CSS 通道同步主题）。 */
function cssVar(name: string): string {
  if (typeof document === "undefined") return "";
  return getComputedStyle(document.documentElement).getPropertyValue(name).trim();
}

interface ChartColors {
  line: string;
  line2: string;
  faint: string;
  up: string;
  down: string;
  accent: string;
}

/** 图表配色：与界面同源于 --c-* 令牌，保证主题/强调色/红绿交换同步生效。 */
export function chartColors(): ChartColors {
  return {
    line: cssVar("--c-line") || "#21262e",
    line2: cssVar("--c-line2") || "#2b3139",
    faint: cssVar("--c-faint") || "#5e6673",
    up: cssVar("--c-up") || "#0ecb81",
    down: cssVar("--c-down") || "#f6465d",
    accent: cssVar("--c-accent") || "#f0b90b"
  };
}
