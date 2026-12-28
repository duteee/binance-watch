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
    const risk = page.getByRole("dialog", { name: "风控中心" });
    await page.goto(base);
    await manage.click();
    await button(dialog, "风控中心").click();
    await risk.locator("summary").filter({ hasText: "控制令牌" }).click();
    await risk.getByLabel("控制令牌").fill("test-controller");
    await button(risk, "仅本页使用").click();
    await button(risk, "关闭风控中心").click();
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
    const switched = page.waitForResponse(r => r.url().endsWith("/activate") && r.status() === 200);
    await button(dialog, "确认切换").click();
    await switched;
    await page.locator('header button[aria-label="账户管理"][title*="测试账本"]').waitFor();
    await manage.click();
    await dialog.getByText(/请在风控中心载入控制令牌/).waitFor();
    await dialog.getByText("后台运行中", { exact: true }).waitFor();
    assert(await button(dialog, "添加账户").isDisabled());
    assert.deepEqual(errors, []);
  } finally {
    await browser.close();
  }
}
main().catch(err => { console.error(err); process.exitCode = 1; });
