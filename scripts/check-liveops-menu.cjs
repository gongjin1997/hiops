const assert = require("node:assert/strict");
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || "playwright");
const base = process.env.LIVEOPS_TEST_URL || "http://127.0.0.1:17880";

async function main() {
  const browser = await chromium.launch({executablePath:process.env.CHROME_BIN || undefined, args:["--no-sandbox","--disable-dev-shm-usage"]});
  try {
    for (const width of [1440,900,390,320]) {
      const context = await browser.newContext({
        viewport:{width,height:width<=390?844:900}, locale:"zh-CN", hasTouch:width<=900, isMobile:width<=390,
      });
      const failures = [];
      const page = await context.newPage();
      page.on("pageerror", e=>failures.push(e.message));
      page.on("response", r=>{ if(r.status()>=400)failures.push(r.status()+" "+new URL(r.url()).pathname); });
      const session = await context.request.post(base+"/liveops/api/v1/login",{data:{username:"admin",password:process.env.LIVEOPS_ADMIN_PASSWORD}});
      assert.equal(session.status(),200);
      for (const p of ["/relayops", "/relayops/", "/relayops/assets/not-present.js", "/api/v1/bootstrap"]) {
        assert.equal((await context.request.get(base+p,{maxRedirects:0})).status(),404,p);
      }
      for (const old of ["/liveops/workspace", "/liveops/workspace/", "/liveops/workspace/index.html?old=1"]) {
        const redirect=await context.request.get(base+old,{maxRedirects:0});
        assert.equal(redirect.status(),303);
        assert.equal(redirect.headers().location,"/liveops/#/platform");
      }
      const tree=await (await context.request.post(base+"/liveops/system/api/menu/root",{data:{}})).json();
      assert.equal(tree.status,"0000");
      assert.ok(tree.listDto.some(item=>item.url==="deployDelivers/"));
      assert.ok(tree.listDto.some(item=>item.url==="appdeploy/"));
      assert.ok(!tree.listDto.some(item=>item.name==="IaC 部署" || item.url?.includes("workspace")),"retired service absent in menu data");
      await page.goto(base+"/liveops/workspace/#releases");
      await page.waitForURL(url=>url.pathname==="/liveops/" && url.hash==="#/platform");
      const bar=page.locator("#hic_Header.liveops-navigation");
      const services=bar.locator(".liveops-services > summary");
      await services.waitFor();
      const envs=await (await context.request.get(base+"/liveops/api/v1/environments")).json();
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
      await bar.getByRole("link",{name:"应用部署",exact:true}).waitFor();
      assert.equal(await bar.getByRole("link",{name:/IaC\s*部署/i}).count(),0);
      await bar.getByRole("link",{name:"部署交付",exact:true}).click();
      await page.waitForURL(u=>u.pathname==="/liveops/deployDelivers/");
      assert.equal(context.pages().length,1);
      const moduleMenu=bar.getByRole("button",{name:"模块栏目"});
      const openModuleMenu=async()=>{
        await page.locator("#hic_MainPanel .ant-layout-sider").first().waitFor({state:"attached"});
        if(width<=1024) await moduleMenu.click();
      };
      await openModuleMenu();
      await page.getByRole("menuitem",{name:"工程列表",exact:true}).click();
      await page.getByRole("button",{name:"创建工程",exact:true}).waitFor();
      await openModuleMenu();
      await page.getByText("系统配置",{exact:true}).first().click();
      await page.getByRole("menuitem",{name:"服务配置",exact:true}).click();
      await page.waitForURL(u=>u.hash.includes("serviceConfig"));
      await bar.locator(".liveops-services > summary").click();
      await bar.getByRole("link",{name:"服务模型",exact:true}).click();
      await page.waitForURL(u=>u.pathname==="/liveops/liveopsIac/");
      await openModuleMenu();
      const [models]=await Promise.all([
        page.waitForResponse(r=>new URL(r.url()).pathname==="/liveops/model/api/config/model"),
        page.getByRole("menuitem",{name:"模型列表",exact:true}).click()
      ]);
      assert.equal(models.status(),200);
      await page.waitForURL(u=>u.hash==="#/appmodel/modelList");
      await page.locator("#hic_MainPanel table").first().waitFor({state:"visible"});
      await bar.locator(".liveops-services > summary").click();
      await bar.getByRole("link",{name:"系统管理",exact:true}).click();
      await page.waitForURL(u=>u.pathname==="/liveops/systemcfg/");
      await page.getByRole("heading",{name:"环境设置",exact:true}).first().waitFor();
      await page.goto(base+"/liveops/systemcfg/#/admin/column");
      await openModuleMenu();
      await page.getByRole("menuitem",{name:"栏目管理",exact:true}).click();
      const [options] = await Promise.all([
        page.waitForResponse(r=>new URL(r.url()).pathname==="/liveops/system/api/menu/visibility-options"),
        page.locator("#hic_MainPanel").getByText("编辑",{exact:true}).first().click(),
      ]);
      assert.equal(options.status(),200,"column editor loads its local visibility options");
      const visibility=page.locator(".ant-form-item").filter({has:page.getByText("栏目权限",{exact:true})});
      await visibility.locator(".ant-select-selector").click();
      const choices=page.locator(".ant-select-dropdown:visible");
      await choices.getByText("环境成员可见",{exact:true}).waitFor();
      await choices.getByText("仅管理员可见",{exact:true}).waitFor();
      await page.keyboard.press("Escape");
      await page.goto(base+"/liveops/systemcfg/#/admin/user");
      await page.getByRole("heading",{name:"平台账号",exact:true}).waitFor();
      assert.equal(await page.locator("#hic_Header").count(),0,"one settings shell");
      if(width<=390) {
        await page.goto(base+"/liveops/appdeploy/#/severManage/initServices");
        await page.locator("#hic_MainPanel table").first().waitFor({state:"visible"});
        await page.getByText("暂无数据",{exact:true}).first().waitFor();
        await page.goto(base+"/liveops/cmdb/#/dynamicGroup");
        await page.locator("#hic_MainPanel table").first().waitFor({state:"visible"});
        await page.goto(base+"/liveops/nodemanage/");
        await page.getByRole("button",{name:"创建节点",exact:true}).click();
        const drawer=page.locator(".ant-drawer-content:visible");
        const close=drawer.locator(".ant-drawer-close");
        await close.waitFor();
        await page.waitForFunction(()=> {
          const panel=document.querySelector(".ant-drawer-open .ant-drawer-content");
          const rect=panel?.getBoundingClientRect();
          return rect && rect.left>=-1 && rect.right<=innerWidth+1;
        });
        for(const control of [close,drawer.getByRole("button",{name:/确\s*认/})]) {
          const bounds=await control.boundingBox();
          assert.ok(bounds && bounds.x>=0 && bounds.x+bounds.width<=width+1,"node drawer control inside viewport");
        }
        await close.click();
        await drawer.waitFor({state:"hidden"});
      }
      assert.deepEqual(failures,[]);await context.close();
    }
    console.log("PASS LiveOps mouse, touch and keyboard navigation, same-tab module/submenu/settings, environment selection display, retired product 404, and single settings shell");
  } finally { await browser.close(); }
}
main().catch(err=>{console.error(err.message);process.exitCode=1;});
