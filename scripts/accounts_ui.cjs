// TestAccountBrowser starts this against a loopback server with a temporary
// SQLite ledger, no exchange credentials, no market feed and no execution loop.
const { chromium } = require("playwright");
const assert = require("node:assert/strict");

async function main() {
  const base = process.argv[2];
  assert.match(base, /^http:\/\/127\.0\.0\.1:\d+$/);
  const browser = await chromium.launch({ executablePath: process.env.BT_HEADLESS_CHROME, headless: true });
  try {
    const page = await browser.newPage({ viewport: { width: 1366, height: 870 } });
    page.setDefaultTimeout(7000);
    await page.route("**/*", route => route.request().url().startsWith(base + "/") ? route.continue() : route.abort());
    const errors = [];
    page.on("pageerror", err => errors.push(err.message));
    const button = (root, name) => root.getByRole("button", { name, exact: true });
    const manage = button(page, "账户管理");
    const dialog = page.getByRole("dialog", { name: "账户管理" });
    const settings = page.getByRole("dialog", { name: "设置" });
    await page.goto(base);
    await manage.click();
    await button(dialog, "操作授权").click();
    await settings.getByLabel("新口令", {exact:true}).fill("test-controller");
    await settings.getByLabel("确认口令").fill("test-controller");
    await button(settings, "保存并解锁").click();
    await button(settings, "锁定本页").click();
    await settings.getByLabel("控制口令").fill("test-controller");
    await button(settings, "解锁本页").click();
    await button(settings, "锁定本页").waitFor();
    await button(settings, "消息通知").click();
    await button(settings, "添加渠道").click();
    const channel=page.getByRole("dialog", {name:"添加采风渠道"});
    await channel.getByLabel("渠道名称").fill("只保存不发送");
    await channel.getByLabel("渠道编号").fill("aa060000-7871-4061-81a3-000000000001");
    await channel.getByLabel("发送令牌").fill("cf_"+"a".repeat(43));
    await button(channel, "保存渠道").click();
    await settings.getByText("只保存不发送", {exact:true}).waitFor();
    await button(settings,"管理渠道").click();
    const editor=page.getByRole("dialog", {name:"管理采风渠道"});
    assert.equal(await editor.getByLabel("发送令牌").inputValue(),"");
    await button(editor,"删除渠道").click();
    await button(page,"确认删除").click();
    await settings.getByText("渠道已删除。").waitFor();
    await button(settings, "关闭设置").click();
    await manage.click();
    await button(dialog, "添加账户").click();
    await dialog.getByLabel("账户名称").fill("测试账本");
    await dialog.getByLabel(/初始资金/).fill("4321");
    await button(dialog, "保存账户").click();
    const row = dialog.locator("article").filter({ hasText: "测试账本" });
    await button(row, "检查数据库").click();
    await dialog.getByText(/本地数据库可用/).waitFor();
    await button(dialog, "备份数据库").click();
    await dialog.getByText(/已校验数据库备份/).waitFor();
    await button(row, "开启后台").click();
    await button(dialog, "确认开启后台").click();
    await row.getByText("后台运行中", { exact: true }).waitFor();
    await button(row, "暂停开仓").click();
    await button(dialog, "确认暂停开仓").click();
    await row.getByText("已暂停开仓", { exact: true }).waitFor();
    await button(row, "关闭后台").click();
    await button(dialog, "确认关闭后台").click();
    await row.getByText("未运行", { exact: true }).waitFor();
    const current = dialog.locator("article").filter({ hasText: "当前账户" });
    await button(current, "开启后台").click();
    await button(dialog, "确认开启后台").click();
    await current.getByText("切走后继续", { exact: true }).waitFor();
    await button(row, "切换").click();
    // The websocket can publish the new revision and reload this tab before
    // Chromium exposes the HTTP response. Assert the request and resulting
    // session in the UI, then TestAccountBrowser checks the backend ledger.
    const switched = page.waitForRequest(r => r.url().endsWith("/activate") && r.method() === "POST");
    await button(dialog, "确认切换").click();
    await switched;
    await page.locator('header button[aria-label="账户管理"][title*="测试账本"]').waitFor();
    await manage.click();
    await dialog.getByText(/请先解锁本页/).waitFor();
    await dialog.getByText("后台运行中", { exact: true }).waitFor();
    assert(await button(dialog, "添加账户").isDisabled());
    assert.deepEqual(errors, []);
  } finally {
    await browser.close();
  }
}
main().catch(err => { console.error(err); process.exitCode = 1; });
