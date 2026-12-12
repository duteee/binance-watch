import { useEffect, useRef, useState } from "react";
import Header from "./components/Header";
import LayoutToolbar from "./components/LayoutToolbar";
import DockWorkspace from "./components/DockWorkspace";
import Footer from "./components/Footer";
import StrategyDrawer from "./components/StrategyDrawer";
import StrategyLib, { StrategyErrorBoundary } from "./components/StrategyLib";
import { api } from "./lib/api";
import { useStore } from "./lib/store";
import { useThemeStore } from "./lib/theme";
import { connectWS, disconnectWS } from "./lib/ws";
import { logWarn } from "./lib/logger";

/**
 * 应用外壳：页头（真实交易状态/操作）+ 布局工具栏 + Dock 工作区。
 * 布局本身（窗口停靠树/浮窗/预设/锁定）全部归 frontend/src/lib/layoutStore.ts，
 * 面板渲染与拖拽交互归 components/DockWorkspace.tsx；本组件只负责数据接入
 * （WS 生命周期 + REST 兜底轮询），不再持有任何尺寸状态——旧实现的
 * 左栏占比/图表高/日志高三组写死尺寸已废弃，统一由布局树表达。
 */
export default function App() {
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [stratLibOpen, setStratLibOpen] = useState(false);

  const setOrders = useStore((s) => s.setOrders);
  const setSignals = useStore((s) => s.setSignals);
  const setPositions = useStore((s) => s.setPositions);
  const setActiveTargets = useStore((s) => s.setActiveTargets);
  const setTrades = useStore((s) => s.setTrades);
  const setAudits = useStore((s) => s.setAudits);
  const pushSnapshot = useStore((s) => s.pushSnapshot);
  const uiScale = useThemeStore((s) => s.scale);
  const lastRestLogRef = useRef(0);
  // REST 兜底失败上报（节流 30s）：断线期间每 2s 轮询，避免日志被同一错误刷屏。
  const restFailLog = (e: unknown) => {
    const now = Date.now();
    if (now - lastRestLogRef.current < 30000) return;
    lastRestLogRef.current = now;
    logWarn("app", "REST 兜底拉取失败（WS 断开期间状态可能滞后）", { err: e instanceof Error ? e.message : String(e) });
  };

  useEffect(() => {
    connectWS();
    api.orders(100).then(setOrders).catch(() => undefined);
    api.signals(100).then(setSignals).catch(() => undefined);
    api.positions().then(setPositions).catch(() => undefined);
    api.activeTargets().then(setActiveTargets).catch(() => undefined);
    api.trades(200).then(setTrades).catch(() => undefined);
    api.audit(300).then(setAudits).catch(() => undefined);
    api.status().then((status) =>
      api.symbols().then((symbols) => pushSnapshot(symbols, status)).catch(() => undefined)
    ).catch(() => undefined);
    return () => disconnectWS();
  }, [setOrders, setSignals, setPositions, setActiveTargets, setTrades, setAudits, pushSnapshot]);

  // WS 断开时 REST 兜底轮询（2s）
  useEffect(() => {
    const t = window.setInterval(() => {
      if (useStore.getState().wsConnected) return;
      api.status()
        .then((status) => api.symbols().then((symbols) => pushSnapshot(symbols, status)))
        .catch(restFailLog);
      api.positions().then(setPositions).catch(restFailLog);
    }, 2000);
    return () => window.clearInterval(t);
  }, [pushSnapshot, setPositions, restFailLog]);

  return (
    <div
      className="h-screen flex flex-col bg-base text-primary overflow-hidden"
      style={{ zoom: uiScale / 100 } as React.CSSProperties}
    >
      <Header onOpenConfig={() => setDrawerOpen(true)} onOpenStrategies={() => setStratLibOpen(true)} />
      <LayoutToolbar />
      <main className="flex-1 min-h-0 min-w-0 p-2">
        <DockWorkspace />
      </main>
      <Footer />
      <StrategyDrawer open={drawerOpen} onClose={() => setDrawerOpen(false)} />
      <StrategyErrorBoundary key={stratLibOpen ? "open" : "closed"} onClose={() => setStratLibOpen(false)}>
        <StrategyLib open={stratLibOpen} onClose={() => setStratLibOpen(false)} />
      </StrategyErrorBoundary>
    </div>
  );
}
