const assert = require("node:assert/strict");
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || "playwright");
const base = process.env.HIOPS_TEST_URL || "http://127.0.0.1:17880";

async function main() {
  const browser = await chromium.launch({executablePath:process.env.CHROME_BIN || undefined, args:["--no-sandbox","--disable-dev-shm-usage"]});
  try {
    const authCtx = await browser.newContext({ locale: "zh-CN" });
    const session = await authCtx.request.post(base+"/api/v1/login",{data:{username:"admin",password:process.env.HIOPS_ADMIN_PASSWORD}});
    assert.equal(session.status(),200);
    const storageState = await authCtx.storageState();
    await authCtx.close();
    for (const width of [1440,900,390,320]) {
      const context = await browser.newContext({
        viewport:{width,height:width<=390?844:900}, locale:"zh-CN", hasTouch:width<=900, isMobile:width<=390, storageState,
      });
      const failures = [];
      const retiredPortalStats = new Set([
        "/liveops/foundation/api/basicom/statis/summary",
        "/liveops/foundation/api/basicom/statis/log",
        "/liveops/opsAppDeploy/api/deploy/queryStaticLogs",
        "/liveops/model/api/deploy/service/list/script/query",
      ]);
      const page = await context.newPage();
      page.on("pageerror", e=>failures.push(e.message));
      page.on("response", r=>{
        const pathname = new URL(r.url()).pathname;
        if(r.status()>=400 && !retiredPortalStats.has(pathname)) failures.push(r.status()+" "+pathname);
      });
      for (const p of ["/relayops", "/relayops/", "/relayops/assets/not-present.js"]) {
        assert.equal((await context.request.get(base+p,{maxRedirects:0})).status(),404,p);
      }
      assert.equal((await context.request.get(base+"/api/v1/bootstrap",{maxRedirects:0})).status(),200,"/api/v1/bootstrap");
      for (const old of ["/liveops/workspace", "/liveops/workspace/", "/liveops/workspace/index.html?old=1"]) {
        const retired=await context.request.get(base+old,{maxRedirects:0});
        assert.equal(retired.status(),404,old);
      }
      const csrfC = (await context.cookies()).find(x => x.name === "hiops_csrf");
      const tree=await (await context.request.post(base+"/liveops/system/api/menu/root",{headers: csrfC ? {"X-CSRF-Token": csrfC.value} : {}, data:{}})).json();
      assert.equal(tree.status,"0000");
      assert.ok(Array.isArray(tree.listDto));
      assert.ok(!tree.listDto.some(item=>item.name==="IaC 部署" || item.url?.includes("workspace")),"retired service absent in menu data");
      assert.equal((await context.request.get(base+"/liveops/system/api/menu/visibility-options")).status(),404,"menu visibility-options retired (ISS-18)");
      const nav=await (await context.request.get(base+"/api/v1/me/navigation")).json();
      assert.ok(Array.isArray(nav.items) && nav.items.length>=1,"permission-computed navigation available");
      await page.goto(base+"/liveops/#/platform");
      await page.waitForURL(url=>url.pathname==="/liveops/" && url.hash==="#/platform");
      const bar=page.locator("#hic_Header.liveops-navigation");
      const services=bar.locator(".liveops-services > summary");
      await services.waitFor();
      const envs=await (await context.request.get(base+"/api/v1/environments")).json();
      await page.waitForFunction(expected=>document.getElementById("headerApplyName")?.textContent===expected,envs.find(e=>e.selected).name);
      const rect=await bar.boundingBox();assert.ok(rect.width<=width+1,"header fits viewport");
      const counters=page.locator('#hic_MainPanel [class*="count-list___"] > li');
      await counters.first().waitFor();
      const cards=await counters.evaluateAll(items=>items.map(item=>item.getBoundingClientRect().toJSON()));
      assert.equal(cards.length,4,"portal counters");
      assert.ok(cards.every(card=>card.width>=85 && card.left>=0 && card.right<=width+1),"portal counters fit "+width+"px");
      assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth),width,"page viewport");
      assert.ok(!(await page.locator("body").innerText()).match(/Administrator|默认W3角色/));
      await services.focus(); await services.press("Enter");
      await bar.getByRole("link",{name:"系统管理",exact:true}).waitFor();
      assert.equal(await bar.getByRole("link",{name:/IaC\s*部署/i}).count(),0);
      await bar.getByRole("link",{name:"系统管理",exact:true}).click();
      await page.waitForURL(u=>u.pathname==="/liveops/systemcfg/");
      assert.equal(context.pages().length,1);
      await page.getByRole("heading",{name:"环境设置",exact:true}).first().waitFor();
      await page.goto(base+"/liveops/deployDelivers/#/delivers");
      await page.getByRole("button",{name:"创建工程",exact:true}).waitFor();
      await page.goto(base+"/liveops/deployDelivers/#/systemcfg/serviceConfig");
      await page.waitForURL(u=>u.hash.includes("serviceConfig"));
      await page.goto(base+"/liveops/systemcfg/#/admin/user");
      await page.getByRole("heading",{name:"平台账号",exact:true}).waitFor();
      assert.equal(await page.locator("#hic_Header").count(),0,"one settings shell");
      if(width<=390) {
        await page.goto(base+"/liveops/cmdb/#/dynamicGroup");
        await page.locator("#hic_MainPanel table").first().waitFor({state:"visible"});
      }
      assert.deepEqual(failures,[]);await context.close();
    }
    console.log("PASS LiveOps mouse, touch and keyboard navigation, same-tab module/submenu/settings, environment selection display, retired product 404, and single settings shell");
  } finally { await browser.close(); }
}
main().catch(err=>{console.error(err.message);process.exitCode=1;});
