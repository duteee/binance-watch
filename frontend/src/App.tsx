import { useEffect, useState } from "react";
import Header from "./components/Header";
import LayoutToolbar from "./components/LayoutToolbar";
import DockWorkspace from "./components/DockWorkspace";
import Footer from "./components/Footer";
import StrategyDrawer from "./components/StrategyDrawer";
import StrategyLib, { StrategyErrorBoundary } from "./components/StrategyLib";
import { useThemeStore } from "./lib/theme";
import { connectTerminal } from "./lib/ws";

export default function App() {
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [stratLibOpen, setStratLibOpen] = useState(false);

  const uiScale = useThemeStore((s) => s.scale);
  useEffect(connectTerminal, []);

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
