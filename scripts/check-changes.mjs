import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
// Uses the operator-provided test account and creates a separate environment for this run.
const origin = process.env.HIOPS_TEST_URL || "http://127.0.0.1:17880";
const base = origin + "/api/v1";
const agentBase = origin + "/agent/v1";
const password = process.env.HIOPS_ADMIN_PASSWORD;
if (!password)
  throw Error("Set HIOPS_ADMIN_PASSWORD for an isolated installation");
const tag = randomUUID().slice(0, 8),
  userpass = randomUUID() + "Aa";
function client() {
  let cookies = {};
  return async function (path, method = "GET", body, key, want = 200) {
    const headers = {};
    const pairs = Object.entries(cookies).filter(([, v]) => v).map(([k, v]) => k + "=" + v);
    if (pairs.length) headers.Cookie = pairs.join("; ");
    if (cookies.hiops_csrf && method !== "GET" && method !== "HEAD")
      headers["X-CSRF-Token"] = cookies.hiops_csrf;
    if (key) headers["Idempotency-Key"] = key;
    let data = body;
    if (body && !(body instanceof FormData)) {
      headers["Content-Type"] = "application/json";
      data = JSON.stringify(body);
    }
    const r = await fetch(base + path, { method, body: data, headers });
    const sc = typeof r.headers.getSetCookie === "function" ? r.headers.getSetCookie() : (r.headers.get("set-cookie") ? [r.headers.get("set-cookie")] : []);
    for (const raw of sc) {
      const pair = raw.split(";")[0];
      const eq = pair.indexOf("=");
      if (eq > 0) cookies[pair.slice(0, eq).trim()] = pair.slice(eq + 1).trim();
    }
    const v = await r.json();
    if (r.status !== want)
      throw Error(
        method +
          " " +
          path +
          " expected " +
          want +
          " got " +
          r.status +
          " " +
          JSON.stringify(v),
      );
    return v;
  };
}
const manager = client(),
  owner = client(),
  reader = client(),
  peer = client();
await manager("/login", "POST", { username: "admin", password });
const environment = await manager(
  "/system/environments",
  "POST",
  { name: "变更隔离验证-" + tag, class: "production" },
  null,
  201,
);
const p = "/environments/" + environment.id;
for (const [c, r, suffix] of [
  [owner, "operator", "op"],
  [reader, "viewer", "ro"],
  [peer, "admin", "ad"],
]) {
  const username = "verify-" + tag + "-" + suffix;
  const { account, temporaryPassword } = await manager("/accounts", "POST", { username, name: username }, null, 201);
  await manager("/system" + p + "/members/" + account.id, "PUT", { role: r });
  // 首次登录用临时密码，先设置新密码（DESIGN.md 7.9），再用新密码登录
  await c("/login", "POST", { username, password: temporaryPassword });
  await c("/me/password", "POST", { current: temporaryPassword, new: userpass });
  await c("/login", "POST", { username, password: userpass });
}
const f = new FormData();
f.set("file", new Blob(["release validation"]), "app.txt");
f.set("name", "change-check");
f.set("version", "1.0");
const art = await owner(p + "/artifacts", "POST", f, null, 201);
const cfg = await owner(
  p + "/configs",
  "POST",
  { name: "env", environment: "production", content: "MODE=prod" },
  null,
  201,
);
const nodes = [];
for (const name of ["node-a", "node-b"])
  nodes.push(
    await manager(
      p + "/nodes",
      "POST",
      { name, address: name + ".local", environment: "production" },
      null,
      201,
    ),
  );
