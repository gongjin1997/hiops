const fs = require("node:fs"),
  path = require("node:path"),
  assert = require("node:assert/strict");
const base = process.env.LIVEOPS_TEST_URL,
  password = process.env.LIVEOPS_ADMIN_PASSWORD,
  P = "/environments/demo",
  stamp = Date.now().toString(),
  sleep = (ms) => new Promise((r) => setTimeout(r, ms));
let cookie = "";
async function req(p, method = "GET", body, headers = {}) {
  const hdr = { ...headers, ...(cookie ? { Cookie: cookie } : {}) };
  const multipart = body instanceof FormData;
  if (body && !multipart) hdr["Content-Type"] = "application/json";
  const r = await fetch(base + "/liveops/api/v1" + p, {
    method,
    headers: hdr,
    body: multipart ? body : body ? JSON.stringify(body) : undefined,
  });
  if (r.headers.get("set-cookie"))
    cookie = r.headers.get("set-cookie").split(";")[0];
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
const all = (v) => (Array.isArray(v) ? v : v.items);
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
async function create(version, name, key) {
  return req(
    P + "/releases",
    "POST",
    {
      name,
      application: "rc-" + stamp,
      environment: "staging",
      artifactId: "hello-" + version,
      configVersionId: "cfg-staging-1",
      nodeIds: ["demo-local"],
    },
    { "Idempotency-Key": stamp + key },
  );
}
function allFiles(d) {
  return fs.readdirSync(d, { withFileTypes: true }).flatMap((e) => {
    const file = path.join(d, e.name);
    return e.isDirectory() ? allFiles(file) : [file];
  });
}
function installed(v) {
  for (const cur of allFiles(
    path.join(process.env.LIVEOPS_STATE_DIR || ".local", "node"),
  ).filter(
    (f) => path.basename(f) === "current" && f.includes("rc-" + stamp),
  )) {
    const dir = fs.realpathSync(cur);
    if (
      fs
        .readFileSync(path.join(dir, "payload"), "utf8")
        .includes("release example " + v) &&
      fs.readFileSync(path.join(dir, "config"), "utf8").includes("logLevel")
    )
      return true;
  }
  return false;
}
async function main() {
  if (!base || !password) throw new Error("Set LIVEOPS_TEST_URL and LIVEOPS_ADMIN_PASSWORD for the acceptance instance");
  await req("/login", "POST", { username: "admin", password });
  let live = false;
  for (let i = 0; i < 60; i++) {
    const nodes = all(await req(P + "/nodes"));
    if (nodes.some((x) => x.id === "demo-local" && x.status === "online")) {
      live = true;
      break;
    }
    await sleep(350);
  }
  assert.ok(live, "node heartbeat");
  const a = await create("1.0.0", "基础版本发布", "a");
  assert.equal((await create("1.0.0", "基础版本发布", "a")).id, a.id);
  await end(a.id);
  const b = await create("1.1.0", "应用版本升级", "b");
  await end(b.id);
  assert.ok(installed("1.1.0"), "version bytes 1.1.0");
  const back = await req(
    P + "/releases/" + b.id + "/rollback",
    "POST",
    {},
    { "Idempotency-Key": stamp + "rb" },
  );
  await end(back.id);
  assert.ok(installed("1.0.0"), "restored bytes 1.0.0");
  console.log(
    "PASS heartbeat, idempotency, publish, verified files and rollback",
  );

  const config = await req(P + "/configs", "POST", {name:"check-" + stamp, environment:"staging", content:"REV=1"});
  const revision = await req(P + "/configs/" + config.id, "PUT", {expectedVersion:1, content:"REV=2"});
  assert.equal(revision.version, 2);
  const history = await req(P + "/configs/" + config.id + "/versions");
  assert.deepEqual(all(history).map(row => row.content), ["REV=2", "REV=1"]);

  const upload = new FormData();
  const payload = "uploaded-" + stamp;
  upload.set("name", "check-file-" + stamp);
  upload.set("version", "0.1");
  upload.set("file", new Blob([payload], {type:"text/plain"}), "verified.txt");
  const artifact = await req(P + "/artifacts", "POST", upload);
  assert.equal(await req(P + "/artifacts/" + artifact.id + "/download"), payload);
  assert.equal((await req(P + "/gateway/invoke/demo-health")).ok, true);
  await req("/logout", "POST");
  console.log("PASS configuration revisions, artifact download and registered gateway read");
}
main().catch(error => {
  console.error(error);
  process.exitCode = 1;
});
