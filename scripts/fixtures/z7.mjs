// Only for the disposable source instance of scripts/verify. Never default to a running installation.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import { resolve } from "node:path";

const state = resolve(process.env.HIOPS_STATE_DIR || ".");
const stamp = createHash("sha256").update(state).digest("hex").slice(0, 12);
export const origin = process.env.HIOPS_TEST_URL;
const port = Number(process.env.HIOPS_PORT);
assert.match(state, /\/hiops-verify\.[\w-]+\/source$/);
assert.equal(process.env.HIOPS_TEST_Z7_INSTANCE, stamp, "expected private verification instance");
assert.ok(Number.isInteger(port) && port > 1023 && port <= 65535 && port !== 17880);
assert.equal(origin, "http://127.0.0.1:" + port);
assert.ok(process.env.HIOPS_ADMIN_PASSWORD);
const db = "hiops-db-" + stamp;
const label = execFileSync("docker", ["inspect", "--format", '{{index .Config.Labels "hiops.instance"}}', db]);
assert.equal(label.toString().trim(), stamp);

export function client() {
  const cookies = {};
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
    const r = await fetch(origin + "/api/v1" + path, {
      method, body: data, headers, redirect: "error",
    });
    const sc = typeof r.headers.getSetCookie === "function" ? r.headers.getSetCookie() : (r.headers.get("set-cookie") ? [r.headers.get("set-cookie")] : []);
    for (const raw of sc) {
      const pair = raw.split(";")[0];
      const eq = pair.indexOf("=");
      if (eq > 0) cookies[pair.slice(0, eq).trim()] = pair.slice(eq + 1).trim();
    }
    const v = await r.json();
    if (r.status !== want) {
      const error = Error(method + " " + path + " expected " + want + " got " + r.status +
        " " + (v.error?.code ?? "") + " " + (v.error?.message ?? ""));
      error.status = r.status;
      throw error;
    }
    return v;
  };
}

export async function requireConfirmation(c, path, body, environment) {
  for (const confirmEnvironment of [undefined, "production"]) {
    const { error } = await c(path, "POST", { ...body, confirmEnvironment }, randomUUID(), 422);
    assert.equal(error.code, "production_confirm_required");
    assert.equal(error.details.environmentName, environment.name);
  }
}

// Use the current execution API. Two separate one-node requests preserve the wave boundary.
export function releaseInput(spec, node, environment) {
  const { name, application, artifactId, configVersionId } = spec;
  return { name, application, environment: spec.environment, artifactId, configVersionId,
    nodeIds: [node.id], confirmEnvironment: environment.name };
}

export async function issue(c, path, input) {
  const key = randomUUID();
  const first = await c(path, "POST", input, key, 201);
  const replay = await c(path, "POST", input, key);
  assert.ok(first.id && first.nodes[0].id);
  for (const field of ["name", "application", "environment", "artifactId", "configVersionId"])
    assert.equal(first[field], input[field]);
  assert.equal(replay.id, first.id);
  assert.deepEqual(replay.nodes.map(t => t.id), [first.nodes[0].id]);
  assert.deepEqual(first.nodes.map(t => t.nodeId), [...new Set(input.nodeIds)].sort());
  await c(path, "POST", { ...input, name: "不同意图" }, key, 409);
  return first;
}

export function checkInstalled(detail, first) {
  assert.equal(detail.id, first.id);
  assert.equal(detail.status, "succeeded");
  assert.equal(detail.nodes.length, 1);
  const task = detail.nodes[0];
  assert.equal(task.id, first.nodes[0].id);
  assert.equal(task.nodeId, first.nodes[0].nodeId);
  assert.equal(task.status, "succeeded");
  assert.equal(task.progress, 100);
  assert.equal(task.resultUncertain, false);
  assert.ok(detail.events.some(e => e.taskId === task.id && e.status === "succeeded"));
}

