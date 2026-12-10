import { useEffect, useState } from "react";
import Header from "./components/Header";
import ScannerTable from "./components/ScannerTable";
import ChartPanel from "./components/ChartPanel";
import PositionsPanel from "./components/PositionsPanel";
import LogsPanel from "./components/LogsPanel";
import StrategyDrawer from "./components/StrategyDrawer";
import { api } from "./lib/api";
import { useStore } from "./lib/store";
import { connectWS, disconnectWS } from "./lib/ws";

export default function App() {
  const [drawerOpen, setDrawerOpen] = useState(false);
  const setOrders = useStore((s) => s.setOrders);
  const setSignals = useStore((s) => s.setSignals);
  const setPositions = useStore((s) => s.setPositions);
  const pushSnapshot = useStore((s) => s.pushSnapshot);

  useEffect(() => {
    connectWS();
    // 首屏 REST 种子数据（WS snapshot 到达后接管实时推送）
    api.orders(100).then(setOrders).catch(() => undefined);
    api.signals(100).then(setSignals).catch(() => undefined);
    api.positions().then(setPositions).catch(() => undefined);
    api.status().then((status) =>
      api.symbols().then((symbols) => pushSnapshot(symbols, status)).catch(() => undefined)
    ).catch(() => undefined);
    return () => disconnectWS();
  }, [setOrders, setSignals, setPositions, pushSnapshot]);

  // WS 断开时 REST 兜底轮询（2s）
  useEffect(() => {
    const t = window.setInterval(() => {
      if (useStore.getState().wsConnected) return;
      api.status()
        .then((status) => api.symbols().then((symbols) => pushSnapshot(symbols, status)))
        .catch(() => undefined);
      api.positions().then(setPositions).catch(() => undefined);
    }, 2000);
    return () => window.clearInterval(t);
  }, [pushSnapshot, setPositions]);

  return (
    <div className="h-screen flex flex-col bg-[#0b0e11] text-slate-100 overflow-hidden">
      <Header onOpenConfig={() => setDrawerOpen(true)} />
      <main className="flex-1 min-h-0 flex flex-col gap-2 p-2">
        <div className="flex-1 min-h-0 flex gap-2">
          <div className="flex-1 min-w-0 flex">
            <ScannerTable />
          </div>
          <div className="w-[420px] shrink-0 flex flex-col gap-2 min-h-0">
            <ChartPanel />
            <PositionsPanel />
          </div>
        </div>
        <LogsPanel />
      </main>
      <StrategyDrawer open={drawerOpen} onClose={() => setDrawerOpen(false)} />
    </div>
  );
}