const spec = {
  name: "验证生产变更",
  application: "change-test",
  environment: "production",
  artifactId: art.id,
  configVersionId: cfg.versionId,
  rationale: "验证分批发布路径",
  acceptance: "每个节点校验文件及配置",
  batches: nodes.map((n) => [n.id]),
};
const k = randomUUID();
await reader(p + "/changes", "POST", spec, k, 403);
await owner(
  p + "/changes",
  "POST",
  { ...spec, batches: [[nodes[0].id], [nodes[0].id]] },
  k,
  422,
);
await owner(
  p + "/releases",
  "POST",
  {
    name: spec.name,
    application: spec.application,
    environment: "production",
    artifactId: art.id,
    configVersionId: cfg.versionId,
    nodeIds: [nodes[0].id],
  },
  randomUUID(),
  409,
);
const id = (await owner(p + "/changes", "POST", spec, k, 201)).id;
assert.equal((await owner(p + "/changes", "POST", spec, k)).id, id);
await owner(p + "/changes", "POST", { ...spec, name: "不同意图" }, k, 409);
const me = (
  await manager(
    p + "/changes",
    "POST",
    { ...spec, name: "自审测试" },
    randomUUID(),
    201,
  )
).id;
let cmd = (c, id, action, revision, code = 200, k = randomUUID()) =>
  c(
    p + "/changes/" + id + "/actions",
    "POST",
    { action, revision, reason: "记录实测确认依据" },
    k,
    code,
  );
await cmd(manager, me, "approve", 1, 403);
await cmd(peer, me, "reject", 1);
await cmd(peer, me, "start", 2, 409);
await cmd(owner, id, "start", 1, 409);
await cmd(reader, id, "approve", 1, 403);
await cmd(manager, id, "approve", 1);
await cmd(owner, id, "start", 1, 409);
let ix = 2;
const jobs = [];
for (const n of nodes) {
  const request = randomUUID();
  const batch = await cmd(owner, id, "start", ix, 200, request);
  const dup = await cmd(owner, id, "start", ix, 200, request);
  assert.equal(batch.activeRelease, dup.activeRelease);
  jobs.push(batch.activeRelease);
  ix++;
  await cmd(owner, id, "check", ix, 409);
  const agentHeaders = {
    "X-Node-ID": n.id,
    Authorization: "Bearer " + n.token,
    "Content-Type": "application/json",
  };
  const response = await fetch(agentBase + "/claim", {
    method: "POST",
    headers: agentHeaders,
    body: "{}",
  });
  const payload = await response.json();
  assert.equal(response.status, 200, JSON.stringify(payload));
  const w = payload.work;
  assert.equal(w.releaseId, batch.activeRelease);
  const report = await fetch(agentBase + "/tasks/" + w.taskId + "/report", {
    method: "POST",
    headers: agentHeaders,
    body: JSON.stringify({
      leaseToken: w.leaseToken,
      status: "succeeded",
      progress: 100,
      message: "合成节点验收回执",
    }),
  });
  assert.equal(report.status, 200, await report.text());
  await cmd(owner, id, "check", ix);
  ix++;
}
await cmd(owner, id, "accept", ix, 403);
const finish = await cmd(peer, id, "accept", ix);
assert.equal(finish.state, "accepted");
const view = await reader(p + "/changes/" + id);
assert.deepEqual(
  view.batches.map((x) => x.releaseId),
  jobs,
);
assert.equal(view.history.length, 7);
assert.deepEqual(
  view.batches.map((x) => x.state),
  ["succeeded", "succeeded"],
);
const inv = p + "/inventory",
  doInv = (cl, b, k = randomUUID(), code = 200) =>
    cl(
      inv + "/commands",
      "POST",
      { reason: "核对资源治理与隔离约束", ...b },
      k,
      code,
    );
