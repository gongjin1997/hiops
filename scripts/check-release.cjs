const { upload: stageFile } = require("./fixtures/upload.cjs");
const fs = require("node:fs"),
  os = require("node:os"),
  path = require("node:path"),
  assert = require("node:assert/strict"),
  { spawn } = require("node:child_process");
const base = process.env.HIOPS_TEST_URL,
  password = process.env.HIOPS_ADMIN_PASSWORD,
  stateDir = process.env.HIOPS_STATE_DIR || ".local",
  agentBin =
    process.env.HIOPS_TEST_AGENT_BIN ||
    path.join(stateDir, "bin", "hiops-agent"),
  stamp = Date.now().toString(),
  sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const cookieMap = {};
async function req(p, method = "GET", body, headers = {}) {
  const pairs = Object.entries(cookieMap).filter(([, v]) => v).map(([k, v]) => k + "=" + v);
  const hdr = { ...headers, ...(pairs.length ? { Cookie: pairs.join("; ") } : {}) };
  if (cookieMap.hiops_csrf && method !== "GET" && method !== "HEAD")
    hdr["X-CSRF-Token"] = cookieMap.hiops_csrf;
  const multipart = body instanceof FormData;
  if (body && !multipart) hdr["Content-Type"] = Buffer.isBuffer(body) ? "application/octet-stream" : "application/json";
  const r = await fetch(base + "/api/v1" + p, {
    method,
    headers: hdr,
    body: multipart || Buffer.isBuffer(body) ? body : body ? JSON.stringify(body) : undefined,
  });
  for (const raw of r.headers.getSetCookie()) {
    const pair = raw.split(";")[0];
    const eq = pair.indexOf("=");
    if (eq > 0) cookieMap[pair.slice(0, eq).trim()] = pair.slice(eq + 1).trim();
  }
  const raw = await r.text();
  let v;
  try {
    v = JSON.parse(raw);
  } catch {
    v = raw;
  }
  if (!r.ok)
    throw Error(method + " " + p + " " + r.status + " " + JSON.stringify(v));
  return v;
}
function allFiles(d) {
  return fs.readdirSync(d, { withFileTypes: true }).flatMap((e) => {
    const file = path.join(d, e.name);
    return e.isDirectory() ? allFiles(file) : [file];
  });
}
function installed(nodeRoot, v, config) {
  for (const cur of allFiles(nodeRoot).filter(
    (f) => path.basename(f) === "current" && f.includes("rc-" + stamp),
  )) {
    const dir = fs.realpathSync(cur);
    if (
      fs.readFileSync(path.join(dir, "payload"), "utf8") === "hiops release example " + v + "\n" &&
      fs.readFileSync(path.join(dir, "config"), "utf8") === config
    )
      return true;
  }
  return false;
}
async function main() {
  if (!base || !password)
    throw new Error(
      "Set HIOPS_TEST_URL and HIOPS_ADMIN_PASSWORD for the acceptance instance",
    );
  const nodeRoot = path.join(path.resolve(stateDir), "node");
  fs.mkdirSync(nodeRoot, { recursive: true });
  const tokenDir = fs.mkdtempSync(path.join(os.tmpdir(), "hiops-release-"));
  let agent = null;
  try {
    await req("/login", "POST", { username: "admin", password });
    const env = await req("/system/environments", "POST", {
      name: "发布回滚验收-" + stamp,
      class: "staging",
    });
    const P = "/environments/" + env.id;
    const node = await req(P + "/nodes", "POST", {
      name: "release-local-" + stamp,
      address: "127.0.0.1",
    });
    const tokenFile = path.join(tokenDir, "agent.token");
    fs.writeFileSync(tokenFile, node.token, { mode: 0o600 });
    agent = spawn(path.resolve(agentBin), [], {
      env: {
        PATH: process.env.PATH,
        HOME: process.env.HOME,
        HIOPS_AGENT_SERVER: base,
        HIOPS_AGENT_NODE_ID: node.id,
        HIOPS_AGENT_TOKEN_FILE: tokenFile,
        HIOPS_AGENT_ROOT: nodeRoot,
      },
      stdio: ["ignore", "ignore", "pipe"],
    });
    agent.stderr.on("data", () => {});

    let live = false;
    for (let i = 0; i < 60; i++) {
      const { items: nodes } = await req(P + "/nodes");
      if (nodes.some((x) => x.id === node.id && x.status === "online")) {
        live = true;
        break;
      }
      await sleep(350);
    }
    assert.ok(live, "node heartbeat");

    const artifacts = {};
    for (const ver of ["1.0.0", "1.1.0"]) {
      const form = new FormData();
      form.set("name", "hello");
      form.set("version", ver);
      form.set(
        "file",
        new Blob(["hiops release example " + ver + "\n"], { type: "text/plain" }),
        "hello-" + ver + ".txt",
      );
      artifacts[ver] = await req(P + "/artifacts", "POST", form);
    }
    // 先更新到第二版，再指定第一版发布。回滚必须同时恢复原制品和原配置。
    const application = "rc-" + stamp;
    await req(P + "/applications/" + application, "PUT", { name: "发布回滚验收" });
    const files = P + "/config-center/files";
    const original = await req(files, "POST", {
      name: "staging-base-" + stamp,
      application,
      uploadId: await stageFile(req, P + "/config-center/files/uploads", "REV=1"),
    });
    const file = files + "/" + original.id;
    const current = await req(file, "PUT", { expectedVersion: 1, uploadId: await stageFile(req, P + "/config-center/files/uploads", "REV=2") });
    assert.equal(current.version, 2);
    const history = await req(file + "/versions");
    assert.deepEqual(
      await Promise.all(history.items.map(async (row) => {
        assert.ok(!Object.hasOwn(row, "content"));
        return [row.versionId, await req(file + "/content?versionId=" + row.versionId)];
      })),
      [[current.versionId, "REV=2"], [original.versionId, "REV=1"]],
    );

    async function end(id) {
      for (let i = 0; i < 170; i++) {
        let j = await req(P + "/releases/" + id);
        if (j.status === "succeeded") return j;
        if (["cancelled", "failed"].includes(j.status))
          throw Error(JSON.stringify(j).slice(-2200));
        await sleep(400);
      }
      throw Error("release timeout " + id);
    }
    async function create(version, name, key, config) {
      return req(
        P + "/releases",
        "POST",
        {
          name,
          application,
          artifactId: artifacts[version].id,
          configVersionId: config.versionId,
          nodeIds: [node.id],
        },
        { "Idempotency-Key": stamp + key },
      );
    }

    const a = await create("1.0.0", "基础版本发布", "a", original);
    assert.equal((await create("1.0.0", "基础版本发布", "a", original)).id, a.id);
    await end(a.id);
    assert.ok(installed(nodeRoot, "1.0.0", "REV=1"), "pinned first revision");
    const b = await create("1.1.0", "应用版本升级", "b", current);
    await end(b.id);
    assert.ok(installed(nodeRoot, "1.1.0", "REV=2"), "second revision");
    const back = await req(
      P + "/releases/" + b.id + "/rollback",
      "POST",
      {},
      { "Idempotency-Key": stamp + "rb" },
    );
    await end(back.id);
    assert.ok(installed(nodeRoot, "1.0.0", "REV=1"), "restored first revision");
    console.log(
      "PASS heartbeat, idempotency, publish, verified files and rollback",
    );

    const records = await req(P + "/deploy/records?application=" + application);
    assert.deepEqual(
      records.items.map((row) => [row.id, row.status, row.configVersionId]),
      [
        [back.id, "succeeded", original.versionId],
        [b.id, "succeeded", current.versionId],
        [a.id, "succeeded", original.versionId],
      ],
    );
    console.log("PASS deployment records match installed configuration revisions");

    const upload = new FormData();
    const payload = "uploaded-" + stamp;
    upload.set("name", "check-file-" + stamp);
    upload.set("version", "0.1");
    upload.set(
      "file",
      new Blob([payload], { type: "text/plain" }),
      "verified.txt",
    );
    const artifact = await req(P + "/artifacts", "POST", upload);
    assert.equal(
      await req(P + "/artifacts/" + artifact.id + "/download"),
      payload,
    );

    const existingDefaults = await req("/system/integrations/upstream_defaults");
    const defaultItems = Array.isArray(existingDefaults?.config?.items)
      ? existingDefaults.config.items.filter((u) => u && u.alias !== "platform")
      : [];
    defaultItems.push({
      alias: "platform",
      name: "平台本机服务",
      baseUrl: base,
      timeoutMs: 10000,
      healthCheckPath: "/healthz",
      enabled: true,
    });
    await req("/system/integrations/upstream_defaults", "PUT", {
      enabled: true,
      config: { items: defaultItems },
    });

    const rule = await req(P + "/gateway/rules", "POST", {
      name: "check-health",
      service: "platform",
      method: "GET",
      path: "/healthz",
      queryKeys: [],
      perMinute: 60,
      enabled: true,
      default: true,
      revision: 0,
    });
    assert.equal((await req(P + "/gateway/invoke/" + rule.id)).ok, true);
    await req("/logout", "POST");
    console.log(
      "PASS configuration revisions, artifact download and registered gateway read",
    );
  } finally {
    if (agent && agent.exitCode === null) {
      agent.kill("SIGTERM");
      await new Promise((ok) => {
        const timer = setTimeout(ok, 3000);
        agent.once("exit", () => {
          clearTimeout(timer);
          ok();
        });
      });
    }
    fs.rmSync(tokenDir, { recursive: true, force: true });
  }
}
main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
