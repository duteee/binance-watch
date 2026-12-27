import test from "node:test";
import assert from "node:assert/strict";
import { api } from "../src/lib/api.ts";
import { connectTerminal } from "../src/lib/ws.ts";
import { useStore } from "../src/lib/store.ts";
import { useLogStore } from "../src/lib/logStore.ts";

const frame = (universe, price, second) => ({
  status: { universe, ts: "2026-01-01T00:00:0" + second + "Z" },
  symbols: [{ symbol: "BTCUSDT", price }],
  positions: [{ symbol: "BTCUSDT", entryPrice: price }],
});

test("a market switch clears the old selection, positions and price history", () => {
  const state = useStore.getState();
  state.pushSnapshot(frame("spot", 50, 1));
  state.setActiveTargets([{ symbol: "BTCUSDT" }]);
  state.setStatus(frame("futures", 60, 2).status);
  assert.equal(useStore.getState().selected, "");
  assert.deepEqual(useStore.getState().activeTargets, []);
  assert.deepEqual(useStore.getState().positions, []);
  state.pushSnapshot(frame("futures", 70, 3));
  state.pushSnapshot(frame("spot", 40, 1));
  assert.deepEqual(useStore.getState().priceHistory.BTCUSDT, [70]);
  assert.equal(useStore.getState().positions[0].entryPrice, 70);
});

test("repeated log history preserves events that arrived over the socket", () => {
  const logs = useLogStore.getState();
  logs.clear();
  const event = { ts: "2026-01-01T00:00:01Z", seq: 2 };
  logs.addBackend(event);
  const history = [{ ...event, seq: 1 }, event];
  logs.hydrateBackend(history);
  logs.hydrateBackend(history);
  assert.equal(useLogStore.getState().entries.length, 2);
});

test("cleanup cancels reconnects, late fallback cannot overwrite WS, reconnect merges missed orders", async (t) => {
  const sockets = [];
  const timers = new Map();
  globalThis.window = {
    location: { protocol: "http:", host: "localhost" },
    setInterval(fn) { timers.set(fn, fn); return fn; },
    setTimeout(fn, ms) { timers.set(fn, ms); return fn; },
    clearInterval: (id) => timers.delete(id),
    clearTimeout: (id) => timers.delete(id),
  };
  const runTimeout = (ms) => {
    const fn = [...timers.keys()].find((key) => timers.get(key) === ms);
    assert.ok(fn);
    timers.delete(fn);
    fn();
  };
  const oldSocket = globalThis.WebSocket;
  globalThis.WebSocket = class {
    constructor() { sockets.push(this); }
    close() { this.onclose(); }
    sendEvent(type, data) { this.onmessage({ data: JSON.stringify({ type, data }) }); }
  };
  t.after(() => {
    globalThis.WebSocket = oldSocket;
    delete globalThis.window;
  });
  const pending = Promise.withResolvers();
  t.mock.method(api, "snapshot", () => pending.promise);
  t.mock.method(api, "orders", async () => sockets.length === 3 ? [{ id: 2 }, { id: 1 }] : [{ id: 1 }]);
  for (const method of ["signals", "trades", "audit", "activeTargets"]) t.mock.method(api, method, async () => []);
  connectTerminal()();
  assert.equal(timers.size, 0);
  const stop = connectTerminal();
  runTimeout(500);
  sockets[1].onopen();
  sockets[1].sendEvent("snapshot", frame("spot", 90, 4));
  pending.resolve(frame("spot", 10, 5));
  await Promise.resolve();
  assert.equal(useStore.getState().symbols[0].price, 90);
  sockets[1].close();
  runTimeout(1000);
  sockets[2].onopen();
  sockets[2].sendEvent("order", { id: 3 });
  sockets[1].sendEvent("order", { id: 4 });
  await Promise.resolve();
  assert.deepEqual(useStore.getState().orders.map((row) => row.id), [3, 2, 1]);
  stop();
  assert.equal(timers.size, 0);
  assert.equal(useStore.getState().wsConnected, false);
});

test("confirmed orders preserve market and the original position identity", async (t) => {
  const sent = [];
  t.mock.method(globalThis, "fetch", async (path, init) => {
    sent.push(JSON.parse(init.body));
    return Response.json({});
  });
  const order = { universe: "spot", symbol: "BTCUSDT", side: "LONG", usdt: 10 };
  await api.manualOrder(order);
  await api.closePosition({ symbol: order.symbol, entryTs: "2026-01-01T00:00:01Z", entryClientId: "entry" }, "close");
  assert.deepEqual(sent, [order, { reason: "close", entryTs: "2026-01-01T00:00:01Z", entryClientId: "entry" }]);
});

test("offline terminal refreshes all histories until WS resumes and ignores late responses after cleanup", async (t) => {
  const timers = new Map();
  const sockets = [];
  const oldSocket = globalThis.WebSocket;
  globalThis.window = {
    location: { protocol: "http:", host: "localhost" },
    setInterval(fn, ms) { timers.set(ms, fn); return ms; },
    setTimeout(fn, ms) { timers.set(ms, fn); return ms; },
    clearInterval: (id) => timers.delete(id),
    clearTimeout: (id) => timers.delete(id),
  };
  globalThis.WebSocket = class {
    constructor() { sockets.push(this); }
    close() { this.onclose(); }
  };
  t.after(() => {
    globalThis.WebSocket = oldSocket;
    delete globalThis.window;
  });
  let id = 101;
  const pending = Promise.withResolvers();
  const methods = ["orders", "signals", "trades", "audit"];
  const keys = ["orders", "signals", "trades", "audits"];
  for (const method of methods) {
    t.mock.method(api, method, async () => id === 104 ? pending.promise : [{ id }]);
  }
  t.mock.method(api, "snapshot", async () => frame("spot", 1, 6));
  t.mock.method(api, "activeTargets", async () => []);
  const stop = connectTerminal();
  timers.get(500)();
  await Promise.resolve();
  for (const key of keys) assert.equal(useStore.getState()[key][0].id, 101);
  id++;
  timers.get(10000)();
  await Promise.resolve();
  for (const key of keys) assert.equal(useStore.getState()[key][0].id, 102);
  id++;
  sockets[0].onopen();
  await Promise.resolve();
  timers.get(10000)();
  for (const method of methods) assert.equal(api[method].mock.callCount(), 3);
  sockets[0].close();
  id++;
  timers.get(10000)();
  stop();
  pending.resolve([{ id: 104 }]);
  await new Promise(setImmediate);
  for (const key of keys) assert.equal(useStore.getState()[key][0].id, 103);
  assert.equal(timers.size, 0);
});
