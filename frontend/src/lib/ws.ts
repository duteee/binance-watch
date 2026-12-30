import { api } from "./api.ts";
import { useStore } from "./store.ts";
import { useLogStore } from "./logStore.ts";
import { clientLog } from "./logger.ts";
import type { ActiveTarget, AuditEvent, LogEntry, Order, Position, Signal, Status, TerminalFrame, TradeRecord, WsMessage } from "./types";

// A mount owns its socket, fallback polling and reconnect timer. Closing a
// previous mount (including React StrictMode cleanup) cannot start a new one.
export function connectTerminal() {
  let socket: WebSocket | undefined;
  let retry: number | undefined;
  let attempts = 0;
  let stopped = false;
  let polling = false;
  let generation = 0;
  const store = useStore.getState();

  // 只报告额外的浏览需求，订阅范围由服务端决定。重连后要为新连接重新声明。
  let reportedView = "";
  function sendView() {
    if (!socket || socket.readyState !== WebSocket.OPEN) return;
    const { status, selected } = useStore.getState();
    const symbol = status?.universe === "futures" ? selected : "";
    if (symbol === reportedView) return;
    socket.send(JSON.stringify({ type: "view", symbol }));
    reportedView = symbol;
  }
  const unsubscribe = useStore.subscribe((state, prev) => {
    if (state.selected !== prev.selected || state.status?.universe !== prev.status?.universe) sendView();
  });

  function backfill() {
    if (stopped) return;
    const signal = AbortSignal.timeout(9000);
    function load<T>(request: Promise<T>, apply: (value: T) => void) {
      void request.then((value) => { if (!stopped && !useStore.getState().accountChanging) apply(value); }).catch(() => undefined);
    }
    load(api.orders(200, signal), store.setOrders);
    load(api.signals(200, signal), store.setSignals);
    load(api.trades(300, signal), store.setTrades);
    load(api.audit(500, signal), store.setAudits);
  }

  async function poll() {
    if (stopped || polling || useStore.getState().wsConnected) return;
    polling = true;
    const start = generation;
    try {
      const signal = AbortSignal.timeout(9000);
      const frame = await api.snapshot(signal);
      if (stopped || start !== generation) return;
      store.pushSnapshot(frame);
      const targets = await api.activeTargets(signal);
      if (!stopped && start === generation && useStore.getState().status?.universe === frame.status.universe) {
        store.setActiveTargets(targets);
      }
    } catch {
      // The HTTP client throttles failed requests. Retry on the next tick.
    } finally {
      polling = false;
    }
  }

  function retryConnection() {
    if (stopped) return;
    store.setWs(false);
    const delay = Math.min(15000, 1000 * 1.6 ** attempts++);
    clientLog("WARN", "ws", "WebSocket 断开，已安排重连", { attempt: attempts, delayMs: Math.round(delay) });
    retry = window.setTimeout(connect, delay);
    void poll();
  }

  function connect() {
    if (stopped) return;
    const proto = window.location.protocol === "https:" ? "wss:" : "ws:";
    let ws: WebSocket;
    try {
      ws = new WebSocket(proto + "//" + window.location.host + "/ws");
    } catch {
      retryConnection();
      return;
    }
    socket = ws;
    ws.onopen = () => {
      if (socket !== ws) return;
      generation++;
      attempts = 0;
      store.setWs(true);
      reportedView = "";
      sendView();
      backfill();
      clientLog("INFO", "ws", "WebSocket 已连接");
    };
    ws.onclose = () => {
      if (socket !== ws) return;
      socket = undefined;
      generation++;
      retryConnection();
    };
    ws.onerror = () => ws.close();
    ws.onmessage = (ev) => {
      if (socket !== ws) return;
      let msg: WsMessage;
      try {
        msg = JSON.parse(String(ev.data)) as WsMessage;
      } catch {
        return;
      }
      if (msg.type === "statusPing") {
        void api.status().then((status) => { if (socket === ws) store.setStatus(status); }).catch(() => undefined);
      } else {
        receive(msg);
      }
    };
  }

  connect();
  const timer = window.setInterval(() => void poll(), 2000);
  // The four event histories are larger than a snapshot. Refresh them at a
  // lower frequency even if snapshot requests are failing independently.
  const historyTimer = window.setInterval(() => {
    if (!useStore.getState().wsConnected) backfill();
  }, 10000);
  // A browser without WS access can still use the terminal via REST.
  const fallback = window.setTimeout(() => {
    if (!stopped && !useStore.getState().wsConnected) {
      backfill();
      void poll();
    }
  }, 500);
  return () => {
    stopped = true;
    unsubscribe();
    window.clearInterval(timer);
    window.clearInterval(historyTimer);
    window.clearTimeout(fallback);
    window.clearTimeout(retry);
    const old = socket;
    socket = undefined;
    old?.close();
    store.setWs(false);
  };
}

function receive(msg: WsMessage) {
  const st = useStore.getState();
  if (st.accountChanging) return;
  // 状态帧通过内容校验切换。普通事件不能建立或更改账户身份，首帧前的错期事件也应丢弃。
  if (msg.type !== "snapshot" && msg.type !== "status" && msg.type !== "log") {
    const expected = st.status?.accountRevision ?? st.initialRevision ?? undefined;
    if ((!st.status && !expected) || msg.accountRevision !== expected) return;
  }
  switch (msg.type) {
    case "snapshot": {
      const frame = msg.data as TerminalFrame;
      if (frame?.status && Array.isArray(frame.symbols) && Array.isArray(frame.positions)) st.pushSnapshot(frame);
      break;
    }
    case "signal": st.pushSignal(msg.data as Signal); break;
    case "order": st.pushOrder(msg.data as Order); break;
    case "positions": st.setPositions(msg.data as Position[]); break;
    case "activeTargets": st.setActiveTargets((msg.data as ActiveTarget[]) ?? []); break;
    case "trade": st.pushTrade(msg.data as TradeRecord); break;
    case "audit": st.pushAudit(msg.data as AuditEvent); break;
    case "status": st.setStatus(msg.data as Status); break;
    case "log": {
      const e = msg.data as LogEntry;
      if (e?.source) useLogStore.getState().addBackend(e);
    }
  }
}
