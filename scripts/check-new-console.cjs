// Hand Infra OPS 新前端（P6）全量端到端与视觉布局门禁验收脚本（DESIGN.md 9.10）。
const assert = require("node:assert/strict");
const { randomUUID } = require("node:crypto");
const fs = require("node:fs");
const path = require("node:path");
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || "playwright");

const base = process.env.HIOPS_TEST_URL;
const adminPassword = process.env.HIOPS_ADMIN_PASSWORD;
const screenshotDir = process.env.HIOPS_P6_SCREENSHOT_DIR || "";

async function maybeShot(page, filename) {
  if (!screenshotDir) return;
  fs.mkdirSync(screenshotDir, { recursive: true });
  await page.screenshot({ path: path.join(screenshotDir, filename), fullPage: false });
}

async function assertLayoutInvariants(page, viewport, label) {
  const metrics = await page.evaluate(() => {
    const header = document.querySelector(".shell-header");
    const sidebar = document.querySelector(".shell-sidebar");
    const h1s = document.querySelectorAll("h1");
    const h1InCrumb = document.querySelector(".shell-crumb h1");
    const se = document.scrollingElement || document.documentElement;
    return {
      headerHeight: header ? Math.round(header.getBoundingClientRect().height) : 0,
      sidebarWidth: sidebar ? Math.round(sidebar.getBoundingClientRect().width) : 0,
      h1Count: h1s.length,
      h1InCrumb: Boolean(h1InCrumb),
      scrollHeight: se.scrollHeight,
      clientHeight: window.innerHeight,
      scrollWidth: se.scrollWidth,
      clientWidth: window.innerWidth,
    };
  });
  assert.equal(metrics.headerHeight, 48, `${label}: header height must be 48px`);
  assert.equal(metrics.h1Count, 1, `${label}: must have exactly one h1`);
  assert.equal(metrics.h1InCrumb, true, `${label}: h1 must live inside .shell-crumb`);
  assert.ok(
    metrics.scrollHeight <= viewport.height + 2,
    `${label}: zero page-level vertical scroll violated (${metrics.scrollHeight} > ${viewport.height})`,
  );
  assert.ok(
    metrics.scrollWidth <= viewport.width + 2,
    `${label}: horizontal overflow (${metrics.scrollWidth} > ${viewport.width})`,
  );
}

