const assert = require("node:assert/strict");
const { randomUUID } = require("node:crypto");
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || "playwright");

async function main() {
  const base = process.env.LIVEOPS_TEST_URL;
  if (!base || !process.env.LIVEOPS_ADMIN_PASSWORD) throw new Error("Isolated test instance required");
  const browser = await chromium.launch({executablePath:process.env.CHROME_BIN || undefined,args:["--no-sandbox","--disable-dev-shm-usage"]});
  try {
    const owner = await browser.newContext({ locale: "zh-CN" });
    const member = await browser.newContext({ locale: "zh-CN", viewport: {width:390,height:844} });
    const admin = await owner.newPage(), user = await member.newPage();
    const errors=[];
    for (const p of [admin,user]) {
      p.on("pageerror",e=>errors.push(e.message));
      p.on("request",request=>{ if (new URL(request.url()).pathname.startsWith("/roma-web/")) errors.push("retired identity endpoint"); });
    }
    const submit = async (p,name,pass) => {
      await p.getByLabel("账号",{exact:true}).fill(name);
      await p.getByLabel("密码",{exact:true}).fill(pass);
      await p.getByRole("button",{name:"登录",exact:true}).click();
    };
    await admin.goto(base+"/liveops/systemcfg/#/admin/user");
    await submit(admin,"admin",process.env.LIVEOPS_ADMIN_PASSWORD);
    await admin.getByRole("heading",{name:"用户管理",exact:true}).waitFor();
    const username="iac-it-"+randomUUID().slice(0,8);
    const password="本地部署人员验收-"+randomUUID();
    await admin.getByLabel("登录名",{exact:true}).fill(username);
    await admin.getByLabel("显示姓名").fill("IaC 验收账号");
    await admin.getByRole("button",{name:"开通账号"}).click();
    const code=await admin.locator("aside code").innerText();
    assert.equal(code.length,64);
    await user.goto(base+"/liveops/activate");
    await user.getByLabel("一次性码").fill(code);
    await user.getByLabel("新密码",{exact:true}).fill(password);
    await user.getByLabel("确认密码").fill(password);
    await user.getByRole("button",{name:"保存密码"}).click();
    await user.getByRole("status",{name:""}).filter({hasText:"密码已设置"}).waitFor();
    // Established local accounts start with no environment grants.
    await user.goto(base+"/liveops/login?returnTo="+encodeURIComponent("https://outside.invalid/fake"));
    await submit(user,username,password);
    const isAccount = url => url.pathname === "/liveops/account";
    await user.waitForURL(isAccount);
    await user.getByRole("heading",{name:"账号中心",exact:true}).waitFor();
    await user.getByRole("heading",{name:"尚未获得环境授权"}).waitFor();
    let res=await member.request.get(base+"/liveops/api/v1/environments");
    assert.deepEqual(await res.json(),[]);
    await user.goto(base + "/liveops/deployDelivers/#/delivers");
    await user.waitForURL(isAccount);
    await user.goto(base + "/liveops/workspace/#releases");
    await user.waitForURL(isAccount);
    await user.getByRole("heading",{name:"账号中心"}).waitFor();
    const actor = await (await member.request.get(base+"/liveops/api/v1/session")).json();
    const adminURL = base+"/liveops/api/v1/accounts/"+encodeURIComponent(actor.id);
    assert.ok((await owner.request.patch(adminURL,{data:{isAdmin:true}})).ok());
    await member.request.post(base+"/liveops/api/v1/logout");
    await user.goto(base+"/liveops/login");
    await submit(user,username,password);
    await user.getByRole("heading",{name:"环境设置",exact:true}).waitFor();
    assert.equal(new URL(user.url()).pathname,"/liveops/systemcfg/");
    await user.goto(base+"/liveops/workspace/#schedules");
    await user.getByRole("heading",{name:"环境设置",exact:true}).waitFor();
    await user.getByRole("link",{name:"栏目管理",exact:true}).click();
    await user.locator("#hic_MainPanel").getByText("编辑",{exact:true}).first().waitFor();
    const profile = await (await member.request.get(base+"/liveops/system/api/login")).json();
    assert.deepEqual(profile.userDto.appIds,[]);
    assert.equal((await member.request.get(base+"/liveops/foundation/api/basicom/statis/summary")).status(),403);
    assert.ok((await owner.request.patch(adminURL,{data:{isAdmin:false}})).ok());
    await member.request.post(base+"/liveops/api/v1/logout");
    await user.goto(base+"/liveops/login");
    await submit(user,username,password);
    await user.waitForURL(isAccount);
    const row=admin.getByRole("row").filter({hasText:username});
    await row.getByRole("button",{name:"停用",exact:true}).click();
    await admin.getByRole("dialog").getByRole("button",{name:"确认操作"}).click();
    await row.getByRole("cell", {name:"已停用", exact:true}).waitFor();
    res=await member.request.get(base+"/liveops/api/v1/session");assert.equal(res.status(),401);
    await user.reload();await user.getByLabel("密码",{exact:true}).waitFor();assert.equal(new URL(user.url()).pathname,"/liveops/login");
    await admin.getByRole("link",{name:"个人账号",exact:true}).click();
    await admin.getByRole("heading",{name:"账号中心",exact:true}).waitFor();
    assert.equal(await admin.getByRole("button",{name:"开通账号",exact:true}).count(),0);
    await admin.getByRole("button",{name:"退出登录",exact:true}).click();
    await admin.getByLabel("账号",{exact:true}).waitFor();
    assert.equal((await owner.request.get(base+"/liveops/api/v1/session")).status(),401);
    assert.deepEqual(errors,[]);
    console.log("PASS native account center, one-time activation, mobile login, local return target, zero default grants, immediate disable and logout");
  } finally { await browser.close(); }
}
main().catch(e=>{console.error(e.message);process.exitCode=1;});
