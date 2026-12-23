// 主路测试：从一个空的平台开始，用真的浏览器走完接入机器、安装、升级、出错重试、升级平台、卸载。
// 平时用 ./scripts/ci e2e 跑，平台和机器都在临时目录里，跑完清干净。
// HIOPS_E2E_SYSTEMD=1 时按手册装成系统服务来走，会动 /opt/hiops 和 systemd，只在用完就扔的机器上用。
// HIOPS_E2E_OUT=目录 时把每一页的截图留在那里。
import { execFileSync, spawn } from "node:child_process";
import { cpSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";

const root = join(import.meta.dirname, "..");
const { chromium } = createRequire(join(root, "ui/package.json"))("playwright-core");
const systemd = process.env.HIOPS_E2E_SYSTEMD === "1";
const out = process.env.HIOPS_E2E_OUT;
const work = mkdtempSync(join(tmpdir(), "hiops-e2e-"));
const data = systemd ? "/opt/hiops/data" : join(work, "data");
const agents = systemd ? ["/opt/hiops-agent", "/opt/hiops-agent-2"] : [join(work, "agent1"), join(work, "agent2")];
const password = "Main-road-2026";
const env = { ...process.env, HOME: work }; // 示例服务把进程号记在主目录里，放进临时目录才好清理
const secrets = [password];

const run = (file, ...args) => execFileSync(file, args, { env, encoding: "utf8", stdio: ["ignore", "pipe", "inherit"] });
/** 要 root 的命令：装成系统服务时加 sudo，否则直接执行。 */
const asRoot = (file, ...args) => (systemd ? run("sudo", file, ...args) : run(file, ...args));
const build = (version) => { const file = join(work, `hiops-${version}`); execFileSync("go", ["build", "-ldflags", `-X main.version=${version}`, "-o", file, "./cmd/hiops"], { cwd: root, env: { ...process.env, CGO_ENABLED: "0" }, stdio: "inherit" }); return file; };
const freePort = () => new Promise((ok) => { const s = createServer().listen(0, () => { const { port } = s.address(); s.close(() => ok(port)); }); });
const until = async (what, test, seconds = 30) => {
  for (const end = Date.now() + seconds * 1000; ;) {
    const value = await Promise.resolve().then(test).catch(() => false);
    if (value) return value;
    if (Date.now() > end) throw new Error(`等了 ${seconds} 秒还没有：${what}`);
    await new Promise((ok) => { setTimeout(ok, 300); });
  }
};
const check = (ok, text) => { if (!ok) throw new Error(text); };

const port = await freePort();
const base = `http://127.0.0.1:${port}`;
let platform; // 不装成系统服务时，平台的进程
async function start(bin) {
  if (systemd) return void console.log(run("sudo", bin, "install", "--listen", `:${port}`).replace(/初始密码 \S+/, "初始密码 ****"));
  if (platform) { const gone = new Promise((ok) => { platform.once("exit", ok); }); platform.kill(); await gone; }
  platform = spawn(bin, ["serve", "--data", data, "--listen", `:${port}`], { env, stdio: ["ignore", "ignore", "inherit"] });
  await until("平台启动", async () => (await fetch(`${base}/healthz`)).ok);
}

const chrome = [process.env.HIOPS_CHROME, "/opt/pw-browsers/chromium", "/usr/bin/google-chrome", "/usr/bin/chromium"].find((x) => x && existsSync(x));
check(chrome, "没有找到 Chrome，用 HIOPS_CHROME 指定");
const browser = await chromium.launch({ executablePath: chrome });
const problems = [];
let page;
/** 开一个新的浏览器会话。页面报错、接口 5xx 都记下来，最后一起算。 */
async function visit() {
  const context = await browser.newContext({ viewport: { width: 1280, height: 720 }, locale: "zh-CN" });
  page = await context.newPage();
  page.setDefaultTimeout(15_000);
  page.on("pageerror", (e) => problems.push(`页面出错：${e.message}`));
  page.on("console", (m) => { if (m.type() === "error" && !m.text().startsWith("Failed to load resource")) problems.push(`控制台报错：${m.text()}`); });
  page.on("response", (r) => { if (r.status() >= 500) problems.push(`接口 ${r.status()}：${r.url()}`); });
  await page.goto(base);
  return context;
}

let shots = 0;
/** 两种屏幕下各看一眼：标题只有一个，页面不能左右滚动，按钮上的字没有被截掉。 */
async function look(name) {
  for (const [width, height] of [[1920, 1080], [1280, 720]]) {
    await page.setViewportSize({ width, height });
    await page.waitForTimeout(250);
    const bad = await page.evaluate(() => {
      const seen = (x) => x.checkVisibility() && x.getBoundingClientRect().width > 0;
      const titles = [...document.querySelectorAll("h1")].filter(seen).length;
      const cut = [...document.querySelectorAll("button, th")].filter((x) => seen(x) && x.innerText && x.scrollWidth > x.clientWidth + 1).map((x) => x.innerText);
      return [titles === 1 ? "" : `有 ${titles} 个 h1`, document.documentElement.scrollWidth > window.innerWidth ? "页面能左右滚动" : "", cut.length ? `字被截掉：${cut.join("、")}` : ""].filter(Boolean);
    });
    check(!bad.length, `${name} 在 ${width}×${height} 下${bad.join("；")}`);
    if (out) await page.screenshot({ path: join(out, `${String(++shots).padStart(2, "0")}-${name}-${width}.png`) });
  }
}

const button = (name) => page.getByRole("button", { name, exact: true });
/** 去别的页面的按钮其实是链接，看起来一样 */
const click = (name) => button(name).or(page.getByRole("link", { name, exact: true })).first().click();
const menu = (name) => page.getByRole("navigation", { name: "主导航" }).getByRole("link", { name }).click();
const heading = (name) => page.getByRole("heading", { name, level: 1 }).waitFor();
const text = (value, options) => page.getByText(value, options).first().waitFor();
const upload = async (file) => { const [chooser] = await Promise.all([page.waitForEvent("filechooser"), click("上传安装包")]); await chooser.setFiles(file); };

async function pick(label, ...names) {
  await page.getByRole("combobox", { name: label }).click();
  for (const name of names) await page.getByRole("option", { name }).click();
  if (await page.getByRole("option").count()) await page.keyboard.press("Escape"); // 能选多个的不会自己收起来
}
/** 表里这一行收在“更多操作”里的一项 */
async function more(row, name) {
  await page.getByRole("row", { name: row }).getByRole("button", { name: "更多操作" }).click();
  await page.getByRole("menuitem", { name }).click();
}
const broken = () => page.getByText("上没做成");
/** 在安装的详情页等它做完。没做成就不等了，页面上写着原因。 */
async function healthy() {
  await page.getByText("正常", { exact: true }).or(broken()).first().waitFor({ timeout: 60_000 });
  check(!(await broken().count()), "没做成，原因看下面的页面内容");
}
async function open(name) {
  await menu("安装部署");
  await page.getByRole("link", { name, exact: true }).click();
  await heading(name);
}
async function uninstall(name) {
  await open(name);
  await click("更多操作");
  await page.getByRole("menuitem", { name: "卸载" }).click();
  await page.getByLabel(`输入“${name}”确认`).fill(name);
  await page.getByRole("dialog").getByRole("button", { name: "卸载" }).click();
  await page.getByText("已卸载", { exact: true }).first().waitFor({ timeout: 60_000 });
}
async function login(user, old, fresh) {
  await page.getByLabel("用户名").fill(user);
  await page.getByLabel("密码", { exact: true }).fill(old);
  await click("登录");
  await page.getByLabel("新密码").fill(fresh);
  await page.getByLabel("再输一遍").fill(fresh);
  await click("保存并进入");
}
/** 产品的网页。平台和节点程序怎么重启，它都不能断。 */
const site = async (address) => (await fetch(address, { signal: AbortSignal.timeout(3000) })).text();

const began = Date.now();
async function step(name, f) {
  const at = Date.now();
  await f();
  console.log(`✓ ${name}（${((Date.now() - at) / 1000).toFixed(1)} 秒）`);
}

let address = "";
let failed = false;
try {
  if (out) mkdirSync(out, { recursive: true });
  const [v1, v2] = ["1.0.0", "1.0.1"].map(build);
  await step("装平台", () => start(v1));

  await step("第一次登录，设置新密码", async () => {
    await visit();
    await text(join(data, "initial-password.txt"));
    const first = asRoot("cat", join(data, "initial-password.txt")).trim();
    secrets.push(first);
    await login("admin", first, password);
    await text("三步装好一套环境");
    await look("引导");
  });

  await step("用页面上的命令接入两台机器", async () => {
    await click("接入机器");
    const command = await page.getByRole("dialog").locator("code").innerText();
    secrets.push(/join\/(\S+)/.exec(command)[1]);
    check(command.endsWith(" | sh"), `接入命令变了：${command}`);
    agents.forEach((dir, i) => run("sh", "-c", `${command} -s -- --name node-${i + 1} --dir ${dir}`));
    await text("接进来了 2 台");
    await look("接入机器");
    await click("去安装软件");
  });

  await step("放入示例包，先装基础服务，再装产品", async () => {
    await click("放入示例包");
    await text("库里有 2 个");
    await click("安装软件");
    await page.getByRole("link", { name: /^示例基础服务/ }).click();
    await pick("安装到", "node-1");
    await page.getByLabel("端口").fill(String(await freePort()));
    await look("安装");
    await click("安装");
    await healthy();
    await menu("安装部署");
    await click("安装软件");
    await look("选软件");
    await page.getByRole("link", { name: /^示例产品/ }).click();
    await text("自动从它那里取");
    await pick("安装到", "node-2");
    await page.getByLabel("端口").fill(String(await freePort()));
    await click("安装");
    await healthy();
    await look("装好了");
    address = await page.getByRole("link", { name: /^http/ }).getAttribute("href");
    check((await site(address)).includes("版本 1.0.0"), "产品的网页打不开，或者版本不对");
  });

  await step("上传新版本，升级产品", async () => {
    const dir = join(work, "app"), yaml = join(dir, "package.yaml"), file = join(work, "app.tar.gz");
    cpSync(join(root, "examples/demo-app"), dir, { recursive: true });
    writeFileSync(yaml, readFileSync(yaml, "utf8").replace("version: 1.0.0", "version: 1.1.0"));
    run(v1, "pkg", "build", dir, "-o", file);
    await menu("安装包库");
    await upload(file);
    await text("示例产品 1.1.0 已放入安装包库");
    await look("安装包库");
    await menu("安装部署");
    await text("有新版本");
    await look("安装部署");
    await open("示例产品");
    await click("升级到 1.1.0");
    await heading("升级：示例产品");
    await click("升级到 1.1.0");
    await healthy();
    check((await site(address)).includes("版本 1.1.0"), "升级以后网页还是旧版本");
  });

  await step("有一步没做成：看得到原因，处理完接着重试", async () => {
    const dir = join(work, "gate");
    mkdirSync(dir);
    writeFileSync(join(dir, "package.yaml"), `name: gate
title: 要放行的服务
version: 1.0.0
kind: base
hosts:
  - {role: node, title: 装到哪些机器, max: 5}
install:
  - {name: 准备, run: 'echo "在 $HIOPS_HOSTNAME 上准备"'}
  - {name: 等放行, run: '[ -f "${work}/open-$HIOPS_HOSTNAME" ] || { echo "缺放行文件"; exit 7; }'}
uninstall:
  - {name: 收拾, run: echo 收拾好了}
`);
    run(v1, "pkg", "build", dir, "-o", join(work, "gate.tar.gz"));
    await menu("安装包库");
    await upload(join(work, "gate.tar.gz"));
    await page.getByRole("row", { name: /要放行的服务/ }).getByRole("button", { name: "安装" }).click();
    await pick("装到哪些机器", "node-1", "node-2");
    await click("安装");
    await text("“等放行”在 node-1、node-2 上没做成");
    await text("缺放行文件");
    await look("没做成");
    writeFileSync(join(work, "open-node-1"), "");
    await page.emulateMedia({ reducedMotion: "reduce" }); // 系统关了动画效果时，按钮转完圈也要能收回来
    await click("重试");
    await text("“等放行”在 node-2 上没做成");
    writeFileSync(join(work, "open-node-2"), "");
    await click("重试");
    await text("已装好"); // 安装包没写检查，好不好看不出来，不能说正常
  });

  await step("升级平台：不用重新登录，机器自己跟上，装好的服务不断", async () => {
    await start(v2);
    await page.goto(`${base}/hosts`);
    await click("账号菜单");
    await text(/1\.0\.1/);
    await page.keyboard.press("Escape");
    await until("两台机器都换成新的节点程序", () => agents.every((dir) => asRoot(join(dir, "hiops"), "version").trim() === "1.0.1"));
    await text("2 台在线，共 2 台");
    if (systemd) run("sudo", "systemctl", "restart", "hiops-agent");
    check((await site(address)).includes("版本 1.1.0"), "平台升级以后，产品的网页断了");
    await look("主机资产");
    await open("示例产品");
    await click("检查");
    await page.getByText("检查 1.1.0").first().waitFor();
    await healthy();
  });

  await step("产品自己挂了：检查看得出来，从头再做拉起来", async () => {
    const id = new URL(page.url()).pathname.split("/").at(-1);
    asRoot("sh", "-c", `kill $(cat ${systemd ? "/root" : work}/.hiops-demo/${id}/pid)`);
    await click("检查");
    await text("“网页能打开，版本对”在 node-2 上没过");
    await look("检查没过");
    await click("从头再做");
    await page.getByText("上没过").first().waitFor({ state: "detached" });
    await healthy();
    check((await site(address)).includes("版本 1.1.0"), "从头再做以后，产品的网页还是打不开");
  });

  await step("给别人开只读账号，只能看", async () => {
    const admin = page;
    await menu("系统设置");
    await look("系统设置");
    await click("新建用户");
    await page.getByLabel("用户名").fill("kan");
    await pick("角色", /^只读/);
    await page.getByRole("dialog").getByRole("button", { name: "新建用户" }).click();
    const first = await page.getByRole("dialog").locator("code").innerText();
    secrets.push(first);
    await click("知道了");
    const other = await visit();
    await login("kan", first, `${password}-kan`);
    await heading("安装部署");
    await page.getByRole("link", { name: "示例产品", exact: true }).waitFor();
    check(!(await button("安装软件").count()), "只读账号看到了安装按钮");
    await other.close();
    page = admin;
  });

  await step("卸载，机器上清干净", async () => {
    await uninstall("示例产品");
    await look("已卸载");
    check(!(await site(address).catch(() => "")), "卸载以后产品的网页还开着");
    await uninstall("要放行的服务");
    await uninstall("示例基础服务");
    for (const dir of agents) check(!asRoot("ls", join(dir, "installs")).trim(), `${dir} 里还有没清掉的文件`);
    await menu("操作记录");
    await page.getByRole("row", { name: /卸载.*示例基础服务/ }).waitFor();
    await look("操作记录");
  });

  await step("卸掉节点程序和平台", async () => {
    asRoot(join(agents[0], "hiops"), "agent", "remove", "--dir", agents[0]); // 一台自己卸，另一台删掉以后跟着卸
    await menu("主机资产");
    for (const name of ["node-1", "node-2"]) {
      await more(new RegExp(name), "删除");
      await page.getByRole("alertdialog").getByRole("button", { name: "删除" }).click();
      await page.getByRole("row", { name: new RegExp(name) }).waitFor({ state: "detached" });
    }
    await text("还没有接入机器");
    await until("删掉的机器把节点程序也卸了", () => !agents.some(existsSync));
    if (systemd) {
      run("sudo", "/opt/hiops/hiops", "remove");
      check(!readdirSync("/etc/systemd/system").some((x) => x.startsWith("hiops")), "系统服务没卸干净");
    }
  });
  check(!problems.length, problems.join("\n"));
} catch (e) {
  failed = true;
  const hide = (s) => secrets.reduce((all, x) => all.replaceAll(x, "****"), s);
  console.error(`\n✗ ${hide(String(e?.stack ?? e))}`);
  if (problems.length) console.error(hide(problems.join("\n")));
  if (page) {
    console.error(`\n当时在 ${page.url()}，页面上是：\n${hide(await page.locator("body").ariaSnapshot().catch(() => "（读不到）"))}`);
    if (out) await page.screenshot({ path: join(out, "没通过.png") }).catch(() => {});
  }
} finally {
  await browser.close();
  platform?.kill();
  if (!systemd) {
    for (const file of agents.map((dir) => join(dir, "pid")).concat(existsSync(join(work, ".hiops-demo")) ? readdirSync(join(work, ".hiops-demo")).map((x) => join(work, ".hiops-demo", x, "pid")) : [])) {
      if (existsSync(file)) try { process.kill(Number(readFileSync(file, "utf8"))); } catch { /* 已经退了 */ }
    }
  }
  rmSync(work, { recursive: true, force: true });
}
console.log(failed ? "主路没走通" : `主路走通了，共 ${((Date.now() - began) / 1000).toFixed(0)} 秒`);
process.exit(failed ? 1 : 0);
