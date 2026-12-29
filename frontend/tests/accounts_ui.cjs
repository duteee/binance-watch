// Optional browser check. Build frontend first and expose Playwright to Node.
// Every request is intercepted, including account creation and live confirmations.
const { chromium } = require("playwright");
const assert = require("node:assert/strict");
const path = require("node:path");

async function main() {
  const { templateStrategy } = await import("../src/lib/strategyTemplates.ts");
  const shared = { ...templateStrategy(), id: "shared", name: "共享策略", version: 0 };
  const browser = await chromium.launch({ executablePath: process.env.BT_HEADLESS_CHROME, headless: true });
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  const root = path.resolve(__dirname, "../dist");
  const errors = [];
  const idle = { background: false, running: false, halted: false, manuallyPaused: false, openPositions: 0, pendingOrders: 0, activeStrategies: 0, archived: false };
  const group = {
    controlled: true, liveAllowed: true, autoTrade: true, revision: "rev-a", activeId: "paper",
    accounts: [
      { ...idle, id: "paper", name: "本地沙盒", mode: "paper", default: true, capital: 100, available: true, running: true, activeStrategies: 2 },
      { ...idle, id: "demo", name: "模拟交易", mode: "demo", default: true, capital: 100, available: false, reason: "尚未配置模拟账户密钥", background: true },
      { ...idle, id: "live", name: "主账户", mode: "live", default: true, capital: 100, available: true },
    ],
  };
  const status = () => ({
    accountId: group.activeId, accountName: group.accounts.find(a => a.id === group.activeId).name,
    accountRevision: group.revision, execMode: group.accounts.find(a => a.id === group.activeId).mode, running: true, multiMarket: true,
    feedMode: "offline", feedStatus: "connected", weightLimitPerMin: 1200, weightPerMin: 0,
    balanceUsdt: 100, equityUsdt: 100, dailyPnlUsdt: 0, dailyLossLimitUsdt: 10, openPositions: group.accounts.find(a => a.id === group.activeId).openPositions,
    configVersion: 1, universe: "spot", ts: new Date().toISOString(),
  });
  const frame = () => ({ status: status(), symbols: [], positions: [] });
  let sockets = 0, connection;
  let tested = 0;
  let strategyUpdates = 0;
  let unsettled = true;
  page.on("dialog", popup => { errors.push("Unexpected native " + popup.type()); void popup.dismiss(); });
  page.on("pageerror", error => errors.push(error.message));
  page.setDefaultTimeout(6000);
  const button = (scope, name) => scope.getByRole("button", { name, exact: true });
  const open = () => button(page.locator("header"), "账户管理").click();
  const dialog = page.getByRole("dialog", { name: "账户管理" });
  const profile = name => dialog.getByRole("article", { name, exact: true });
  const authorize = async () => {
    await button(dialog, "操作授权").click();
    const settings = page.getByRole("dialog", { name: "设置" });
    await settings.getByLabel("控制口令").fill("local-test");
    await button(settings, "解锁本页").click();
    await button(settings, "锁定本页").waitFor();
    await button(settings, "关闭设置").click();
  };
  const snap = async name => {
    if (process.env.BT_UI_SHOTS === "1") await page.screenshot({ path: path.join(root, "accounts-" + name + ".png") });
  };
  try {
    await page.routeWebSocket("**/ws", ws => {
      connection = ws;
      sockets++;
      ws.send(JSON.stringify({ type: "snapshot", data: frame() }));
    });
    await page.route("**/*", route => {
      const req = route.request();
      const p = new URL(req.url()).pathname;
      const send = json => route.fulfill({ json, headers: { "X-Account-Revision": group.revision } });
      if (p === "/") return route.fulfill({ path: path.join(root, "index.html") });
      if (p.startsWith("/assets/")) return route.fulfill({ path: path.join(root, "assets", path.basename(p)) });
      if (p === "/api/snapshot") return send(frame());
      if (p === "/api/status") return send(status());
      if (p === "/api/control") return send({ configured:true, authorized:req.headers().authorization==="Bearer local-test", version:0,
        account:group.activeId, mode:status().execMode, local:true, multi:true, live:true, permissions:{ autoTrade:group.autoTrade } });
      if (p === "/api/control/unlock") {
        assert.equal(req.postDataJSON().password, "local-test");
        return send({session:"local-test"});
      }
      if (p === "/api/control/permission") {
        assert.equal(req.headers()["x-account-revision"], "rev-d");
        assert.equal(req.headers().authorization, "Bearer local-test");
        assert.deepEqual(req.postDataJSON(), {version:0, name:"autoTrade",enabled:true,confirm:"live:live:autoTrade"});
        group.autoTrade=true;
        return send({ok:true});
      }
      if (p === "/api/config") return send({ market: { universe: "spot" }, risk: {}, scanner: {}, execution: {} });
      if (p === "/api/strategies") return send([shared]);
      if (p === "/api/strategies/validate") return send({ ok: true });
      if (p === "/api/strategies/shared" && req.method() === "PUT") {
        assert.equal(req.headers()["x-account-revision"], "rev-d");
        assert.equal(req.postDataJSON().expectedEnabled, false);
        assert.equal(req.postDataJSON().enabled, true);
        strategyUpdates++;
        return send({ ...shared, enabled: true, version: shared.version + 1 });
      }
      if (p === "/api/strategies/shared" && req.method() === "DELETE") {
        assert.equal(new URL(req.url()).search, "?version=0");
        assert.equal(req.headers()["x-account-revision"], group.revision);
        shared.version++;
        shared.name = "已更新的共享版本";
        return route.fulfill({ status: 409, json: { ok: false, error: "共享策略已变更，请重新核对" } });
      }
      if (p === "/api/risk") return send({ locks: {}, mode: status().execMode, asOf: new Date().toISOString(), universe: "spot",
        halted: false, pending: [], positions: [], equity: 100, cash: 100, dayStart: 100, dailyPnL: 0, peak: 100,
        drawdownPct: 0, gross: 0, net: 0, reserved: 0, dailyLimit: 10, lastReconcile: new Date().toISOString() });
      if (!p.startsWith("/api/accounts")) return send([]);
      if (req.method() === "GET") return send(group);
      assert.equal(req.headers()["x-account-revision"], group.revision);
      assert.equal(req.headers().authorization, "Bearer local-test");
      const body = req.postDataJSON();
      const [, , , id, action] = p.split("/");
      const item = group.accounts.find(a => a.id === id);
      if (!id) {
        if (body.mode === "paper") assert.equal(body.apiKey, undefined);
        if (body.mode === "live") {
          assert.equal(body.confirm, "live-create");
          assert.equal(body.apiSecret, "not-a-real-secret");
        }
        group.accounts.push({ ...idle, id: "account-" + group.accounts.length, name: body.name, mode: body.mode, capital: body.capital, available: true });
      } else if (id === "backup") return send({ ok: true, message: "备份已完成" });
      else if (action === "test") tested++;
      else if (action === "rename") item.name = body.name;
      else if (action === "archive") item.archived = true;
      else if (action === "background") {
        assert.equal(body.revision, group.revision);
        assert.equal(typeof body.enabled, "boolean");
        assert.equal(body.confirm, (body.enabled ? "background-on-" : "background-off-") + item.mode);
        item.background = body.enabled;
        item.running = id === group.activeId || body.enabled;
      }
      else if (action === "pause") {
        assert.equal(body.revision, group.revision);
        assert.equal(body.confirm, "pause-" + item.mode);
        assert(item.running);
        item.halted = true;
        item.manuallyPaused = true;
      }
      else if (action === "activate") {
        assert.equal(body.confirm, "activate-paper");
        assert.equal(body.keepLive ?? false, group.activeId === "live");
        assert.equal(body.revision, group.revision);
        if (unsettled) return route.fulfill({ status: 409, json: { error: "存在未决委托，无法切换" } });
        group.activeId = id;
        item.running = true;
        group.revision = "rev-b";
      } else throw new Error("Unknown operation");
      return send({ ok: true });
    });
    await page.goto("http://127.0.0.1/");
    await open();
    await dialog.getByText("当前账户", { exact: true }).waitFor();
    assert(await button(dialog, "添加账户").isDisabled());
    assert(await button(profile("本地沙盒"), "开启后台").isDisabled());
    await button(page.locator("header"), "账户管理").filter({ hasText: "后台异常 1" }).waitFor();
    await authorize();
    await button(page.locator("header"), "策略库").click();
    const library = page.getByRole("dialog", { name: "策略库" });
    await library.getByText("共享策略", { exact: true }).waitFor();
    const deletion = page.getByRole("dialog", { name: "删除策略", exact: true });
    const remove = library.getByTitle("删除策略", { exact: true });
    await remove.click();
    await deletion.getByText(/所有账户/).waitFor();
    await deletion.getByText("v0", { exact: true }).waitFor();
    assert(await deletion.evaluate(el => el.matches(":modal") && el.contains(document.activeElement)));
    await snap("strategy-delete");
    await page.keyboard.press("Escape");
    await deletion.waitFor({ state: "hidden" });
    assert(await remove.evaluate(el => el === document.activeElement));
    assert.equal(shared.version, 0);
    await library.getByTitle("删除策略", { exact: true }).click();
    await button(deletion, "确认删除").click();
    await library.getByText(/共享策略已变更，请重新核对/).waitFor();
    await library.getByText("已更新的共享版本", { exact: true }).waitFor();
    await library.getByText("当前版本 v0", { exact: true }).waitFor();
    await button(library, "关闭策略库").click();
    await open();
    await button(dialog, "备份数据库").click();
    await dialog.getByText("备份已完成").waitFor();
    assert(await button(profile("模拟交易"), "切换").isDisabled());
    await button(profile("模拟交易"), "关闭后台").click();
    await button(dialog, "确认关闭后台").click();
    await profile("模拟交易").getByText("未运行").waitFor();
    await button(dialog, "添加账户").click();
    await dialog.getByLabel("账户名称").fill("本地回归");
    await button(dialog, "保存账户").click();
    await button(profile("本地回归"), "重命名").click();
    await dialog.getByLabel("账户名称").fill("模拟二号");
    await button(dialog, "保存名称").click();
    await profile("模拟二号").waitFor();
    await snap("desktop");
    await button(dialog, "添加账户").click();
    await button(dialog, "官方模拟").click();
    await dialog.getByLabel("API Key").fill("not-a-real-demo-key");
    await button(dialog, "实盘 LIVE").click();
    assert.equal(await dialog.getByLabel("API Key").inputValue(), "");
    await dialog.getByLabel("账户名称").fill("实盘演练");
    for (const [name, val] of [["API Key", "not-a-real-key"], ["API Secret", "not-a-real-secret"]]) {
      const field = dialog.getByLabel(name);
      assert.equal(await field.getAttribute("type"), "password");
      await field.fill(val);
    }
    assert(await button(dialog, "确认添加实盘账户").isDisabled());
    await dialog.getByRole("checkbox").check();
    await button(dialog, "确认添加实盘账户").click();
    await button(profile("实盘演练"), "测试连接").click();
    await dialog.getByText(/检查通过/).waitFor();
    assert.equal(tested, 1);
    await button(profile("实盘演练"), "切换").click();
    assert(await button(dialog, "确认切换至实盘").isDisabled());
    await button(dialog, "取消").click();
    await button(profile("实盘演练"), "开启后台").click();
    await dialog.getByText(/此账户的策略自动开仓/).waitFor();
    assert(await button(dialog, "确认开启后台").isDisabled());
    await dialog.getByRole("checkbox").check();
    await button(dialog, "确认开启后台").click();
    await profile("实盘演练").getByText("后台运行中").waitFor();
    assert(await button(profile("实盘演练"), "归档").isDisabled());
    await button(page.locator("header"), "账户管理").filter({ hasText: "运行中 2" }).waitFor();
    assert.equal(group.activeId, "paper");
    const live = group.accounts.find(a => a.name === "实盘演练");
    live.halted = true;
    live.identityIssue = "币安账户已绑定其他账本";
    await button(dialog, "刷新").click();
    await profile("实盘演练").getByText(/禁止新开仓.*币安账户已绑定其他账本/).waitFor();
    assert(await button(profile("实盘演练"), "暂停开仓").isEnabled());
    delete live.identityIssue;
    await button(dialog, "刷新").click();
    await profile("实盘演练").getByText(/风控停开，可能自动恢复/).waitFor();
    await button(profile("实盘演练"), "暂停开仓").click();
    await dialog.getByText(/仅对上方账户生效/).waitFor();
    assert(!live.manuallyPaused);
    await button(dialog, "确认暂停开仓").click();
    await profile("实盘演练").getByText("已暂停开仓").waitFor();
    assert(await button(profile("实盘演练"), "暂停开仓").isDisabled());
    const accountButton = button(page.locator("header"), "账户管理");
    await accountButton.filter({ hasText: "实盘后台 1" }).filter({ hasText: "后台暂停 1" }).waitFor();
    assert.equal(group.accounts[0].halted, false);
    live.pendingOrders = 1;
    await button(dialog, "刷新").click();
    await profile("实盘演练").getByText(/请切换到此账户结清/).waitFor();
    assert(await button(profile("实盘演练"), "关闭后台").isDisabled());
    await snap("background");
    live.pendingOrders = 0;
    await button(dialog, "刷新").click();
    await button(profile("实盘演练"), "关闭后台").click();
    assert(await button(dialog, "确认关闭后台").isDisabled());
    await dialog.getByRole("checkbox").check();
    await button(dialog, "确认关闭后台").click();
    await button(profile("实盘演练"), "归档").click();
    await button(dialog, "确认归档").click();
    await dialog.getByText(/已归档账户/).waitFor();
    const localState = await page.evaluate(() => JSON.stringify([localStorage, sessionStorage, document.body.innerText]));
    assert(!localState.includes("not-a-real"));
    await page.setViewportSize({ width: 390, height: 844 });
    assert(await dialog.evaluate(el => el.scrollWidth <= el.clientWidth + 1));
    await snap("mobile");
    await button(profile("模拟二号"), "切换").click();
    await button(dialog, "确认切换").click();
    await dialog.getByRole("alert").filter({ hasText: "未决委托" }).waitFor();
    assert.equal(group.activeId, "paper");
    assert.equal(sockets, 1);
    unsettled = false;
    await button(dialog, "取消").click();
    group.accounts[0].openPositions = 1;
    connection.send(JSON.stringify({ type: "status", data: status() }));
    await dialog.getByText(/当前账户有持仓/).waitFor();
    assert(await button(profile("模拟二号"), "切换").isDisabled());
    await button(profile("本地沙盒"), "开启后台").click();
    await button(dialog, "确认开启后台").click();
    await profile("本地沙盒").getByText("切走后继续").waitFor();
    await button(profile("本地沙盒"), "关闭后台").click();
    await button(dialog, "确认关闭后台").click();
    await profile("本地沙盒").getByText("前台运行中").waitFor();
    assert(group.accounts[0].running);
    await button(profile("本地沙盒"), "开启后台").click();
    await button(dialog, "确认开启后台").click();
    await button(profile("模拟二号"), "切换").click();
    await dialog.getByText(/原账户切走后将继续/).waitFor();
    await button(dialog, "确认切换").click();
    await button(page.locator("header"), "账户管理").filter({ hasText: "模拟二号" }).waitFor();
    assert.equal(sockets, 2);
    await open();
    await dialog.getByText(/请先解锁本页/).waitFor();
    await profile("本地沙盒").getByText("后台运行中").waitFor();
    group.revision = "rev-c";
    group.activeId = "paper";
    connection.send(JSON.stringify({ type: "status", data: status() }));
    await button(page.locator("header"), "账户管理").filter({ hasText: "本地沙盒" }).waitFor();
    assert.equal(sockets, 3);
    group.revision = "rev-d";
    group.activeId = "live";
    group.autoTrade = false;
    Object.assign(group.accounts.find(a => a.id === "live"), { background: true, running: true });
    connection.send(JSON.stringify({ type: "status", data: status() }));
    await button(page.locator("header"), "账户管理").filter({ hasText: "主账户" }).waitFor();
    await open();
    await authorize();
    await open();
    await dialog.getByText("未开启", {exact:true}).waitFor();
    await button(dialog, "操作授权").click();
    const auto = page.getByRole("switch",{name:"策略自动开仓"});
    await auto.click();
    await button(page, "取消").click();
    assert.equal(group.autoTrade,false);
    await auto.click();
    await button(page, "确认开启").click();
    await page.getByText(/策略自动开仓已开启/).waitFor();
    assert.equal(group.autoTrade,true);
    await button(page, "关闭设置").click();
    await button(page.locator("header"), "策略库").click();
    await library.getByText("已更新的共享版本", { exact: true }).click();
    await library.getByRole("switch", { name: "启用扫描" }).click();
    const liveSave = page.getByRole("dialog", { name: "保存实盘策略", exact: true });
    await button(library, "保存策略").click();
    await liveSave.getByText(/主账户.*真实资金/).waitFor();
    assert(await liveSave.evaluate(el => el.scrollWidth <= el.clientWidth + 1));
    await snap("strategy-live-mobile");
    await button(liveSave, "取消").click();
    assert.equal(strategyUpdates, 0);
    await button(library, "保存策略").click();
    await button(liveSave, "确认保存").click();
    await liveSave.waitFor({ state: "hidden" });
    assert.equal(strategyUpdates, 1);
    await button(library, "关闭策略库").click();
    await open();
    await button(profile("本地沙盒"), "切换").click();
    await dialog.getByText(/原实盘账户切走后仍会在后台运行/).waitFor();
    assert(await button(dialog, "确认切换").isDisabled());
    await button(dialog, "取消").click();
    assert.equal(group.activeId, "live");
    assert.equal(sockets, 4);
    await button(profile("本地沙盒"), "切换").click();
    await dialog.getByRole("checkbox").check();
    await button(dialog, "确认切换").click();
    await button(page.locator("header"), "账户管理").filter({ hasText: "本地沙盒" }).waitFor();
    assert.equal(group.activeId, "paper");
    assert(group.accounts.find(a => a.id === "live").running);
    assert.deepEqual(errors, []);
    console.log("Passed account controls, versioned strategy conflict, per-account pause, live confirmations, credential masking and switch isolation.");
  } catch (error) {
    await snap("failure");
    console.error(errors, (await page.locator("body").innerText()).slice(-900));
    throw error;
  } finally {
    await browser.close();
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
