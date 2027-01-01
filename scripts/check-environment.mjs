import { upload as stageFile } from "./fixtures/upload.cjs";
import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { checkInstalled, client, issue, origin, releaseInput, requireConfirmation } from "./fixtures/instance.mjs";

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
  { name: "环境隔离验证-" + tag, class: "production" },
  null,
  201,
);
const p = "/environments/" + environment.id;
for (const [c, level, suffix] of [
  [owner, "operate", "op"],
  [reader, "read", "ro"],
  [peer, "manage", "ad"],
]) {
  const username = "verify-" + tag + "-" + suffix;
  // P7-03: the workflow owner and event actors use display names, distinct from login and ID.
  const name = "环境验证-" + tag + "-" + suffix;
  const { account, temporaryPassword } = await manager("/accounts", "POST", { username, name }, null, 201);
  const member = await manager("/system" + p + "/members/" + account.id, "PUT", { level });
  assert.equal(member.level, level);
  // 首次登录用临时密码，先设置新密码（页面设计「首次改密」），再用新密码登录
  await c("/login", "POST", { username, password: temporaryPassword });
  await c("/me/password", "POST", { current: temporaryPassword, new: userpass });
  await c("/login", "POST", { username, password: userpass });
}
const f = new FormData();
f.set("file", new Blob(["release validation"]), "app.txt");
f.set("name", "release-check");
f.set("version", "1.0");
const art = await owner(p + "/artifacts", "POST", f, null, 201);
const cfg = await owner(
  p + "/config-center/files",
  "POST",
  { name: "env", uploadId: await stageFile(owner, p + "/config-center/files/uploads", "MODE=prod") },
  null,
  201,
);
const nodes = [];
for (const [name, address] of [["node-a", "192.0.2.11"], ["node-b", "192.0.2.12"]])
  nodes.push(
    await manager(
      p + "/nodes",
      "POST",
      { name, address },
      null,
      201,
    ),
  );
const spec = {
  name: "验证生产发布",
  application: "release-test",
  artifactId: art.id,
  configVersionId: cfg.versionId,
};
const releases = p + "/releases";
const releasePage = p + "/deploy/records?kind=release";
const requester = (await owner("/me")).user, reviewer = (await peer("/me")).user;
assert.equal(requester.name, "环境验证-" + tag + "-op");
assert.equal(reviewer.name, "环境验证-" + tag + "-ad");
const input = releaseInput(spec, nodes[0], environment);
await reader(releases, "POST", input, randomUUID(), 403);
await requireConfirmation(owner, releases, input, environment);
const emptyNodesErr = await owner(releases, "POST", { ...input, nodeIds: [] }, randomUUID(), 422);
assert.equal(emptyNodesErr?.error?.code, "VALIDATION_FAILED", "empty nodeIds must return VALIDATION_FAILED");
assert.ok(
  Array.isArray(emptyNodesErr?.error?.details?.fields) &&
    emptyNodesErr.error.details.fields.some((f) => f?.field === "nodeIds" && typeof f?.message === "string" && f.message.length > 0),
  "empty nodeIds must report 422 details.fields entry for nodeIds",
);
assert.deepEqual(await reader(releasePage), { items: [] });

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
  assert.equal((await reader(releasePage)).items.length, jobs.length);
  if (i === 0) assert.ok(!(await agent(nodes[1], "/claim")).work);
  const { work } = await agent(n, "/claim");
  assert.equal(work.releaseId, batch.id);
  assert.equal(work.taskId, batch.nodes[0].id);
  assert.equal(work.artifactId, art.id);
  assert.ok(!Object.hasOwn(work, "config"));
  assert.equal(work.configSize, Buffer.byteLength("MODE=prod"));
  const file = await fetch(origin + "/agent/v1/tasks/" + work.taskId + "/config", {
    headers: { "X-Node-ID": n.id, Authorization: "Bearer " + n.token, "X-Lease-Token": work.leaseToken },
  });
  assert.equal(file.status, 200);
  assert.equal(await file.text(), "MODE=prod");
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
const outside = await manager("/system/environments", "POST",
  { name: "隔离对照-" + tag, class: "development" }, null, 201);
