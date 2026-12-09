const assert = require("node:assert/strict");
const { randomUUID } = require("node:crypto");
const { mkdir } = require("node:fs/promises");
const { join } = require("node:path");
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || "playwright");

const base = process.env.HIOPS_TEST_URL;
const adminPassword = process.env.HIOPS_ADMIN_PASSWORD;
const screenshots = process.env.HIOPS_TEST_SCREENSHOTS;
const system = "/liveops/systemcfg/";
const api = "/api/v1";
const permissions = "#/systemcfg/authManager";

async function login(context, username, password) {
  const response = await context.request.post(base + api + "/login", { data: { username, password } });
  assert.equal(response.status(), 200, "local login");
}

async function createAccount(page, { username, name }) {
  await page.getByRole("textbox", { name: "登录名", exact: true }).fill(username);
  await page.getByRole("textbox", { name: "显示姓名", exact: true }).fill(name);
  await page.getByRole("button", { name: "开通账号", exact: true }).click();
  const code = page.locator(".account-code code");
  await code.waitFor();
  const value = await code.textContent();
  assert.match(value, /^[a-f0-9]{64}$/);
  await page.getByRole("button", { name: "收起", exact: true }).click();
  return value;
}

async function grantMember(page, username, role) {
  await page.getByRole("button", { name: "添加成员", exact: true }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("textbox", { name: "登录名", exact: true }).fill(username);
  await dialog.getByRole("button", { name: "查找账号", exact: true }).click();
  await dialog.getByRole("combobox", { name: "环境角色", exact: true }).selectOption(role);
  await dialog.getByRole("button", { name: "保存授权", exact: true }).click();
  await dialog.waitFor({ state: "hidden" });
}

async function manageBusinessPolicies(page, memberPage, account) {
  const button = (root, name) => root.getByRole("button", { name, exact: true });
  await page.getByRole("link", { name: "业务访问规则", exact: true }).click();
  const panel = page.locator("section.sys-policy");
  const choose = kind => panel.getByLabel("管理内容").selectOption(kind);
  const dialog = page.getByRole("dialog");
  const create = async (name,code) => {
    await button(panel,"新建" + name).click();
    await dialog.getByLabel("名称", {exact:true}).fill(name + "验收");
    await dialog.getByLabel("编码", {exact:true}).fill(code);
    await button(dialog,"保存").click();
    await dialog.waitFor({state:"hidden"});
  };
  const group = panel.getByRole("listitem").filter({hasText:"权限组验收"});
  const permission = panel.getByRole("listitem").filter({hasText:"权限项验收"});
  await create("权限组","audit.operators");
  await choose("perms");
  await create("权限项","audit.dictionary");
  await button(permission,"接口规则").click();
  await dialog.getByLabel("业务接口路径").fill("/liveops/system/api/dictionary");
  await button(dialog,"添加规则").click();
  await dialog.getByText("GET /liveops/system/api/dictionary",{exact:true}).waitFor();
  await button(dialog,"关闭").click();
  const read = async () => (await memberPage.context().request.get(base + "/liveops/system/api/dictionary")).status();
  assert.equal(await read(),403,"an active member has no implicit grant");
  await choose("roles");
  await button(group,"配置权限组").click();
  await dialog.getByRole("checkbox",{name:"权限项验收"}).check();
  await button(dialog,"保存权限项").click();
  await dialog.getByText("已保存组内权限。").waitFor();
  const members = dialog.getByLabel("环境成员",{exact:true});
  await members.selectOption({label:account.name+"（"+account.username+"）"});
  await button(dialog,"添加成员").click();
  await dialog.getByText("已添加成员。").waitFor();
  assert.equal(await read(),200,"same existing member session gains read access");
  await button(dialog,"关闭").click();
  await page.setViewportSize({width:390,height:844});
  await button(group,"配置权限组").click();
  assert.equal(await dialog.getByRole("checkbox",{name:"权限项验收"}).isChecked(),true);
  await button(dialog,"移除").click();
  await dialog.getByText("已移除成员。").waitFor();
  assert.equal(await read(),403,"same session loses read access immediately");
  assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth),390);
  await button(dialog,"关闭").click();
  await page.setViewportSize({width:1440,height:900});
  await choose("perms");
  await button(permission,"接口规则").click();
  await button(dialog,"删除").click();
  await button(dialog,"确认移除规则").click();
  await dialog.getByText("此权限项暂无接口规则。").waitFor();
  assert.equal(await read(),200,"clearing the final rule restores the basic environment role");
  await button(dialog,"关闭").click();
  await page.getByRole("link", { name: "环境成员", exact: true }).click();
}