// Insert only archival rows. Refuse incomplete, cross-environment or mismatched real batches.
// These decisions are synthetic history, never evidence of approval or a way to execute work.
export async function archive(c, environment, spec, releases, requester, reviewer) {
  const id = "verify-z7-" + randomUUID();
  assert.equal(releases.length, 2);
  assert.equal(spec.batches.length, 2);
  assert.equal(new Set(spec.batches.flat()).size, 2);
  assert.equal(new Set(releases).size, 2);
  assert.notEqual(requester.id, reviewer.id);
  const actions = ["submit", "approve", "start", "check", "start", "check", "accept"];
  const decisions = actions.map((action, i) => ({
    action, revision: i + 1, actor: [1, 6].includes(i) ? reviewer.id : requester.id,
  }));
  const data = JSON.stringify({ id, project: environment.id, spec, releases, decisions, requester: requester.id });
  execFileSync("docker", ["exec", "-i", db, "psql", "-Xq", "-U", "hiops", "-d", "hiops",
    "-v", "ON_ERROR_STOP=1", "-v", "fixture=" + data], { input: `
BEGIN;
WITH f AS (SELECT :'fixture'::jsonb AS j), matched AS (
 SELECT r.id
 FROM f, jsonb_array_elements_text(j->'releases') WITH ORDINALITY AS b(rid,ordinality)
 JOIN release_records r ON r.id=b.rid
 JOIN release_tasks t ON t.release_id=r.id
 WHERE r.project_id=j->>'project' AND r.requested_by=j->>'requester'
   AND r.status='succeeded' AND t.status='succeeded' AND NOT t.result_uncertain
   AND (SELECT count(*) FROM release_tasks WHERE release_id=r.id)=1
   AND EXISTS (SELECT 1 FROM release_receipts WHERE task_id=t.id AND attempt=t.attempt)
   AND r.application=j->'spec'->>'application' AND r.environment=j->'spec'->>'environment'
   AND r.artifact_id=j->'spec'->>'artifactId' AND r.config_version_id=j->'spec'->>'configVersionId'
   AND j->'spec'->'batches'->(b.ordinality::int-1)=jsonb_build_array(t.node_id)
)
INSERT INTO release_change_plans(id,project_id,requester,intent_key,fingerprint,spec,state,revision,next_batch)
SELECT j->>'id',j->>'project',j->>'requester',j->>'id',encode(sha256(convert_to((j->'spec')::text,'UTF8')),'hex'),j->'spec','accepted',7,2
FROM f WHERE (SELECT count(DISTINCT id) FROM matched)=2;
-- The foreign keys below abort the entire transaction if the guarded insert found no matching pair.
INSERT INTO release_change_batches(plan_id,batch,release_id)
SELECT :'fixture'::jsonb->>'id',ordinality-1,value
FROM jsonb_array_elements_text(:'fixture'::jsonb->'releases') WITH ORDINALITY;
INSERT INTO release_change_decisions(plan_id,actor,action,reason,revision)
SELECT :'fixture'::jsonb->>'id',actor,action,'隔离验收历史样例',revision
FROM jsonb_to_recordset(:'fixture'::jsonb->'decisions') AS d(actor text,action text,revision integer);
COMMIT;
` });
  const path = "/environments/" + environment.id + "/changes";
  const view = await c(path + "/" + id);
  const list = await c(path);
  assert.deepEqual(list.filter(row => row.id === id), [view.plan]);
  assert.equal(view.plan.id, id);
  assert.equal(view.plan.state, "accepted");
  assert.equal(view.plan.requester, requester.id);
  assert.equal(view.plan.revision, 7);
  assert.equal(view.plan.nextBatch, 2);
  assert.deepEqual(view.plan.spec, spec);
  assert.deepEqual(view.history.map(({ action, revision, actor }) => ({ action, revision, actor })),
    decisions.map(d => ({ ...d, actor: d.actor === requester.id ? requester.name : reviewer.name })));
  assert.deepEqual(view.batches, releases.map((releaseId, index) => ({ index, releaseId, state: "succeeded" })));
  console.log("PASS historical fixture", id, "decisions=7 batches=2 releases", ...releases);
  return view;
}
