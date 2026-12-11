// 把设计稿渲染成 docs/design/ 下的 PNG。页面稿的视口是 1440 × 900，与 DESIGN.md 的设计基准一致；两张标注图另设画布尺寸。
// 用法：PLAYWRIGHT_MODULE=… CHROME_BIN=… node docs/design/mockups/render.cjs [稿件名…]
const path = require("node:path");
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || "playwright");

const pages = [
  ["home", "01-workbench"], ["list", "02-project-list"], ["detail-scene", "03-project-scene"],
  ["detail", "04-project-deploy"], ["form", "05-project-new"], ["templates", "06-templates"],
  ["builder", "07-builder-library"], ["builder-props", "08-builder-step"], ["stack-new", "09-stack-new"],
  ["run-log", "10-stack-run"], ["hosts", "11-hosts"], ["env-detail", "12-env-members"],
  ["overlay-drawer", "13-drawer"], ["overlay-confirm", "14-confirm"], ["env-switch", "15-env-switch"],
  ["search", "16-search"], ["login", "17-login"], ["components", "18-components", true],
  ["approvals", "19-approvals"], ["change", "20-change"], ["run-group", "21-run-group"],
  ["inspection", "22-node-inspection"], ["hosts-hex", "23-hosts-honeycomb"], ["deploy-fleet", "24-deploy-fleet"],
  ["login-password", "25-login-password"],
  ["anatomy", "layout-shell", false, [1840, 1060]], ["patterns", "layout-patterns", false, [1760, 1140]],
];

(async () => {
  const only = new Set(process.argv.slice(2));
  const browser = await chromium.launch({ executablePath: process.env.CHROME_BIN || undefined });
  let failed = false;
  for (const [source, target, fullPage, [width, height] = [1440, 900]] of pages) {
    if (only.size && !only.has(source)) continue;
    const page = await browser.newPage({ viewport: { width, height }, deviceScaleFactor: 1 });
    const errors = [];
    page.on("pageerror", error => errors.push(error.message));
    await page.goto("file://" + path.join(__dirname, source + ".html"));
    await page.waitForTimeout(150);
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth > innerWidth);
    await page.screenshot({ path: path.join(__dirname, "..", target + ".png"), fullPage: Boolean(fullPage) });
    if (errors.length || overflow) failed = true;
    console.log(source, "->", target + ".png", overflow ? "横向溢出" : "", errors.join("; "));
    await page.close();
  }
  await browser.close();
  if (failed) process.exitCode = 1;
})();
