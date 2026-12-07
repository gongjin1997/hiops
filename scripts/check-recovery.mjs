import assert from "node:assert/strict";
import { randomUUID, createHash } from "node:crypto";
import { execFileSync } from "node:child_process";
import { readFileSync, readdirSync } from "node:fs";
import { join, resolve } from "node:path";
const base = process.env.LIVEOPS_TEST_URL,
  dbState = process.env.LIVEOPS_STATE_DIR,
  pw = process.env.LIVEOPS_ADMIN_PASSWORD;
if (!base || !dbState || !pw)
  throw Error(
    "Set LIVEOPS_TEST_URL, LIVEOPS_STATE_DIR and LIVEOPS_ADMIN_PASSWORD for a dedicated local validation instance",
  );
if (!["127.0.0.1", "localhost"].includes(new URL(base).hostname))
  throw Error("Restart validation needs a dedicated local instance");
const state = resolve(dbState),
  stamp = createHash("sha256").update(state).digest("hex").slice(0, 12),
  tag = randomUUID().slice(0, 8);
function restart(type) {
  const name = "liveops-" + type + "-" + stamp;
  assert.equal(
    execFileSync(
      "docker",
      [
        "inspect",
        "--format",
        '{{index .Config.Labels "liveops.instance"}}',
        name,
      ],
      { encoding: "utf8" },
    ).trim(),
    stamp,
  );
  execFileSync("docker", ["restart", "-t", "5", name], { stdio: "ignore" });
}
let ck = "";
async function req(path, method = "GET", body, key) {
  const headers = { Cookie: ck };
  if (body) headers["Content-Type"] = "application/json";
  if (key) headers["Idempotency-Key"] = key;
  const r = await fetch(base + "/liveops/api/v1" + path, {
    method,
    headers,
    body: body ? JSON.stringify(body) : undefined,
  });
  if (r.headers.get("set-cookie"))
    ck = r.headers.get("set-cookie").split(";")[0];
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
const p = "/environments/demo",
  flow = p + "/workflows";
await req("/login", "POST", { username: "admin", password: pw });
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
          environment: "staging",
          artifactId: "hello-1.1.0",
          configVersionId: "cfg-staging-1",
          nodeIds: ["demo-local"],
        },
      },
    ],
  },
});
const operatorPassword = randomUUID();
const { account, code } = await req("/accounts", "POST", {
  username: "recover-" + tag,
  name: "恢复验收操作员",
});
await req("/account/activate", "POST", { code, password: operatorPassword });
await req("/system" + p + "/members/" + account.id, "PUT", { role: "operator" });
await req("/login", "POST", { username: account.username, password: operatorPassword });
const key = randomUUID(),
  body = { template: t.id, revision: 1, changes: {} },
  r = await req(flow + "/runs", "POST", body, key);
const read = () => req(flow + "/runs/" + r.id);
await until(
  async () =>
    (await read()).steps.find((s) => s.key === "review").state === "waiting",
);
restart("web");
await until(async () => (await fetch(base + "/readyz")).ok);
assert.equal((await req(flow + "/runs", "POST", body, key)).id, r.id);
await req("/login", "POST", { username: "admin", password: pw });
await req(flow + "/runs/" + r.id + "/actions", "POST", {
  action: "approve",
  key: "review",
  reason: "已核对恢复点、软件版本与目标环境",
});
const child = await until(async () => {
  const d = await read();
  return d.steps.find((s) => s.key === "install").releaseId;
});
restart("node");
await until(async () => (await read()).run.state === "succeeded");
const end = await read();
assert.equal(end.steps.find((s) => s.key === "install").releaseId, child);
const releases = await req(p + "/releases");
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
const cur = locate(join(state, "node"));
assert.ok(cur);
assert.equal(
  readFileSync(join(cur, "payload"), "utf8"),
  "LiveOps release example 1.1.0\n",
);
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
