import { lazy, Suspense, useEffect, useState } from "react";
import Header from "./components/Header";
import DockWorkspace from "./components/DockWorkspace";
import Footer from "./components/Footer";
import { useControlCenter } from "./components/useControlCenter";
import { useRiskActions } from "./components/useRiskActions";
import { useThemeStore } from "./lib/theme";
import { connectTerminal } from "./lib/ws";
import { useStore } from "./lib/store";

const StrategyLib = lazy(() => import("./components/StrategyLib"));

export default function App() {
  const center = useControlCenter();
  const risk = useRiskActions(center.page === "overview", center.showReceipt);
  const [stratLibOpen, setStratLibOpen] = useState(false);

  const uiScale = useThemeStore((s) => s.scale);
  const accountChanging = useStore((s) => s.accountChanging);
  useEffect(() => {
    if (!accountChanging) return connectTerminal();
  }, [accountChanging]);

  if (accountChanging) {
    return (
      <main className="h-screen bg-base text-primary flex items-center justify-center gap-3 text-sm">
        <p role="status">账户已更改，正在重新载入账本…</p>
        <button className="text-accent underline" onClick={() => window.location.reload()}>刷新页面</button>
      </main>
    );
  }

  return (
    <div
      className="terminal-root flex flex-col bg-base text-primary overflow-hidden"
      style={{ "--terminal-scale": uiScale / 100 } as React.CSSProperties}
    >
      <Header center={center} risk={risk} onOpenStrategies={() => setStratLibOpen(true)} />
      <main className="flex-1 min-h-0 min-w-0 p-2" hidden={!!center.page} inert={!!center.page}>
        <DockWorkspace />
      </main>
      <Footer />
      {stratLibOpen && (
        <Suspense fallback={null}>
          <StrategyLib onClose={() => setStratLibOpen(false)} />
        </Suspense>
      )}
    </div>
  );
}
