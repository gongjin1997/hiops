const assert = require("node:assert/strict");
const { randomUUID } = require("node:crypto");
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || "playwright");
const { mkdir } = require("node:fs/promises");
const { join } = require("node:path");

const base = process.env.HIOPS_TEST_URL;
const api = base + "/api/v1";
const project = base + "/liveops/model/api/deploy/project";
const list = base + "/liveops/deployDelivers/#/delivers";

async function run(width) {
  const browser = await chromium.launch({ executablePath: process.env.CHROME_BIN, args: ["--no-sandbox"] });
  try {
    const context = await browser.newContext({ locale: "zh-CN", viewport: { width, height: width === 390 ? 844 : 900 } });
    const errors = [];
    context.on("weberror", event => errors.push(event.error().message));
    await context.route("**/*", route => new URL(route.request().url()).origin === base ? route.continue() : route.abort());
    const http = context.request;
    const login = await http.post(api + "/login", { data: { username: "admin", password: process.env.HIOPS_ADMIN_PASSWORD } });
    assert.equal(login.status(), 200);
    const csrfHeaders = async () => { const c = (await context.cookies()).find(x => x.name === "hiops_csrf"); return c ? { "X-CSRF-Token": c.value } : {}; };
    const suffix = randomUUID().slice(0,8);
    async function createEnvironment(name) {
      const reply = await http.post(api + "/system/environments", { headers: await csrfHeaders(), data:{ name: name + suffix, class:"staging" }});
      assert.equal(reply.status(),201);
      return reply.json();
    }
    const alpha = await createEnvironment("预发布甲");
    const beta = await createEnvironment("预发布乙");
    const select = async target => assert.equal((await http.post(api + "/session/environment",{ headers: await csrfHeaders(), data:{environmentId:target.id}})).status(),200);
    await select(alpha);
    const page = await context.newPage();
    await page.goto(list);
    await page.locator("#headerApplyName").getByText(alpha.name, {exact:true}).waitFor();
    await page.getByRole("button", {name:"创建工程"}).click();
    await page.getByRole("heading",{name:"创建工程",exact:true}).waitFor();
    const form = page.locator("form");
    const name = "标签页归属" + suffix;
    await form.locator("#name").fill(name);
    await form.getByRole("combobox").fill("1.0");
    await form.locator("#description").fill("甲环境打开的表单");
    await form.locator("label").filter({has:page.getByRole("radio",{name:"部署",exact:true})}).click();
    const second = await context.newPage();
    await second.goto(base + "/liveops/#/platform");
    await second.locator("#headerApplyName").click();
    const switched = second.waitForResponse(reply => reply.request().method() === "POST" && new URL(reply.url()).pathname === "/api/v1/session/environment");
    await second.locator("button[data-env-id]").filter({hasText:beta.name}).click();
    assert.equal((await switched).status(),200);
    await second.waitForURL(url => url.pathname === "/liveops/" && url.searchParams.get("viewEnvironment") === beta.id);
    await second.locator("#headerApplyName").getByText(beta.name,{exact:true}).waitFor();
    if (process.env.HIOPS_TEST_SCREENSHOTS) {
      await mkdir(process.env.HIOPS_TEST_SCREENSHOTS,{recursive:true});
      await page.screenshot({path:join(process.env.HIOPS_TEST_SCREENSHOTS,"first-tab-before-save-"+width+".png")});
    }
    const saving = page.waitForResponse(reply => reply.request().method() === "POST" && new URL(reply.url()).pathname === new URL(project).pathname);
    await form.getByRole("button", {name:/确\s*认/}).click();
    const result = await (await saving).json();
    assert.equal(result.code,"200",result.message);
    await page.getByText(name,{exact:true}).first().waitFor();
    assert.equal(new URL(page.url()).searchParams.get("viewEnvironment"),alpha.id);
    const exported = await page.evaluate(async url => {
      const response = await fetch(url,{referrerPolicy:"no-referrer"});
      return response.json();
    }, project+"/export?id="+encodeURIComponent(result.data));
    assert.equal(exported.data.name,name);
    await page.reload();
    await page.locator("#headerApplyName").getByText(alpha.name,{exact:true}).waitFor();
    await page.getByText(name,{exact:true}).first().waitFor();
    const counts = [];
    for (const target of [alpha,beta]) {
      await select(target);
      const response = await http.get(project,{params:{id:result.data,pageNum:1,pageSize:10}});
      const body = await response.json();
      assert.equal(body.code,"200",body.message);
      counts.push(body.data.total);
    }
    console.log("工程在甲、乙环境的实际写入数",counts.join(","));
    assert.deepEqual(counts,[1,0],"the original form must write to its displayed environment");
    assert.deepEqual(errors,[]);
    await context.close();
    console.log("PASS two original business tabs retain the environment of the open form, export and refresh at",width);
  } finally {
    await browser.close();
  }
}

(async () => {
  await run(1440);
  await run(390);
})().catch(error => { console.error(error.message); process.exitCode=1; });
