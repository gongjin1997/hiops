import { upload as stageFile } from "./fixtures/upload.cjs";
import assert from "node:assert/strict";
import { randomUUID, createHash } from "node:crypto";
import { execFileSync, spawn } from "node:child_process";
import {
  mkdirSync,
  mkdtempSync,
  readFileSync,
  readdirSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
const base = process.env.HIOPS_TEST_URL,
  dbState = process.env.HIOPS_STATE_DIR,
  pw = process.env.HIOPS_ADMIN_PASSWORD,
  agentBin =
    process.env.HIOPS_TEST_AGENT_BIN ||
    (dbState ? join(dbState, "bin", "hiops-agent") : "");
if (!base || !dbState || !pw || !agentBin)
  throw Error(
    "Set HIOPS_TEST_URL, HIOPS_STATE_DIR, HIOPS_ADMIN_PASSWORD and HIOPS_TEST_AGENT_BIN for a dedicated local validation instance",
  );
if (!["127.0.0.1", "localhost"].includes(new URL(base).hostname))
  throw Error("Restart validation needs a dedicated local instance");
const state = resolve(dbState),
  stamp = createHash("sha256").update(state).digest("hex").slice(0, 12),
  tag = randomUUID().slice(0, 8),
  nodeRoot = join(state, "node"),
  tokenDir = mkdtempSync(join(tmpdir(), "hiops-recovery-"));
mkdirSync(nodeRoot, { recursive: true });

function restartWeb() {
  const name = "hiops-web-" + stamp;
  assert.equal(
    execFileSync(
      "docker",
      [
        "inspect",
        "--format",
        '{{index .Config.Labels "hiops.instance"}}',
        name,
      ],
      { encoding: "utf8" },
    ).trim(),
    stamp,
  );
  execFileSync("docker", ["restart", "-t", "5", name], { stdio: "ignore" });
}
let ck = "";
let ckMap = {};
async function req(path, method = "GET", body, key) {
  const headers = {};
  const pairs = Object.entries(ckMap).filter(([, v]) => v).map(([k, v]) => k + "=" + v);
  if (pairs.length) headers.Cookie = pairs.join("; ");
  if (ckMap.hiops_csrf && method !== "GET" && method !== "HEAD")
    headers["X-CSRF-Token"] = ckMap.hiops_csrf;
  const multipart = body instanceof FormData;
  if (body && !multipart) headers["Content-Type"] = Buffer.isBuffer(body) ? "application/octet-stream" : "application/json";
  if (key) headers["Idempotency-Key"] = key;
  const r = await fetch(base + "/api/v1" + path, {
    method,
    headers,
    body: multipart || Buffer.isBuffer(body) ? body : body ? JSON.stringify(body) : undefined,
  });
  const sc = typeof r.headers.getSetCookie === "function" ? r.headers.getSetCookie() : (r.headers.get("set-cookie") ? [r.headers.get("set-cookie")] : []);
  for (const raw of sc) {
    const pair = raw.split(";")[0];
    const eq = pair.indexOf("=");
    if (eq > 0) ckMap[pair.slice(0, eq).trim()] = pair.slice(eq + 1).trim();
  }
  const v = await r.json();
  assert.ok(r.ok, r.status + " " + JSON.stringify(v));
  return v;
}
async function until(fn, timeout = 100000) {
  const stop = Date.now() + timeout;
  let err;
  while (Date.now() < stop) {
    try {
      const v = await fn();
      if (v) return v;
    } catch (e) {
      err = e;
    }
    await new Promise((r) => setTimeout(r, 220));
  }
  throw err || Error("recovery validation timeout");
}
function spawnAgent(nodeID, tokenFile) {
  const proc = spawn(resolve(agentBin), [], {
    env: {
      PATH: process.env.PATH,
      HOME: process.env.HOME,
      HIOPS_AGENT_SERVER: base,
      HIOPS_AGENT_NODE_ID: nodeID,
      HIOPS_AGENT_TOKEN_FILE: tokenFile,
      HIOPS_AGENT_ROOT: nodeRoot,
    },
    stdio: ["ignore", "ignore", "pipe"],
  });
  proc.stderr.on("data", () => {});
  return proc;
}
async function stopAgent(proc) {
  if (!proc || proc.exitCode !== null || proc.signalCode) return;
  proc.kill("SIGTERM");
  await new Promise((ok) => {
    const timer = setTimeout(ok, 3000);
    proc.once("exit", () => {
      clearTimeout(timer);
      ok();
    });
  });
}

let agent = null;
try {
  await req("/login", "POST", { username: "admin", password: pw });
  const env = await req("/system/environments", "POST", {
    name: "故障恢复验收-" + tag,
    class: "staging",
  });
  const p = "/environments/" + env.id,
    flow = p + "/workflows";
  const node = await req(p + "/nodes", "POST", {
    name: "recover-node-" + tag,
    address: "127.0.0.1",
  });
  const tokenFile = join(tokenDir, "agent.token");
  writeFileSync(tokenFile, node.token, { mode: 0o600 });
  agent = spawnAgent(node.id, tokenFile);
  await until(async () => {
    const list = await req(p + "/nodes");
    const items = Array.isArray(list) ? list : list.items;
    return items.some((n) => n.id === node.id && n.status === "online");
  });

  const payloadText = "hiops release example 1.1.0\n";
  const form = new FormData();
  form.set("name", "recover-pkg");
  form.set("version", "1.1.0");
  form.set("file", new Blob([payloadText], { type: "text/plain" }), "pkg.txt");
  const art = await req(p + "/artifacts", "POST", form);
  const cfg = await req(p + "/config-center/files", "POST", {
    name: "recover-cfg-" + tag,
    uploadId: await stageFile(req, p + "/config-center/files/uploads", JSON.stringify({ environment: "staging", logLevel: "info" })),
  });

  const t = await req(flow + "/templates", "POST", {
    spec: {
      name: "恢复验证 " + tag,
      steps: [
        { key: "review", kind: "checkpoint", after: [] },
        {
          key: "install",
          kind: "deploy",
          after: ["review"],
          release: {
            name: "故障恢复部署 " + tag,
            application: "recover-" + tag,
            artifactId: art.id,
            configVersionId: cfg.versionId,
            nodeIds: [node.id],
          },
        },
      ],
    },
  });
  const operatorPassword = randomUUID() + "Aa1!";
  const { account, temporaryPassword } = await req("/accounts", "POST", {
    username: "recover-" + tag,
    name: "恢复验收操作员",
  });
  await req("/system" + p + "/members/" + account.id, "PUT", {
    level: "operate",
  });
  // 首次登录用平台生成的临时密码，先设置新密码（页面设计「首次改密」），改密后全部会话结束，再用新密码登录
  await req("/login", "POST", { username: account.username, password: temporaryPassword });
  await req("/me/password", "POST", { current: temporaryPassword, new: operatorPassword });
  await req("/login", "POST", {
    username: account.username,
    password: operatorPassword,
  });
  const key = randomUUID(),
    body = { template: t.id, revision: 1 },
    r = await req(flow + "/runs", "POST", body, key);
  const read = () => req(flow + "/runs/" + r.id);
  await until(
    async () =>
      (await read()).steps.find((s) => s.key === "review").state === "waiting",
  );
  restartWeb();
  await until(async () => (await fetch(base + "/readyz")).ok);
  assert.equal((await req(flow + "/runs", "POST", body, key)).id, r.id);
  await req("/login", "POST", { username: "admin", password: pw });
  await req(flow + "/runs/" + r.id + "/actions/approve", "POST", {
    key: "review",
    reason: "已核对恢复点、软件版本与目标环境",
  });
  const child = await until(async () => {
    const d = await read();
    return d.steps.find((s) => s.key === "install").releaseId;
  });
  await stopAgent(agent);
  agent = spawnAgent(node.id, tokenFile);
  await until(async () => (await read()).run.state === "succeeded");
  const end = await read();
  assert.equal(end.steps.find((s) => s.key === "install").releaseId, child);
  const { items: releases } = await req(p + "/deploy/records?kind=release");
  assert.equal(
    releases.filter((s) => s.name === "故障恢复部署 " + tag).length,
    1,
  );
  function locate(dir) {
    for (const e of readdirSync(dir, { withFileTypes: true })) {
      const f = join(dir, e.name);
      if (e.isDirectory()) {
        const x = locate(f);
        if (x) return x;
      } else if (e.name === "current" && f.includes("recover-" + tag)) return f;
    }
  }
  const cur = locate(nodeRoot);
  assert.ok(cur);
  assert.equal(readFileSync(join(cur, "payload"), "utf8"), payloadText);
  assert.equal(
    JSON.parse(readFileSync(join(cur, "config"), "utf8")).environment,
    "staging",
  );
  assert.equal(
    end.events.filter((e) => e.step === "install" && e.action === "running")
      .length,
    1,
  );
  console.log(
    "PASS restart control plane at durable checkpoint, replay command, restart node, one child release and verified installed payload/config",
  );
} finally {
  await stopAgent(agent);
  rmSync(tokenDir, { recursive: true, force: true });
}
