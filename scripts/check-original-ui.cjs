const assert = require("node:assert/strict");
const { randomUUID } = require("node:crypto");
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || "playwright");

const base = process.env.LIVEOPS_TEST_URL || "http://127.0.0.1:17880";
const password = process.env.LIVEOPS_ADMIN_PASSWORD;
const catalogVersion = process.env.LIVEOPS_UI_CATALOG_VERSION;
const api = "/liveops/api/v1";
const projectPath = "/liveops/model/api/deploy/project";
const listPath = "/liveops/deployDelivers/#/delivers";
const routes = [
  ["/liveops/#/platform", "我的主机"],
  ["/liveops/config/", "配置分组"],
  ["/liveops/cmdb/", "主机调配"],
  ["/liveops/appdeploy/", "创建组合模板"],
  [listPath, "创建工程"],
  ["/liveops/systemcfg/", "环境设置"],
  ["/liveops/systemcfg/#/admin/user", "用户管理"],
  ["/liveops/nodemanage/", "创建节点"],
  ["/liveops/liveopsIac/", "操作流程"],
  ["/liveops/account", "账号中心"],
];

function observe(page, failures) {
  page.setDefaultTimeout(15000);
  page.on("pageerror", e => failures.push(e.message));
  page.on("console", m => {
    if (m.type() === "error") failures.push(m.text().slice(0, 160));
  });
  page.on("response", r => {
    if (r.status() >= 400) failures.push(r.status() + " " + new URL(r.url()).pathname);
  });
}

// The published desktop layout places a 460 px card next to a 547 px illustration.
async function checkLoginLayout(page) {
  const art = page.locator(".auth-art img");
  const form = page.locator(".auth-card");
  const field = page.getByRole("textbox", { name: "账号", exact: true });
  await field.waitFor();
  for (const width of [1440, 1280, 1024, 768, 390, 320]) {
    const height = width === 320 ? 568 : width === 390 ? 844 : 900;
    await page.setViewportSize({ width, height });
    const [image, card, input] = await Promise.all([art.boundingBox(), form.boundingBox(), field.boundingBox()]);
    assert.ok(image && card && input, "login layout");
    if (width >= 1280) {
      assert.equal(image.width, 547);
      assert.equal(image.height, 495);
      assert.equal(card.x, width / 2 + 50);
      assert.ok(Math.abs(card.y - width / 10) < 1);
      assert.equal(card.width, 460);
      assert.equal(card.height, 380);
    } else {
      assert.ok(card.x >= 0 && card.x + card.width <= width, "mobile login card");
      assert.ok(input.x >= 0 && input.x + input.width <= width, "mobile login field");
      assert.ok(image.x >= 0 && image.x + image.width <= width, "login artwork fits viewport");
      const submit = await page.getByRole("button", {name: "登录", exact: true}).boundingBox();
      assert.ok(submit && submit.y + submit.height <= height, "login action fits first viewport");
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width);
    }
  }
  await page.setViewportSize({ width: 1440, height: 900 });
}

async function actionResponse(page, method, path, action) {
  try {
    const [response] = await Promise.all([
      page.waitForResponse(r => new URL(r.url()).pathname === path && r.request().method() === method),
      action(),
    ]);
    return await response.json();
  } catch (err) {
    const fields = await page.locator(".ant-form-item-explain-error:visible").allTextContents();
    throw new Error(method + " " + path + " " + err.message + " " + fields.join(", "));
  }
}