const other = "/environments/" + outside.id;
assert.deepEqual(await manager(other + "/deploy/records?kind=release"), { items: [] });
await manager(other + "/releases/" + jobs[0], "GET", undefined, null, 404);
await reader(other + "/deploy/records?kind=release", "GET", undefined, null, 404);
assert.equal((await reader(releasePage)).items.length, 2);
console.log("PASS releases: read-only 403, production name missing/wrong 422, empty nodes 422, duplicate nodes deduped, replay 200, changed intent 409, two synthetic HTTP receipts, other environment 404");

// 主机台账：两人同时登记只有一个成功，在用的不能退役，退役的不能再发布。
const found = await manager(p + "/hosts", "POST", { hostName: "node-a", address: "192.0.2.11", lifecycleStatus: "active" }, null, 201);
const host = p + "/hosts/" + found.id;
await manager(host.replace(p, other), "GET", undefined, null, 404);
const use = { purpose: "核对登记与隔离约束" };
await reader(host + "/uses", "POST", use, null, 403);
const claims = await Promise.allSettled(
  [owner, peer].map((c) => c(host + "/uses", "POST", use, null, 201)));
assert.equal(claims.filter((x) => x.status === "fulfilled").length, 1);
assert.equal(claims.find((x) => x.status === "rejected").reason.status, 409);
const winner = claims.findIndex((x) => x.status === "fulfilled");
const registration = claims[winner].value;
const usage = async () => (await reader(host + "/uses")).items;
assert.deepEqual((await usage()).map((x) => [x.id, x.userId, x.returnedAt]),
  [[registration.id, [requester.id, reviewer.id][winner], undefined]]);
const lifecycle = p + "/hosts/batch-lifecycle";
const retire = { hosts: [{ id: found.id, revision: found.revision }], status: "retired", reason: "验证退役约束" };
await manager(lifecycle, "POST", retire, null, 409);
const giveBack = host + "/uses/" + registration.id + "/return";
await reader(giveBack, "POST", {}, null, 403);
await [owner, peer][winner](giveBack, "POST", { note: "验证完成" }, null);
assert.equal((await usage())[0].returnNote, "验证完成");
await reader(lifecycle, "POST", retire, null, 403);
assert.equal((await manager(lifecycle, "POST", retire)).changed, 1);
assert.equal((await reader(host)).lifecycleStatus, "retired");
assert.deepEqual((await reader(host + "/history")).items.map((x) => x.action),
  ["cmdb.host.retire", "cmdb.host.usage.return", "cmdb.host.usage.register", "cmdb.host.create"]);
