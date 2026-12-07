"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || "playwright");
const config = JSON.parse(fs.readFileSync(0, "utf8"));
const origin = new URL(config.origin);
assert.equal(origin.hostname, "127.0.0.1", "this check controls processes in its own loopback fixture");
const ns = "/liveops/nodemanage/";
const scope = "?viewEnvironment="+encodeURIComponent(config.environment);
const proof = {checks:[], requestedActions:[], receiptReads:0, pageErrors:[], consoleErrors:[], viewports:[1440,390]};

async function main() {
  fs.mkdirSync(config.output, {recursive:true});
  const browser = await chromium.launch({executablePath:process.env.CHROME_BIN || "/usr/bin/google-chrome",
    args:["--no-sandbox","--disable-background-networking"]});
  try {
    const context = await browser.newContext({viewport:{width:1440,height:900}, locale:"zh-CN",serviceWorkers:"block"});
    const login = await context.request.post(origin.origin+"/liveops/api/v1/login",
      {data:{username:config.username,password:config.password}});
    assert.equal(login.status(),200);
    const page = await context.newPage();
    page.on("pageerror",error=>proof.pageErrors.push(error.message));
    page.on("console", message=>{if (message.type()==="error") proof.consoleErrors.push(message.text());});
    page.on("request",req=>{
      const url=new URL(req.url());
      if (/\/role-lifecycle\/[0-9a-f]+$/.test(url.pathname) && req.method()==="GET") proof.receiptReads++;
      const op = url.pathname.match(/^\/liveops\/agent-platform\/api\/(agent|master|router)\/(start|stop)$/);
      if (op && req.method()==="POST") {
        const body=req.postDataJSON();
        proof.requestedActions.push({role:op[1],action:op[2],keys:Object.keys(body),directory:body[op[1]+"Id"],
          hasRequestKey:Boolean(req.headers()["idempotency-key"]),scope:req.headers()["x-liveops-environment"]});
      }
    });
    async function rowFor(role) {
      await page.goto(origin.origin+ns+scope+"#/nodemanage/"+role);
      const node=page.getByRole("row").filter({has:page.getByText(config.roles[role].name,{exact:true})});
      const row=node.filter({has:page.getByRole("button",{name:"停止",exact:true})}).first();
      await row.waitFor({timeout:18000});
      assert.ok(page.url().includes("#/nodemanage/"+role));
      return row;
    }
    for (const role of ["router","master"]) {
      const row = await rowFor(role);
      await row.getByRole("button",{name:"停止",exact:true}).first().click();
      const dialog=page.getByRole("dialog");
      assert.ok((await dialog.innerText()).includes(config.roles[role].name));
      assert.equal(await dialog.locator('input[type="password"]').count(),0);
      await dialog.getByRole("button",{name:"返回",exact:true}).click();
      proof.checks.push(role+" original directory row opened a host-bound confirmation without a mutation");
    }
    const agent=await rowFor("agent");
    await agent.getByRole("button",{name:"停止",exact:true}).first().click();
    let dialog=page.getByRole("dialog");
    await dialog.screenshot({path:path.join(config.output,"agent-stop-dialog.png")});
    await dialog.getByRole("button",{name:"确认停止",exact:true}).click();
    await dialog.locator('[data-status="succeeded"]').waitFor({timeout:45000});
    await dialog.getByRole("button",{name:"关闭",exact:true}).click();
    const stopped=page.getByRole("row").filter({has:page.getByText(config.roles.agent.name,{exact:true})})
      .filter({has:page.getByRole("button",{name:"启动",exact:true})}).first();
    await stopped.waitFor();
    await page.setViewportSize({width:390,height:844});
    await stopped.getByRole("button",{name:"启动",exact:true}).first().click();
    dialog=page.getByRole("dialog");
    const bounds=await dialog.boundingBox();
    assert.ok(bounds && bounds.x>=0 && bounds.x+bounds.width<=391);
    await page.screenshot({path:path.join(config.output,"mobile-agent-start.png")});
    await dialog.getByRole("button",{name:"确认启动",exact:true}).click();
    await dialog.locator('[data-status="succeeded"]').waitFor({timeout:45000});
    await dialog.getByRole("button",{name:"关闭",exact:true}).click();
    await agent.getByRole("button",{name:"停止",exact:true}).first().waitFor();
    assert.deepEqual(proof.requestedActions.map(a=>a.action),["stop","start"]);
    assert.ok(proof.requestedActions.every(a=>a.role==="agent" && String(a.directory)===String(config.roles.agent.id) &&
      a.scope===config.environment && a.hasRequestKey && a.keys.length===1 && a.keys[0]==="agentId"));
    assert.ok(proof.receiptReads>=2);
    assert.deepEqual(proof.pageErrors,[]);
    assert.deepEqual(proof.consoleErrors,[]);
    assert.ok(await page.title());
    assert.equal(await page.locator("vite-error-overlay,nextjs-portal").count(),0);
    proof.checks.push("actual Agent stop and start each reached a terminal receipt and refreshed the selected row",
      "only directory ID was submitted with scope and idempotency key", "mobile confirmation fits the viewport", "browser page and console clean");
    fs.writeFileSync(path.join(config.output,"proof.json"),JSON.stringify(proof,null,2)+"\n");
  } finally {await browser.close();}
}
main().catch(error=>{console.error(error.message);process.exitCode=1;});