const g1 = (
  await doInv(manager, {
    action: "group.create",
    tree: "business",
    name: "业务",
  })
).id;
const g2 = (
  await doInv(manager, {
    action: "group.create",
    tree: "business",
    name: "模块",
    parent: g1,
  })
).id;
const rg = (
  await doInv(manager, {
    action: "group.create",
    tree: "resource",
    name: "地域",
  })
).id;
await doInv(
  manager,
  { action: "group.move", id: g1, parent: g2, revision: 1 },
  randomUUID(),
  409,
);
await doInv(
  manager,
  { action: "group.move", id: g2, parent: rg, revision: 1 },
  randomUUID(),
  422,
);
const model = (
  await doInv(manager, {
    action: "model.create",
    name: "服务实例",
    fields: [{ key: "owner", type: "text", required: true }],
  })
).id;
const specAsset = {
  action: "asset.create",
  name: "一号节点",
  model,
  key: "node-1",
  environment: "production",
  business: g2,
  resource: rg,
  node: nodes[0].id,
  attrs: { owner: "平台组" },
};
await doInv(reader, specAsset, randomUUID(), 403);
await doInv(owner, { ...specAsset, attrs: { owner: 35 } }, randomUUID(), 400);
const assetkey = randomUUID(),
  asset = (await doInv(owner, specAsset, assetkey)).id;
assert.equal((await doInv(owner, specAsset, assetkey)).id, asset);
const r1 = (await doInv(owner, { action: "request.create", asset })).id;
const r2 = (await doInv(peer, { action: "request.create", asset })).id;
await doInv(
  peer,
  { action: "request.assign", id: r2, revision: 1 },
  randomUUID(),
  403,
);
const transitions = await Promise.allSettled([
  doInv(manager, { action: "request.assign", id: r1, revision: 1 }),
  doInv(manager, { action: "request.assign", id: r2, revision: 1 }),
]);
assert.equal(transitions.filter((x) => x.status === "fulfilled").length, 1);
assert.match(
  transitions.find((x) => x.status === "rejected").reason.message,
  /409/,
);
const assigned = transitions[0].status === "fulfilled" ? r1 : r2,
  free = assigned === r1 ? r2 : r1;
await doInv(
  manager,
  { action: "asset.retire", id: asset, revision: 1 },
  randomUUID(),
  409,
);
await doInv(manager, { action: "request.return", id: assigned, revision: 2 });
await doInv(manager, { action: "request.reject", id: free, revision: 1 });
await doInv(manager, { action: "asset.retire", id: asset, revision: 1 });
const snapshot = await reader(inv);
assert.equal(snapshot.assets.find((x) => x.id === asset).retired, true);
assert.equal((await reader(inv + "/" + asset + "/history")).length, 2);
await owner(
  p + "/changes",
  "POST",
  { ...spec, name: "退役节点复用" },
  randomUUID(),
  400,
);
assert.ok(Array.isArray((await reader(p + "/operations")).items));
const wf = p + "/workflows";
const fmt = {
  name: "持续交付模板",
  steps: [
    { key: "start", kind: "checkpoint", after: [] },
    { key: "verify", kind: "change", after: ["start"] },
    { key: "done", kind: "checkpoint", after: ["verify"] },
  ],
};
await owner(
  wf + "/templates",
  "POST",
  {
    spec: {
      ...fmt,
      steps: [
        { key: "start", kind: "checkpoint", after: ["end"] },
        { key: "end", kind: "checkpoint", after: ["start"] },
      ],
    },
  },
  null,
  400,
);
const def = await owner(wf + "/templates", "POST", { spec: fmt }, null, 201);
await owner(
  wf + "/templates",
  "POST",
  { id: def.id, expectedRevision: 0, spec: fmt },
  null,
  409,
);
await owner(
  wf + "/templates",
  "POST",
  {
    id: def.id,
    expectedRevision: 1,
    spec: {
      ...fmt,
      steps: [{ key: "replace", kind: "checkpoint", after: [] }],
    },
  },
  null,
  201,
);
const fkey = randomUUID(),
  arg = { template: def.id, revision: 1, changes: { verify: id } },
  runId = (await owner(wf + "/runs", "POST", arg, fkey, 201)).id;
