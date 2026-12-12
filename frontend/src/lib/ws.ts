import { api } from "./api";
import { useStore } from "./store";
import { useLogStore } from "./logStore";
import { clientLog } from "./logger";
import type { ActiveTarget, AuditEvent, LogEntry, Order, Position, Signal, Snapshot, Status, TradeRecord, WsMessage } from "./types";

let socket: WebSocket | null = null;
let retryTimer: number | undefined;
let attempts = 0;
let stopped = false;

function scheduleReconnect() {
  if (stopped) return;
  attempts += 1;
  const delay = Math.min(15000, 1000 * Math.pow(1.6, attempts));
  clientLog("WARN", "ws", "WebSocket 断开，已安排重连（期间 REST 兜底）", { attempt: attempts, delayMs: Math.round(delay) });
  retryTimer = window.setTimeout(connect, delay);
}

export function connectWS() {
  stopped = false;
  connect();
}

export function disconnectWS() {
  stopped = true;
  if (retryTimer) window.clearTimeout(retryTimer);
  if (socket) {
    socket.close();
    socket = null;
  }
}

// connect 建立 WebSocket 并在断开后指数退避重连（1s 起、上限 15s，成功连接后计数清零）；
// 断线期间的快照与状态由 App 的 REST 兜底轮询覆盖。
function connect() {
  const proto = window.location.protocol === "https:" ? "wss:" : "ws:";
  const url = proto + "//" + window.location.host + "/ws";
  const ws = new WebSocket(url);
  socket = ws;
  const store = useStore.getState();

  ws.onopen = () => {
    attempts = 0;
    store.setWs(true);
    clientLog("INFO", "ws", "WebSocket 已连接");
  };
  ws.onclose = () => {
    store.setWs(false);
    if (socket === ws) socket = null;
    scheduleReconnect();
  };
  ws.onerror = () => {
    try { ws.close(); } catch { /* ignore */ }
  };
  ws.onmessage = (ev) => {
    let msg: WsMessage;
    try {
      msg = JSON.parse(String(ev.data)) as WsMessage;
    } catch {
      return;
    }
    const st = useStore.getState();
    if (msg.type === "snapshot") {
      const d = msg.data as { symbols: Snapshot[]; status: Status };
      if (d && d.symbols) st.pushSnapshot(d.symbols, d.status);
    } else if (msg.type === "signal") {
      st.pushSignal(msg.data as Signal);
    } else if (msg.type === "order") {
      st.pushOrder(msg.data as Order);
    } else if (msg.type === "positions") {
      st.setPositions(msg.data as Position[]);
    } else if (msg.type === "activeTargets") {
      st.setActiveTargets((msg.data as ActiveTarget[]) ?? []);
    } else if (msg.type === "trade") {
      st.pushTrade(msg.data as TradeRecord);
    } else if (msg.type === "audit") {
      st.pushAudit(msg.data as AuditEvent);
    } else if (msg.type === "status") {
      st.setStatus(msg.data as Status);
    } else if (msg.type === "log") {
      const e = msg.data as LogEntry;
      if (e && e.source) useLogStore.getState().addBackend(e);
    } else if (msg.type === "statusPing") {
      api.status().then(st.setStatus).catch(() => undefined);
    }
  };
}
