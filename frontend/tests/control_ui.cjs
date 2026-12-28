const assert = require("node:assert/strict");

module.exports = async ({page, click, btn, wait, capture, checkSquareCorners, dimensions, revision}) => {
  const state = { version: 0, configured:false, local:true, live:false, multi:true, account:"paper", mode:"paper", permissions:{} };
  const password = "fixture-passphrase";
  const changes = [];
  await page.route("**/api/control**", route => {
    const req = route.request();
    const path = new URL(req.url()).pathname;
    const send = (json, status = 200) => route.fulfill({ status, json, headers: {"X-Account-Revision":revision} });
    if (path === "/api/control") return send({ ...state, authorized: !!req.headers().authorization });
    const body = req.postDataJSON();
    if (path === "/api/control/unlock") {
      if (body.password === "wrong") return send({ error: "控制口令不正确" }, 400);
      assert(["notification-fixture","fixture-only"].includes(body.password));
      return send({session: body.password});
    }
    assert.equal(req.headers()["x-account-revision"], revision);
    if (path === "/api/control/password") {
      assert.deepEqual(body, {version:0, password});
      state.configured = true;
      state.version++;
      return send({session:"test-authorization"});
    }
    assert.equal(req.headers().authorization,"Bearer test-authorization");
    assert.equal(path,"/api/control/live");
    assert.equal(body.version,state.version++);
    assert.equal(body.confirm,"live-access");
    state.live = body.enabled;
    changes.push(body.enabled);
    return send({ok:true});
  });
  await click("设置");
  await click("操作授权");
  await btn("保存并解锁").waitFor();
  await checkSquareCorners();
  await capture("authorization-setup");
  await capture("authorization-fields", ".cc-box");
  await dimensions(320);
  await dimensions(1440);
  await page.getByLabel("新口令",{exact:true}).fill(password);
  await page.getByLabel("确认口令").fill(password+"x");
  await click("保存并解锁");
  await wait("两次输入的口令不一致");
  assert.equal(state.version,0);
  await page.getByLabel("确认口令").fill(password);
  await click("保存并解锁");
  await btn("锁定本页").waitFor();
  assert.equal(await page.evaluate(value => JSON.stringify([localStorage,sessionStorage]).includes(value),password), false);
  await capture("authorization-paper");
  const live = page.getByRole("switch",{name:"实盘准入"});
  await live.click();
  await click("取消");
  assert.deepEqual(changes, []);
  await live.click();
  await click("确认开启");
  await wait("实盘准入已开启");
  await live.click();
  await click("确认关闭");
  await wait("实盘准入已关闭");
  assert.deepEqual(changes,[true,false]);
  await click("锁定本页");
  await page.getByLabel("控制口令").fill("wrong");
  await click("解锁本页");
  await wait("控制口令不正确");
  assert.equal(await live.count(),0);
  await click("关闭设置");
};