assert.equal((await owner(wf + "/runs", "POST", arg, fkey)).id, runId);
const endpoint = wf + "/runs/" + runId;
async function waitForFlow(check) {
  for (let i = 0; i < 80; i++) {
    const d = await reader(endpoint);
    if (check(d)) return d;
    await new Promise((r) => setTimeout(r, 220));
  }
  throw Error("flow did not reach target state");
}
await waitForFlow((d) =>
  d.steps.some((s) => s.key === "start" && s.state === "waiting"),
);
await owner(
  endpoint + "/actions",
  "POST",
  { action: "approve", key: "start", reason: "发起人不能审批自己的编排" },
  null,
  403,
);
await peer(endpoint + "/actions", "POST", {
  action: "approve",
  key: "start",
  reason: "审核验收标准与输入",
});
await waitForFlow((d) =>
  d.steps.some((s) => s.key === "done" && s.state === "waiting"),
);
await peer(endpoint + "/actions", "POST", {
  action: "approve",
  key: "done",
  reason: "完成验收",
});
const terminal = await waitForFlow((d) => d.run.state === "succeeded");
assert.equal(terminal.run.revision, 1);
assert.equal(terminal.steps.filter((s) => s.state === "succeeded").length, 3);
const rejectedId = (
  await owner(
    wf + "/runs",
    "POST",
    { template: def.id, revision: 2, changes: {} },
    randomUUID(),
    201,
  )
).id;
for (let i = 0; i < 45; i++) {
  const d = await reader(wf + "/runs/" + rejectedId);
  if (d.steps[0].state === "waiting") break;
  await new Promise((r) => setTimeout(r, 200));
}
await peer(wf + "/runs/" + rejectedId + "/actions", "POST", {
  action: "reject",
  key: "replace",
  reason: "验收门禁驳回",
});
let rejected = false;
for (let i = 0; i < 45; i++) {
  if ((await reader(wf + "/runs/" + rejectedId)).run.state === "failed") {
    rejected = true;
    break;
  }
  await new Promise((r) => setTimeout(r, 200));
}
assert.ok(rejected);
const settings = p + "/settings",
  mut = (c, b, k = randomUUID(), code = 200) =>
    c(settings + "/commands", "POST", b, k, code);
