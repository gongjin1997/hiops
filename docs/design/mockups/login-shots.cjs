// 登录页的两张稿件是实现截图（D31）：17-login.png 和 25-login-password.png，视口 1440 × 900。
// 先启动前端开发服务器（npm run dev --prefix ui）：舞台的 seek 钩子只在开发模式下有。接口全部用拦截的响应，不需要后端。
// 用法：PLAYWRIGHT_MODULE=… CHROME_BIN=… BASE=http://127.0.0.1:5173 node docs/design/mockups/login-shots.cjs
const path = require("node:path");
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || "playwright");

const base = process.env.BASE || "http://127.0.0.1:5173";
const out = path.join(__dirname, "..");
const actor = { id: "u-ligong", name: "李工", username: "ligong", isAdmin: false, subjectType: "user" };
const security = {
  mustChangePassword: true, passwordExpired: false, passwordExpiringSoon: false,
  passwordExpiresInDays: 0, mfaEnabled: false, mfaEnrollmentRequired: false,
};

/** 拦截 /api/v1：signedIn 决定 /bootstrap 和 /me；没列出的接口一律 404。 */
async function stub(page, signedIn) {
  await page.route("**/api/v1/**", (route) => {
    const p = new URL(route.request().url()).pathname.replace(/^\/api\/v1/, "");
    const send = (status, body) => route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) });
    if (p === "/bootstrap") return send(200, { user: signedIn ? actor : null });
    if (p === "/me" && signedIn) return send(200, { user: actor, platformPermissions: [], envPermissions: [], security });
    if (p === "/sso/providers") return send(200, { enabled: true, kind: "oidc", name: "", loginUrl: "/api/v1/sso/oidc/login" });
    if (p === "/login") return send(401, { error: { code: "invalid_credentials", message: "登录名或密码不正确", details: { remainingAttempts: 3 } } });
    return send(404, { error: { code: "not_found", message: "not found" } });
  });
}

/** 把舞台定格在 t 秒，等画布淡入。 */
async function freeze(page, t) {
  await page.waitForFunction(() => document.querySelector("aside canvas")?.hiopsStage, null, { timeout: 30000 });
  await page.evaluate((t) => document.querySelector("aside canvas").hiopsStage.seek(t), t);
  await page.waitForTimeout(1200);
}

(async () => {
  const browser = await chromium.launch({ executablePath: process.env.CHROME_BIN || undefined });
  const errors = [];
  const open = async (signedIn) => {
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1 });
    page.on("pageerror", (e) => errors.push(e.message));
    await stub(page, signedIn);
    await page.goto(base + "/login");
    return page;
  };

  // 17：输错一次密码，错误提示条写还剩 3 次；重新输入密码时的样子
  const login = await open(false);
  await login.getByLabel("登录名", { exact: true }).fill("ligong");
  await login.getByLabel("密码", { exact: true }).fill("not-my-password");
  await login.getByRole("button", { name: "登录", exact: true }).click();
  await login.getByText("还可以再试 3 次").waitFor();
  await login.getByLabel("密码", { exact: true }).fill("Ligong-2026-ops");
  await freeze(login, 14.4);
  await login.screenshot({ path: path.join(out, "17-login.png") });

  // 25：临时密码登录后的强制改密，新密码满足前两条规则
  const change = await open(true);
  await change.getByLabel("临时密码", { exact: true }).fill("Tmp-7Kq2-Wx9p");
  await change.getByLabel("新密码", { exact: true }).fill("Ligong-2026-ops");
  await change.getByLabel("确认新密码", { exact: true }).fill("Ligong-2026-ops");
  await change.getByLabel("新密码", { exact: true }).focus();
  await freeze(change, 22.4);
  await change.screenshot({ path: path.join(out, "25-login-password.png") });

  await browser.close();
  if (errors.length) {
    console.error(errors.join("\n"));
    process.exitCode = 1;
  } else {
    console.log("17-login.png、25-login-password.png 已更新");
  }
})();
