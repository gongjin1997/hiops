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
  const base = process.env.HIOPS_TEST_URL;
  const origin = new URL(base).origin;
  const browser = await chromium.launch({ executablePath: process.env.CHROME_BIN || undefined, args: ["--no-sandbox"] });
  const home = fs.mkdtempSync(path.join(os.tmpdir(), "hiops-browser-node-"));
  let agent;
  let stopped;
  try {
    const context = await browser.newContext({ locale: "zh-CN", viewport: { width: 1440, height: 900 } });
    await context.route("**/*", route => new URL(route.request().url()).origin === origin ? route.continue() : route.abort());
    const login = await context.request.post(base + "/api/v1/login", { data: { username: "admin", password: process.env.HIOPS_ADMIN_PASSWORD } });
    assert.equal(login.status(), 200);
    const csrfHeaders = async () => { const c = (await context.cookies()).find(x => x.name === "hiops_csrf"); return c ? { "X-CSRF-Token": c.value } : {}; };
    const suffix = randomUUID().slice(0, 8);
    const target = "node-" + suffix;
    const jobName = "节点巡检-" + suffix;
    const address = "192.0.2.77";
    const enroll = await context.request.post(base + "/api/v1/environments/main/nodes", {
      headers: await csrfHeaders(),
      data: { name: target, address, environment: "staging" },
    });
    assert.equal(enroll.status(), 201);
    const node = await enroll.json();

    // Register, submit, and approve the script via the platform script registry (P3-07)
    // before starting the agent so its initial loop pulls and acks the signed bundle immediately.
    const createdScript = await context.request.post(base + "/api/v1/environments/main/ops/scripts", {
      headers: await csrfHeaders(),
      data: { scriptName: "hostname-" + suffix, scriptDesc: "browser e2e hostname check", type: "shell", content: "hostname", grade: "ordinary" },
    });
    assert.equal(createdScript.status(), 201, await createdScript.text());
    const scriptRec = await createdScript.json();
    assert.equal((await context.request.post(base + "/api/v1/environments/main/ops/scripts/" + scriptRec.id + "/actions/submit", { headers: await csrfHeaders(), data: { comment: "e2e" } })).status(), 200);
    assert.equal((await context.request.post(base + "/api/v1/environments/main/ops/scripts/" + scriptRec.id + "/actions/approve", { headers: await csrfHeaders(), data: { comment: "e2e" } })).status(), 200);

    const packaged = path.join(__dirname, "../bin/hiops-agent");
    const binary = process.env.HIOPS_TEST_AGENT_BIN || (fs.existsSync(packaged) ? packaged : path.join(process.env.HIOPS_STATE_DIR, "bin/hiops-agent"));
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
    // Unregistered scripts must be rejected before execution (P3-07).
    const rejected = await page.evaluate(async input => {
      const response = await fetch("/liveops/foundation/api/basicom/runscript/start", {
        method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(input),
      });
      return response.json();
    }, {
      jobName: "unapproved-" + suffix, taskExeType: "script", applyType: "0", fourName: "0", jobType: 0, agentTag: 0, timeout: 300, executeUser: "",
      serverList: [{ hostName: target, ip1: address }], jobParameters: { scriptType: "shell", script: "echo unapproved-" + suffix, parameter: [] },
    });
    assert.notEqual(rejected.code, "200", "unapproved script must be rejected at submit time");

    // Wait for the running Go agent to pull and ack the signed script registry automatically (no manual node files).
    let synced = false;
    for (let poll = 0; poll < 80; poll++) {
      const precheck = await context.request.post(base + "/api/v1/environments/main/ops/scripts/precheck", {
        headers: await csrfHeaders(),
        data: { scriptId: scriptRec.id, targetHosts: [target] },
      });
      if (precheck.status() === 200 && (await precheck.json()).ready) {
        synced = true;
        break;
      }
      await delay(250);
    }
    assert.equal(synced, true, "Go agent did not sync signed script registry within timeout");

    const result = await page.evaluate(async input => {
      const response = await fetch("/liveops/foundation/api/basicom/runscript/start", {
        method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(input),
      });
      return response.json();
    }, {
      jobName, taskExeType: "script", applyType: "0", fourName: "0", jobType: 0, agentTag: 0, timeout: 300, executeUser: "",
      serverList: [{ hostName: target, ip1: address }], jobParameters: { scriptId: scriptRec.id, scriptType: "shell", script: "hostname", parameter: [] },
    });
    assert.equal(result.code, "200", JSON.stringify(result));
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
