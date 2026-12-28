// Runs inside the fully intercepted terminal fixture in risk_ui.cjs.
const assert = require("node:assert/strict");
module.exports = async ({ page, click, btn, wait, capture, checkSquareCorners, dimensions, revision }) => {
  const state = {
    version: 0, account: "paper", rules: [], suppressed: 0, dropped: 0, recent: [],
    channels: [{ id: "desk-a", name: "策略观察" }, { id: "desk-b", name: "交易值班" }],
    events: Object.entries({
      "strategy.activated": "异动激活", "strategy.armed": "进入观察", "strategy.entry": "入场规则命中", "strategy.skipped": "信号未执行或待核对",
      "strategy.exit": "退出规则命中", "strategy.scale_out": "分批止盈触发", "strategy.exit_failed": "策略退出未完成", "strategy.warning": "策略计算提醒",
      "order.submitting": "开始提交委托", "order.accepted": "委托已挂起或触发", "order.partial": "委托部分成交",
      "order.filled": "委托已成交", "order.cancelled": "委托撤销或过期", "order.unknown": "委托结果待核对",
      "order.rejected": "委托被拒绝", "order.reconciled": "委托已核对",
      "trade.settled": "退出成交记账", "trade.expiry": "到期交割结算", "trade.convert": "闪兑记录", "trade.p2p": "P2P 操作记录",
      "risk.halted": "账户停开", "risk.resumed": "停开限制解除", "risk.emergency": "紧急退出停开",
      "risk.reset": "重置回撤基准", "risk.warning": "风险预算提醒", "risk.recovered": "风险预算恢复",
      "market.warning": "行情监控提醒", "market.recovered": "行情监控恢复",
    }).map(([kind, title]) => ({ kind, title })),
    fields: ["event", "title", "time", "account", "mode", "market", "symbol", "strategy", "strategyId", "rule", "side", "action", "price", "qty", "filled", "pnl", "status", "reason", "clientId"],
  };
  let tests = 0, unavailable = false, readFailed = false;
  const endpoints = /\/api\/notifications(?:\/(?:test|channel))?$/;
  await page.route(endpoints, route => {
    const req = route.request();
    const send = (json, status = 200) => route.fulfill({ status, json, headers: { "X-Account-Revision": revision } });
    if (unavailable) {
      assert.equal(req.headers().authorization, undefined);
      return send({ error: "通知服务暂不可用" }, 503);
    }
    if (req.headers().authorization !== "Bearer notification-fixture") return send({ error: "需要授权" }, 403);
    if (req.method() === "GET") return readFailed ? send({ error: "通知存储暂不可用" }, 503) : send(state);
    assert.equal(req.headers()["x-account-revision"], revision);
    const data = req.postDataJSON();
    if (req.url().endsWith("/channel")) {
      if (req.method() === "DELETE") {
        assert.deepEqual(data, {id:"managed",version:2,confirm:"managed"});
        state.channels.pop();
      } else {
        assert.equal(data.address, "https://localhost:18444");
        assert.equal(data.token, data.id ? "" : "cf_"+"a".repeat(43));
        if (data.id) state.channels.pop();
        state.channels.push({id:"managed",name:data.name,managed:{version:data.version+1,address:data.address,remoteId:data.remoteId}});
      }
      return send({ok:true});
    }
    if (req.method() === "PUT") {
      assert.deepEqual(Object.keys(data).sort(), ["rules", "version"]);
      if (data.version !== state.version) return send({ error: "版本冲突" }, 412);
      state.rules = data.rules;
      return send({ version: ++state.version });
    }
    assert.equal(req.method(), "POST");
    assert.deepEqual(data, { channel: "desk-b", confirm: "desk-b" });
    state.recent = [{ id: ++tests, channel: "交易值班", state: "accepted", kind: "test",
      message: "渠道测试", attempts: 1, createdAt: Date.now(), updatedAt: Date.now() }];
    return send({ state: "queued" }, 202);
  });
  await page.route("**/api/strategies", route => route.fulfill({ json: [{ id: "trend", name: "双均线策略" }],
    headers: { "X-Account-Revision": revision } }));
  await click("设置");
  await click("消息通知");
  await click("前往操作授权");
  await page.getByLabel("控制口令").fill("notification-fixture");
  await click("解锁本页");
  await btn("锁定本页").waitFor();
  await click("消息通知");
  const queue = page.getByRole("group", { name: "通知队列" });
  // An older server has no queue measurements. Never infer a healthy, empty queue.
  await queue.getByText("未能保留 0 条").waitFor();
  await click("添加渠道");
  await page.getByLabel("渠道名称").fill("测试通道");
  await page.getByLabel("渠道编号").fill("aa060000-7871-4061-81a3-000000000001");
  await page.getByLabel("发送令牌").fill("cf_"+"a".repeat(43));
  await checkSquareCorners();
  await capture("channel-setup");
  await click("保存渠道");
  await wait("测试通道");
  await click("管理渠道");
  assert.equal(await page.getByLabel("发送令牌").inputValue(),"");
  await page.getByLabel("渠道名称").fill("轮换测试");
  await click("保存渠道");
  await wait("轮换测试");
  await click("管理渠道");
  await click("删除渠道");
  await click("确认删除");
  await wait("渠道已删除");
  assert.equal(tests,0);
  assert.equal(await queue.getByText("内存待写").count(), 0);
  state.reliability = { buffered: 0, staged: 0, recovered: 0, retries: 0, degraded: false, overflow: 0 };
  await click("刷新记录");
  await queue.getByText("内存待写 0 条").waitFor();
  assert.equal(await page.getByRole("alert").count(), 0);
  await click("新建订阅");
  await click("策略观察");
  await click("双均线策略");
  await page.getByLabel("标的 · 逗号分隔").fill("btcusdt，ETHUSDT");
  const ruleField = page.getByLabel("策略规则 ID · 逗号分隔");
  for (const invalid of ['"open', '"x"y', 'a,,b', '""', ',']) {
    await ruleField.fill(invalid);
    assert(await btn("保存订阅").isDisabled(), invalid);
  }
  const ids = ["break out", "a,b", "甲，乙", 'a"b'];
  await ruleField.fill('break out， "a,b", "甲，乙","a""b"');
  await click("保存订阅");
  await wait("订阅已保存");
  assert.deepEqual(state.rules[0].symbols, ["BTCUSDT", "ETHUSDT"]);
  assert.deepEqual(state.rules[0].strategies, ["trend"]);
  assert.deepEqual(state.rules[0].ruleIds, ids);
  await click("编辑");
  assert.equal(await ruleField.inputValue(), 'break out, "a,b", "甲，乙", "a""b"');
  await click("保存订阅");
  await wait("订阅已保存");
  assert.deepEqual(state.rules[0].ruleIds, ids);
  await click("新建订阅");
  await click("开始卖出");
  await click("交易值班");
  const editor = page.locator("#notification-template");
  await editor.fill("【{mode}】{title} · {symbol} {side}  参考价 ");
  await click("插入价格");
  assert.equal(await editor.inputValue(), "【{mode}】{title} · {symbol} {side}  参考价 {price}");
  await checkSquareCorners();
  await capture("notification-editor");
  await dimensions(320);
  const modal = page.getByRole("dialog", { name: "新建消息订阅" });
  assert(await modal.evaluate(e => e.scrollWidth <= e.clientWidth + 1));
  await click("保存订阅");
  await wait("订阅已保存");
  assert.deepEqual(state.rules[1].sides, ["SELL"]);
  assert.deepEqual(state.rules[1].events, ["order.submitting"]);
  assert.equal(state.rules[1].template, "【{mode}】{title} · {symbol} {side}  参考价 {price}");
  assert.deepEqual(state.rules[1].channels, ["desk-b"]);
  await btn("发送测试").last().click();
  await click("取消");
  assert.equal(tests, 0);
  await btn("发送测试").last().click();
  await click("确认发送测试");
  await wait("采风已受理");
  assert.equal(tests, 1);
  state.reliability = { buffered: 13, staged: 17, recovered: 3, retries: 5, degraded: true, overflow: 11 };
  state.suppressed = 2;
  await click("刷新记录");
  const degraded = page.getByRole("alert").filter({ hasText: "通知存储或恢复异常" });
  await degraded.waitFor();
  assert.match(await degraded.innerText(), /消息可能延迟或丢失/);
  for (const text of ["内存待写 13 条", "已暂存 17 条", "转入后备缓冲 11 条",
    "写入重试 5 次", "从交易流水补建 3 条", "冷却跳过 2 条", "未能保留 0 条"]) {
    assert(await queue.getByText(text, { exact: true }).isVisible(), text);
  }
  assert.equal(await queue.getByRole("alert").count(), 0);
  await dimensions(320);
  assert(await queue.evaluate(el => el.scrollWidth <= el.clientWidth + 1));
  await checkSquareCorners();
  await queue.scrollIntoViewIfNeeded();
  await capture("notification-mobile");
  await page.setViewportSize({ width: 1440, height: 960 });
  await capture("notifications");
  state.reliability = { ...state.reliability, buffered: 0, staged: 0, recovered: 7, degraded: false };
  state.dropped = 1;
  await click("刷新记录");
  await queue.getByRole("alert").filter({ hasText: "未能保留 1 条" }).waitFor();
  assert.equal(await degraded.count(), 0);
  assert(await queue.getByText("从交易流水补建 7 条").isVisible());
  // A failed poll must not present the previous snapshot as current.
  readFailed = true;
  await click("刷新记录");
  await wait("当前队列状态未知");
  assert.equal(await queue.count(), 0);
  readFailed = false;
  await click("刷新记录");
  await queue.waitFor();
  await click("上移 开始卖出");
  await page.getByRole("button", { name: "下移 开始卖出" }).waitFor();
  await page.waitForFunction(() => document.querySelector('[aria-label="上移 开始卖出"]')?.disabled &&
    !document.querySelector('[aria-label="下移 开始卖出"]')?.disabled);
  assert.equal(state.rules[0].name, "开始卖出");
  await page.getByRole("switch", { name: "启用 开始卖出" }).click();
  await page.locator('[aria-label="启用 开始卖出"][aria-checked=false]').waitFor();
  assert.equal(state.rules[0].enabled, false);
  await btn("编辑").first().click();
  state.version++;
  await click("保存订阅");
  await wait("其他页面已更新订阅");
  assert.equal(state.rules.length, 2);
  await click("取消");
  await btn("删除").first().click();
  await click("确认删除");
  await wait("订阅已保存");
  assert.equal(state.rules.length, 1);
  // Clearing credentials while the API is unavailable must hide protected data
  // immediately, even if the next request cannot return an authorization error.
  await click("操作授权");
  await click("锁定本页");
  await btn("解锁本页").waitFor();
  unavailable = true;
  await click("消息通知");
  await wait("通知服务暂不可用");
  assert.equal(await page.getByText("采风已受理").count(), 0);
  assert.equal(await page.getByText("入场提醒", { exact: true }).count(), 0);
  await click("关闭设置");
  await page.unroute(endpoints);
  await page.unroute("**/api/strategies");
};
