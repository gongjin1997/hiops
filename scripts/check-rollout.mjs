import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { randomUUID, createHash } from "node:crypto";
import { mkdtempSync, mkdirSync, readFileSync, writeFileSync, rmSync, existsSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
const base = process.env.HIOPS_TEST_URL,
  adminPassword = process.env.HIOPS_ADMIN_PASSWORD,
  bin = process.env.HIOPS_TEST_AGENT_BIN;
if (!base || !adminPassword || !bin)
  throw Error(
    "Set HIOPS_TEST_URL, HIOPS_ADMIN_PASSWORD and HIOPS_TEST_AGENT_BIN on an acceptance instance",
  );
const tag = randomUUID().slice(0, 8),
  root = mkdtempSync(join(tmpdir(), "hiops-rollout-")),
  children = [];
function client() {
  let cookies = {};
  return async (p, method = "GET", body, idem) => {
    const h = {};
    const pairs = Object.entries(cookies).filter(([, v]) => v).map(([k, v]) => k + "=" + v);
    if (pairs.length) h.Cookie = pairs.join("; ");
    if (cookies.hiops_csrf && method !== "GET" && method !== "HEAD")
      h["X-CSRF-Token"] = cookies.hiops_csrf;
    let data = body;
    if (idem) h["Idempotency-Key"] = idem;
    if (data && !(data instanceof FormData)) {
      h["Content-Type"] = "application/json";
      data = JSON.stringify(data);
    }
    const resp = await fetch(base + "/api/v1" + p, {
      method,
      headers: h,
      body: data,
    });
    const sc = typeof resp.headers.getSetCookie === "function" ? resp.headers.getSetCookie() : (resp.headers.get("set-cookie") ? [resp.headers.get("set-cookie")] : []);
    for (const raw of sc) {
      const pair = raw.split(";")[0];
      const eq = pair.indexOf("=");
      if (eq > 0) cookies[pair.slice(0, eq).trim()] = pair.slice(eq + 1).trim();
    }
    const v = await resp.json();
    assert.ok(
      resp.ok,
      method + " " + p + " " + resp.status + " " + JSON.stringify(v),
    );
    return v;
  };
}
async function wait(read) {
  const deadline = Date.now() + 100000;
  while (Date.now() < deadline) {
    const r = await read();
    if (r) return r;
    await new Promise((ok) => setTimeout(ok, 220));
  }
  throw Error("node rollout timeout");
}
function bytesAt(n) {
  const here = join(root, n, "orders", "production", "current");
  return existsSync(here)
    ? {
        file: readFileSync(join(here, "payload"), "utf8"),
        config: JSON.parse(readFileSync(join(here, "config"), "utf8")),
      }
    : null;
}
const admin = client(),
  op = client(),
  password = randomUUID() + "xx";
try {
  await admin("/login", "POST", { username: "admin", password: adminPassword });
  const environment = await admin("/system/environments", "POST", {
      name: "多节点实发验收-" + tag,
      class: "production",
    }),
    p = "/environments/" + environment.id;
  const { account, temporaryPassword } = await admin("/accounts", "POST", {
    name: "发布人员",
    username: "roll-" + tag,
  });
  await admin("/system" + p + "/members/" + account.id, "PUT", { role: "operator" });
  // 首次登录用临时密码，先设置新密码（DESIGN.md 7.9），再用新密码登录
  await op("/login", "POST", { username: "roll-" + tag, password: temporaryPassword });
  await op("/me/password", "POST", { current: temporaryPassword, new: password });
  await op("/login", "POST", { username: "roll-" + tag, password });
  const nodes = [];
  for (const name of ["canary", "general"]) {
    const x = await admin(p + "/nodes", "POST", {
      name,
      environment: "production",
      address: name + ".local",
    });
    nodes.push(x);
    mkdirSync(join(root, name));
    const tokenFile = join(root, name + ".token");
    writeFileSync(tokenFile, x.token, { mode: 0o600 });
    const proc = spawn(resolve(bin), [], {
      env: {
        PATH: process.env.PATH,
        HOME: process.env.HOME,
        HIOPS_AGENT_SERVER: base,
        HIOPS_AGENT_NODE_ID: x.id,
        HIOPS_AGENT_TOKEN_FILE: tokenFile,
        HIOPS_AGENT_ROOT: join(root, name),
      },
      stdio: ["ignore", "ignore", "pipe"],
    });
    children.push(proc);
    proc.stderr.on("data", () => {});
  }
  await wait(async () => {
    const v = await op(p + "/nodes");
    return v.items.length === 2 && v.items.every((n) => n.status === "online");
  });
  const versions = [];
  let cfg;
  for (const rev of [1, 2]) {
    const raw = "orders build " + rev + "\n",
      f = new FormData();
    f.set("file", new Blob([raw]), "orders.bin");
    f.set("name", "orders");
    f.set("version", "1." + rev);
    const art = await op(p + "/artifacts", "POST", f);
    assert.equal(art.sha256, createHash("sha256").update(raw).digest("hex"));
    cfg =
      rev === 1
        ? await op(p + "/configs", "POST", {
            name: "orders",
            environment: "production",
            content: JSON.stringify({ revision: rev }),
          })
        : await op(p + "/configs/" + cfg.id, "PUT", {
            expectedVersion: cfg.version,
            content: JSON.stringify({ revision: rev }),
          });
    versions.push({ rev, raw, versionId: cfg.versionId, artifactId: art.id });
  }
  async function deploy(v, prev) {
    const spec = {
      name: "订单生产变更 " + v.rev,
      application: "orders",
      environment: "production",
      artifactId: v.artifactId,
      configVersionId: v.versionId,
      rationale: "核对生产灰度与文件版本",
      acceptance: "每台节点的制品字节和配置修订同时匹配",
      batches: nodes.map((n) => [n.id]),
    };
    const submitted = await op(p + "/changes", "POST", spec, randomUUID());
    let revision = 1;
    const cmd = async (c, action, k = randomUUID()) =>
      c(
        p + "/changes/" + submitted.id + "/actions",
        "POST",
        { action, revision, reason: "已核实当前批次的前置条件与实际文件内容" },
        k,
      );
    await cmd(admin, "approve");
    revision++;
    const runs = [];
    for (const [i, node] of nodes.entries()) {
      const key = randomUUID();
      const r = await cmd(op, "start", key);
      assert.equal(
        (await cmd(op, "start", key)).activeRelease,
        r.activeRelease,
      );
      revision++;
      runs.push(r.activeRelease);
      await wait(async () => {
        const j = await op(p + "/releases/" + r.activeRelease);
        if (j.status === "failed" || j.status === "cancelled")
          throw Error("deployment " + j.status);
        return j.status === "succeeded" && j.nodes.length === 1;
      });
      assert.deepEqual(bytesAt(node.name), {
        file: v.raw,
        config: { revision: v.rev },
      });
      if (i === 0)
        assert.deepEqual(
          bytesAt(nodes[1].name),
          prev ? { file: prev.raw, config: { revision: prev.rev } } : null,
        );
      await cmd(op, "check");
      revision++;
    }
    await cmd(admin, "accept");
    const detail = await op(p + "/changes/" + submitted.id);
    assert.equal(detail.plan.state, "accepted");
    assert.equal(detail.history.length, 7);
    assert.deepEqual(
      detail.batches.map((b) => b.releaseId),
      runs,
    );
  }
  await deploy(versions[0], null);
  await deploy(versions[1], versions[0]);
  await deploy(versions[0], versions[1]);
  console.log(
    "PASS two independent Go agents, three approved two-wave changes, 6 physical installations, canary gate, unchanged second node before release, exact build and config bytes, governed version rollback",
  );
} finally {
  for (const child of children) child.kill("SIGTERM");
  await Promise.all(
    children.map((c) =>
      c.exitCode !== null || c.signalCode
        ? Promise.resolve()
        : new Promise((ok) => c.once("exit", ok)),
    ),
  );
  rmSync(root, { recursive: true, force: true });
}
