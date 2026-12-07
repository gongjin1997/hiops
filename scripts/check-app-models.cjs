const assert = require("node:assert/strict");
const { randomUUID } = require("node:crypto");
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || "playwright");

const base = process.env.LIVEOPS_TEST_URL;
const password = process.env.LIVEOPS_ADMIN_PASSWORD;
const prefix = "/liveops/opsAppDeploy/api/appModel/";

async function verifyResourceFlavorPicker(context, page, suffix) {
  const path = "/liveops/opsAppDeploy/api/template";
  const source = {
    templateName: "浏览器规格验收-" + suffix,
    enterprise: "tenant",
    appid: "cloud-app-" + suffix,
    projectId: "project",
    account: "connector",
    bizType: "compute",
    region: "region-a",
    availabilityZone: "zone-a",
    flavorType: "performance",
    flavorTypeName: "性能型",
    flavor: "4c8g",
    flavorName: "4 核 8 GiB",
    vcpus: 4,
    ram: 8192,
  };
  const post = async (operation, data) => {
    const response = await context.request.post(base + path + "/" + operation, { data });
    assert.equal(response.status(), 200, operation);
    const result = await response.json();
    assert.equal(result.code, "200", JSON.stringify(result));
    return result.data;
  };
  const fixture = await post("save", source);
  try {
    const loaded = page.waitForResponse(response =>
      new URL(response.url()).pathname === path + "/flavorTypes" && response.request().method() === "POST");
    await page.goto(base + "/liveops/appdeploy/#/resourceManage/resourceDeploy");
    const response = await loaded;
    assert.equal(response.status(), 200);
    assert.equal((await response.json()).code, "200");

    const scope = {
      bizTypeCode: source.bizType,
      regionCode: source.region,
      azCode: source.availabilityZone,
      projectId: source.projectId,
      account: source.account,
      appId: source.appid,
    };
    const classes = await post("flavorTypes", scope);
    const flavors = await post("flavors", { ...scope, flavorTypeCode: source.flavorType });
    assert.deepEqual(classes.map(value => [value.flavorTypeCode, value.label]), [["performance", "性能型"]]);
    assert.deepEqual(flavors.map(value => [value.flavorCode, value.flavorName, value.vcpus]), [["4c8g", "4 核 8 GiB", 4]]);
    assert.deepEqual(await post("flavorTypes", { ...scope, projectId: "different-project" }), []);
  } finally {
    await post("delete", { id: fixture.id });
  }
  console.log("PASS 原版云资源页面规格筛选及已登记规格读回");
}

async function main() {
  if (!base || !password) throw new Error("Set the URL and admin password for an isolated LiveOps instance");
  const browser = await chromium.launch({
    executablePath: process.env.CHROME_BIN || undefined,
    args: ["--no-sandbox", "--disable-dev-shm-usage"],
  });
  const name = "verify-app-" + randomUUID().slice(0, 8);
  const edited = name + "-updated";
  let savedID;
  try {
    const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, locale: "zh-CN" });
    await context.route("**/*", route => new URL(route.request().url()).origin === new URL(base).origin ? route.continue() : route.abort());
    const auth = await context.request.post(base + "/liveops/api/v1/login", { data: { username: "admin", password } });
    assert.equal(auth.status(), 200);
    const page = await context.newPage();
    const errors = [];
    page.on("pageerror", error => errors.push(error.message));
    page.setDefaultTimeout(12000);
    const initial = page.waitForResponse(response => new URL(response.url()).pathname === prefix + "query");
    await page.goto(base + "/liveops/appdeploy/#/application/list");
    assert.equal((await (await initial).json()).code, "200");
    const row = text => page.getByRole("row").filter({ has: page.getByRole("cell", { name: text, exact: true }) });
    const save = (action, click) => Promise.all([
      page.waitForResponse(response => new URL(response.url()).pathname === prefix + action),
      click(),
    ]).then(async ([response]) => {
      assert.equal(response.status(), 200, action);
      const body = await response.json();
      assert.equal(body.code, "200", JSON.stringify(body));
      return body;
    });
    try {
      await page.getByRole("button", { name: "创建模板", exact: true }).click();
      await page.getByRole("textbox", { name: /模型名称/ }).fill(name);
      await page.getByRole("textbox", { name: /版本/ }).fill("1.0");
      await page.getByRole("tab", { name: "部署步骤", exact: true }).click();
      await page.getByRole("tab", { name: "控制操作", exact: true }).click();
      const starter = page.getByRole("tabpanel", { name: "控制操作" }).getByRole("listitem").filter({ hasText: "启动被停止的应用依赖" });
      await starter.hover();
      await starter.getByRole("button", { name: /添\s*加/ }).click();
      await page.getByRole("textbox", { name: /步骤显示名/ }).fill("验收启动");
      const persist = () => page.getByRole("button", { name: /保\s*存/ }).click();
      savedID = (await save("save", persist)).data;
      assert.match(savedID, /^[a-f0-9]{32}$/);
      await row(name).waitFor();

      const search = page.getByRole("textbox", { name: "请输入模板名称" });
      await search.fill(name);
      await save("query", () => page.getByRole("button", { name: /查\s*询/ }).click());
      await row(name).waitFor();
      await row(name).getByRole("button", { name: "编辑", exact: true }).click();
      await page.getByRole("tab", { name: "基础信息", exact: true }).click();
      const editName = page.getByRole("textbox", { name: /模型名称/ });
      assert.equal(await editName.inputValue(), name);
      await editName.fill(edited);
      await save("update", persist);
      await row(edited).waitFor();

      await page.reload();
      await row(edited).waitFor();
      await row(edited).getByRole("button", { name: "删除", exact: true }).click();
      const confirm = page.locator(".ant-popconfirm:visible, .ant-modal:visible").getByRole("button", { name: /确\s*认/ });
      await save("delete", () => confirm.click());
      await row(edited).waitFor({ state: "hidden" });
      const loaded = await context.request.post(base + prefix + "query", { data: { amId: savedID } });
      assert.deepEqual((await loaded.json()).data, []);
      assert.deepEqual(errors, []);
      console.log("PASS 原版我的模板创建、筛选、编辑、刷新和删除");
      await verifyResourceFlavorPicker(context, page, name.slice(-8));
    } finally {
      if (savedID) await context.request.post(base + prefix + "delete", { data: { amIds: [savedID] } });
    }
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  console.error(error);
  process.exitCode = 1;
});
