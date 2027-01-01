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
assert.equal(process.env.HIOPS_TEST_INSTANCE, stamp, "expected private verification instance");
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
    if (Buffer.isBuffer(body)) {
      headers["Content-Type"] = "application/octet-stream";
    } else if (body && !(body instanceof FormData)) {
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
    const v = r.headers.get("content-type")?.startsWith("application/octet-stream") ? await r.text() : await r.json();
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
  return { name, application, artifactId, configVersionId,
    nodeIds: [node.id], confirmEnvironment: environment.name };
}

export async function issue(c, path, input) {
  const key = randomUUID();
  const first = await c(path, "POST", input, key, 201);
  const replay = await c(path, "POST", input, key);
  assert.ok(first.id && first.nodes[0].id);
  for (const field of ["name", "application", "artifactId", "configVersionId"])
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
