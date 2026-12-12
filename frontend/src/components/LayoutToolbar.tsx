import { useEffect, useRef, useState } from "react";
import { Check, ChevronDown, Lock, RotateCcw, Save, Trash2, Unlock } from "lucide-react";
import { BUILTIN_PRESETS, collectPanels, useLayoutStore } from "../lib/layoutStore";
import { PANEL_IDS, PANEL_META } from "./DockWorkspace";
import { cn } from "../lib/utils";
import { Tooltip } from "./ui/tooltip";

/**
 * 布局工具栏（窗口系统的一级入口）：预设布局（下拉）/ 面板显示开关（下拉菜单）/
 * 币种条模式 / 锁定 / 存为自定义预设。预设名只在下拉里占位，常驻栏只留两个入口按钮省空间。
 * 全部状态在 layoutStore 并落 localStorage，刷新后恢复（含手动拖拽结果）。
 */

export default function LayoutToolbar() {
  const activePresetId = useLayoutStore((s) => s.activePresetId);
  const applyPreset = useLayoutStore((s) => s.applyPreset);
  const applyCustom = useLayoutStore((s) => s.applyCustom);
  const saveCustom = useLayoutStore((s) => s.saveCustom);
  const deleteCustom = useLayoutStore((s) => s.deleteCustom);
  const customPresets = useLayoutStore((s) => s.customPresets);
  const resetToBuiltin = useLayoutStore((s) => s.resetToBuiltin);
  const togglePanel = useLayoutStore((s) => s.togglePanel);
  const tree = useLayoutStore((s) => s.tree);
  const floats = useLayoutStore((s) => s.floats);
  const locked = useLayoutStore((s) => s.locked);
  const setLocked = useLayoutStore((s) => s.setLocked);
  const [saving, setSaving] = useState(false);
  const [saveName, setSaveName] = useState("");
  const [panelMenuOpen, setPanelMenuOpen] = useState(false);
  const panelMenuRef = useRef<HTMLDivElement>(null);

  // 面板下拉：点外部/Esc 关闭（菜单内点击不关，便于连续切换多个面板）
  useEffect(() => {
    if (!panelMenuOpen) return;
    const onDown = (e: MouseEvent) => {
      if (panelMenuRef.current && !panelMenuRef.current.contains(e.target as Node)) setPanelMenuOpen(false);
    };
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape") setPanelMenuOpen(false); };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
    };
  }, [panelMenuOpen]);

  const openPanels = collectPanels(tree);
  const isPanelOpen = (id: string) =>
    openPanels.includes(id as never) || floats.some((f) => f.panel === id);
  const openCount = PANEL_IDS.filter((id) => isPanelOpen(id)).length;
  // 预设布局下拉值：builtin:<id> / custom:<名> / ""=手动调整后的当前布局（未套用任何预设）
  const presetValue = activePresetId ? (activePresetId.startsWith("custom:") ? activePresetId : "builtin:" + activePresetId) : "";
  const onPresetChange = (v: string) => {
    if (v.startsWith("builtin:")) {
      const p = BUILTIN_PRESETS.find((x) => x.id === v.slice(8));
      if (p) applyPreset(p);
    } else if (v.startsWith("custom:")) {
      applyCustom(v.slice(7));
    }
  };

  const doSave = () => {
    const name = saveName.trim();
    if (!name) return;
    saveCustom(name);
    setSaveName("");
    setSaving(false);
  };

  return (
    <div className="flex min-h-9 shrink-0 flex-wrap items-center gap-x-2 gap-y-1 border-b border-line bg-panel px-2 py-1">
      <label className="flex shrink-0 items-center gap-1.5">
        <span className="text-[10px] font-bold uppercase tracking-[0.14em] text-faint">预设布局</span>
        <select
          aria-label="预设布局"
          title="选择预设布局（套用后可再拖拽微调，微调后这里显示「当前布局」）"
          value={presetValue}
          onChange={(e) => onPresetChange(e.target.value)}
          className="h-6 w-[150px] border border-line2 bg-input px-1.5 text-[11px] font-semibold text-body cursor-pointer"
        >
          <option value="" hidden>当前布局</option>
          <optgroup label="预设布局">
            {BUILTIN_PRESETS.map((p) => (
              <option key={p.id} value={"builtin:" + p.id} title={p.desc}>{p.name}</option>
            ))}
          </optgroup>
          {customPresets.length > 0 ? (
            <optgroup label="自定义布局">
              {customPresets.map((c) => (
                <option key={c.name} value={"custom:" + c.name}>{c.name}</option>
              ))}
            </optgroup>
          ) : null}
        </select>
      </label>

      <span className="h-4 w-px shrink-0 bg-line2" />
      <div className="relative shrink-0" ref={panelMenuRef}>
        <Tooltip placement="bottom" label="显示/隐藏窗口面板（活跃目标池、币种监控、走势图、持仓、复盘留痕）">
          <button
            type="button"
            aria-haspopup="menu"
            aria-expanded={panelMenuOpen}
            onClick={() => setPanelMenuOpen((v) => !v)}
            className={cn(
              "flex h-6 items-center gap-1 border px-2 text-[11px] font-semibold cursor-pointer whitespace-nowrap",
              panelMenuOpen ? "border-accent text-accent" : "border-line2 text-muted hover:text-body"
            )}
          >
            面板
            <span className="text-[10px] tabular-nums text-faint">{openCount}/{PANEL_IDS.length}</span>
            <ChevronDown className={cn("h-3 w-3 transition-transform", panelMenuOpen && "rotate-180")} />
          </button>
        </Tooltip>
        {panelMenuOpen ? (
          <div role="menu" className="absolute left-0 top-full z-50 mt-1 w-48 border border-line2 bg-raised py-1 shadow-xl">
            <div className="px-2 py-1 text-[10px] text-faint">点击切换窗口显示 / 隐藏</div>
            {PANEL_IDS.map((id) => {
              const M = PANEL_META[id];
              const I = M.icon;
              const open = isPanelOpen(id);
              return (
                <button
                  key={id}
                  type="button"
                  role="menuitemcheckbox"
                  aria-checked={open}
                  title={open ? "隐藏" + M.title + "窗口" : "显示" + M.title + "窗口"}
                  onClick={() => togglePanel(id)}
                  className="flex w-full items-center gap-2 px-2 py-1.5 text-left text-[11px] hover:bg-panel2 cursor-pointer"
                >
                  {open ? <Check className="h-3.5 w-3.5 shrink-0 text-accent" /> : <span className="h-3.5 w-3.5 shrink-0" />}
                  <I className={cn("h-3.5 w-3.5 shrink-0", open ? "text-accent" : "text-faint")} />
                  <span className={open ? "font-semibold text-primary" : "text-muted"}>{M.title}</span>
                  <span className="ml-auto text-[10px] text-faint">{open ? "已显示" : "已隐藏"}</span>
                </button>
              );
            })}
          </div>
        ) : null}
      </div>

      <span className="ml-auto flex shrink-0 items-center gap-1">
        {activePresetId?.startsWith("custom:") ? (
            <Tooltip placement="bottom" label="删除当前选中的自定义布局">
              <button
                type="button"
                aria-label="删除当前选中的自定义布局"
                onClick={() => { if (activePresetId?.startsWith("custom:")) deleteCustom(activePresetId.slice(7)); }}
                className="flex h-6 w-6 items-center justify-center border border-line2 text-faint hover:text-danger cursor-pointer"
              >
                <Trash2 className="h-3.5 w-3.5" />
              </button>
            </Tooltip>
        ) : null}

        {saving ? (
          <span className="flex items-center gap-1">
            <input
              autoFocus
              value={saveName}
              onChange={(e) => setSaveName(e.target.value)}
              onKeyDown={(e) => { if (e.key === "Enter") doSave(); if (e.key === "Escape") setSaving(false); }}
              placeholder="布局名，如 晚间盯盘"
              className="h-6 w-36 border border-accent bg-input px-1.5 text-[11px] text-primary"
            />
            <button type="button" onClick={doSave} className="h-6 bg-accent px-2 text-[11px] font-bold text-black cursor-pointer">保存</button>
            <button type="button" onClick={() => setSaving(false)} className="h-6 border border-line2 px-2 text-[11px] text-muted cursor-pointer">取消</button>
          </span>
        ) : (
          <Tooltip placement="bottom" label="把当前布局存为自定义预设">
            <button
              type="button"
              aria-label="存为自定义预设"
              onClick={() => setSaving(true)}
              className="flex h-6 w-6 items-center justify-center border border-line2 text-muted hover:text-body cursor-pointer"
            >
              <Save className="h-3.5 w-3.5" />
            </button>
          </Tooltip>
        )}

        <Tooltip placement="bottom" label={locked ? "布局已锁定，点按解锁（拖拽/吸附/缩放分隔条）" : "锁定布局，防误拖"}>
          <button
            type="button"
            aria-label={locked ? "解锁布局" : "锁定布局"}
            onClick={() => setLocked(!locked)}
            className={cn(
              "flex h-6 w-6 items-center justify-center border cursor-pointer",
              locked ? "border-accent text-accent" : "border-line2 text-muted hover:text-body"
            )}
          >
            {locked ? <Lock className="h-3.5 w-3.5" /> : <Unlock className="h-3.5 w-3.5" />}
          </button>
        </Tooltip>

        <Tooltip placement="bottom" label="重置为默认「大屏走势」布局（自定义预设不受影响）">
          <button
            type="button"
            aria-label="重置为默认大屏走势布局"
            onClick={() => resetToBuiltin()}
            className="flex h-6 w-6 items-center justify-center border border-line2 text-muted hover:text-danger cursor-pointer"
          >
            <RotateCcw className="h-3.5 w-3.5" />
          </button>
        </Tooltip>
      </span>
    </div>
  );
}
