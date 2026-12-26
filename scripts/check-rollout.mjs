import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { randomUUID, createHash } from "node:crypto";
import { mkdtempSync, mkdirSync, readFileSync, writeFileSync, rmSync, existsSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { archive, checkInstalled, client, issue, origin as base, releaseInput, requireConfirmation } from "./fixtures/z7.mjs";

const adminPassword = process.env.HIOPS_ADMIN_PASSWORD,
  bin = process.env.HIOPS_TEST_AGENT_BIN;
assert.ok(bin, "Set HIOPS_TEST_AGENT_BIN to the isolated hiops-agent binary");
const tag = randomUUID().slice(0, 8),
  root = mkdtempSync(join(tmpdir(), "hiops-rollout-")),
  children = [];
async function wait(read) {
  const deadline = Date.now() + 100000;
  while (Date.now() < deadline) {
    if (children.some(c => c.launchFailed || c.exitCode !== null || c.signalCode))
      throw Error("hiops-agent exited before rollout completed");
    const r = await read();
    if (r) return r;
    await new Promise((ok) => setTimeout(ok, 220));
  }
  throw Error("node rollout timeout");
}
function installedAt(n) {
  const here = join(root, n, "orders", "production", "current");
  return existsSync(here)
    ? {
        file: readFileSync(join(here, "payload"), "utf8"),
        config: readFileSync(join(here, "config"), "utf8"),
        manifest: JSON.parse(readFileSync(join(here, "manifest.json"), "utf8")),
      }
    : null;
}
const admin = client(),
  op = client(),
  password = randomUUID() + "Ax1!";
try {
  await admin("/login", "POST", { username: "admin", password: adminPassword });
  const environment = await admin("/system/environments", "POST", {
      name: "多节点实发验收-" + tag,
      class: "production",
    }, null, 201),
    p = "/environments/" + environment.id;
  const { account, temporaryPassword } = await admin("/accounts", "POST", {
    name: "发布人员",
    username: "roll-" + tag,
  }, null, 201);
  assert.equal(environment.changeApprovalRequired, false);
  await admin("/system" + p + "/members/" + account.id, "PUT", { level: "operate" });
  // 首次登录用临时密码，先设置新密码（页面设计「首次改密」），再用新密码登录
  await op("/login", "POST", { username: "roll-" + tag, password: temporaryPassword });
  await op("/me/password", "POST", { current: temporaryPassword, new: password });
  await op("/login", "POST", { username: "roll-" + tag, password });
  const nodes = [];
  for (const name of ["canary", "general"]) {
    const x = await admin(p + "/nodes", "POST", {
      name,
      environment: "production",
      address: name + ".local",
    }, null, 201);
    nodes.push(x);
    mkdirSync(join(root, name));
    const tokenFile = join(root, name + ".token");
    writeFileSync(tokenFile, x.token, { mode: 0o600 });
    const proc = spawn(resolve(bin), ["--poll", "200ms"], {
      env: {
        PATH: process.env.PATH,
        HOME: join(root, name),
        HIOPS_AGENT_SERVER: base,
        HIOPS_AGENT_NODE_ID: x.id,
        HIOPS_AGENT_TOKEN_FILE: tokenFile,
        HIOPS_AGENT_ROOT: join(root, name),
      },
      stdio: "ignore",
    });
    children.push(proc);
    proc.on("error", () => { proc.launchFailed = true; });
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
    const art = await op(p + "/artifacts", "POST", f, null, 201);
    assert.equal(art.sha256, createHash("sha256").update(raw).digest("hex"));
    cfg =
      rev === 1
        ? await op(p + "/configs", "POST", {
            name: "orders",
            environment: "production",
            content: JSON.stringify({ revision: rev }),
          }, null, 201)
        : await op(p + "/configs/" + cfg.id, "PUT", {
            expectedVersion: cfg.version,
            content: JSON.stringify({ revision: rev }),
          });
    assert.equal(cfg.version, rev);
    versions.push({ rev, raw, versionId: cfg.versionId, artifactId: art.id });
  }
  const requester = await op("/session"), reviewer = await admin("/session");
  const releases = new Set(), tasks = new Set(), installed = new Map();
  function checkNode(node) {
    assert.deepEqual(installedAt(node.name), installed.get(node.id) ?? null);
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
    const runs = [];
    const path = p + "/releases";
    await requireConfirmation(op, path, releaseInput(spec, nodes[0], environment), environment);
    for (const [i, node] of nodes.entries()) {
      for (const n of nodes) checkNode(n);
      assert.equal((await op(path)).length, releases.size);
      const first = await issue(op, path, releaseInput(spec, node, environment));
      const detail = await wait(async () => {
        const j = await op(path + "/" + first.id);
        if (j.status === "failed" || j.status === "cancelled")
          throw Error("deployment " + j.status);
        return j.status === "succeeded" && j;
      });
      checkInstalled(detail, first);
      assert.equal(detail.artifactId, v.artifactId);
      assert.equal(detail.configVersionId, v.versionId);
      const config = JSON.stringify({ revision: v.rev });
      installed.set(node.id, {
        file: v.raw, config,
        manifest: {
          taskId: detail.nodes[0].id, releaseId: first.id, artifactId: v.artifactId,
          artifactSha256: createHash("sha256").update(v.raw).digest("hex"),
          configSha256: createHash("sha256").update(config).digest("hex"),
          size: Buffer.byteLength(v.raw),
        },
      });
      // After wave one, general must still have its previous manifest and bytes (or no install).
      for (const n of nodes) checkNode(n);
      runs.push(first.id);
      releases.add(first.id);
      tasks.add(detail.nodes[0].id);
      assert.equal((await op(path)).length, releases.size);
      console.log("PASS install", node.name, "revision", v.rev, "previous", prev?.rev ?? "none",
        "release", first.id, "task", detail.nodes[0].id, "payload/config/manifest equal");
    }
    assert.equal(installed.size, 2);
    await archive(op, environment, spec, runs, requester, reviewer);
  }
  await deploy(versions[0], null);
  await deploy(versions[1], versions[0]);
  await deploy(versions[0], versions[1]);
  assert.equal(releases.size, 6);
  assert.equal(tasks.size, 6);
  assert.equal((await op(p + "/changes")).length, 3);
  console.log(
    "PASS two independent hiops-agent nodes, three confirmed two-wave releases, 6 physical installations, canary gate, unchanged second node before release, exact build and config bytes, version rollback",
  );
} finally {
  for (const child of children) child.kill("SIGTERM");
  await Promise.all(
    children.map((c) =>
      c.launchFailed || c.exitCode !== null || c.signalCode
        ? Promise.resolve()
        : new Promise((ok) => c.once("exit", ok)),
    ),
  );
  rmSync(root, { recursive: true, force: true });
}
