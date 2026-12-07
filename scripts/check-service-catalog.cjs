const assert = require("node:assert/strict");
const { randomUUID } = require("node:crypto");
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || "playwright");

async function main() {
  const base = process.env.LIVEOPS_TEST_URL;
  const api = "/liveops/api/v1";
  const suffix = randomUUID().slice(0, 8);
  const name = "交付联调-" + suffix;
  const filename = "monitor-" + suffix + ".json";
  const id = "monitor-" + suffix;
  const model = { amId: id, amName: name, amVersion: "1", amType: "app", steps: [{stepName:"开始", stepType:"startStep"}] };
  const browser = await chromium.launch({ executablePath: process.env.CHROME_BIN, args:["--no-sandbox"] });
  try {
    const ctx = await browser.newContext({ locale:"zh-CN", viewport:{width:1440,height:900} });
    const faults = [];
    await ctx.route("**/*", route => new URL(route.request().url()).origin === base ? route.continue() : route.abort());
    const page = await ctx.newPage();
    page.on("pageerror", e => faults.push(e.message));
    page.on("response", r => { if(r.status() >= 400) faults.push(r.status()+" "+new URL(r.url()).pathname); });
    const post = (path, data) => ctx.request.post(base+path,{data});
    assert.equal((await post(api+"/login",{username:"admin",password:process.env.LIVEOPS_ADMIN_PASSWORD})).status(),200);
    const added = await post(api+"/system/environments",{name, class:"development"});
    assert.equal(added.status(),201);
    const env = (await added.json()).id;

    await page.goto(base+"/liveops/systemcfg/");
    await page.getByRole("row").filter({hasText:name}).getByRole("button",{name:"交付文件",exact:true}).click();
    const library = page.getByRole("dialog",{name:"交付文件 · "+name});
    await library.getByRole("button",{name:"上传文件",exact:true}).click();
    // Exceed the packaged web container's 12 MiB memory filesystem and still
    // import a valid file under the 16 MiB template JSON contract.
    const content = Buffer.concat([Buffer.from(JSON.stringify(model)),Buffer.alloc(13 << 20,0x20)]);
    await library.getByLabel("选择文件").setInputFiles({name:filename,mimeType:"application/json",buffer:content});
    await library.getByRole("button",{name:"开始上传",exact:true}).click();
    await library.getByText("文件已上传。").waitFor();
    await library.getByText(filename,{exact:true}).waitFor();
    await library.getByRole("button",{name:"关闭",exact:true}).click();
    assert.equal((await post(api+"/session/environment",{environmentId:env})).status(),200);

    const part = await ctx.request.post(base+"/liveops/opsFile/api/fileManager/upLoadFile", {
      multipart:{fileId:"catalog-"+suffix, orgName:filename, fileSize:String(content.length), savePath:"/delivery/compat",
        file:{name:"0",mimeType:"application/json",buffer:content}},
    });
    assert.equal((await part.json()).code,"200","large original multipart upload");
    const copied = await ctx.request.get(base+api+"/system/environments/"+encodeURIComponent(env)+"/delivery-files/content?"+
      new URLSearchParams({key:"compat/"+filename}));
    assert.equal(copied.status(),200);
    assert.ok((await copied.body()).equals(content),"original uploaded file can be read through the environment library");

    const delivery = "/liveops/model/api/deploy/service/list";
    const resources = ["/liveops/model/api/deploy/bucket/list", "/liveops/model/api/project/manage/getProjectParams", delivery+"/script/query"];
    const initial = Promise.all(resources.map(path => page.waitForResponse(r => new URL(r.url()).pathname === path)));
    await page.goto(base+"/liveops/deployDelivers/#/systemcfg/serviceConfig");
    const replies = await initial;
    for(const response of replies) assert.equal((await response.json()).code,"200",new URL(response.url()).pathname);
    await page.getByRole("button",{name:/新\s*增/}).click();
    const form = page.getByRole("dialog").last();
    await form.getByText("脚本",{exact:true}).click();
    await form.getByRole("img",{name:"more",exact:true}).click();
    const row = page.getByRole("row").filter({hasText:filename});
    await row.getByRole("radio").check();
    const imported = page.waitForResponse(r => new URL(r.url()).pathname === delivery+"/script/import");
    await page.getByRole("button",{name:/确\s*认/}).last().click();
    const receipt = await (await imported).json();
    assert.equal(receipt.code,"200",receipt.message);
    assert.equal(receipt.data,id);
    await page.waitForFunction(want => document.querySelector("#testScriptId")?.value === want,id);
    await form.locator("#serviceName").fill("服务-"+suffix);
    await form.locator("#serviceLevel").fill("1");
    await form.locator("#appId").fill("app-"+suffix);
    await form.locator("#templateMatch").fill("svc-"+suffix);
    const saved = page.waitForResponse(r => new URL(r.url()).pathname === delivery && r.request().method() === "POST");
    await form.getByRole("button",{name:/确\s*定/}).click();
    const record = await (await saved).json();
    assert.equal(record.code,"200",record.message);
    await page.reload();
    const savedRow = page.getByRole("row").filter({hasText:"服务-"+suffix});
    await savedRow.waitFor();
    assert.ok((await savedRow.innerText()).includes(id),"saved service is bound to imported template");
    assert.deepEqual(faults,[]);
    await post(api+"/logout",{});
    console.log("PASS pinned environment 13 MiB file upload, original service configuration picker and model import, saved script reference after reload");
  } finally {await browser.close()}
}
main().catch(err=>{ console.error(err.message); process.exitCode=1; });
