const assert = require("node:assert/strict");
const { spawn } = require("node:child_process");
const { randomUUID } = require("node:crypto");
const { once } = require("node:events");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { setTimeout: delay } = require("node:timers/promises");
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || "playwright");

async function main() {
  const base = process.env.LIVEOPS_TEST_URL;
  const origin = new URL(base).origin;
  const browser = await chromium.launch({ executablePath: process.env.CHROME_BIN || undefined, args: ["--no-sandbox"] });
  const home = fs.mkdtempSync(path.join(os.tmpdir(), "liveops-browser-node-"));
  let agent;
  let stopped;
  try {
    const context = await browser.newContext({ locale: "zh-CN", viewport: { width: 1440, height: 900 } });
    await context.route("**/*", route => new URL(route.request().url()).origin === origin ? route.continue() : route.abort());
    const login = await context.request.post(base + "/liveops/api/v1/login", { data: { username: "admin", password: process.env.LIVEOPS_ADMIN_PASSWORD } });
    assert.equal(login.status(), 200);
    const suffix = randomUUID().slice(0, 8);
    const target = "node-" + suffix;
    const jobName = "节点巡检-" + suffix;
    const address = "192.0.2.77";
    const enroll = await context.request.post(base + "/liveops/api/v1/environments/main/nodes", {
      data: { name: target, address, environment: "staging" },
    });
    assert.equal(enroll.status(), 201);
    const node = await enroll.json();
    const packaged = path.join(__dirname, "../bin/hiops-agent");
    const binary = process.env.HIOPS_TEST_AGENT_BIN || process.env.LIVEOPS_AGENT_BIN || (fs.existsSync(packaged) ? packaged : path.join(process.env.HIOPS_STATE_DIR || process.env.LIVEOPS_STATE_DIR, "bin/hiops-agent"));
    const tokenFile = path.join(home, "agent.token");
    fs.writeFileSync(tokenFile, node.token, { mode: 0o600 });
    agent = spawn(binary, [], { stdio: "ignore", env: {
      PATH: process.env.PATH, HOME: process.env.HOME, HIOPS_AGENT_SERVER: base, HIOPS_AGENT_NODE_ID: node.id, HIOPS_AGENT_TOKEN_FILE: tokenFile, HIOPS_AGENT_ROOT: home,
    } });
    stopped = once(agent, "exit");
    const errors = [];
    const page = await context.newPage();
    page.on("pageerror", e => errors.push(e.message));
    await page.goto(base + "/liveops/#/resourcebundle/order");
    const result = await page.evaluate(async input => {
      const response = await fetch("/liveops/foundation/api/basicom/runscript/start", {
        method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(input),
      });
      return response.json();
    }, {
      jobName, taskExeType: "script", applyType: "0", fourName: "0", jobType: 0, agentTag: 0, timeout: 300, executeUser: "",
      serverList: [{ hostName: target, ip1: address }], jobParameters: { scriptType: "shell", script: "hostname", parameter: [] },
    });
    assert.equal(result.code, "200");
    let state;
    for (let poll = 0; poll < 100; poll++) {
      const reply = await context.request.get(base + "/liveops/foundation/api/basicom/job/log?jobOid=" + result.data);
      state = (await reply.json()).data.status;
      if (state !== "running") break;
      await delay(200);
    }
    assert.equal(state, "success");
    await page.goto(base + "/liveops/#/resourcebundle/log");
    const row = page.getByRole("row").filter({ hasText: jobName }).first();
    await row.getByText("查看日志", { exact: true }).click();
    const dialog = page.getByRole("dialog").last();
    const machine = dialog.getByText(target, { exact: true }).first();
    await machine.waitFor();
    const output = dialog.getByText(os.hostname(), { exact: true }).first();
    if (!await output.isVisible()) await machine.click();
    await output.waitFor();
    assert.deepEqual(errors, []);
    console.log("PASS registered Go agent and original job log dialog show the observed hostname");
  } finally {
    if (agent && agent.exitCode === null) {
      agent.kill();
      await Promise.race([stopped, delay(3000)]);
    }
    await browser.close();
    fs.rmSync(home, { recursive: true, force: true });
  }
}

main().catch(error => { console.error(error.message); process.exitCode = 1; });