await mut(manager, { action: "environment", slug: "staging", name: "验收预发布目标" });
const custom = "green";
await mut(
  owner,
  { action: "environment", slug: custom, name: "隔离生产", protected: true },
  randomUUID(),
  403,
);
await mut(manager, {
  action: "environment",
  slug: custom,
  name: "隔离生产",
  protected: true,
});
await mut(
  manager,
  {
    action: "environment",
    slug: custom,
    name: "取消保护",
    protected: false,
    revision: 1,
  },
  randomUUID(),
  409,
);
const sk = randomUUID();
await mut(
  owner,
  {
    action: "parameters",
    environment: custom,
    tag: "service",
    body: { port: 9090, live: true, zone: "north" },
  },
  sk,
);
await mut(owner, {
  action: "parameters",
  environment: custom,
  tag: "service",
  revision: 1,
  body: { port: 9091, live: true, zone: "south" },
});
await mut(
  owner,
  {
    action: "parameters",
    environment: custom,
    tag: "service",
    revision: 1,
    body: { port: 4 },
  },
  randomUUID(),
  409,
);
const snap = (
  await mut(owner, {
    action: "materialize",
    name: "service",
    environment: custom,
    tag: "service",
    sourceRevision: 1,
  })
).id;
const promoted = (
  await mut(owner, {
    action: "promote",
    environment: "staging",
    sourceVersion: snap,
    name: "staging-copy",
  })
).id;
const configs = (await reader(p + "/configs")).items;
assert.equal(
  JSON.parse(configs.find((v) => v.versionId === promoted).content).port,
  9090,
);
assert.equal(
  (await reader(settings + "/parameters/" + custom + "/service")).length,
  2,
);
const green = await manager(
  p + "/nodes",
  "POST",
  { name: "node-green", address: "local-green", environment: custom },
  null,
  201,
);
await owner(
  p + "/releases",
  "POST",
  {
    name: "保护环境校验",
    application: "guard-check",
    environment: custom,
    artifactId: art.id,
    configVersionId: snap,
    nodeIds: [green.id],
  },
  randomUUID(),
  409,
);
await mut(manager, {
  action: "app",
  slug: "retired-app",
  name: "归档应用",
  archived: true,
});
const staging = await manager(
  p + "/nodes",
  "POST",
  { name: "staging-check", address: "staging-local", environment: "staging" },
  null,
  201,
);
await owner(
  p + "/releases",
  "POST",
  {
    name: "归档应用校验",
    application: "retired-app",
    environment: "staging",
    artifactId: art.id,
    configVersionId: promoted,
    nodeIds: [staging.id],
  },
  randomUUID(),
  409,
);
await reader(p + "/configs");
const metrics = await reader(p + "/telemetry?hours=1");
assert.ok(
  metrics.routes.some((r) => r.route.includes("/configs") && r.calls > 0),
);
assert.ok(
  metrics.routes.every(
    (r) => !r.route.includes(environment.id) && !r.route.includes("/telemetry"),
  ),
);
await mut(manager, { action: "app", slug: "limited", name: "受限应用" });
const policyURI = "/system" + p + "/apps/limited/access";
const grant = await manager(policyURI);
const actorID = (await owner("/session")).id;
await manager(policyURI, "PUT", {
  revision: grant.revision,
  restricted: true,
  users: [],
});
const manifest = {
  name: "受限发布",
  application: "limited",
  environment: "staging",
  artifactId: art.id,
  configVersionId: promoted,
  nodeIds: [staging.id],
};
await owner(p + "/releases", "POST", manifest, randomUUID(), 403);
let policy = await manager(policyURI);
await manager(policyURI, "PUT", {
  revision: policy.revision,
  restricted: true,
  users: [actorID],
});
const issued = await owner(
  p + "/releases",
  "POST",
  manifest,
  randomUUID(),
  201,
);
await owner(p + "/releases/" + issued.id + "/cancel", "POST", {});
const journal = await reader(p + "/releases/" + issued.id + "/events");
assert.ok(journal.items.length);
assert.equal(
  (await reader(p + "/releases/" + issued.id + "/events?after=" + journal.next))
    .items.length,
  0,
);
const page1 = await reader(p + "/releases?paged=1&limit=1");
assert.equal(page1.items.length, 1);
assert.ok(page1.next);
const page2 = await reader(
  p + "/releases?paged=1&limit=1&before=" + encodeURIComponent(page1.next),
);
assert.notEqual(page1.items[0].id, page2.items[0].id);
const totals = await reader(p + "/overview?days=7&timezone=Asia%2FTokyo");
assert.ok(totals.total >= 3);
assert.equal(totals.days.length, 7);
assert.equal(
  totals.total,
  totals.days.reduce((sum, b) => sum + b.total, 0),
);
await reader(p + "/audit/page?limit=2", "GET", undefined, undefined, 403);
assert.ok((await peer(p + "/audit/page?limit=2")).hasMore);
console.log(
  "PASS application grant denial and grant activation, terminal feed cursor, keyset release pages, full-project chart counts and audit paging",
);
console.log(
  "PASS protected environments, immutable parameter snapshots, cross-environment promotion, stale writes, application lifecycle and scoped API metrics",
);
console.log(
  "PASS immutable workflow revisions, graph cycle rejection, stale writes, independent checkpoint review, change dependency, idempotent runs and rejection",
);
console.log(
  "PASS typed asset schema, topology cycles and tree scope, immutable external ID, exclusive concurrent allocation, retirement rules, asset history and monitoring",
);
console.log(
  "PASS production admission, independent review, viewer separation, idempotency, stale revision, isolated canary batches, actual task receipts and acceptance history",
);
