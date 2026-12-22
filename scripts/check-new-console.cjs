// Hand Infra OPS 新前端（P6）全量端到端与视觉布局门禁验收脚本（DESIGN.md 9.9）。
const assert = require("node:assert/strict");
const { createHash, randomUUID } = require("node:crypto");
const fs = require("node:fs");
const path = require("node:path");

const base = process.env.HIOPS_TEST_URL;
const adminPassword = process.env.HIOPS_ADMIN_PASSWORD;
const screenshotDir = process.env.HIOPS_P6_SCREENSHOT_DIR || "";

async function maybeShot(page, filename) {
  if (!screenshotDir) return;
  fs.mkdirSync(screenshotDir, { recursive: true });
  await page.screenshot({ path: path.join(screenshotDir, filename), fullPage: false });
}

const desktop = { width: 1440, height: 900 };
const compact = { width: 1280, height: 720 };
const named = (root, role, name) => root.getByRole(role, { name, exact: true });
const formText = (root, label) => root.getByRole("textbox", { name: new RegExp(`^\\*?\\s*${label}$`) });
const sidebar = (page) => named(page, "navigation", "主导航");
const header = (page) => page.getByRole("banner");
const retired = /审批中心|角色权限|角色管理|切换角色|\/(approvals|roles)(?:[/?#]|$)/;

// DESIGN.md 2.3，internal/iam/menu/navigation.go 与 ui/src/app/nav.ts。
// 服务端和侧栏都使用当前页面地址。菜单键沿用原名，预期路径不从运行时响应推导。
function expectedMenus(env) {
  const leaf = (key, name, role, marker, options = {}) => ({ key, name, role, marker, ...options });
  const group = (key, name, segment, children) => {
    const scope = key === "system" ? "platform" : "environment";
    const root = scope === "platform" ? "/console/admin" : `${env}/${segment}`;
    return {
      key, name, scope, path: root,
      children: children.map((c) => ({
        ...c, key: `${key}.${c.key}`, scope, path: `${root}/${c.apiPath ?? c.route ?? c.key}`,
        href: `${root}/${c.route ?? c.key}`, crumbs: [name, c.name],
      })),
    };
  };
  const direct = (key, name, route, role, marker, shot) => ({
    key, name, scope: "environment", path: `${env}/${route}`, href: `${env}/${route}`,
    role, marker, shot, crumbs: [name],
  });
  return [
    direct("overview", "运维总览", "home", "panel", "节点健康", "02-overview.png"),
    group("delivery", "交付管理", "delivery", [
      leaf("projects", "交付工程", "columnheader", "工程名称", { shot: "03-delivery-projects.png" }),
      leaf("ledger", "交付台账", "columnheader", "验收时间"),
      leaf("versions", "产品版本", "columnheader", "版本号", { shot: "04-delivery-versions.png" }),
      leaf("params", "工程参数", "tab", "部署规划"),
      leaf("rules", "制品规则", "textbox", "搜索规则组", { route: "artifact-rules" }),
      leaf("catalog", "服务目录", "combobox", "产品版本", { route: "service-catalog", altRole: "button", altMarker: "去导入产品版本" }),
    ]),
    group("release", "发布管理", "release", [
      leaf("releases", "发布记录", "columnheader", "发布名称", { shot: "05-releases.png" }),
      leaf("changes", "变更管理", "columnheader", "批次进度"),
      leaf("workflows", "编排流程", "textbox", "搜索编排名称"),
      leaf("schedules", "定时任务", "columnheader", "执行规则"),
    ]),
    group("deploy", "应用部署", "apps", [
      leaf("templates", "部署模板", "columnheader", "模板名称", { shot: "06-apps-templates.png" }),
      leaf("rungroups", "运行分组", "columnheader", "运行组名称", { apiPath: "run-groups", route: "run-groups" }),
      leaf("components", "组件模板", "columnheader", "组件名称"),
      leaf("stacks", "部署堆栈", "columnheader", "堆栈名称"),
    ]),
    group("assets", "资产管理", "assets", [
      leaf("hosts", "主机资产", "radio", "业务拓扑", { shot: "07-assets-hosts.png" }),
      leaf("nodes", "执行节点", "columnheader", "最近心跳", { shot: "08-assets-nodes.png" }),
      leaf("topology", "业务拓扑", "radio", "业务拓扑"),
      leaf("processes", "进程管理", "columnheader", "进程名称"),
      leaf("groups", "动态分组", "columnheader", "命中主机"),
      leaf("models", "资产模型", "columnheader", "模型名称"),
    ]),
    group("config", "配置管理", "config", [
      leaf("items", "配置中心", "textbox", "搜索数据 ID 或说明", { shot: "09-config-center.png" }),
      leaf("files", "配置文件", "textbox", "搜索文件名"),
      leaf("masterdata", "基础数据", "combobox", "层级", { route: "master-data" }),
      leaf("dictionaries", "数据字典", "radio", "平台空间", { route: "dictionary" }),
    ]),
    group("ops", "运维作业", "ops", [
      leaf("dispatch", "文件分发", "heading", "将要分发"),
      leaf("collect", "文件收集", "heading", "将要收集"),
      leaf("command", "命令执行", "heading", "执行前预检", { route: "commands" }),
      leaf("records", "执行记录", "columnheader", "执行名称", { route: "runs", shot: "10-ops-records.png" }),
      leaf("scripts", "脚本仓库", "columnheader", "脚本名称"),
      leaf("software", "软件仓库", "columnheader", "软件名称", { route: "packages" }),
      leaf("accounts", "执行账号", "columnheader", "凭据类型"),
    ]),
    group("gateway", "接口管理", "api", [
      leaf("apis", "接口列表", "columnheader", "请求路径"),
      leaf("routes", "接口路由", "columnheader", "目标地址", { shot: "11-api-routes.png" }),
      leaf("upstreams", "上游服务", "columnheader", "基础地址"),
      leaf("calls", "调用记录", "columnheader", "调用方"),
    ]),
    group("observe", "监控告警", "monitor", [
      leaf("alerts", "告警事件", "columnheader", "最近发生"),
      leaf("metrics", "运行指标", "panel", "接口路由统计", { shot: "12-monitor-metrics.png" }),
      leaf("checks", "服务检查", "columnheader", "检查目标"),
    ]),
    direct("audit", "审计日志", "audit", "textbox", "搜索操作人、动作或对象", "13-audit.png"),
    group("system", "系统管理", "admin", [
      leaf("environments", "环境管理", "columnheader", "环境名称", { shot: "14-admin-environments.png" }),
      leaf("users", "用户管理", "columnheader", "登录名"),
      leaf("tokens", "访问令牌", "columnheader", "令牌前缀"),
      leaf("menus", "菜单管理", "columnheader", "页面地址", { route: "navigation" }),
      leaf("integrations", "集成配置", "heading", "文件收集对象存储", { section: "对象存储", shot: "15-admin-integrations.png" }),
      leaf("oplogs", "操作日志", "textbox", "搜索动作、对象或操作人", { route: "operation-log" }),
      leaf("upgrade", "平台升级", "panel", "安装与升级记录"),
    ]),
  ];
}

async function getJSON(page, pathname) {
  const res = await page.request.get(`${base}/api/v1${pathname}`);
  assert.equal(res.status(), 200, `GET ${pathname}`);
  return res.json();
}

async function submit(page, button, pathname, status) {
  const [res] = await Promise.all([
    page.waitForResponse((r) => r.request().method() === "POST" && r.url() === `${base}/api/v1${pathname}`),
    button.click(),
  ]);
  assert.equal(res.status(), status, `POST ${pathname} returned ${res.status()}`);
  return res;
}

async function assertMenus(page, envId, menus) {
  const { items, environmentId } = await getJSON(page, `/me/navigation?environment=${encodeURIComponent(envId)}`);
  assert.equal(environmentId, envId);
  assert.equal(items.length, 11, "一级菜单数量");
  assert.equal(items.flatMap((g) => g.children ?? []).length, 45, "二级菜单数量");
  const tree = (nodes) => nodes.map(({ key, name, scope, path, children }) => {
    assert.match(name, /^\p{Script=Han}{4}$/u, `${key} must be four Chinese characters`);
    assert.doesNotMatch(name, retired);
    assert.doesNotMatch(path, retired);
    return { key, name, scope, path, children: tree(children ?? []) };
  });
  assert.deepEqual(tree(items), tree(menus), "服务端导航的键、名称、顺序、范围、路径和层级");

  const nav = sidebar(page);
  const links = (root) => root.getByRole("link").evaluateAll((list) =>
    list.map((a) => [a.innerText.trim(), a.getAttribute("href")]));
  const expectedLinks = (entries) => entries.map((entry) => [entry.name, entry.href]);
  await named(nav, "button", "系统管理").waitFor();
  assert.doesNotMatch(await nav.innerText(), retired);
  assert.deepEqual(await nav.getByRole("link").or(nav.getByRole("button")).allInnerTexts(), menus.map((g) => g.name));
  const direct = menus.filter((g) => !g.children);
  assert.deepEqual(await links(nav), expectedLinks(direct));
  for (const group of menus.filter((g) => g.children)) {
    const toggle = named(nav, "button", group.name);
    await toggle.click();
    await nav.getByRole("button", { name: group.name, exact: true, expanded: true }).waitFor();
    assert.equal(await nav.getByRole("button", { expanded: true }).count(), 1, "侧栏同一时间只展开一个分组");
    assert.doesNotMatch(await nav.innerText(), retired);
    assert.deepEqual(await links(toggle.locator("..")), expectedLinks(group.children), `${group.name} 的链接与次序`);
    assert.equal(await nav.getByRole("link").count(), direct.length + group.children.length);
  }
  await named(nav, "button", "系统管理").click();
  await nav.getByRole("button", { expanded: true }).waitFor({ state: "hidden" });
}

async function assertLayoutInvariants(page, label, width = 220) {
  const viewport = page.viewportSize();
  const metrics = await page.evaluate(() => {
    const se = document.scrollingElement || document.documentElement;
    return { scrollHeight: se.scrollHeight, scrollWidth: se.scrollWidth };
  });
  assert.equal(await header(page).evaluate((el) => el.getBoundingClientRect().height), 48, `${label}: header height`);
  assert.equal(await sidebar(page).evaluate((el) => el.getBoundingClientRect().width), width, `${label}: sidebar width`);
  assert.equal(await page.locator("h1").count(), 1, `${label}: must have exactly one h1`);
  await named(header(page), "navigation", "当前位置").locator("h1").waitFor();
  assert.ok(
    metrics.scrollHeight <= viewport.height + 2,
    `${label}: zero page-level vertical scroll violated (${metrics.scrollHeight} > ${viewport.height})`,
  );
  assert.ok(
    metrics.scrollWidth <= viewport.width + 2,
    `${label}: horizontal overflow (${metrics.scrollWidth} > ${viewport.width})`,
  );
}

async function assertPage(page, entry, environment) {
  const { href, crumbs, role, marker, altRole, altMarker, section } = entry;
  await page.waitForURL((u) => u.pathname === href);
  const main = page.getByRole("main");
  if (role === "radio") {
    // 分段控件把原生 input 隐藏在可见标签内，分别验证标签和选中状态。
    await main.getByText(marker, { exact: true }).waitFor();
    assert.ok(await named(main, role, marker).isChecked(), marker);
  } else if (role === "panel") {
    await main.locator(".ant-card-head-title").getByText(marker, { exact: true }).waitFor();
  } else if (altRole && altMarker) {
    await main.getByRole(role, { name: marker, exact: true, selected: role === "tab" ? true : undefined })
      .or(main.getByRole(altRole, { name: altMarker, exact: true })).waitFor();
  } else {
    await main.getByRole(role, { name: marker, exact: true, selected: role === "tab" ? true : undefined }).waitFor();
  }
  const trail = section ? [...crumbs, section] : crumbs;
  const crumb = named(header(page), "navigation", "当前位置");
  await crumb.getByRole("heading", { name: trail.at(-1), exact: true, level: 1 }).waitFor();
  assert.deepEqual((await crumb.innerText()).split(/\s*\/\s*/), trail, `${href}: breadcrumb`);
  const nav = sidebar(page);
  await named(nav, "button", "系统管理").waitFor();
  const current = nav.locator('a[aria-current="page"]');
  if (entry.key) {
    await current.waitFor();
    assert.equal(await current.innerText(), entry.name, `${href}: current menu`);
    assert.equal(await current.getAttribute("href"), entry.menuHref ?? href, `${href}: current link`);
    if (crumbs.length > 1) {
      await nav.getByRole("button", { name: crumbs[0], exact: true, expanded: true }).waitFor();
    }
  } else {
    assert.equal(await current.count(), 0, `${href}: must not select a sidebar menu`);
  }

  const envButton = header(page).locator('button[aria-haspopup="listbox"]');
  const global = entry.scope === "platform";
  await envButton.getByText(global ? "全局" : environment.name, { exact: true }).waitFor();
  const production = !global && environment.class === "production";
  const shadow = await header(page).evaluate((el) => getComputedStyle(el).boxShadow);
  // DESIGN.md 2.9、3.2、4.1：底边实测 2px 错误色 #b3222b，平台页和非生产环境无红线。
  assert.equal(shadow, production ? "rgb(179, 34, 43) 0px -2px 0px 0px inset" : "none", `${href}: production line`);
  assert.equal(await envButton.getByText("生产", { exact: true }).isVisible(), production, `${href}: production tag`);
  assert.equal(new URL(page.url()).pathname, href, "page changed during render");
  const states = main.getByText(/^(页面不存在|没有权限访问此页面|没有权限查看|页面出错了|读取失败|此环境已不可访问)$/);
  assert.deepEqual(await states.allTextContents(), entry.demoStates ?? [], href);
  assert.equal(await page.locator('a[href*="/approvals"], a[href*="/admin/roles"]').count(), 0, href);
  for (const role of ["button", "link", "tab", "menuitem"]) {
    assert.equal(await page.getByRole(role, { name: retired }).count(), 0, `${href}: 已取消的审批或角色入口`);
  }
  await assertLayoutInvariants(page, href);
}

async function assertOverview(page, entry, environment) {
  await assertPage(page, entry, environment);
  const main = page.getByRole("main");
  const root = `/console/env/${encodeURIComponent(environment.id)}`;
  for (const [label, check] of [
    ["进行中的工程", (href) => assert.equal(href, `${root}/delivery/projects?status=in_progress`, "进行中的工程")],
    ["待我处理", (href) => assert.equal(href, `${root}/home?attention=all`, "待我处理")],
    ["近 7 天失败执行", (href) => {
      const u = new URL(href, base);
      assert.equal(u.pathname, `${root}/ops/runs`, "近 7 天失败执行路径");
      assert.equal(u.searchParams.get("status"), "failed", "近 7 天失败执行筛选");
      assert.ok(u.searchParams.get("from") && u.searchParams.get("to"), "近 7 天失败执行时间窗");
    }],
    ["异常主机", (href) => assert.equal(href, `${root}/assets/hosts?view=hex&health=abnormal`, "异常主机")],
  ]) {
    const stat = main.getByRole("link", { name: new RegExp(`^${label}\\s*\\d`) });
    await stat.waitFor();
    check(await stat.getAttribute("href"));
  }
  for (const title of ["待我处理", "近 14 天执行次数", "节点健康"]) {
    await main.locator(".ant-card-head-title").getByText(title, { exact: true }).waitFor();
  }
  await main.getByRole("tab", { name: "最近的工程", exact: true, selected: true }).waitFor();
}

async function checkSearch(page, hosts, environment) {
  await page.keyboard.press("Control+k");
  const dialog = page.getByRole("dialog", { includeHidden: true });
  const input = named(dialog, "combobox", "搜索页面，也可以输入旧菜单名");
  await input.fill("资源管理");
  await dialog.getByRole("option", { name: "主机资产 原名：资产管理 › 资源管理", selected: true, exact: true }).waitFor();
  await maybeShot(page, "17-search-palette.png");
  await input.press("Enter");
  await dialog.waitFor({ state: "detached" });
  await assertPage(page, hosts, environment);
  await maybeShot(page, hosts.shot);

  await page.keyboard.press("Control+k");
  await input.waitFor();
  for (const old of ["审批中心", "角色权限"]) {
    await input.fill(old);
    await dialog.getByText(`未找到“${old}”`, { exact: true }).waitFor();
    assert.equal(await dialog.getByRole("option").count(), 0, `旧入口 ${old}`);
  }
  await input.press("Escape");
  await dialog.waitFor({ state: "detached" });
  assert.equal(await input.count(), 0, "Esc must close search palette");
}

async function checkNotFound(page, pathname) {
  await page.goto(base + pathname);
  const status = page.getByRole("main").getByRole("status");
  await status.getByText("页面不存在", { exact: true }).waitFor();
  await named(status, "button", "回到运维总览").waitFor();
  assert.equal(new URL(page.url()).pathname, pathname);
  assert.equal(await sidebar(page).locator('[aria-current="page"]').count(), 0);
  assert.doesNotMatch(await page.getByRole("main").innerText(), retired);
}

// 虚拟列表中 role=option 只覆盖活动项附近的读屏副本，点击同一个弹层内可见的选项。
async function selectOption(page, combo, label) {
  await combo.click();
  const list = page.getByRole("listbox");
  await list.locator("..").getByTitle(label, { exact: true }).click();
  await combo.and(page.locator('[aria-expanded="false"]')).waitFor();
  await page.locator("form").getByText(label, { exact: true }).filter({ visible: true }).waitFor();
}

async function checkProduction(page, environments, home) {
  const prodName = `验收生产-${randomUUID().slice(0, 6)}`;
  await page.goto(base + environments.href);
  await assertPage(page, environments);
  await named(page.getByRole("main"), "button", "新建环境").click();
  const drawer = named(page, "dialog", "新建环境");
  await formText(drawer, "环境名称").fill(prodName);
  await selectOption(page, drawer.getByRole("combobox", { name: /^\*?\s*环境类型/ }), "生产");
  assert.doesNotMatch(await drawer.innerText(), /审批|受保护/);
  const res = await submit(page, named(drawer, "button", "新建"), "/system/environments", 201);
  const created = await res.json();
  await drawer.waitFor({ state: "hidden" });
  await page.getByRole("row").filter({ has: named(page, "link", prodName) }).getByText("生产", { exact: true }).waitFor();
  const envList = await getJSON(page, "/system/environments");
  const prod = envList.find((e) => e.name === prodName);
  assert.ok(prod?.id && prod.id === created.id && prod.class === "production", "production env must be created");

  const href = `/console/env/${encodeURIComponent(prod.id)}/home`;
  await page.goto(base + href);
  await assertOverview(page, { ...home, href }, prod);
  await page.goto(base + environments.href);
  await assertPage(page, environments);
}

// verify 提供一个新建的交付源目录。调测工程从已有产品中选，空库先用真实的产品版本页引入样例。
async function prepareSample(page, versions, env) {
  const product = "sample-erp";
  const available = await getJSON(page, `/environments/${encodeURIComponent(env.id)}/product-versions?limit=200`);
  if (available.items?.some((v) => v.product === product)) return product;
  const root = process.env.HIOPS_DELIVERY_KIT_ROOT;
  assert.ok(root, "空版本库需提供 scripts/verify 的临时 HIOPS_DELIVERY_KIT_ROOT 以引入样例");
  const dir = fs.mkdtempSync(path.join(root, "console-"));
  const version = process.env.HIOPS_UI_CATALOG_VERSION || "1.0.0";
  const data = "console inspection fixture\n";
  const digest = createHash("sha256").update(data).digest("hex");
  const manifest = {
    formatVersion: 2, product, version, name: "验收样例",
    artifactory: [{ id: "sample", type: "file", name: "sample.txt", service_name: "sample", version, path: "sample.txt", checksum_sha256: digest }],
    services: [{ name: "sample", app: product, tier: "M1", deployMode: "none", artifactRefs: ["sample"] }],
  };
  try {
    fs.writeFileSync(path.join(dir, "sample.txt"), data);
    fs.writeFileSync(path.join(dir, "manifest-v2.json"), JSON.stringify(manifest));
    await page.goto(base + versions.href);
    await assertPage(page, versions, env);
    await named(page, "button", "引入版本").click();
    const dialog = named(page, "dialog", "引入产品版本");
    await formText(dialog, "清单路径").fill(`${path.basename(dir)}/manifest-v2.json`);
    const res = await submit(page, named(dialog, "button", "开始引入"), "/system/product-versions/import", 201);
    const saved = await res.json();
    assert.equal(saved.product, product);
    assert.equal(saved.version, version);
    await page.getByRole("row").filter({ hasText: product }).getByText(version, { exact: true }).waitFor();
    console.log(`PASS sample import ${saved.product} ${saved.version} (HTTP ${res.status()})`);
  } finally {
    fs.rmSync(dir, { recursive: true });
  }
  return product;
}

async function checkDelivery(page, projects, versions, env) {
  const product = await prepareSample(page, versions, env);
  const main = page.getByRole("main");
  const projName = `验收调测工程-${randomUUID().slice(0, 6)}`;
  await page.goto(`${base}${projects.href}/new`);
  await named(header(page), "heading", "新建工程").waitFor();
  await formText(main, "工程名称").fill(projName);
  const scenario = named(main, "radiogroup", "场景").getByRole("radio", { name: /^服务调测/ });
  await scenario.click();
  assert.ok(await scenario.isChecked(), "服务调测场景应已选中");
  await selectOption(page, main.getByRole("combobox", { name: /^\*?\s*产品/ }), product);

  const api = `/environments/${encodeURIComponent(env.id)}/delivery/projects`;
  const res = await submit(page, named(main, "button", "创建工程"), api, 201);
  const project = await res.json();
  assert.ok(project.id);
  assert.equal(project.envId, env.id);
  assert.equal(project.name, projName);
  assert.equal(project.product, product);
  assert.equal(project.scenario, "dialingTest");
  assert.equal(project.status, "draft");
  const href = `${projects.href}/${encodeURIComponent(project.id)}`;
  await assertPage(page, { ...projects, href, menuHref: projects.href, section: projName, role: "navigation", marker: "工程步骤" }, env);
  await main.getByText(projName, { exact: true }).waitFor();
  const tree = named(main, "navigation", "工程步骤");
  assert.equal(project.currentStep, "scene_confirm");
  assert.deepEqual(project.stepTree.map((s) => s.key), ["scene_confirm", "execute", "accept"]);
  const rows = tree.getByRole("listitem");
  assert.equal(await rows.count(), project.stepTree.length);
  for (const [i, step] of project.stepTree.entries()) {
    await rows.nth(i).getByText(step.label, { exact: true }).waitFor();
  }
  const current = tree.locator('a[aria-current="step"]');
  await current.getByText("场景确认", { exact: true }).waitFor();
  assert.equal(await current.getAttribute("href"), `${href}/${project.currentStep}`);
  await main.locator(".ant-card-head-title").getByText("场景确认", { exact: true }).waitFor();
  await maybeShot(page, "18-delivery-project-detail.png");
  await page.goto(base + projects.href);
  await named(main, "link", projName).waitFor();
  assert.equal(await named(main, "link", projName).getAttribute("href"), href);
}

async function measureVisibleInAncestors(locator, stopAtEl) {
  return locator.evaluate((el, stop) => {
    const r = el.getBoundingClientRect();
    let left = r.left, right = r.right, top = r.top, bottom = r.bottom;
    let styleVisible = r.width >= 10 && r.height >= 10;
    for (let p = el; p && styleVisible; p = p.parentElement) {
      const cs = getComputedStyle(p);
      if (cs.display === "none" || cs.visibility !== "visible" || parseFloat(cs.opacity) === 0) {
        styleVisible = false;
        break;
      }
      if (p !== el) {
        const clipX = cs.overflowX && cs.overflowX !== "visible";
        const clipY = cs.overflowY && cs.overflowY !== "visible";
        if (clipX || clipY) {
          const pr = p.getBoundingClientRect();
          if (clipX) {
            left = Math.max(left, pr.left);
            right = Math.min(right, pr.right);
          }
          if (clipY) {
            top = Math.max(top, pr.top);
            bottom = Math.min(bottom, pr.bottom);
          }
        }
      }
      if (stop && p === stop) break;
    }
    const clippedWidth = Math.max(0, right - left);
    const clippedHeight = Math.max(0, bottom - top);
    return {
      width: r.width,
      height: r.height,
      clippedWidth,
      clippedHeight,
      visible: styleVisible && clippedWidth >= 10 && clippedHeight >= 10,
    };
  }, stopAtEl || null);
}

async function assertVisibleSectionTitle(root, title, timeout = 30000) {
  // 必须同时存在具名 region 与可见标题文本（卡片头或 SectionTitle 标题，不能只查 aria-label），
  // 防止 variant="inset" 丢弃标题或仅设 aria-label 无可见标题的回归。
  const region = named(root, "region", title);
  await region.waitFor({ state: "visible", timeout });
  const heading = region.locator(".ant-card-head-title, h2, h3, h4, h5, h6").getByText(title, { exact: true });
  await heading.waitFor({ state: "visible", timeout });
  const regionHandle = await region.elementHandle();
  try {
    const metrics = await measureVisibleInAncestors(heading, regionHandle);
    assert.ok(metrics.visible, `expected visible section title for ${title}, got ${JSON.stringify(metrics)}`);
  } finally {
    await regionHandle?.dispose();
  }
  return region;
}

async function assertVisibleTableBody(region, contentLocator, label, timeout = 30000) {
  // 同时核验卡片表体（若在卡片内）与表格包裹区未塌陷（防 height="auto" 卡片内 flex-basis:0 将表体压成 0px 仅余 57px 卡片头），
  // 以及表体行或空态在所有滚动/裁剪祖先内具备真实可见几何尺寸。
  await contentLocator.waitFor({ state: "visible", timeout });
  const regionHandle = await region.elementHandle();
  try {
    const frameMetrics = await region.evaluate((card) => {
      const cardRect = card.getBoundingClientRect();
      const body = card.querySelector(".ant-card-body");
      const wrap = card.querySelector(".hi-table-card, .hi-table-inset, .ant-table-wrapper");
      const table = card.querySelector(".ant-table-container, .ant-table");
      const bodyRect = body ? body.getBoundingClientRect() : null;
      const wrapRect = wrap ? wrap.getBoundingClientRect() : null;
      const tableRect = table ? table.getBoundingClientRect() : null;
      return {
        hasCardBody: Boolean(body),
        cardHeight: Math.round(cardRect.height),
        bodyHeight: bodyRect ? Math.round(bodyRect.height) : 0,
        wrapHeight: wrapRect ? Math.round(wrapRect.height) : 0,
        tableHeight: tableRect ? Math.round(tableRect.height) : 0,
      };
    });
    const bodyOk = frameMetrics.hasCardBody ? frameMetrics.bodyHeight >= 40 : frameMetrics.cardHeight >= 40 && frameMetrics.tableHeight >= 40;
    assert.ok(
      bodyOk && frameMetrics.wrapHeight >= 40,
      `expected non-collapsed table body for ${label}, got ${JSON.stringify(frameMetrics)}`,
    );
    const contentMetrics = await measureVisibleInAncestors(contentLocator, regionHandle);
    assert.ok(
      contentMetrics.visible,
      `expected unclipped visible table content for ${label}, got ${JSON.stringify(contentMetrics)}`,
    );
    return { frameMetrics, contentMetrics };
  } finally {
    await regionHandle?.dispose();
  }
}

async function readDescriptionValue(container, label) {
  return container.evaluate((root, want) => {
    const pickValue = (cell) => {
      const content = cell.querySelector(".ant-descriptions-item-content") || cell;
      const hintWrapVal = content.querySelector(".ant-flex > span");
      return (hintWrapVal ? hintWrapVal.innerText : content.innerText).trim();
    };
    const labelText = (cell) => {
      const lbl = cell.querySelector(".ant-descriptions-item-label");
      return (lbl ? lbl.innerText : cell.innerText).trim();
    };
    for (const table of root.querySelectorAll(".ant-descriptions table")) {
      const rows = [...table.querySelectorAll("tr")];
      for (let i = 0; i < rows.length; i++) {
        for (const item of rows[i].querySelectorAll(".ant-descriptions-item")) {
          const lbl = item.querySelector(".ant-descriptions-item-label");
          const val = item.querySelector(".ant-descriptions-item-content");
          if (lbl && val && lbl.innerText.trim() === want) return pickValue(val);
        }
        const ths = [...rows[i].querySelectorAll("th")];
        const idx = ths.findIndex((th) => labelText(th) === want);
        if (idx >= 0) {
          const nextEl = ths[idx].nextElementSibling;
          if (nextEl && nextEl.tagName === "TD") return pickValue(nextEl);
          if (rows[i + 1]) {
            const tds = [...rows[i + 1].querySelectorAll("td")];
            if (tds[idx]) return pickValue(tds[idx]);
          }
        }
      }
    }
    return null;
  }, label);
}

async function checkTopology(page, topology, env) {
  // D55：业务拓扑去页签，侧栏切换业务拓扑与资源分组（?tree=resource），右侧标题按钮进区域规则子页（topology/rules）。
  await page.goto(base + topology.href);
  await assertPage(page, topology, env);
  const main = page.getByRole("main");
  await main.getByText("资源分组", { exact: true }).click();
  await page.waitForURL((u) => u.pathname === topology.href && u.searchParams.get("tree") === "resource");
  await main.getByRole("radio", { name: "资源分组", exact: true, checked: true }).waitFor({ state: "attached" });
  await named(main, "button", "区域规则").click();
  await assertPage(
    page,
    { ...topology, href: `${topology.href}/rules`, menuHref: topology.href, section: "区域规则", role: "columnheader", marker: "归类到" },
    env,
  );
}

async function checkInspection(page, nodes, env) {
  // D54：执行节点页本身是 Go Agent 表，Salt 通道（nodes/salt/masters）与巡检（nodes/inspection）由工具栏进入。
  await page.goto(base + nodes.href);
  await assertPage(page, nodes, env);
  const main = page.getByRole("main");
  await named(main, "button", "Salt 通道").click();
  await assertPage(
    page,
    { ...nodes, href: `${nodes.href}/salt/masters`, menuHref: nodes.href, crumbs: [...nodes.crumbs, "Salt 通道"], section: "主控", role: "columnheader", marker: "API 地址" },
    env,
  );
  await named(main, "navigation", "Salt 通道").getByRole("link", { name: /Minion 归属/ }).waitFor();

  await page.goto(base + nodes.href);
  await assertPage(page, nodes, env);
  await named(main, "button", "巡检").click();
  const href = `${nodes.href}/inspection`;
  await assertPage(page, { ...nodes, href, menuHref: nodes.href, section: "巡检", role: "button", marker: "登记概况" }, env);
  await main.getByText("还没有巡检结果", { exact: true }).waitFor();
  await named(main, "button", "按主机巡检").waitFor();

  // D54：登记概况在只读抽屉内，抽屉内发起真实 /salt/inspect 巡检并核对描述列表与两张明细表。
  await named(main, "button", "登记概况").click();
  const drawer = named(page, "dialog", "登记概况");
  await drawer.waitFor();
  await drawer.getByText("还没有登记概况", { exact: true }).waitFor();
  const res = await submit(page, named(drawer, "button", "开始巡检"), `/environments/${encodeURIComponent(env.id)}/salt/inspect`, 200);
  const report = await res.json();
  assert.equal(report.envId, env.id);
  assert.ok(Number.isFinite(Date.parse(report.inspectedAt)));
  await drawer.getByText(/^巡检于 \d{4}-\d{2}-\d{2} /).waitFor();
  await assertVisibleSectionTitle(drawer, "Go Agent 节点");
  const masters = await assertVisibleSectionTitle(drawer, "Salt 主控");
  const epCol = named(masters, "columnheader", "API 地址");
  const runCol = named(masters, "columnheader", "运行状态");
  await assertVisibleTableBody(masters, epCol, "Salt 主控 列头 API 地址");
  await assertVisibleTableBody(masters, runCol, "Salt 主控 列头 运行状态");
  if (report.saltMasters === 0) {
    await assertVisibleTableBody(
      masters,
      masters.getByText("本次未返回 Salt 主控。", { exact: true }),
      "Salt 主控 空态",
    );
  } else {
    await assertVisibleTableBody(
      masters,
      masters.locator(".ant-table-tbody tr").first(),
      "Salt 主控 数据行",
    );
  }
  assert.ok(Number.isInteger(report.onlineNodes) && Number.isInteger(report.totalNodes));
  assert.ok(report.onlineNodes >= 0 && report.totalNodes >= report.onlineNodes);
  const paged = report.nodeTotal !== undefined;
  assert.equal(await readDescriptionValue(drawer, paged ? "本页在线节点" : "本次在线节点"), `${report.onlineNodes} / ${report.totalNodes}`, "登记概况在线节点计数");
  for (const [label, count] of [[paged ? "本页主控" : "本次返回主控", report.saltMasters], ["Minion 归属记录", report.saltBindings], ["受管文件记录", report.managedFiles]]) {
    assert.ok(Number.isInteger(count) && count >= 0, label);
    assert.equal(await readDescriptionValue(drawer, label), String(count), `登记概况 ${label}`);
  }
  const closeBtn = named(drawer, "button", "关闭");
  if (await closeBtn.isVisible().catch(() => false)) {
    await closeBtn.click();
  } else {
    await page.keyboard.press("Escape");
  }
  await drawer.waitFor({ state: "hidden" });
}

// 凭据只在内存中使用。Playwright 定位失败时的调用记录可能包含 fill 值。
const passwords = new Set([adminPassword]);
const field = (page, label, autocomplete) =>
  page.getByLabel(label, { exact: true }).and(page.locator(`form input[autocomplete="${autocomplete}"]`));

async function login(page, username, password, firstLogin = false) {
  await field(page, "登录名", "username").fill(username);
  await field(page, "密码", "current-password").fill(password);
  const res = await submit(page, named(page, "button", "登录"), "/login", 200);
  const actor = await res.json();
  assert.equal(actor.username, username);
  assert.equal(actor.mustChangePassword, firstLogin);
}

async function checkAccount(page, userPage, users) {
  const username = `ui-e2e-${randomUUID().slice(0, 6)}`;
  const password = `HiOps-E2E-Pass-${randomUUID()}!`;
  passwords.add(password);
  await page.goto(base + users.href);
  await assertPage(page, users);
  await named(page, "button", "新建用户").click();
  const drawer = named(page, "dialog", "新建用户");
  await formText(drawer, "登录名").fill(username);
  await formText(drawer, "姓名").fill("前端验收用户");
  assert.doesNotMatch(await drawer.innerText(), retired);
  const created = await submit(page, named(drawer, "button", "新建"), "/accounts", 201);
  const issued = await created.json();
  passwords.add(issued.temporaryPassword);
  assert.equal(issued.account.username, username);
  assert.equal(issued.account.isAdmin, false);
  const dialog = named(page, "dialog", "前端验收用户 的临时密码");
  const secret = dialog.getByLabel("一次性凭证", { exact: true });
  const temporary = (await secret.inputValue()).trim();
  passwords.add(temporary);
  assert.ok(temporary.length >= 12 && temporary === issued.temporaryPassword, "must show the issued temporary password once");
  await named(dialog, "button", "已交给本人，关闭").click();
  // DESIGN.md 5.21：关闭后不可见，列表不回显；离开用户列表后必须清除明文。
  const credential = page.getByLabel("一次性凭证", { exact: true });
  await credential.waitFor({ state: "hidden" });
  await dialog.waitFor({ state: "hidden" });
  const row = page.getByRole("row").filter({ hasText: username });
  await row.getByText("须改密", { exact: true }).waitFor();
  assert.ok(!(await page.getByRole("main").innerText()).includes(temporary), "temporary password must not reappear");
  await named(row, "link", issued.account.name).click();
  await page.waitForURL((u) => u.pathname === `${users.href}/${encodeURIComponent(issued.account.id)}/profile`);
  await named(header(page), "navigation", "当前位置").getByText("基本资料", { exact: true }).waitFor();
  await credential.waitFor({ state: "detached" });
  assert.ok(!(await page.locator("body").textContent()).includes(temporary), "离开用户列表应清除临时密码");
  // 管理员请求和 SPA 一样带 CSRF 头，未登录用户也必须得到 404。
  const csrf = (await page.context().cookies(base)).find((c) => c.name === "hiops_csrf");
  assert.ok(csrf?.value, "missing CSRF cookie");
  passwords.add(csrf.value);
  const data = { code: "x".repeat(64), password: `Retired-${randomUUID()}!` };
  passwords.add(data.password);
  const activate = `${base}/api/v1/account/activate`;
  const activation = await page.request.post(activate, { data, headers: { "X-CSRF-Token": csrf.value } });
  assert.equal(activation.status(), 404, "activation endpoint must be gone");
  assert.equal((await userPage.request.post(activate, { data })).status(), 404, "public activation must be gone");

  await userPage.goto(`${base}/activate`);
  await userPage.waitForURL((u) => u.pathname === "/login");
  await login(userPage, username, temporary, true);
  await named(userPage, "heading", "设置新密码").waitFor();
  assert.ok(await field(userPage, "临时密码", "current-password").inputValue() === temporary, "prefill temporary password");
  await field(userPage, "新密码", "new-password").fill(password);
  await field(userPage, "确认新密码", "new-password").fill(password);
  await submit(userPage, named(userPage, "button", "保存新密码"), "/me/password", 200);
  await userPage.getByText("密码已更新，请用新密码登录", { exact: true }).waitFor();
  assert.equal(await field(userPage, "登录名", "username").inputValue(), username);
  assert.equal((await userPage.request.get(`${base}/api/v1/session`)).status(), 401, "改密后原会话失效");
  await login(userPage, username, password);
  await userPage.getByRole("main").getByRole("status").getByText("尚未分配环境", { exact: true }).waitFor();
  assert.equal(new URL(userPage.url()).pathname, "/console/admin");
  assert.deepEqual(await getJSON(userPage, "/environments"), [], "新账号无默认环境权限");
  await userPage.context().close();

  await named(header(page), "button", "账号").click();
  const menu = page.locator(".ant-dropdown-menu");
  await named(menu, "menuitem", "基本资料").waitFor();
  assert.equal(await menu.getByRole("menuitem", { name: retired }).count(), 0);
  await submit(page, named(menu, "menuitem", "退出登录"), "/logout", 200);
  await page.waitForURL((u) => u.pathname === "/login");
  await field(page, "登录名", "username").waitFor();
  assert.equal((await page.request.get(`${base}/api/v1/session`)).status(), 401);
}

async function main() {
  if (!base || !adminPassword) {
    throw new Error("HIOPS_TEST_URL and HIOPS_ADMIN_PASSWORD are required");
  }
  const { chromium } = require(process.env.PLAYWRIGHT_MODULE || "playwright");
  const extraArgs = (process.env.CHROME_ARGS || "").split(/\s+/).filter(Boolean);
  const browser = await chromium.launch({
    executablePath: process.env.CHROME_BIN || undefined,
    headless: true,
    args: ["--no-sandbox", "--disable-dev-shm-usage", ...extraArgs],
  });
  try {
    const pageErrors = [];
    const badRequests = [];
    const nonV1ApiCalls = [];
    const openPage = async (viewport) => {
      const page = await browser.newPage({ locale: "zh-CN", viewport });
      page.on("pageerror", (err) => pageErrors.push(err.message));
      page.on("response", (res) => {
        const url = new URL(res.url());
        if (res.status() >= 500) badRequests.push(`${res.status()} ${url.pathname}`);
        const type = res.request().resourceType();
        if (["fetch", "xhr", "eventsource"].includes(type) && !url.pathname.startsWith("/api/v1/")) {
          nonV1ApiCalls.push(url.pathname);
        }
      });
      return page;
    };

    console.log(`Chromium ${browser.version()}`);
    const page = await openPage(desktop);
    await page.goto(`${base}/console`);
    await page.waitForURL((u) => u.pathname === "/login");
    await field(page, "登录名", "username").waitFor();
    await field(page, "密码", "current-password").waitFor();
    await maybeShot(page, "01-login.png");
    await login(page, process.env.HIOPS_TEST_ADMIN_USERNAME || "admin", adminPassword);
    const env = (await getJSON(page, "/environments")).find((e) => e.selected);
    assert.ok(env?.id, "管理员应有选中的默认环境");
    const root = `/console/env/${encodeURIComponent(env.id)}`;
    const menus = expectedMenus(root);
    const pages = menus.flatMap((g) => g.children ?? [g]);
    const byKey = Object.fromEntries(pages.map((p) => [p.key, p]));
    const home = byKey.overview;
    await assertOverview(page, home, env);
    await assertMenus(page, env.id, menus);
    await maybeShot(page, home.shot);
    const toggle = named(header(page), "button", "折叠或展开导航");
    await toggle.click();
    const collapsedGroup = sidebar(page).getByRole("button", { name: "交付管理", exact: true });
    await sidebar(page).locator('button[aria-haspopup="menu"]').first().waitFor();
    assert.equal(await sidebar(page).locator('button[aria-haspopup="menu"][aria-expanded="false"]').count(),
      menus.filter((item) => item.children).length);
    await assertLayoutInvariants(page, "collapsed", 56);
    await collapsedGroup.focus();
    await collapsedGroup.press("Tab");
    const firstChild = named(page, "link", "交付工程");
    await firstChild.waitFor();
    assert.equal(await firstChild.evaluate((el) => el === document.activeElement), true, "Tab 进入首个子菜单");
    await firstChild.press("Escape");
    await sidebar(page).getByRole("button", { name: "交付管理", expanded: false }).waitFor();
    assert.equal(await collapsedGroup.evaluate((el) => el === document.activeElement), true, "Esc 回到分组");
    await toggle.click();
    await sidebar(page).locator('button[aria-haspopup="menu"]').first().waitFor({ state: "hidden" });
    await sidebar(page).getByRole("button", { name: "交付管理", expanded: false }).waitFor();
    await assertOverview(page, home, env);
    await checkSearch(page, byKey["assets.hosts"], env);
    console.log("PASS login, overview, 11+44 API and sidebar menus, collapse/expand, Ctrl+K and Esc");

    const extras = [
      // 组件总览展示 ErrorState 和 ForbiddenState 两个示例，其余页面不能出现这些状态。
      { href: "/console/components", crumbs: ["组件总览"], role: "panel", marker: "颜色", scope: "platform",
        demoStates: ["读取失败", "没有权限查看"], shot: "16-components.png" },
      { href: "/account/profile", crumbs: ["个人账号", "基本资料"], role: "navigation", marker: "个人账号分区", scope: "platform" },
    ];
    for (const entry of [...pages, ...extras]) {
      console.log("Check", entry.key || entry.href);
      await page.goto(base + entry.href);
      await assertPage(page, entry, env);
      if (entry.key === "system.menus") {
        await page.getByRole("main").getByText("运维总览", { exact: true }).waitFor();
        assert.doesNotMatch(await page.getByRole("main").innerText(), retired);
      }
      if (entry.shot && entry !== home && entry !== byKey["assets.hosts"]) await maybeShot(page, entry.shot);
      await page.setViewportSize(compact);
      await assertLayoutInvariants(page, `${entry.href} 1280x720`);
      await page.setViewportSize(desktop);
    }
    await page.setViewportSize(compact);
    await page.goto(base + home.href);
    await assertOverview(page, home, env);
    await page.setViewportSize(desktop);
    for (const pathname of [`${root}/approvals`, "/console/admin/roles", `${root}/nonexistent-route`]) {
      await checkNotFound(page, pathname);
    }
    console.log(`PASS ${pages.length + extras.length} pages at 1440x900 and 1280x720, retired routes and 404`);

    await checkProduction(page, byKey["system.environments"], home);
    console.log("PASS production tag, 2px red line and global context");
    await checkDelivery(page, byKey["delivery.projects"], byKey["delivery.versions"], env);
    console.log("PASS Track-2 delivery creation and server step tree");
    await checkTopology(page, byKey["assets.topology"], env);
    await checkInspection(page, byKey["assets.nodes"], env);
    console.log("PASS D54/D55 topology sidebar, Go Agent/Salt subpages and inspection drawer");
    await checkAccount(page, await openPage({ width: 390, height: 844 }), byKey["system.users"]);
    await page.context().close();
    assert.deepEqual(pageErrors, [], "unexpected page errors");
    assert.deepEqual(badRequests, [], "unexpected 5xx responses");
    assert.deepEqual(nonV1ApiCalls, [], "new SPA must ONLY call /api/v1/*");
    console.log("PASS P6 new console SPA E2E (11+44 menus, temporary password first login, zero default access, logout, zero page errors/5xx/legacy APIs)");
  } finally {
    await browser.close();
  }
}

module.exports = { assertVisibleSectionTitle, assertVisibleTableBody, expectedMenus };

if (require.main === module) {
  main().catch((err) => {
    let message = (err.stack || String(err)).replace(/^.*\b(?:cookie|authorization|x-csrf-token):.*$/gim, "[redacted header]");
    for (const password of passwords) {
      if (password) message = message.replaceAll(password, "[redacted]");
    }
    console.error(message);
    process.exitCode = 1;
  });
}