const retired = await owner(releases, "POST", { ...input, name: "退役节点复用" }, randomUUID(), 422);
assert.ok(retired.error.message.includes(nodes[0].name + "（已退役）"));
assert.equal((await reader(releasePage)).items.length, jobs.length);
console.log("PASS hosts: concurrent registrations 201/409, returned, retired", found.id);
const wf = p + "/workflows";
const fmt = {
  name: "持续交付模板",
  steps: [
    { key: "start", kind: "checkpoint", after: [] },
    { key: "verify", kind: "checkpoint", after: ["start"] },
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
// 管理员也不能在别的环境里运行这个编排。
await manager(other + "/workflows/runs", "POST", { template: def.id, revision: 1 }, randomUUID(), 404);
const fkey = randomUUID();
const arg = { template: def.id, revision: 1, confirmEnvironment: environment.name };
await requireConfirmation(owner, wf + "/runs", arg, environment);
await reader(wf + "/runs", "POST", arg, randomUUID(), 403);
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
  endpoint + "/actions/approve",
  "POST",
  { key: "start", reason: "只读成员不能确认编排" },
  null,
  403,
);
await peer(endpoint + "/actions/approve", "POST", {
  key: "start",
  // F-13: an operation reason is optional.
});
await peer(endpoint + "/actions/approve", "POST",
  { key: "start", reason: "已确认的步骤不能重放" }, null, 409);
await waitForFlow((d) =>
  d.steps.some((s) => s.key === "verify" && s.state === "waiting"),
);
await peer(endpoint + "/actions/approve", "POST", { key: "verify" });
await waitForFlow((d) =>
  d.steps.some((s) => s.key === "done" && s.state === "waiting"),
);
await peer(endpoint + "/actions/approve", "POST", {
  key: "done",
  reason: "完成验收",
});
const terminal = await waitForFlow((d) => d.run.state === "succeeded");
assert.equal(terminal.run.revision, 1);
assert.equal(terminal.run.owner, requester.name);
assert.deepEqual(terminal.events.filter(e => e.action === "approve").map(e => [e.actor, e.reason]),
  [[reviewer.name, ""], [reviewer.name, ""], [reviewer.name, "完成验收"]]);
assert.equal(terminal.steps.filter((s) => s.state === "succeeded").length, 3);
const rejectedId = (
  await owner(
    wf + "/runs",
    "POST",
    { template: def.id, revision: 2, confirmEnvironment: environment.name },
    randomUUID(),
    201,
  )
).id;
// Z4 also permits the operator who started a workflow to decide a checkpoint, with a reason.
const rejectedPath = wf + "/runs/" + rejectedId;
await waitForFlow(d => d.steps[0].state === "waiting", rejectedPath);
// A supplied reason is bounded in UTF-8 bytes. Invalid input must not advance the step.
const invalidReason = await owner(rejectedPath + "/actions/reject", "POST",
  { key: "replace", reason: "界".repeat(800) + "!" }, null, 422);
assert.ok(invalidReason.error.details.fields.some(f => f.field === "reason"));
assert.equal((await reader(rejectedPath)).steps[0].state, "waiting");
await owner(rejectedPath + "/actions/reject", "POST", {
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
console.log("PASS workflow", runId, "other environment 404, rejection", rejectedId);
const saveApp = (c, slug, body, code = 200) => c(p + "/applications/" + slug, "PUT", body, null, code);
await saveApp(owner, "orders", { name: "订单" }, 403);
assert.equal((await saveApp(manager, "orders", { name: "订单" })).revision, 1);
await saveApp(manager, "orders", { name: "重复登记" }, 409);
assert.equal((await saveApp(manager, "orders", { name: "订单服务", revision: 1 })).revision, 2);
await saveApp(manager, "orders", { name: "拿旧修订保存", revision: 1 }, 409);
// 配置文件：同名只有一份，改一次多一个修订，拿旧修订保存要报冲突。
const service = await owner(p + "/config-center/files", "POST", { name: "service", uploadId: await stageFile(owner, p + "/config-center/files/uploads", "port=9090\n") }, randomUUID(), 201);
await owner(p + "/config-center/files", "POST", { name: "service", uploadId: await stageFile(owner, p + "/config-center/files/uploads", "port=1\n") }, randomUUID(), 409);
const revised = await owner(p + "/config-center/files/" + service.id, "PUT", { expectedVersion: 1, uploadId: await stageFile(owner, p + "/config-center/files/uploads", "port=9091\n") });
await owner(p + "/config-center/files/" + service.id, "PUT", { expectedVersion: 1, uploadId: await stageFile(owner, p + "/config-center/files/uploads", "port=4\n") }, randomUUID(), 409);
const history = (await reader(p + "/config-center/files/" + service.id + "/versions")).items;
assert.deepEqual(history.map((v) => v.version).sort(), [1, 2]);
const configs = (await reader(p + "/config-center/files")).items;
assert.ok(history.every((v) => !Object.hasOwn(v, "content")));
assert.equal(await reader(p + "/config-center/files/" + service.id + "/content?versionId=" + revised.versionId), "port=9091\n");
assert.equal(configs.find((v) => v.versionId === revised.versionId).id, service.id);
assert.ok(configs.every((v) => !Object.hasOwn(v, "content")));
const target = await manager(p + "/nodes", "POST", { name: "node-c", address: "192.0.2.13" }, null, 201);
const confirmedInput = {
  name: "生产确认校验",
  application: "guard-check",
  artifactId: art.id,
  configVersionId: revised.versionId,
  nodeIds: [target.id],
  confirmEnvironment: environment.name,
};
await requireConfirmation(owner, releases, confirmedInput, environment);
const cancelledJob = await owner(releases, "POST", confirmedInput, randomUUID(), 201);
assert.equal((await owner(releases + "/" + cancelledJob.id + "/cancel", "POST", {})).status, "cancelled");
await saveApp(manager, "retired-app", { name: "归档应用", archived: true });
await owner(releases, "POST", { ...confirmedInput, name: "归档应用校验", application: "retired-app" }, randomUUID(), 409);

// 维护只读：查看照常，发起和修改都被拒绝，结束维护后恢复。
const maintain = async (on) => {
  const { revision } = await manager("/system" + p);
  return manager("/system" + p, "PATCH", { revision, maintenanceReadOnly: on });
};
await maintain(true);
for (const [method, path, body] of [
  ["POST", releases, confirmedInput],
  ["POST", wf + "/runs", arg],
  ["POST", p + "/nodes", { name: "node-d", address: "192.0.2.14" }],
  ["PUT", p + "/applications/orders", { name: "维护中改名", revision: 2 }],
  ["PUT", p + "/config-center/files/" + service.id, { expectedVersion: 2, uploadId: "forbidden" }],
]) {
  const refused = await manager(path, method, body, randomUUID(), 409);
  assert.equal(refused.error.code, "environment_maintenance", path);
}
assert.equal((await reader(releasePage)).items.length, 3);
await maintain(false);
await saveApp(manager, "orders", { name: "订单", revision: 2 });
console.log("PASS maintenance: reads stay open, release, workflow, node, application and configuration writes 409 until it ends");
await reader(p + "/config-center/files");
const metrics = await reader(p + "/telemetry?hours=1");
assert.ok(
  metrics.routes.some((r) => r.route.includes("/config-center/files") && r.calls > 0),
);
assert.ok(
  metrics.routes.every(
    (r) => !r.route.includes(environment.id) && !r.route.includes("/telemetry"),
  ),
);
await saveApp(manager, "limited", { name: "受限应用" });
const policyURI = "/system" + p + "/apps/limited/access";
await manager(policyURI, "GET", undefined, null, 404);
await manager(policyURI, "PUT", { restricted: true, users: [requester.id] }, null, 404);
const memberURI = "/system" + p + "/members/" + requester.id;
// Role changes keep the latest active session, whose effective level must change immediately.
async function changeMembership(previous, level) {
  const current = client();
  await current("/login", "POST", { username: requester.username, password: userpass });
  assert.equal((await current("/me")).user.id, requester.id);
  if (level) assert.equal((await manager(memberURI, "PUT", { level })).level, level);
  else assert.equal((await manager(memberURI, "DELETE")).ok, true);
  await previous("/me", "GET", undefined, null, 401);
  assert.equal((await current("/me")).user.id, requester.id);
  console.log("PASS membership", level ?? "removed", "old session 401, current session 200");
  return current;
}
const manifest = { ...confirmedInput, name: "受限发布", application: "limited" };
const downgraded = await changeMembership(owner, "read");
assert.equal((await downgraded(releasePage)).items.length, 3);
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
await removed(releasePage, "GET", undefined, null, 404);
await removed(releases, "POST", manifest, randomUUID(), 404);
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
const page1 = await reader(releasePage + "&limit=1");
assert.equal(page1.items.length, 1);
assert.ok(page1.nextCursor);
const page2 = await reader(
  releasePage + "&limit=1&before=" + encodeURIComponent(page1.nextCursor),
);
assert.equal(page2.items.length, 1);
assert.equal(page1.items[0].id, issued.id);
assert.equal(page2.items[0].id, cancelledJob.id);
assert.notEqual(page1.items[0].id, page2.items[0].id);
const totals = await reader(p + "/overview?days=7&timezone=Asia%2FTokyo");
// U01 keeps all-time release counts separate from the daily independent executions.
const { items: published } = await reader(releasePage);
assert.ok(published.every(r => r.nodeCount > 0 && !("nodes" in r) && !("events" in r)));
assert.equal(totals.total, 4);
assert.equal(totals.active, 0);
assert.equal(totals.total, published.length);
assert.deepEqual(published.map(r => r.id).sort(), [...jobs, cancelledJob.id, issued.id].sort());
const records = await reader(p + "/executions");
const expected = [
  ...jobs.map(job => [job, "release", "succeeded"]),
  [cancelledJob.id, "release", "cancelled"],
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
await reader(p + "/audit-logs?limit=2", "GET", undefined, undefined, 403);
assert.ok((await peer(p + "/audit-logs?limit=2")).hasMore);
console.log(
  "PASS retired app grants 404, membership downgrade, activation and revocation, invalidated sessions, release cancellation, terminal feed cursor, keyset release pages, full-project chart counts and audit paging",
);
console.log(
  "PASS production confirmation, configuration file revisions, stale writes, application lifecycle and scoped API metrics",
);
console.log(
  "PASS immutable workflow revisions, graph cycle rejection, stale writes, read-only denial and peer checkpoint confirmation, idempotent runs and rejection",
);
