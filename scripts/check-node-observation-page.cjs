"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const {chromium} = require(process.env.PLAYWRIGHT_MODULE || "playwright");
const cfg = JSON.parse(fs.readFileSync(0,"utf8"));
const origin = new URL(cfg.origin);
assert.equal(origin.hostname,"127.0.0.1","use this check only with its private loopback fixture");
const base = origin.origin + "/liveops/";
const scope = "?viewEnvironment="+encodeURIComponent(cfg.environment);
const routeFor = role => base+"nodemanage/"+scope+"#/nodemanage/"+role;
const proof = {calls:[], mutations:[], checks:[], pageErrors:[], consoleErrors:[], viewports:[1440,390]};

function requestBody(request) {
  const data=request.postData() || "";
  if (!data) return {};
  let value;
  try { value=JSON.parse(data); } catch {
    const encoded=new URLSearchParams(data);
    if (encoded.has("body")) return JSON.parse(encoded.get("body"));
    const match=data.match(/name="body"\r?\n\r?\n([^\r\n]*)/);
    if (!match) throw Error("Unrecognized original form data");
    return JSON.parse(match[1]);
  }
  return typeof value.body==="string" ? JSON.parse(value.body) : value;
}

async function main(){
  fs.mkdirSync(cfg.output,{recursive:true});
  const browser=await chromium.launch({executablePath:process.env.CHROME_BIN || "/usr/bin/google-chrome",
    args:["--no-sandbox","--disable-background-networking"]});
  try {
    const ctx=await browser.newContext({locale:"zh-CN",viewport:{width:1440,height:900},serviceWorkers:"block"});
    let result=await ctx.request.post(base+"api/v1/login",{data:{username:cfg.username,password:cfg.password}});
    assert.equal(result.status(),200);
    const page=await ctx.newPage();
    page.setDefaultTimeout(12000);
    page.on("pageerror",e=>proof.pageErrors.push(e.message));
    page.on("console",msg=>{if(msg.type()==="error")proof.consoleErrors.push(msg.text());});
    page.on("request",req=>{
      const p=new URL(req.url()).pathname;
      if(p.endsWith("/agent-topology") && ["PUT","DELETE"].includes(req.method())) proof.mutations.push({method:req.method(),body:req.postDataJSON()});
    });
    await page.goto(base+"systemcfg/"+scope+"#/systemcfg/hostSoftware");
    await page.getByRole("heading",{name:"主机软件",exact:true}).waitFor();
    await page.getByLabel("目标环境").selectOption("staging");
    await page.getByRole("button",{name:"设置 Agent 归属",exact:true}).click();
    const dialog=page.getByRole("dialog",{name:"设置 Agent 归属",exact:true});
    await dialog.getByLabel("已有主机").selectOption(cfg.node);
    const parents=dialog.getByLabel("上级主节点");
    await page.waitForFunction(id=>document.querySelector("dialog select:last-of-type") &&
      Array.from(document.querySelectorAll("dialog select")).some(s=>s.value===String(id)),cfg.master);
    assert.equal(await parents.inputValue(),String(cfg.master));
    const choices=await parents.locator("option").evaluateAll(items=>items.map(i=>i.value));
    assert.ok(choices.includes(String(cfg.master)) && choices.includes(String(cfg.nextMaster)));
    await dialog.screenshot({path:path.join(cfg.output,"bound-masters.png")});
    await dialog.getByRole("button",{name:"解除归属",exact:true}).click();
    await dialog.getByRole("button",{name:"返回",exact:true}).click();
    assert.equal(proof.mutations.length,0);
    await dialog.getByRole("button",{name:"解除归属",exact:true}).click();
    let reply=page.waitForResponse(r=>r.url().endsWith("/agent-topology") && r.request().method()==="DELETE");
    await dialog.getByRole("button",{name:"确认解除",exact:true}).click();
    assert.equal((await (await reply).json()).status,"unbound");
    await dialog.getByText("已解除这台主机的上级归属。",{exact:false}).waitFor();
    await parents.selectOption(String(cfg.nextMaster));
    await page.setViewportSize({width:390,height:844});
    const rectangle=await dialog.boundingBox();assert.ok(rectangle && rectangle.x>=0 && rectangle.x+rectangle.width<=391);
    await page.screenshot({path:path.join(cfg.output,"mobile-parent-choice.png")});
    reply=page.waitForResponse(r=>r.url().endsWith("/agent-topology") && r.request().method()==="PUT");
    await dialog.getByRole("button",{name:"保存归属",exact:true}).click();
    assert.equal((await (await reply).json()).masterId,cfg.nextMaster);
    await dialog.getByRole("link",{name:"打开 Agent 列表"}).click();
    assert.ok(page.url().includes("#/nodemanage/agent"));
    await page.setViewportSize({width:1440,height:900});
    proof.checks.push("two evidenced Masters available; cancelled removal sent no write; explicit removal and new parent persisted");

    const matchRoute=(url,role,action)=>new URL(url).pathname.endsWith("/api/"+role+"/"+action);
    async function press(role,action,label,expect="200",checkQuery=true) {
      const response=page.waitForResponse(r=>r.request().method()==="POST" && matchRoute(r.url(),role,action));
      const nextQuery=checkQuery ? page.waitForResponse(r=>matchRoute(r.url(),role,"query")) : null;
      await page.getByRole("button",{name:label,exact:true}).click();
      const res=await response;assert.equal(res.status(),200);
      const data=await res.json();assert.equal(String(data.code),expect,data.message);
      if (nextQuery) {const q=await nextQuery;assert.equal(q.status(),200);}
      const sent=requestBody(res.request());
      proof.calls.push({role,action,ids:sent[role+"Ids"]||[],code:String(data.code),message:data.message});
      return data;
    }
    // Reconcile the explicit new topology through the original Agent page.
    await page.getByRole("row").filter({has:page.getByText(cfg.host,{exact:true})}).first().waitFor();
    await press("agent","refresh","同步数据");
    for(const [role,name,id] of [["agent",cfg.host,cfg.agent],["master",cfg.masterHost,cfg.master],["router",cfg.routerHost,cfg.router]]){
      await page.goto(routeFor(role));
      const row=page.getByRole("row").filter({has:page.getByText(name,{exact:true})}).filter({has:page.getByRole("checkbox")}).first();
      await row.getByRole("checkbox").first().check();
      await press(role,"scan","状态扫描");
      assert.deepEqual(proof.calls.at(-1).ids.map(Number),[id]);
      if(role==="router") await press(role,"refresh","同步路由");
    }
    proof.checks.push("all five original operations returned real results; each selected scan sent only its checked directory ID; visible lists reread results");
    // A directory row with no enrolled role or declared legacy endpoint
    // forces the real partial-result branch on a full scan.
    const marker="observation-unbound-"+Date.now();
    result=await ctx.request.post(base+"foundation/api/router/save",{headers:{"X-LiveOps-Environment":cfg.environment},data:{
      name:marker,hostName:marker,hostIp:"192.0.2.219",parentId:cfg.otherRouter,tcpPort:25001,httpPort:25002,state:1,
    }});
    const added=await result.json();assert.equal(added.code,"200",added.message);
    try {
      const reloaded=page.waitForResponse(r=>r.request().method()==="POST" && matchRoute(r.url(),"router","query"));
      await page.reload();
      const listing=await (await reloaded).json();
      assert.equal(String(listing.code),"200",listing.message);
      assert.ok(JSON.stringify(listing.data).includes(marker),"Router list did not include the newly saved directory row");
      await page.getByText(marker,{exact:true}).first().waitFor();
      const partial=await press("router","scan","状态扫描","201");
      assert.ok(partial.message);
      await page.getByText(partial.message,{exact:true}).last().waitFor();
      await page.screenshot({path:path.join(cfg.output,"partial-observation.png")});
      proof.checks.push("partial full scan surfaced the server reason and refreshed successful rows");
    } finally {
      const drop=await ctx.request.post(base+"foundation/api/router/delete",{headers:{"X-LiveOps-Environment":cfg.environment},data:{routerId:added.data.routerId}});
      assert.equal((await drop.json()).code,"200");
    }
    assert.equal(proof.mutations.length,2);
    assert.ok(await page.title());
    assert.equal(await page.locator("vite-error-overlay,nextjs-portal").count(),0);
    assert.deepEqual(proof.pageErrors,[]);assert.deepEqual(proof.consoleErrors,[]);
    fs.writeFileSync(path.join(cfg.output,"proof.json"),JSON.stringify(proof,null,2)+"\n");
  } finally {await browser.close();}
}
main().catch(e=>{console.error(e.message);process.exitCode=1;});

