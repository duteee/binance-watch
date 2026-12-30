import test from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { onlineManager } from "@tanstack/react-query";
import { createTerminalClient } from "../src/lib/queryClient.ts";
import { api, APIError, hasControlToken, setControlToken } from "../src/lib/api.ts";
import { trading } from "../src/lib/trading.ts";
import { accountApi, accountSummary, availability, modeRestriction, switchBlocked } from "../src/lib/accounts.ts";
import { connectTerminal } from "../src/lib/ws.ts";
import { useStore } from "../src/lib/store.ts";
import { useLogStore } from "../src/lib/logStore.ts";

test("frontend actions use themed dialogs instead of browser popups", () => {
  const src = join(import.meta.dirname, "../src");
  for (const file of readdirSync(src, { recursive: true })) {
    if (!/\.[jt]sx?$/.test(file)) continue;
    const code = readFileSync(join(src, file), "utf8");
    assert.doesNotMatch(code, /\b(?:alert|prompt|confirm)\s*(?:\?\.)?\s*\(/, file);
  }
});

const frame = (universe, price, second) => ({
  status: { universe, ts: "2026-01-01T00:00:0" + second + "Z" },
  symbols: [{ symbol: "BTCUSDT", price }],
  positions: [{ symbol: "BTCUSDT", entryPrice: price }],
});

test("ledger review survives pool refresh without changing live selection and clears on navigation", (t) => {
  accountSession(t);
  const { pushSnapshot, reviewTrade, select } = useStore.getState();
  const trade = { id: 1, symbol: "OLDUSDT", universe: "spot" };
  pushSnapshot(frame("spot", 1, 1));
  reviewTrade(trade);
  pushSnapshot(frame("spot", 2, 2));
  const first = useStore.getState().review;
  assert.equal(first.trade.symbol, "OLDUSDT");
  assert.equal(useStore.getState().selected, "BTCUSDT");
  reviewTrade(trade);
  assert.notEqual(useStore.getState().review, first);
  select("BTCUSDT");
  assert.equal(useStore.getState().review, undefined);
  reviewTrade(trade, true);
  pushSnapshot(frame("futures", 3, 3));
  assert.equal(useStore.getState().review, undefined);
});

test("journal backfill enriches the same closed trade and keeps newer socket records", t => {
  accountSession(t);
  useStore.setState({ trades: [{ id: 8 }, { id: 7, mfePct: 0, maePct: 0 }] });
  useStore.getState().setTrades([{ id: 7, mfePct: 8, maePct: -2, excursionSource: "klines" }]);
  const rows = useStore.getState().trades;
  assert.deepEqual(rows.map(t => t.id), [8, 7]);
  assert.equal(rows[1].excursionSource, "klines");
});

function accountSession(t) {
  const previous = useStore.getState();
  let reloads = 0;
  globalThis.window = { location: { reload: () => { reloads++; } } };
  useStore.setState({ status: null, accountChanging: false, initialRevision: undefined });
  t.after(() => {
    useStore.setState(previous, true);
    setControlToken("");
    delete globalThis.window;
  });
  return () => reloads;
}

const accountStatus = (id, revision, second = 1) => ({
  ...frame("spot", 10, second).status, accountId: id, accountRevision: revision, accountName: "账户",
});

test("emergency storage errors keep the exit result only for the confirmed account", async (t) => {
  accountSession(t);
  useStore.getState().setStatus(accountStatus("paper-1", "rev-2"));
  const result = { closed: 2, risk: { positions: [{ symbol: "BTCUSDT" }], pending: [] } };
  let headers = { "X-Account-Revision": "rev-2" };
  t.mock.method(globalThis, "fetch", async () =>
    Response.json({ ...result, error: "账本写入异常" }, { status: 409, headers }));
  await assert.rejects(api.closeAll("paper"), err => {
    assert.equal(err.status, 409);
    assert.deepEqual(err.closeResult, result);
    return true;
  });
  headers = {};
  await assert.rejects(api.closeAll("paper"), /版本不匹配/);
});

test("account actions bind trading and configuration requests to the revision displayed in that tab", async (t) => {
  const reloads = accountSession(t);
  const sent = [];
  const profile = { id: "target", mode: "demo" };
  useStore.getState().setStatus(accountStatus("paper-1", "rev-2"));
  setControlToken("local-control");
  t.mock.method(globalThis, "fetch", async (path, init) => {
    const headers = new Headers(init.headers);
    assert.equal(headers.get("Authorization"), "Bearer local-control");
    assert.equal(headers.get("X-Account-Revision"), "rev-2");
    sent.push([path, JSON.parse(init.body)]);
    return Response.json({ ok: true }, { headers: { "X-Account-Revision": "rev-2" } });
  });
  await trading.submit({ mode: "paper", requestId: "ticket" });
  await api.killswitch(true);
  await api.switchUniverse("spot");
  await accountApi.activate(profile, "rev-2");
  await accountApi.activate(profile, "rev-2", true);
  await accountApi.archive("other");
  await accountApi.rename("other", "  观察账户  ");
  await accountApi.test(profile.id);
  await accountApi.backup();
  await accountApi.background(profile, "rev-2", true);
  await accountApi.pause(profile, "rev-2");
  await accountApi.background(profile, "rev-2", false);
  assert.deepEqual(sent, [
    ["/api/trading/orders", { mode: "paper", requestId: "ticket" }],
    ["/api/killswitch", { halted: true }],
    ["/api/universe", { universe: "spot" }],
    ["/api/accounts/target/activate", { confirm: "activate-demo", revision: "rev-2" }],
    ["/api/accounts/target/activate", { confirm: "activate-demo", revision: "rev-2", keepLive: true }],
    ["/api/accounts/other/archive", { confirm: "archive" }],
    ["/api/accounts/other/rename", { name: "观察账户" }],
    ["/api/accounts/target/test", {}],
    ["/api/accounts/backup", {}],
    ["/api/accounts/target/background", { enabled: true, confirm: "background-on-demo", revision: "rev-2" }],
    ["/api/accounts/target/pause", { confirm: "pause-demo", revision: "rev-2" }],
    ["/api/accounts/target/background", { enabled: false, confirm: "background-off-demo", revision: "rev-2" }],
  ]);
  assert.equal(reloads(), 0);
});

test("only a foreground account set to continue running may switch with positions or pending orders", () => {
  const active = { id: "front", mode: "paper", available: true, running: true, openPositions: 0, pendingOrders: 1 };
  const live = { id: "other", mode: "live", available: true, background: true, running: true, halted: true, manuallyPaused: true };
  assert.equal(switchBlocked(active, 0), true);
  assert.equal(switchBlocked({ ...active, pendingOrders: 0 }, 1), true);
  assert.equal(switchBlocked({ ...active, background: true }, 2), false);
  assert.equal(switchBlocked({ ...active, pendingOrders: 0 }, 0), false);
  assert.equal(switchBlocked(undefined, 0), true);
  assert.deepEqual(accountSummary({ activeId: active.id, accounts: [
    { ...active, background: true }, live, { ...live, id: "retired", archived: true },
    { ...live, id: "fault", running: false }, { id: "stopped", available: false },
  ] }), { running: 2, liveBackground: 1, paused: 1, failed: 1 });
  const temporary = { ...live, manuallyPaused: false };
  assert.equal(accountSummary({ activeId: active.id, accounts: [active, temporary] }).paused, 0);
  assert.equal(accountSummary({ activeId: active.id, accounts: [active, { ...temporary, emergencyHalted: true }] }).paused, 1);
  const duplicate = { ...temporary, identityIssue: "币安账户已绑定其他账本" };
  assert.deepEqual(accountSummary({ activeId: active.id, accounts: [active, duplicate] }),
    { running: 2, liveBackground: 1, paused: 0, failed: 1 });
});

test("a stale strategy draft cannot silently adopt another tab's account switch setting", async t => {
  accountSession(t);
  useStore.getState().setStatus(accountStatus("front", "rev"));
  const sent = [];
  t.mock.method(globalThis, "fetch", async (path, init) => {
    assert.equal(path, "/api/strategies/shared");
    assert.equal(init.method, "PUT");
    sent.push(JSON.parse(init.body));
    return Response.json({ error: "请重新核对" }, { status: 409 });
  });
  const draft = { id: "shared", version: 2, switchRevision: 4, enabled: true };
  for (const expected of [true, false]) {
    await assert.rejects(() => api.updateStrategy(draft, expected), /请重新核对/);
  }
  assert.deepEqual(sent, [{ ...draft, expectedEnabled: true }, { ...draft, expectedEnabled: false }]);
});

test("config edits retain the original settings ETag across refetches and never retry conflicts", async t => {
  accountSession(t);
  useStore.getState().setStatus(accountStatus("front", "rev"));
  let writes = 0, reads = 0;
  const config = { risk: { maxOrderUsdt: 20 }, execution: {}, market: {}, scanner: {} };
  t.mock.method(globalThis, "fetch", async (path, init) => {
    assert.equal(path, "/api/config");
    const headers = { "X-Account-Revision": "rev" };
    if (!init.method) return Response.json(config, { headers: { ...headers, ETag: '"cfg-' + ++reads + '"' } });
    assert.equal(init.headers.get("If-Match"), '"cfg-1"');
    assert.equal(init.headers.get("X-Account-Revision"), "rev");
    assert.deepEqual(JSON.parse(init.body), config);
    writes++;
    return Response.json({ error: "设置已变化" }, { headers, status: 412 });
  });
  const draft = await api.config();
  assert.equal((await api.config()).settingsETag, '"cfg-2"');
  await assert.rejects(() => api.putConfig(draft), err => err.status === 412);
  assert.equal(writes, 1);
});

test("offline trading fails immediately and reconnect never replays the command", async t => {
  accountSession(t);
  useStore.getState().setStatus(accountStatus("front", "rev"));
  const client = createTerminalClient();
  const online = onlineManager.isOnline();
  client.mount();
  t.after(() => { client.unmount(); client.clear(); onlineManager.setOnline(online); });
  onlineManager.setOnline(false);
  const send = t.mock.method(globalThis, "fetch", async () => { throw new Error("offline"); });
  const mutation = client.getMutationCache().build(client, { mutationFn: trading.submit });
  const result = assert.rejects(mutation.execute({ mode: "live" }), /offline/);
  await new Promise(setImmediate);
  assert.equal(mutation.state.isPaused, false);
  assert.equal(send.mock.callCount(), 1);
  onlineManager.setOnline(true);
  await result;
  await new Promise(setImmediate);
  assert.equal(send.mock.callCount(), 1);
});

test("deleting a shared strategy includes its viewed version including v0 and returns server conflicts", async t => {
  const reloads = accountSession(t);
  useStore.getState().setStatus(accountStatus("front", "front-rev"));
  t.mock.method(globalThis, "fetch", async (path, init) => {
    assert.equal(path, "/api/strategies/shared?version=0");
    assert.equal(init.method, "DELETE");
    assert.equal(new Headers(init.headers).get("X-Account-Revision"), "front-rev");
    return Response.json({ ok: false, error: "其他账户正在使用" }, { status: 409 });
  });
  await assert.rejects(() => api.deleteStrategy("shared", 0), err =>
    err instanceof APIError && err.status === 409 && err.message.includes("其他账户正在使用"));
  assert.equal(reloads(), 0);
});

test("websocket events cannot establish identity or leak background account orders, signals and targets", t => {
  let stop;
  t.after(() => stop?.());
  const reloads = accountSession(t);
  Object.assign(globalThis.window, { setInterval() {}, clearInterval() {}, setTimeout() {}, clearTimeout() {} });
  const oldSocket = globalThis.WebSocket;
  let ws;
  globalThis.WebSocket = class {
    constructor() { ws = this; }
    close() {}
    sendFrame(type, data, accountRevision) {
      this.onmessage({ data: JSON.stringify({ type, data, accountRevision }) });
    }
  };
  stop = connectTerminal();
  t.after(() => { globalThis.WebSocket = oldSocket; });
  useStore.setState({ orders: [], signals: [], trades: [], audits: [], activeTargets: [], positions: [] });
  ws.sendFrame("order", { id: 1 }, "wrong");
  assert.deepEqual(useStore.getState().orders, []);
  useStore.setState({ initialRevision: "front" });
  ws.sendFrame("order", { id: 2 }, "front");
  ws.sendFrame("order", { id: 3 }, "wrong");
  assert.deepEqual(useStore.getState().orders.map(o => o.id), [2]);
  ws.sendFrame("status", accountStatus("one", "front"), "wrong");
  for (const [type, key] of [["signal", "signals"], ["trade", "trades"], ["audit", "audits"],
    ["activeTargets", "activeTargets"], ["positions", "positions"]]) {
    const array = type === "positions" || type === "activeTargets";
    ws.sendFrame(type, array ? [{ id: 7 }] : { id: 7 }, "wrong");
    assert.deepEqual(useStore.getState()[key], []);
    ws.sendFrame(type, array ? [{ id: 8 }] : { id: 8 }, "front");
    assert.deepEqual(useStore.getState()[key], [{ id: 8 }]);
  }
  ws.sendFrame("signal", { id: 9 });
  assert.deepEqual(useStore.getState().signals, [{ id: 8 }]);
  assert.equal(reloads(), 0);
  ws.sendFrame("snapshot", { ...frame("spot", 2, 2), status: accountStatus("other", "new", 2) }, "front");
  assert.equal(reloads(), 1);
});

test("a switched or restarted backend cannot route a confirmation to a different ledger", async (t) => {
  const reloads = accountSession(t);
  setControlToken("local-control");
  const state = useStore.getState();
  state.setStatus(accountStatus("one", "rev-1"));
  state.setOrders([{ id: 1 }]);
  state.setStatus({ ...accountStatus("one", "rev-1"), accountName: "重命名" });
  assert.equal(reloads(), 0);
  const next = accountStatus("one", "rev-3", 2);
  state.pushSnapshot({ ...frame("spot", 11, 2), status: next });
  state.setStatus(next);
  state.reloadAccount();
  assert.equal(reloads(), 1);
  assert.equal(useStore.getState().status, null);
  assert.equal(hasControlToken(), false);
  assert.deepEqual(useStore.getState().orders, []);
  const fetch = t.mock.method(globalThis, "fetch", async () => Response.json({}));
  await assert.rejects(() => trading.submit({ mode: "paper" }), /刷新/);
  assert.equal(fetch.mock.callCount(), 0);
});

test("a successful activation changes revision and triggers one reload even with a matching socket notice", async (t) => {
  const reloads = accountSession(t);
  const state = useStore.getState();
  state.setStatus(accountStatus("one", "rev-1"));
  t.mock.method(globalThis, "fetch", async () =>
    Response.json({ ok: true }, { headers: { "X-Account-Revision": "rev-2" } }));
  const reply = await accountApi.activate({ id: "two", mode: "paper" }, "rev-1");
  assert.equal(reply.ok, true);
  state.setStatus(accountStatus("two", "rev-2"));
  assert.equal(reloads(), 1);
  assert.equal(useStore.getState().accountChanging, true);
});

test("account-scoped HTTP history and the first websocket status agree before accepting a new session", async (t) => {
  const reloads = accountSession(t);
  let revision = "rev-a";
  t.mock.method(globalThis, "fetch", async () =>
    Response.json([{ id: 2 }], { headers: { "X-Account-Revision": revision } }));
  const state = useStore.getState();
  state.setOrders(await api.orders());
  state.setStatus(accountStatus("one", "rev-a"));
  assert.equal(reloads(), 0);
  revision = "rev-b";
  await assert.rejects(() => api.orders(), /账户已更改/);
  assert.equal(reloads(), 1);
  assert.deepEqual(useStore.getState().orders, []);
});

test("a switch while reading the HTTP response body discards the old ledger, even for the same mode", async t => {
  const reloads = accountSession(t);
  const pending = Promise.withResolvers();
  const reading = Promise.withResolvers();
  const state = useStore.getState();
  state.setStatus({ ...accountStatus("A", "rev-a"), execMode: "live" });
  t.mock.method(globalThis, "fetch", async () => ({
    headers: new Headers({ "X-Account-Revision": "rev-a" }), ok: true,
    json: () => { reading.resolve(); return pending.promise; },
  }));
  const result = api.orders().then(state.setOrders);
  await reading.promise;
  state.setStatus({ ...accountStatus("B", "rev-b", 2), execMode: "live" });
  pending.resolve([{ id: 7 }]);
  await assert.rejects(result, /刷新/);
  assert.equal(reloads(), 1);
  assert.deepEqual(useStore.getState().orders, []);
});

test("versioned sessions refuse untagged account data but accept shared endpoints", async t => {
  accountSession(t);
  useStore.getState().setStatus(accountStatus("A", "rev"));
  t.mock.method(globalThis, "fetch", async () => Response.json([]));
  await assert.rejects(() => api.positions(), /缺少账户版本/);
  await assert.rejects(() => api.config(), /缺少账户版本/);
  assert.deepEqual(await api.logs(), []);
  assert.deepEqual(await api.klines("spot", "BTCUSDT"), []);
});

test("legacy history before the first frame cannot carry into a restarted multi-account backend", async t => {
  const reloads = accountSession(t);
  t.mock.method(globalThis, "fetch", async () => Response.json([{ id: 1 }]));
  const state = useStore.getState();
  state.setOrders(await api.orders());
  state.setStatus(accountStatus("front", "rev"));
  assert.equal(reloads(), 1);
  assert.deepEqual(useStore.getState().orders, []);
});

test("legacy history and a matching legacy first frame remain usable", async t => {
  const reloads = accountSession(t);
  t.mock.method(globalThis, "fetch", async () => Response.json([{ id: 1 }]));
  const state = useStore.getState();
  state.setOrders(await api.orders());
  state.pushSnapshot(frame("spot", 2, 1));
  assert.equal(reloads(), 0);
  assert.deepEqual(useStore.getState().orders, [{ id: 1 }]);
});

test("account creation requires explicit live consent, omits stale credentials and keeps errors out of logs", async (t) => {
  accountSession(t);
  const sent = [];
  const signed = { name: "实盘测试", mode: "live", capital: 100, apiKey: "test-key", apiSecret: "test-secret" };
  const logs = useLogStore.getState();
  logs.clear();
  t.mock.method(globalThis, "fetch", async (path, init) => {
    assert.equal(path, "/api/accounts");
    assert.equal(init.redirect, "error");
    const body = JSON.parse(init.body);
    sent.push(body);
    if (body.mode === "demo") return Response.json({ error: "error test-secret" }, { status: 400 });
    return Response.json({ ok: true });
  });
  await assert.rejects(() => accountApi.create(signed), /确认/);
  await assert.rejects(() => accountApi.create({ ...signed, mode: "demo", apiKey: "" }), /Key/);
  await assert.rejects(() => accountApi.create({ ...signed, mode: "paper", capital: NaN }), /初始资金/);
  assert.equal(sent.length, 0);
  await accountApi.create({ ...signed, mode: "paper", name: "模拟" });
  assert.deepEqual(sent[0], { name: "模拟", mode: "paper", capital: 100 });
  await accountApi.create({ ...signed, confirmLive: true });
  assert.deepEqual(sent[1], { ...signed, confirm: "live-create" });
  await assert.rejects(() => accountApi.create({ ...signed, mode: "demo" }), /账户创建失败/);
  assert.deepEqual(useLogStore.getState().entries, []);
  assert.match(modeRestriction("live", { controlled: true, liveAllowed: false }), /实盘/);
  assert.match(modeRestriction("demo", { controlled: false }), /操作授权/);
  assert.equal(availability({ available: false, reason: "查无账户" }, {}), "查无账户");
  assert.equal(availability({ mode: "paper", available: true }, { controlled: false }), "");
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

test("order history and socket events preserve the newest fill", () => {
  const state = useStore.getState();
  const original = { id: 12, status: "NEW", filledQty: 0, updateTs: "2026-01-01T00:00:00.001000001Z" };
  const filled = { ...original, status: "FILLED", filledQty: 1, updateTs: "2026-01-01T00:00:00.001000002Z" };
  useStore.setState({ orders: [] });
  state.setOrders([filled, original]);
  state.pushOrder(original);
  state.setOrders([original]);
  assert.deepEqual(useStore.getState().orders, [filled]);
  useStore.setState({ orders: [original] });
  state.setOrders([filled]);
  state.pushOrder({ ...original, updateTs: filled.updateTs });
  assert.deepEqual(useStore.getState().orders, [filled]);
  useStore.setState({ orders: [] });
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
    static OPEN = 1;
    readyState = 0;
    sent = [];
    send(message) { this.sent.push(JSON.parse(message)); }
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
  useStore.setState({ selected: "", status: null });
  sockets[1].readyState = 1;
  sockets[1].onopen();
  sockets[1].sendEvent("snapshot", frame("spot", 90, 4));
  pending.resolve(frame("spot", 10, 5));
  await Promise.resolve();
  assert.equal(useStore.getState().symbols[0].price, 90);
  assert.deepEqual(sockets[1].sent, []);
  sockets[1].sendEvent("snapshot", frame("futures", 90, 5));
  sockets[1].sendEvent("snapshot", frame("futures", 90, 6));
  useStore.getState().select("ETHUSDT");
  assert.deepEqual(sockets[1].sent, [{ type: "view", symbol: "BTCUSDT" }, { type: "view", symbol: "ETHUSDT" }]);
  sockets[1].close();
  runTimeout(1000);
  sockets[2].readyState = 1;
  sockets[2].onopen();
  assert.deepEqual(sockets[2].sent, [{ type: "view", symbol: "ETHUSDT" }]);
  sockets[2].sendEvent("snapshot", frame("spot", 90, 7));
  assert.deepEqual(sockets[2].sent.at(-1), { type: "view", symbol: "" });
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
  await api.closePosition({ symbol: order.symbol, entryTs: "2026-01-01T00:00:01Z", entryClientId: "entry", qty: 0.75 }, "close");
  assert.deepEqual(sent, [order, { reason: "close", entryTs: "2026-01-01T00:00:01Z", entryClientId: "entry", expectedQty: 0.75 }]);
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