async function main() {
  if (!base || !adminPassword) {
    throw new Error("Set HIOPS_TEST_URL and HIOPS_ADMIN_PASSWORD for an isolated acceptance instance");
  }
  const origin = new URL(base).origin;
  const browser = await chromium.launch({
    executablePath: process.env.CHROME_BIN || undefined,
    args: ["--no-sandbox", "--disable-dev-shm-usage"],
  });
  const faults = [];

  async function newPage(username, password) {
    const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, locale: "zh-CN" });
    await login(context, username, password);
    await context.route("**/*", route => {
      const url = new URL(route.request().url());
      if (url.protocol.startsWith("http") && url.origin !== origin) {
        faults.push("unexpected resource origin " + url.origin);
        return route.abort();
      }
      return route.continue();
    });
    const page = await context.newPage();
    page.setDefaultTimeout(12000);
    page.on("pageerror", error => faults.push(error.message));
    page.on("console", message => {
      if (message.type() === "error") faults.push(message.text());
    });
    return page;
  }

  async function screenshot(page, filename) {
    if (!screenshots) return;
    await mkdir(screenshots, { recursive: true });
    await page.screenshot({ path: join(screenshots, filename) });
  }

  try {
    const run = randomUUID().slice(0, 8);
    const name = "验收环境 " + run;
    const updated = "改名验收环境 " + run;
    const delegate = { username: "qa-env-admin-" + run, name: "环境验收管理员" };
    const member = { username: "qa-env-user-" + run, name: "环境验收成员" };
    const app = { slug: "qa-app-" + run, name: "应用部署验收" };
    const page = await newPage("admin", adminPassword);

    await page.goto(base + system);
    await page.getByRole("heading", { name: "环境设置", exact: true }).waitFor();
    assert.match(await page.title(), /环境设置.*运维平台/);
    assert.equal(await page.locator(".sys-admin-sidebar").evaluate(node => node.offsetWidth), 200);
    assert.equal(await page.getByText(/Administrator|默认W3角色/).count(), 0);
    await page.getByRole("button", { name: "新建环境", exact: true }).click();
    const editor = page.getByRole("dialog");
    await editor.getByRole("textbox", { name: "环境名称", exact: true }).fill(name);
    await editor.getByRole("combobox", { name: "环境类型", exact: true }).selectOption("staging");
    const parameterStore = editor.getByRole("combobox", { name: "新部署的全局参数", exact: true });
    assert.equal(await parameterStore.inputValue(), "environment");
    await parameterStore.selectOption("runtime");
    await parameterStore.selectOption("environment");
    await editor.getByRole("textbox", { name: "环境说明", exact: true }).fill("浏览器验收");
    const config = editor.getByRole("textbox", { name: "环境配置（JSON）", exact: true });
    await config.fill("[]");
    await editor.getByRole("button", { name: "保存环境", exact: true }).click();
    await editor.getByRole("alert").getByText("环境配置须为 JSON 对象，例如 {}。").waitFor();
    await config.fill('{"retentionDays": 7}');
    await editor.getByRole("button", { name: "保存环境", exact: true }).click();
    await editor.waitFor({ state: "hidden" });
    await page.getByRole("row").filter({ hasText: name }).getByRole("button", { name: "编辑", exact: true }).click();
    await editor.getByRole("textbox", { name: "环境名称", exact: true }).fill(updated);
    assert.match(await config.inputValue(), /retentionDays/);
    assert.equal(await parameterStore.inputValue(), "environment");
    await screenshot(page, "environment-deployment-parameters.png");
    await editor.getByRole("button", { name: "保存环境", exact: true }).click();
    await editor.waitFor({ state: "hidden" });
    let environment = page.getByRole("row").filter({ hasText: updated });
    const registryAction = environment.getByRole("button", { name: "镜像仓库", exact: true });
    await registryAction.click();
    await editor.getByLabel("仓库根地址").fill("https://registry.example.invalid");
    await editor.getByLabel("命名空间").fill("qa-team");
    await editor.getByLabel("认证方式").selectOption("basic");
    await editor.getByLabel("仓库用户名").fill("registry-fixture");
    await editor.getByLabel("仓库密码").fill("disposable-password-" + run);
    await editor.getByRole("button", { name: "保存仓库" }).click();
    await editor.waitFor({ state: "hidden" });
    await registryAction.click();
    assert.equal(await editor.getByLabel("命名空间").inputValue(), "qa-team");
    assert.equal(await editor.getByLabel("仓库用户名").inputValue(), "");
    assert.equal(await editor.getByLabel("仓库密码").inputValue(), "");
    await editor.getByRole("button", { name: "取消" }).click();
    await editor.waitFor({ state: "hidden" });

    await environment.getByRole("button", { name: "设为当前", exact: true }).click();
    await environment.getByText("当前环境", { exact: true }).waitFor();
    await page.reload();
    await environment.getByText("当前环境", { exact: true }).waitFor();
    await screenshot(page, "environment-settings.png");
    await environment.getByRole("link", { name: "管理权限", exact: true }).click();
    assert.equal(new URL(page.url()).hash, permissions);
    const environmentID = new URL(page.url()).searchParams.get("environment");
    assert.ok(environmentID);
    const adminCSRF = (await page.context().cookies()).find(x => x.name === "hiops_csrf");
    const application = await page.context().request.post(base + api + "/environments/" + environmentID + "/settings/commands", {
      headers: { "Idempotency-Key": randomUUID(), ...(adminCSRF ? { "X-CSRF-Token": adminCSRF.value } : {}) },
      data: { action: "app", slug: app.slug, name: app.name, revision: 0 },
    });
    assert.equal(application.status(), 200, "create an application for deployment permissions");

    await page.getByRole("link", { name: "用户管理", exact: true }).click();
    await page.getByRole("heading", { name: "用户管理", exact: true }).waitFor();
    const delegateCode = await createAccount(page, delegate);
    const memberCode = await createAccount(page, member);
    await screenshot(page, "local-users.png");
    await page.getByRole("link", { name: "环境权限", exact: true }).click();
    await page.getByRole("combobox", { name: "授权环境", exact: true }).waitFor();
    assert.equal(await page.getByRole("combobox", { name: "授权环境", exact: true }).inputValue(), environmentID);
    await grantMember(page, delegate.username, "admin");
    const delegatePass = "Local-Env-Fixture-01";
    const activation = await page.context().request.post(base + api + "/account/activate", {
      data: { code: delegateCode, password: delegatePass },
    });
    assert.equal(activation.status(), 200);

    const delegated = await newPage(delegate.username, delegatePass);
    await delegated.goto(base + "/liveops/login?returnTo=" + encodeURIComponent("/liveops/deployDelivers/#/delivers"));
    await delegated.waitForURL(url => url.pathname === "/liveops/deployDelivers/" && url.hash === "#/delivers");
    await delegated.getByRole("button", { name: "创建工程", exact: true }).waitFor();
    const currentEnvironment = delegated.locator("#hic_Header #headerApplyName");
    await currentEnvironment.getByText(updated, {exact:true}).waitFor();
    await delegated.goto(base + system + permissions);
    await delegated.getByRole("heading", { name: "环境权限", exact: true }).waitFor();
    assert.equal(await delegated.getByRole("link", { name: "用户管理", exact: true }).count(), 0);
    assert.equal(await delegated.getByRole("link", { name: "栏目管理", exact: true }).count(), 0);
    const scopePicker = delegated.getByRole("combobox", { name: "授权环境", exact: true });
    const unknownEnvironment = randomUUID();
    await delegated.goto(base + system + "?environment=" + unknownEnvironment + permissions);
    await delegated.getByText("链接中的环境不存在或您没有该环境的管理权限。", { exact: true }).waitFor();
    assert.equal(await scopePicker.inputValue(), "");
    assert.equal(await delegated.getByRole("button", { name: "添加成员", exact: true }).count(), 0);
    await scopePicker.selectOption(environmentID);
    await delegated.getByRole("button", { name: "添加成员", exact: true }).waitFor();
    await delegated.goBack();
    await delegated.getByText("链接中的环境不存在或您没有该环境的管理权限。", { exact: true }).waitFor();
    await delegated.goForward();
    await delegated.getByRole("button", { name: "添加成员", exact: true }).waitFor();
    for (const [fragment, directory] of [["role", "roles"], ["perm", "perms"], ["appPerm", "sources"]]) {
      await delegated.goto(base + system + "?environment=" + environmentID + "#/admin/" + fragment);
      await delegated.getByRole("heading", { name: "业务访问规则", exact: true }).waitFor();
      await delegated.waitForFunction(expected => document.querySelector("section.sys-policy select")?.value === expected, directory);
      assert.equal(await scopePicker.inputValue(), environmentID);
    }
    await delegated.getByRole("link", { name: "环境成员", exact: true }).click();
    await grantMember(delegated, member.username, "operator");
    const memberPass = "Scoped-Biz-Fixture-01";
    const activated = await delegated.context().request.post(base + api + "/account/activate", {data:{code:memberCode,password:memberPass}});
    assert.equal(activated.status(),200);
    const memberBrowser = await newPage(member.username,memberPass);
    await manageBusinessPolicies(delegated,memberBrowser,member);
    console.log("PASS native business policy editor, role and permission, real allow/revoke for an existing session at desktop and mobile widths");
    const memberRow = delegated.getByRole("row").filter({ hasText: member.username });
    await memberRow.getByRole("cell", { name: "环境操作员", exact: true }).waitFor();
    const scope = new URLSearchParams({environment:environmentID, app:app.slug});
    await delegated.goto(base + system + "?" + scope + permissions);
    const deploymentTarget = new URL(delegated.url());
    assert.equal(deploymentTarget.pathname, system);
    assert.equal(deploymentTarget.hash, permissions);
    assert.equal(deploymentTarget.searchParams.get("environment"), environmentID);
    assert.equal(deploymentTarget.searchParams.get("app"), app.slug);
    const deploymentRow = delegated.getByRole("row").filter({ hasText: app.name });
    await deploymentRow.getByRole("cell", { name: "所有环境操作员", exact: true }).waitFor();
    assert.equal(await deploymentRow.getAttribute("class"), "is-targeted");
    await deploymentRow.getByRole("button", { name: "编辑部署授权", exact: true }).click();
    const deployment = delegated.getByRole("dialog");
    await deployment.getByRole("checkbox", { name: "仅指定环境操作员可部署", exact: true }).check();
    const designated = deployment.getByRole("checkbox", { name: new RegExp(member.name) });
    await designated.check();
    await deployment.getByRole("button", { name: "保存授权", exact: true }).click();
    await deploymentRow.getByRole("cell", { name: "限指定操作员", exact: true }).waitFor();
    await delegated.reload();
    await deploymentRow.getByRole("cell", { name: "限指定操作员", exact: true }).waitFor();
    await deploymentRow.getByRole("button", { name: "编辑部署授权", exact: true }).click();
    assert.ok(await designated.isChecked());
    await screenshot(delegated, "application-permissions.png");
    await deployment.getByRole("button", { name: "取消", exact: true }).click();
    await delegated.getByRole("link", { name: "环境成员", exact: true }).click();
    await memberRow.getByRole("button", { name: "调整权限", exact: true }).click();
    await delegated.getByRole("dialog").getByRole("combobox", { name: "环境角色", exact: true }).selectOption("viewer");
    await delegated.getByRole("button", { name: "保存授权", exact: true }).click();
    await memberRow.getByRole("cell", { name: "只读成员", exact: true }).waitFor();
    await screenshot(delegated, "environment-permissions.png");
    await memberRow.getByRole("button", { name: "撤销权限", exact: true }).click();
    await delegated.getByRole("button", { name: "确认撤销", exact: true }).click();
    await memberRow.waitFor({ state: "detached" });
    await delegated.getByRole("link", { name: "环境设置", exact: true }).click();
    await delegated.getByRole("row").filter({ hasText: updated }).waitFor();
    assert.equal(await delegated.getByRole("button", { name: "新建环境", exact: true }).count(), 0);

    await page.getByRole("link", { name: "环境设置", exact: true }).click();
    environment = page.getByRole("row").filter({ hasText: updated });
    await environment.waitFor();
    for (const width of [800, 620, 320, 390]) {
      await page.setViewportSize({ width, height: 844 });
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width);
      const wrap = page.locator(".sys-admin-table-wrap").first();
      assert.ok(await wrap.evaluate(el => el.scrollWidth <= el.clientWidth + 1), "environment table fits " + width);
      const editBox = await environment.getByRole("button", { name: "编辑", exact: true }).boundingBox();
      assert.ok(editBox && editBox.x >= 0 && editBox.x + editBox.width <= width + 1, "edit action fits " + width);
    }
    await screenshot(page, "environment-settings-mobile.png");
    assert.deepEqual(faults, []);
    console.log("PASS environment settings and masked registry credentials, environment selection, account registration, delegated permissions, application deployment permissions, and responsive layout");
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  console.error(error.stack || error.message);
  process.exitCode = 1;
});