async function main() {
  if (!password) throw new Error("Acceptance account password is required");
  const browser = await chromium.launch({
    executablePath: process.env.CHROME_BIN || undefined,
    args: ["--no-sandbox", "--disable-dev-shm-usage"],
  });
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 }, locale: "zh-CN" });
  const origin = new URL(base).origin;
  const failures = [];
  let projectID, originalEnvironment;
  try {
    await ctx.route("**/*", route => {
      const u = new URL(route.request().url());
      if (["http:", "https:"].includes(u.protocol) && u.origin !== origin) {
        failures.push("unexpected origin");
        return route.abort();
      }
      return route.continue();
    });
    const page = await ctx.newPage();
    observe(page, failures);
    await page.goto(base + "/#delivery");
    await page.locator("input[type=password]").waitFor();
    assert.equal(new URL(page.url()).pathname, "/liveops/login");
    await checkLoginLayout(page);
    await page.locator("input:visible:not([type=password])").first().fill("admin");
    await page.locator("input[type=password]").fill(password);
    await page.getByRole("button", { name: "登录", exact: true }).click();
    await page.waitForURL(u => u.pathname === "/liveops/deployDelivers/" && u.hash === "#/delivers");
    const create = page.getByRole("button", { name: "创建工程" });
    await create.waitFor();
    const environmentChoices = await ctx.request.get(base + api + "/environments");
    assert.ok(environmentChoices.ok());
    originalEnvironment = (await environmentChoices.json()).find(environment => environment.selected);
    assert.equal(originalEnvironment.name, "默认环境");
    await page.locator("#headerApplyName").filter({ hasText: originalEnvironment.name }).waitFor();
    assert.equal(await page.getByText(/^(Administrator|默认W3角色)$/).count(), 0);
    // A direct login with an assigned environment opens the original portal.
    const landing = await ctx.newPage();
    await landing.goto(base + "/liveops/login");
    await landing.waitForURL(u => u.pathname === "/liveops/" && u.hash === "#/platform");
    await landing.getByText("我的主机", { exact: true }).waitFor();
    await landing.close();

    for (let i = 0; i < routes.length; i += 3) {
      await Promise.all(routes.slice(i, i + 3).map(async ([url, label]) => {
        const tab = await ctx.newPage();
        try {
          observe(tab, failures);
          await tab.goto(base + url);
          await tab.getByText(label, { exact: false }).first().waitFor();
          await tab.waitForLoadState("networkidle");
          assert.ok(await tab.title(), url);
        } finally {
          await tab.close();
        }
      }));
    }

    const name = "原页验收-" + randomUUID().slice(0, 8);
    const version = catalogVersion || "2.4.6.8";
    const catalog = await actionResponse(page, "POST", "/liveops/model/api/project/manage/getversion", () => create.click());
    const form = page.locator("form");
    await form.locator("#name").fill(name);
    const versionBox = form.getByRole("combobox");
    if (catalogVersion) {
      assert.equal(catalog.code, "200", catalog.message);
      assert.ok(catalog.data.includes(version), "expected version in source directory");
      await versionBox.click();
      await page.locator(".ant-select-item-option:visible").getByText(version, { exact: true }).click();
    } else {
      await versionBox.fill(version);
    }
    await form.locator("#description").fill("发布页面验证");
    const type = form.getByRole("radio", { name: "部署", exact: true });
    await form.locator("label").filter({ has: page.getByRole("radio", { name: "部署", exact: true }) }).click();
    assert.ok(await type.isChecked(), "deployment type selected");
    assert.equal(await versionBox.inputValue(), version);
    const record = await actionResponse(page, "POST", projectPath, () => form.getByRole("button", { name: /确\s*认/ }).click());
    assert.equal(record.code, "200", record.message);
    projectID = record.data;

    await page.waitForURL(/projectDetail/);
    await page.getByText(name, { exact: true }).first().waitFor();
    await page.reload();
    await page.getByText(name, { exact: true }).first().waitFor();
    await page.goto(base + listPath);
    const row = page.locator("tr").filter({ hasText: name });
    await row.waitFor();
    assert.ok((await row.innerText()).includes(version));
    const exported = await actionResponse(page, "GET", projectPath + "/export", () => row.getByText("导出", { exact: true }).click());
    assert.equal(exported.data.name, name);

    const isolatedEnvironmentName = "原页环境隔离-" + randomUUID().slice(0, 8);
    const createdEnvironment = await ctx.request.post(base + api + "/system/environments", {
      data: { name: isolatedEnvironmentName, class: "development" },
    });
    assert.equal(createdEnvironment.status(), 201);
    const isolatedEnvironment = await createdEnvironment.json();
    await page.reload();
    async function chooseEnvironment(environment) {
      await page.locator("#headerApplyName").click();
      await page.getByRole("button", { name: environment.name, exact: true }).click();
      await page.waitForURL(u => u.pathname === "/liveops/" && u.hash === "#/platform");
      await page.locator("#headerApplyName").filter({ hasText: environment.name }).waitFor();
      const result = await ctx.request.get(base + api + "/environments");
      assert.equal((await result.json()).find(item => item.selected).id, environment.id);
      await page.goto(base + listPath);
      await page.getByRole("button", { name: "创建工程" }).waitFor();
    }
    await chooseEnvironment(isolatedEnvironment);
    const filtered = await ctx.request.get(base + projectPath, { params: { id: projectID, pageNum: 1, pageSize: 10 } });
    const isolatedProjects = await filtered.json();
    assert.equal(isolatedProjects.code, "200", isolatedProjects.message);
    assert.equal(isolatedProjects.data.total, 0, "delivery record must remain in its original environment");
    await chooseEnvironment(originalEnvironment);
    await row.waitFor();
    await page.setViewportSize({ width: 390, height: 844 });
    await page.getByText(name, { exact: true }).first().waitFor();
    assert.deepEqual(failures, []);
    console.log("PASS private login link, published modules and system settings, delivery create/detail/export, isolated environment switching and mobile list");
  } finally {
    try {
      if (projectID) {
        const session = await ctx.request.post(base + api + "/session/environment", {
          data: { environmentId: originalEnvironment.id },
        });
        assert.ok(session.ok());
        const result = await ctx.request.delete(base + projectPath, { params: { id: projectID } });
        assert.equal((await result.json()).code, "200");
      }
    } finally {
      await browser.close();
    }
  }
}
main().catch(err => {
  console.error(err.stack);
  process.exitCode = 1;
});