async function main() {
  if (!base || !adminPassword) {
    throw new Error("HIOPS_TEST_URL and HIOPS_ADMIN_PASSWORD are required");
  }
  const browser = await chromium.launch({
    executablePath: process.env.CHROME_BIN || undefined,
    args: ["--no-sandbox", "--disable-dev-shm-usage"],
  });

  try {
    const context = await browser.newContext({
      locale: "zh-CN",
      viewport: { width: 1440, height: 900 },
    });
    const page = await context.newPage();
    const pageErrors = [];
    const badRequests = [];
    const nonV1ApiCalls = [];

    page.on("pageerror", (err) => pageErrors.push(err.message));
    page.on("response", (res) => {
      const url = new URL(res.url());
      if (res.status() >= 500) {
        badRequests.push(`${res.status()} ${url.pathname}`);
      }
      const rtype = res.request().resourceType();
      if (
        (rtype === "fetch" || rtype === "xhr" || rtype === "eventsource") &&
        !url.pathname.startsWith("/api/v1/")
      ) {
        nonV1ApiCalls.push(url.pathname);
      }
    });

    // 1. 未登录访问 /console 自动跳转 /login
    await page.goto(`${base}/console`);
    await page.waitForURL((u) => u.pathname === "/login");
    await page.getByPlaceholder("请输入登录名").waitFor();
    await maybeShot(page, "01-login.png");

    // 2. 登录进入运维总览
    await page.getByPlaceholder("请输入登录名").fill("admin");
    await page.getByPlaceholder("请输入密码").fill(adminPassword);
    await page.getByRole("button", { name: "登录", exact: true }).click();
    await page.waitForURL((u) => u.pathname.startsWith("/console/env/") && u.pathname.endsWith("/home"));
    await page.locator(".shell-sidebar").waitFor();
    await page.locator(".stats").waitFor();

    // 3. 核对服务端权限计算的 12 个一级菜单与 42 个四字二级菜单
    const navRes = await context.request.get(`${base}/api/v1/me/navigation?environment=main`);
    assert.equal(navRes.status(), 200);
    const navJson = await navRes.json();
    const navItems = Array.isArray(navJson) ? navJson : navJson.items || [];
    assert.equal(navItems.length, 12, `expected 12 top-level menus, got ${navItems.length}`);
    let subCount = 0;
    for (const top of navItems) {
      assert.equal([...top.name].length, 4, `top menu ${top.name} must be 4 Chinese chars`);
      for (const ch of top.children || []) {
        subCount += 1;
        assert.equal([...ch.name].length, 4, `submenu ${ch.name} must be 4 Chinese chars`);
      }
    }
    assert.equal(subCount, 42, `expected 42 four-char submenus, got ${subCount}`);

    // 4. 校验 1440x900 布局不变量与折叠侧栏
    await assertLayoutInvariants(page, { width: 1440, height: 900 }, "overview-1440");
    await maybeShot(page, "02-overview.png");
    await page.getByRole("button", { name: "折叠导航" }).click();
    await page.waitForFunction(() => document.querySelector(".shell-root")?.classList.contains("is-collapsed"));
    await page.getByRole("button", { name: "展开导航" }).click();
    await page.waitForFunction(() => !document.querySelector(".shell-root")?.classList.contains("is-collapsed"));

    // 5. 键盘快捷键 Ctrl+K 打开全局搜索，输入旧菜单名“资源管理”跳到“主机资产”
    await page.keyboard.press("Control+k");
    const searchInput = page.getByLabel("搜索菜单");
    await searchInput.waitFor();
    await searchInput.fill("资源管理");
    await page.locator(".palette").getByText("主机资产").first().waitFor();
    await maybeShot(page, "17-search-palette.png");
    await page.keyboard.press("Enter");
    await page.waitForURL((u) => u.pathname.endsWith("/assets/hosts"));
    await assertLayoutInvariants(page, { width: 1440, height: 900 }, "hosts-1440");
    await maybeShot(page, "07-assets-hosts.png");

    // 验证 Esc 关闭全局搜索面板
    await page.keyboard.press("Control+k");
    await searchInput.waitFor();
    await page.keyboard.press("Escape");
    assert.equal(await page.locator(".palette").count(), 0, "Esc must close search palette");

    // 6. 巡航全部 12 组代表页面 + 组件总览 + 个人账号 + 404 状态
    const envMatch = new URL(page.url()).pathname.match(/^\/console\/env\/([^/]+)/);
    const envId = envMatch ? envMatch[1] : "main";
    const pagesToVerify = [
      { path: `/console/env/${envId}/delivery/projects`, shot: "03-delivery-projects.png", title: "交付工程" },
      { path: `/console/env/${envId}/delivery/params`, title: "工程参数" },
      { path: `/console/env/${envId}/delivery/rules`, title: "制品规则" },
      { path: `/console/env/${envId}/delivery/catalog`, title: "服务目录" },
      { path: `/console/env/${envId}/approvals`, shot: "04-approvals.png", title: "审批中心" },
      { path: `/console/env/${envId}/release/releases`, shot: "05-releases.png", title: "发布记录" },
      { path: `/console/env/${envId}/release/changes`, title: "变更管理" },
      { path: `/console/env/${envId}/release/workflows`, title: "编排流程" },
      { path: `/console/env/${envId}/release/schedules`, title: "定时任务" },
      { path: `/console/env/${envId}/apps/templates`, shot: "06-apps-templates.png", title: "部署模板" },
      { path: `/console/env/${envId}/apps/components`, title: "组件模板" },
      { path: `/console/env/${envId}/apps/stacks`, title: "部署堆栈" },
      { path: `/console/env/${envId}/assets/nodes`, shot: "08-assets-nodes.png", title: "执行节点" },
      { path: `/console/env/${envId}/assets/topology`, title: "业务拓扑" },
      { path: `/console/env/${envId}/assets/processes`, title: "进程管理" },
      { path: `/console/env/${envId}/assets/groups`, title: "动态分组" },
      { path: `/console/env/${envId}/assets/models`, title: "资产模型" },
      { path: `/console/env/${envId}/config/items`, shot: "09-config-center.png", title: "配置中心" },
      { path: `/console/env/${envId}/config/files`, title: "配置文件" },
      { path: `/console/env/${envId}/config/masterdata`, title: "基础数据" },
      { path: `/console/env/${envId}/config/dictionaries`, title: "数据字典" },
      { path: `/console/env/${envId}/ops/dispatch`, title: "文件分发" },
      { path: `/console/env/${envId}/ops/collect`, title: "文件收集" },
      { path: `/console/env/${envId}/ops/command`, title: "命令执行" },
      { path: `/console/env/${envId}/ops/records`, shot: "10-ops-records.png", title: "执行记录" },
      { path: `/console/env/${envId}/ops/scripts`, title: "脚本仓库" },
      { path: `/console/env/${envId}/ops/software`, title: "软件仓库" },
      { path: `/console/env/${envId}/ops/accounts`, title: "执行账号" },
      { path: `/console/env/${envId}/api/apis`, title: "接口列表" },
      { path: `/console/env/${envId}/api/routes`, shot: "11-api-routes.png", title: "接口路由" },
      { path: `/console/env/${envId}/api/calls`, title: "调用记录" },
      { path: `/console/env/${envId}/monitor/alerts`, title: "告警事件" },
      { path: `/console/env/${envId}/monitor/metrics`, shot: "12-monitor-metrics.png", title: "运行指标" },
      { path: `/console/env/${envId}/monitor/checks`, title: "服务检查" },
      { path: `/console/env/${envId}/audit`, shot: "13-audit.png", title: "审计日志" },
      { path: `/console/admin/environments`, shot: "14-admin-environments.png", title: "环境管理", platform: true },
      { path: `/console/admin/users`, title: "用户管理", platform: true },
      { path: `/console/admin/roles`, title: "角色权限", platform: true },
      { path: `/console/admin/tokens`, title: "访问令牌", platform: true },
      { path: `/console/admin/menus`, title: "菜单管理", platform: true },
      { path: `/console/admin/integrations`, shot: "15-admin-integrations.png", title: "集成配置", platform: true },
      { path: `/console/admin/oplogs`, title: "操作日志", platform: true },
      { path: `/console/admin/upgrade`, title: "平台升级", platform: true },
      { path: `/console/components`, shot: "16-components.png", title: "组件总览", platform: true },
      { path: `/account/profile`, title: "个人账号", platform: true },
    ];

    for (const entry of pagesToVerify) {
      await page.goto(`${base}${entry.path}`);
      await page.locator(".shell-crumb h1").filter({ hasText: entry.title }).waitFor();
      if (entry.platform) {
        const swText = await page.locator(".env-switch").innerText();
        assert.ok(swText.includes("全局"), `${entry.path} must display 全局 in env switcher`);
        assert.equal(await page.locator(".shell-header.is-production").count(), 0, `${entry.path} must not show production red border`);
      }
      await assertLayoutInvariants(page, { width: 1440, height: 900 }, entry.path);
      if (entry.shot) await maybeShot(page, entry.shot);
    }

    // 7. 校验 1280x720 视口布局不变量
    await page.setViewportSize({ width: 1280, height: 720 });
    await page.goto(`${base}/console/env/${envId}/home`);
    await page.locator(".stats").waitFor();
    await assertLayoutInvariants(page, { width: 1280, height: 720 }, "overview-1280x720");
    await page.setViewportSize({ width: 1440, height: 900 });

    // 8. 交互端到端：新建生产环境并验证页头 2px 生产红线
    const prodName = `验收生产-${randomUUID().slice(0, 6)}`;
    await page.goto(`${base}/console/admin/environments`);
    await page.getByRole("button", { name: "新建环境" }).click();
    await page.getByPlaceholder("例如：华东生产").fill(prodName);
    await page.getByRole("radio", { name: /生产/ }).click();
    await page.getByRole("button", { name: "创建环境" }).click();
    await page.getByText(prodName).first().waitFor();

    const envList = await (await context.request.get(`${base}/api/v1/system/environments`)).json();
    const createdProd = (Array.isArray(envList) ? envList : []).find((e) => e.name === prodName);
    assert.ok(createdProd && createdProd.class === "production", "production env must be created");

    // 切换到新生产环境验证生产红线
    await page.goto(`${base}/console/env/${encodeURIComponent(createdProd.id)}/home`);
    await page.locator(".shell-header.is-production").waitFor();

    // 9. 交互端到端：新建第 2 轨交付工程并验证后端步骤树渲染
    await page.goto(`${base}/console/env/${envId}/delivery/projects/new`);
    const projName = `验收调测工程-${randomUUID().slice(0, 6)}`;
    await page.getByPlaceholder(/首次部署/).fill(projName);
    await page.getByRole("radio", { name: /服务调测/ }).click();
    await page.getByPlaceholder("例如：sample-erp", { exact: true }).fill("sample-erp");
    await page.getByRole("button", { name: "创建并进入工程" }).click();
    await page.waitForURL((u) => u.pathname.includes("/delivery/projects/") && !u.pathname.endsWith("/new"));
    await page.getByText(projName).first().waitFor();
    await page.locator(".tl-row").first().waitFor();
    await maybeShot(page, "18-delivery-project-detail.png");

    // 10. 交互端到端：节点双通道巡检
    await page.goto(`${base}/console/env/${envId}/assets/nodes/inspection`);
    await page.getByRole("button", { name: "开始双通道巡检" }).click();
    await page.getByText("Go Agent 节点总数").waitFor();

    // 11. 404 状态与不出现空白页
    await page.goto(`${base}/console/env/${envId}/nonexistent-route`);
    await page.getByText("页面不存在").first().waitFor();

    // 12. 新建用户得到平台生成的临时密码（只显示一次），本人首次登录先设置新密码，零默认环境权限（DESIGN.md 7.9、7.17）
    const newUsername = `ui-e2e-${randomUUID().slice(0, 6)}`;
    const newPassword = `HiOps-E2E-Pass-${randomUUID()}!`;
    await page.goto(`${base}/console/admin/users`);
    await page.getByRole("button", { name: "新建用户" }).click();
    const drawer = page.getByRole("dialog");
    await drawer.getByLabel("登录名").fill(newUsername);
    await drawer.getByLabel("姓名").fill("前端验收用户");
    await drawer.getByRole("button", { name: "新建" }).click();
    const temporaryPassword = (await page.getByLabel("一次性凭证").innerText()).trim();
    assert.ok(temporaryPassword.length >= 12, "temporary password must be shown once after creating a user");
    await page.getByRole("button", { name: "已交给本人，关闭" }).click();
    assert.equal((await context.request.post(`${base}/api/v1/account/activate`, { data: { code: "x".repeat(64), password: newPassword } })).status(), 404, "activation endpoint must be gone");

    const userCtx = await browser.newContext({ locale: "zh-CN", viewport: { width: 390, height: 844 } });
    const userPage = await userCtx.newPage();
    userPage.on("pageerror", (err) => pageErrors.push(`userPage: ${err.message}`));
    await userPage.goto(`${base}/activate`);
    await userPage.waitForURL((u) => u.pathname === "/login");
    await userPage.getByLabel("登录名").fill(newUsername);
    await userPage.getByLabel("密码", { exact: true }).fill(temporaryPassword);
    await userPage.getByRole("button", { name: "登录", exact: true }).click();
    await userPage.getByRole("heading", { name: "设置新密码" }).waitFor();
    await userPage.getByLabel("新密码", { exact: true }).fill(newPassword);
    await userPage.getByLabel("确认新密码").fill(newPassword);
    await userPage.getByRole("button", { name: "保存新密码" }).click();
    await userPage.getByText("密码已更新，请用新密码登录").waitFor();
    await userPage.getByLabel("密码", { exact: true }).fill(newPassword);
    await userPage.getByRole("button", { name: "登录", exact: true }).click();
    await userPage.getByText("尚未分配环境").waitFor();
    await userCtx.close();

    // 退出管理员登录并校验会话清除
    await page.locator(".account").click();
    await page.getByRole("menuitem", { name: "退出登录" }).click();
    await page.waitForURL((u) => u.pathname === "/login");
    assert.equal((await context.request.get(`${base}/api/v1/session`)).status(), 401);

    assert.deepEqual(pageErrors, [], `unexpected page errors: ${pageErrors.join("; ")}`);
    assert.deepEqual(badRequests, [], `unexpected 5xx responses: ${badRequests.join("; ")}`);
    assert.deepEqual(nonV1ApiCalls, [], `new SPA must ONLY call /api/v1/*, saw: ${nonV1ApiCalls.join(", ")}`);

    console.log("PASS P6 new console SPA E2E (12+42 menus, 1440x900 & 1280x720 layout invariants, Ctrl+K aliases, Track-2 delivery, prod red line, temporary password first login, zero legacy APIs)");
    await context.close();
  } finally {
    await browser.close();
  }
}

main().catch((err) => {
  console.error(err);
  process.exitCode = 1;
});
