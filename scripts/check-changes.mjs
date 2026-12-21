import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { archive, checkInstalled, client, issue, origin, releaseInput, requireConfirmation } from "./fixtures/z7.mjs";

const password = process.env.HIOPS_ADMIN_PASSWORD;
const tag = randomUUID().slice(0, 8), userpass = randomUUID() + "Aa1!";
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
assert.equal(environment.changeApprovalRequired, false);
for (const [c, level, suffix] of [
  [owner, "operate", "op"],
  [reader, "read", "ro"],
  [peer, "manage", "ad"],
]) {
  const username = "verify-" + tag + "-" + suffix;
  // P7-03: the workflow owner and event actors use display names, distinct from login and ID.
  const name = "变更验证-" + tag + "-" + suffix;
  const { account, temporaryPassword } = await manager("/accounts", "POST", { username, name }, null, 201);
  const member = await manager("/system" + p + "/members/" + account.id, "PUT", { level });
  assert.equal(member.level, level);
  // 首次登录用临时密码，先设置新密码（docs/design/页面设计.md 7.9），再用新密码登录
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
const changes = p + "/changes", releases = p + "/releases";
const requester = await owner("/session"), reviewer = await peer("/session");
assert.equal(requester.name, "变更验证-" + tag + "-op");
assert.equal(reviewer.name, "变更验证-" + tag + "-ad");
const input = releaseInput(spec, nodes[0], environment);
assert.deepEqual(await reader(changes), []);
await reader(changes, "POST", spec, randomUUID(), 404);
await owner(changes, "POST", spec, randomUUID(), 404);
await reader(releases, "POST", input, randomUUID(), 403);
await requireConfirmation(owner, releases, input, environment);
const emptyNodesErr = await owner(releases, "POST", { ...input, nodeIds: [] }, randomUUID(), 422);
assert.equal(emptyNodesErr?.error?.code, "VALIDATION_FAILED", "empty nodeIds must return VALIDATION_FAILED");
assert.ok(
  Array.isArray(emptyNodesErr?.error?.details?.fields) &&
    emptyNodesErr.error.details.fields.some((f) => f?.field === "nodeIds" && typeof f?.message === "string" && f.message.length > 0),
  "empty nodeIds must report 422 details.fields entry for nodeIds",
);
assert.deepEqual(await reader(releases), []);

async function agent(node, path, body = {}) {
  const response = await fetch(origin + "/agent/v1" + path, {
    method: "POST",
    redirect: "error",
    headers: {
      "X-Node-ID": node.id,
      Authorization: "Bearer " + node.token,
      "Content-Type": "application/json",
    },
    body: JSON.stringify(body),
  });
  assert.equal(response.status, 200, path);
  return response.json();
}

// Synthetic HTTP receipts here. check-rollout independently verifies real processes and disk bytes.
const jobs = [];
for (const [i, n] of nodes.entries()) {
  const reqBody = releaseInput(spec, n, environment);
  if (i === 0) reqBody.nodeIds = [n.id, n.id];
  const batch = await issue(owner, releases, reqBody);
  assert.equal(batch.nodes.length, 1, "repeated nodeIds must deduplicate to one node task");
  jobs.push(batch.id);
  assert.equal(batch.status, "queued");
  assert.equal((await reader(releases)).length, jobs.length);
  if (i === 0) assert.ok(!(await agent(nodes[1], "/claim")).work);
  const { work } = await agent(n, "/claim");
  assert.equal(work.releaseId, batch.id);
  assert.equal(work.taskId, batch.nodes[0].id);
  assert.equal(work.artifactId, art.id);
  assert.equal(work.config, "MODE=prod");
  const detail = releases + "/" + batch.id;
  for (const [status, progress] of [["running", 50], ["succeeded", 100]]) {
    const ack = await agent(n, "/tasks/" + work.taskId + "/report", {
      leaseToken: work.leaseToken, status, progress, message: "合成节点验收回执",
    });
    assert.equal(ack.accepted, true);
    const current = await reader(detail);
    assert.equal(current.status, status);
    assert.equal(current.nodes[0].progress, progress);
    if (status === "succeeded") checkInstalled(current, batch);
  }
  assert.ok(!(await agent(n, "/claim")).work);
}
assert.deepEqual(await reader(changes), []);
const view = await archive(reader, environment, spec, jobs, requester, reviewer);
const id = view.plan.id, history = changes + "/" + id;
await manager(history, "PATCH", { rationale: "禁止改写历史" }, null, 404);
for (const [c, action] of [
  [owner, "approve"], [reader, "approve"], [manager, "approve"], [peer, "reject"],
  [owner, "start"], [owner, "check"], [peer, "accept"],
]) {
  await c(history + "/actions", "POST",
    { action, revision: view.plan.revision, reason: "已下线的变更动作" }, randomUUID(), 404);
}
for (const action of ["retry-batch", "abandon-remaining"]) {
  await manager(history + "/actions/" + action, "POST", { reason: "验证写入口已下线" }, randomUUID(), 404);
}
assert.deepEqual(await reader(history), view);
assert.deepEqual(await reader(changes), [view.plan]);
const outside = await manager("/system/environments", "POST",
  { name: "历史隔离验证-" + tag, class: "development" }, null, 201);
const other = "/environments/" + outside.id;
assert.deepEqual(await manager(other + "/changes"), []);
await manager(other + "/changes/" + id, "GET", undefined, null, 404);
await reader(other + "/changes", "GET", undefined, null, 404);
assert.equal((await reader(releases)).length, 2);
console.log("PASS Z7 writes 404, authorized history unchanged, read-only release 403, production name missing/wrong 422, empty nodes 422, duplicate nodes deduped, replay 200, changed intent 409, two synthetic HTTP receipts");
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
await doInv(owner, { ...specAsset, action: "asset.update", id: asset, revision: 1, key: "other" }, randomUUID(), 409);
// Z4 directly assigns the asset. Race the two registrations, then inspect the unique winner.
const register = { action: "request.create", asset };
await doInv(reader, register, randomUUID(), 403);
const transitions = await Promise.allSettled([doInv(owner, register), doInv(peer, register)]);
assert.equal(transitions.filter(x => x.status === "fulfilled").length, 1);
assert.equal(transitions.find(x => x.status === "rejected").reason.status, 409);
const winner = transitions.findIndex(x => x.status === "fulfilled");
const assigned = transitions[winner].value.id;
const usage = async () => (await reader(inv)).requests.filter(x => x.asset === asset);
const held = await usage();
assert.equal(held.length, 1);
assert.equal(held[0].id, assigned);
assert.equal(held[0].requester, [requester.id, reviewer.id][winner]);
assert.equal(held[0].state, "assigned");
assert.equal(held[0].revision, 1);
await doInv(owner, { action: "request.assign", id: assigned, revision: 1 }, randomUUID(), 403);
await doInv(manager, { action: "request.reject", id: assigned, revision: 1 }, randomUUID(), 409);
await doInv(manager, { action: "asset.retire", id: asset, revision: 1 }, randomUUID(), 409);
await doInv(reader, { action: "request.return", id: assigned, revision: 1 }, randomUUID(), 403);
await doInv([owner, peer][winner], { action: "request.return", id: assigned, revision: 1 });
const returned = (await usage())[0];
assert.equal(returned.id, assigned);
assert.equal(returned.revision, 2);
assert.equal(returned.state, "returned");
await doInv(manager, { action: "request.return", id: assigned, revision: 1 }, randomUUID(), 409);
await doInv(manager, { action: "asset.retire", id: asset, revision: 1 });
const snapshot = await reader(inv);
assert.equal(snapshot.assets.find((x) => x.id === asset).retired, true);
assert.equal((await reader(inv + "/" + asset + "/history")).length, 2);
console.log("PASS direct registrations 200/409", assigned, "returned, retired", asset);
const retired = await owner(releases, "POST", { ...input, name: "退役节点复用" }, randomUUID(), 422);
assert.match(retired.error.message, /已退服/);
assert.ok(retired.error.message.includes(nodes[0].id));
assert.equal((await reader(releases)).length, jobs.length);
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
const cycleErr = await owner(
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
  422,
);
assert.equal(cycleErr?.error?.code, "VALIDATION_FAILED", "workflow cycle must return VALIDATION_FAILED");
assert.ok(
  Array.isArray(cycleErr?.error?.details?.fields) && cycleErr.error.details.fields.length > 0,
  "workflow cycle must return non-empty 422 details.fields array",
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
// Even an administrator cannot attach a valid change from another environment.
const foreignDef = await manager(other + "/workflows/templates", "POST", { spec: fmt }, null, 201);
await manager(other + "/workflows/runs", "POST",
  { template: foreignDef.id, revision: 1, changes: { verify: id } }, randomUUID(), 400);
const fkey = randomUUID();
const arg = { template: def.id, revision: 1, changes: { verify: id }, confirmEnvironment: environment.name };
await requireConfirmation(owner, wf + "/runs", arg, environment);
await reader(wf + "/runs", "POST", arg, randomUUID(), 403);
await owner(wf + "/runs", "POST", { ...arg, changes: { verify: randomUUID() } }, randomUUID(), 400);
const runId = (await owner(wf + "/runs", "POST", arg, fkey, 201)).id;
assert.equal((await owner(wf + "/runs", "POST", arg, fkey)).id, runId);
const endpoint = wf + "/runs/" + runId;
async function waitForFlow(check, path = endpoint) {
  for (let i = 0; i < 80; i++) {
    const d = await reader(path);
    if (check(d)) return d;
    await new Promise((r) => setTimeout(r, 220));
  }
  throw Error("flow did not reach target state");
}
await waitForFlow((d) =>
  d.steps.some((s) => s.key === "start" && s.state === "waiting"),
);
await reader(
  endpoint + "/actions",
  "POST",
  { action: "approve", key: "start", reason: "只读成员不能确认编排" },
  null,
  403,
);
await peer(endpoint + "/actions", "POST", {
  action: "approve",
  key: "start",
  // F-13: an operation reason is optional.
});
await peer(endpoint + "/actions", "POST",
  { action: "approve", key: "start", reason: "已确认的步骤不能重放" }, null, 409);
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
assert.equal(terminal.run.owner, requester.name);
assert.equal(terminal.steps.find(s => s.key === "verify").changeId, id);
assert.deepEqual(terminal.events.filter(e => e.action === "approve").map(e => [e.actor, e.reason]),
  [[reviewer.name, ""], [reviewer.name, "完成验收"]]);
assert.equal(terminal.steps.filter((s) => s.state === "succeeded").length, 3);
const rejectedId = (
  await owner(
    wf + "/runs",
    "POST",
    { template: def.id, revision: 2, changes: {}, confirmEnvironment: environment.name },
    randomUUID(),
    201,
  )
).id;
// Z4 also permits the operator who started a workflow to decide a checkpoint, with a reason.
const rejectedPath = wf + "/runs/" + rejectedId;
await waitForFlow(d => d.steps[0].state === "waiting", rejectedPath);
// A supplied reason is bounded in UTF-8 bytes. Invalid input must not advance the step.
const invalidReason = await owner(rejectedPath + "/actions", "POST",
  { action: "reject", key: "replace", reason: "界".repeat(800) + "!" }, null, 422);
assert.ok(invalidReason.error.details.fields.some(f => f.field === "reason"));
assert.equal((await reader(rejectedPath)).steps[0].state, "waiting");
await owner(rejectedPath + "/actions", "POST", {
  action: "reject",
  key: "replace",
  reason: "隔离验收驳回",
});
const rejectedFlow = await waitForFlow(d => d.run.state === "failed", rejectedPath);
assert.equal(rejectedFlow.run.revision, 2);
assert.equal(rejectedFlow.run.owner, requester.name);
assert.equal(rejectedFlow.steps[0].state, "failed");
const rejection = rejectedFlow.events.find(e => e.action === "reject");
assert.equal(rejection.actor, requester.name);
assert.equal(rejection.reason, "隔离验收驳回");
console.log("PASS linked workflow", runId, "history", id, "foreign history blocked, rejection", rejectedId);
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
const protectedInput = {
  name: "保护环境校验",
  application: "guard-check",
  environment: custom,
  artifactId: art.id,
  configVersionId: snap,
  nodeIds: [green.id],
  confirmEnvironment: environment.name,
};
await requireConfirmation(owner, releases, protectedInput, environment);
await owner(releases, "POST", { ...protectedInput, confirmEnvironment: custom }, randomUUID(), 422);
const protectedJob = await owner(releases, "POST", protectedInput, randomUUID(), 201);
assert.equal((await owner(releases + "/" + protectedJob.id + "/cancel", "POST", {})).status, "cancelled");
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
    confirmEnvironment: environment.name,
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
await manager(policyURI, "GET", undefined, null, 404);
await manager(policyURI, "PUT", { restricted: true, users: [requester.id] }, null, 404);
const memberURI = "/system" + p + "/members/" + requester.id;
// Role changes keep the latest active session, whose effective level must change immediately.
async function changeMembership(previous, level) {
  const current = client();
  await current("/login", "POST", { username: requester.username, password: userpass });
  assert.equal((await current("/session")).id, requester.id);
  if (level) assert.equal((await manager(memberURI, "PUT", { level })).level, level);
  else assert.equal((await manager(memberURI, "DELETE")).ok, true);
  await previous("/session", "GET", undefined, null, 401);
  assert.equal((await current("/session")).id, requester.id);
  console.log("PASS membership", level ?? "removed", "old session 401, current session 200");
  return current;
}
const manifest = {
  name: "受限发布",
  application: "limited",
  environment: "staging",
  artifactId: art.id,
  configVersionId: promoted,
  nodeIds: [staging.id],
  confirmEnvironment: environment.name,
};
const downgraded = await changeMembership(owner, "read");
assert.deepEqual(await downgraded(history), view);
await downgraded(releases, "POST", manifest, randomUUID(), 403);
await downgraded(memberURI, "PUT", { level: "operate" }, null, 404);
const authorized = await changeMembership(downgraded, "operate");
const issued = await authorized(
  p + "/releases",
  "POST",
  manifest,
  randomUUID(),
  201,
);
const cancel = releases + "/" + issued.id + "/cancel";
await reader(cancel, "POST", {}, null, 403);
assert.equal((await authorized(cancel, "POST", {})).status, "cancelled");
const removed = await changeMembership(authorized, null);
await removed(changes, "GET", undefined, null, 404);
await removed(history, "GET", undefined, null, 404);
await removed(releases, "POST", manifest, randomUUID(), 404);
assert.deepEqual(await reader(history), view);
const journal = await reader(p + "/releases/" + issued.id + "/events");
assert.ok(journal.items.length);
assert.equal(journal.items.at(-1).status, "cancelled");
assert.equal(journal.next, journal.latest);
assert.equal(journal.hasMore, false);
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
assert.equal(page2.items.length, 1);
assert.equal(page1.items[0].id, issued.id);
assert.equal(page2.items[0].id, protectedJob.id);
assert.notEqual(page1.items[0].id, page2.items[0].id);
const totals = await reader(p + "/overview?days=7&timezone=Asia%2FTokyo");
// U01 keeps all-time release counts separate from the daily independent executions.
const published = await reader(releases);
assert.equal(totals.total, 4);
assert.equal(totals.active, 0);
assert.equal(totals.total, published.length);
assert.deepEqual(published.map(r => r.id).sort(), [...jobs, protectedJob.id, issued.id].sort());
const records = await reader(p + "/executions");
const expected = [
  ...jobs.map(job => [job, "release", "succeeded"]),
  [protectedJob.id, "release", "cancelled"],
  [issued.id, "release", "cancelled"],
  [runId, "workflow_run", "succeeded"],
  [rejectedId, "workflow_run", "failed"],
];
assert.equal(records.total, expected.length);
assert.deepEqual(records.items.map(r => [r.id, r.type, r.status]).sort(), expected.sort());
assert.equal(totals.days.length, 7);
assert.equal(totals.timezone, "Asia/Tokyo");
assert.equal(new Set(totals.days.map(d => d.day)).size, 7);
const dayOf = new Intl.DateTimeFormat("sv-SE", { timeZone: totals.timezone });
for (const day of totals.days) {
  const rows = records.items.filter(r => dayOf.format(new Date(r.startedAt)) === day.day);
  assert.equal(day.total, rows.length);
  assert.equal(day.done, rows.filter(r => r.status === "succeeded").length);
  assert.equal(day.failed, rows.filter(r => r.status === "failed").length);
}
assert.equal(totals.days.reduce((sum, b) => sum + b.total, 0), records.total);
console.log("PASS U01 releases=4 active=0 independent=6 succeeded=3 cancelled=2 failed=1 days=7");
await reader(p + "/audit/page?limit=2", "GET", undefined, undefined, 403);
assert.ok((await peer(p + "/audit/page?limit=2")).hasMore);
console.log(
  "PASS retired app grants 404, membership downgrade, activation and revocation, invalidated sessions, release cancellation, terminal feed cursor, keyset release pages, full-project chart counts and audit paging",
);
console.log(
  "PASS protected environments, immutable parameter snapshots, cross-environment promotion, stale writes, application lifecycle and scoped API metrics",
);
console.log(
  "PASS immutable workflow revisions, graph cycle rejection, stale writes, read-only denial and peer checkpoint confirmation, change dependency, idempotent runs and rejection",
);
console.log(
  "PASS typed asset schema, topology cycles and tree scope, immutable external ID, exclusive concurrent allocation, retirement rules, asset history and monitoring",
);
console.log(
  "PASS Z7 history retained after membership revocation, direct releases reconciled",
);
