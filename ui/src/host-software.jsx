import React, { useCallback, useEffect, useRef, useState } from "react";
import { Package, RefreshCw } from "lucide-react";
import { api, Field, Modal } from "./shared";
import { hostSoftwareLink } from "./entry-path";
import { InstalledHostServices } from "./host-service-controls";
import { keyForRequest, useRead } from "./host-software-requests";
import { AgentTopology } from "./agent-topology";
import { HostEnrollment } from "./host-enrollment";
import "./host-software.css";

const elastic = "elasticsearch-tar";
const formats = { executable: "Linux 可执行程序", [elastic]: "Elasticsearch" };
const states = {
  queued: "排队中", running: "运行中", succeeded: "成功", failed: "失败", cancelled: "已取消",
  submitted: "待审批", approved: "已批准", rejected: "已驳回", paused: "等待下一批", review: "待验收", accepted: "已验收",
  registered: "已登记", offline: "离线", online: "在线",
};
const actions = {
  cancel: "取消", retry: "重试失败节点", rollback: "回退", approve: "批准",
  reject: "驳回", start: "执行下一批", check: "核对执行结果", accept: "确认验收",
};
const active = value => ["queued", "running"].includes(value);
const statusLabel = value => states[value] || value;
const pathFor = id => encodeURIComponent(id);
const digestPattern = /^[a-f0-9]{128}$/;
const versionPattern = /^\d{1,3}\.\d{1,3}\.\d{1,4}$/;
const installed = item => Boolean(formats[item.packageFormat]);
const softwareLabel = item => formats[item.packageFormat];
const formatTime = value => value ? new Date(value).toLocaleString("zh-CN") : "—";

function uploadArtifact(base, file, name, version, signal) {
  const body = new FormData();
  Object.entries({ name, version, file }).forEach(([key, value]) => body.append(key, value));
  return api(base + "/artifacts", { method: "POST", body, signal });
}

async function uploadArchive(base, file, sha512, signal) {
  const response = await fetch("/liveops/api/v1" + base + "/software-packages/" + sha512, {
    credentials: "same-origin", method: "PUT", headers: { "Content-Type": "application/gzip" }, body: file, signal,
  });
  const result = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(result.error || "官方压缩包上传失败 " + response.status);
  if (result.sha512 !== sha512 || result.size !== file.size) throw new Error("软件源返回的摘要或字节数与选定的软件包不一致。");
}

async function readElasticManifest(base, artifact, signal) {
  if (!artifact?.filename.endsWith(".json") || artifact.size > 16384) {
    throw new Error("请选择已上传的 Elasticsearch 小清单。");
  }
  const response = await fetch("/liveops/api/v1" + base + "/artifacts/" + pathFor(artifact.id) + "/download", {
    credentials: "same-origin", signal,
  });
  if (!response.ok) throw new Error("无法读取所选 Elasticsearch 清单。");
  const manifest = await response.json().catch(() => null);
  if (!manifest || Object.keys(manifest).length !== 3 || manifest.kind !== "elasticsearch" ||
      !versionPattern.test(manifest.version) || artifact.version !== manifest.version ||
      !digestPattern.test(manifest.sha512)) {
    throw new Error("Elasticsearch 清单须包含与制品一致的版本及有效的 SHA-512。");
  }
}

function Notice({ error, status }) {
  return error ? <p className="sys-admin-error" role="alert">{error}</p> :
    status ? <p className="sys-admin-status" role="status">{status}</p> : null;
}

function SoftwareSource({ base, format, artifacts, value, setValue, busy, transfer, onUploaded, formRef }) {
  const [source, setSource] = useState("existing");
  const [error, setError] = useState("");
  const [uploading, setUploading] = useState(false);
  const manifests = artifacts.filter(item => item.filename.endsWith(".json") && item.size <= 16384);
  const choices = format === elastic ? manifests : artifacts.filter(item => !manifests.includes(item));

  function changeSource(event) {
    setSource(event.target.value);
    setError("");
    setValue("");
  }

  async function upload() {
    const values = new FormData(formRef.current);
    const request = transfer.start();
    if (!request) return;
    setUploading(true);
    setError("");
    try {
      const file = values.get("artifactFile");
      const archive = values.get("archiveFile");
      const signaled = request.signal;
      const version = values.get("artifactVersion").trim();
      const name = values.get("artifactName")?.trim() || "Elasticsearch";
      let artifact;
      if (format === elastic) {
        const sha512 = values.get("sha512").trim().toLowerCase();
        if (!versionPattern.test(version) || !digestPattern.test(sha512)) throw new Error("填写官方版本号与 128 位 SHA-512 摘要。");
        if (archive?.size) {
          if (archive.size > 1024 ** 3 || !archive.name.endsWith(".tar.gz")) throw new Error("选择不超过 1 GiB 的官方 .tar.gz 压缩包。");
          await uploadArchive(base, archive, sha512, signaled);
        }
        const content = JSON.stringify({ kind: "elasticsearch", version, sha512 }) + "\n";
        const manifest = new File([content], "elasticsearch-" + version + ".json", { type: "application/json" });
        artifact = await uploadArtifact(base, manifest, name, version, signaled);
      } else {
        if (!name || !version || !file?.size || file.size > 128 * 1024 ** 2) throw new Error("填写制品名称和版本，并选择不超过 128 MiB 的可执行文件。");
        artifact = await uploadArtifact(base, file, name, version, signaled);
      }
      if (!signaled.aborted) {
        setValue(artifact.id);
        onUploaded(artifact);
        setSource("existing");
      }
    } catch (failure) {
      if (!request.signal.aborted) setError(failure.message);
    } finally {
      setUploading(false);
      transfer.finish(request);
    }
  }
  return <div className="host-software-source">
    <Field label="软件来源"><select value={source} disabled={busy} onChange={changeSource}>
      <option value="existing">选择已上传{format === elastic ? "清单" : "制品"}</option>
      <option value="upload">{format === elastic ? "生成并上传 Elasticsearch 清单" : "上传 Linux 可执行文件"}</option>
    </select></Field>
    {source === "existing" ? <Field label={format === elastic ? "软件清单版本" : "软件版本"}>
      <select value={value} onChange={event => setValue(event.target.value)} required>
        <option value="">请选择</option>
        {choices.map(a => <option key={a.id} value={a.id}>{a.name} / {a.version} · {a.filename}</option>)}
      </select>
    </Field> : <div className="host-software-upload">
      {format === elastic ? <>
        <div className="host-software-fields">
          <Field label="官方版本"><input name="artifactVersion" placeholder="例如 8.19.0" maxLength={13} /></Field>
          <Field label="官方 SHA-512"><input name="sha512" maxLength={128} spellCheck={false} /></Field>
        </div>
        <Field label="将官方压缩包存入此环境（可选）"><input name="archiveFile" type="file" accept=".tar.gz,application/gzip" /></Field>
        <p className="host-software-muted">清单只包含版本和 SHA-512。可使用本环境已缓存的压缩包或节点的只读软件目录，同摘要的软件包复用。</p>
      </> : <>
        <div className="host-software-fields">
          <Field label="制品名称"><input name="artifactName" maxLength={128} /></Field>
          <Field label="制品版本"><input name="artifactVersion" maxLength={64} /></Field>
        </div>
        <Field label="可执行文件"><input name="artifactFile" type="file" /></Field>
      </>}
      <button type="button" className="sys-admin-button" onClick={upload} disabled={busy}>
        {uploading ? "正在上传…" : format === elastic ? "生成并保存清单" : "上传软件"}
      </button>
    </div>}
    <Notice error={error} />
  </div>;
}

function ConfigChoice({ base, configs, value, setValue, revision }) {
  const [config, setConfig] = useState("");
  const versions = useRead(config ? base + "/configs/" + pathFor(config) + "/versions" : null, revision);
  return <div className="host-software-fields">
    <Field label="配置"><select value={config} required onChange={event => {
      setConfig(event.target.value);
      setValue(configs.find(item => item.id === event.target.value)?.versionId || "");
    }}>
      <option value="">请选择</option>
      {configs.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
    </select></Field>
    <Field label="配置版本"><select value={value} onChange={event => setValue(event.target.value)} required>
      <option value="">请选择</option>
      {(versions?.data?.items ?? configs.filter(item => item.id === config)).map(item =>
        <option key={item.versionId} value={item.versionId}>v{item.version}</option>)}
    </select></Field>
    <Notice error={versions?.error} />
  </div>;
}

function InstallForm({ base, target, catalog, transfer, busy, saved }) {
  const [format, setFormat] = useState("executable");
  const [artifact, setArtifact] = useState("");
  const [extraArtifacts, setExtraArtifacts] = useState([]);
  const [version, setVersion] = useState("");
  const [nodes, setNodes] = useState([]);
  const [error, setError] = useState("");
  const submitKey = useRef(null);
  const formRef = useRef(null);
  const protectedTarget = target.protected || target.slug === "production";
  const relevantNodes = catalog.nodes.items.filter(node => node.environment === target.slug && !node.disabledAt);
  const configs = catalog.configs.items.filter(item => item.environment === target.slug);
  const artifacts = [...extraArtifacts, ...catalog.artifacts.items.filter(item => !extraArtifacts.some(extra => extra.id === item.id))];

  async function submit(event) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    const request = transfer.start();
    if (!request) return;
    setError("");
    try {
      if (!artifact || !version || !nodes.length || nodes.length > 100) throw new Error("请选择软件、配置版本和 1 至 100 台主机。");
      if (!nodes.every(id => relevantNodes.some(node => node.id === id))) throw new Error("所选节点已变更，请刷新并重新选择。");
      if (format === elastic) await readElasticManifest(base, artifacts.find(item => item.id === artifact), request.signal);
      const body = { packageFormat: format, name: form.get("releaseName").trim(), application: form.get("application"),
        environment: target.slug, artifactId: artifact, configVersionId: version, nodeIds: nodes.slice().sort() };
      if (protectedTarget) {
        body.rationale = form.get("rationale").trim();
        body.acceptance = form.get("acceptance").trim();
        body.batches = [body.nodeIds];
        delete body.nodeIds;
      }
      const fingerprint = JSON.stringify(body);
      if (submitKey.current?.fingerprint !== fingerprint) submitKey.current = { fingerprint, key: keyForRequest() };
      const result = await api(base + (protectedTarget ? "/changes" : "/releases"), {
        method: "POST", body, signal: request.signal, headers: { "Idempotency-Key": submitKey.current.key },
      });
      if (!request.signal.aborted) saved(result, protectedTarget);
    } catch (failure) {
      if (!request.signal.aborted) setError(failure.message);
    } finally {
      transfer.finish(request);
    }
  }

  function toggle(id) {
    setNodes(values => values.includes(id) ? values.filter(value => value !== id) : [...values, id]);
  }

  return <form id="host-software-form" ref={formRef} className="host-software-form" onSubmit={submit}>
    <fieldset disabled={busy} className="host-software-fieldset">
      <div className="host-software-fields">
        <Field label="安装任务名称"><input name="releaseName" maxLength={100} required /></Field>
        <Field label="应用"><select name="application" required><option value="">请选择</option>
          {catalog.settings.applications.filter(item => !item.archived).map(item => <option key={item.slug} value={item.slug}>{item.name} · {item.slug}</option>)}
        </select></Field>
        <Field label="软件类型"><select value={format} onChange={event => { setFormat(event.target.value); setArtifact(""); }}>
          {Object.entries(formats).map(([key, title]) => <option key={key} value={key}>{title}</option>)}
        </select></Field>
      </div>
      <SoftwareSource key={format} base={base} format={format} artifacts={artifacts} value={artifact} setValue={setArtifact}
        busy={busy} transfer={transfer} formRef={formRef} onUploaded={item => setExtraArtifacts(items => [item, ...items])} />
      <ConfigChoice base={base} configs={configs} value={version} setValue={setVersion} revision={catalog.revision} />
      <fieldset className="host-software-node-picker">
        <legend>已有主机（已选 {nodes.length}）</legend>
        {!relevantNodes.length ? <p className="host-software-muted">此目标环境中没有可用的已登记主机。</p> :
          relevantNodes.map(node => <label key={node.id}>
            <input type="checkbox" checked={nodes.includes(node.id)} disabled={nodes.length >= 100 && !nodes.includes(node.id)} onChange={() => toggle(node.id)} />
            <strong>{node.name}</strong><span>{node.address || "—"}</span><span>{statusLabel(node.status)}</span>
          </label>)}
      </fieldset>
      {protectedTarget ? <div className="host-software-fields">
        <Field label="变更理由"><textarea name="rationale" rows={2} maxLength={500} required /></Field>
        <Field label="验收标准"><textarea name="acceptance" rows={2} maxLength={500} required /></Field>
      </div> : null}
      <Notice error={error} />
      <button type="submit" className="sys-admin-button is-primary" disabled={busy || !artifact || !nodes.length || !version}>
        {busy ? "处理中…" : protectedTarget ? "提交审批" : "提交安装"}
      </button>
    </fieldset>
  </form>;
}

function State({ value }) {
  return <span className={"host-software-state state-" + value}>{statusLabel(value)}</span>;
}

function ReleaseDetail({ release, canWrite, protectedTarget, act }) {
  const [node, setNode] = useState("");
  return <>
    <p className="host-software-muted">版本 {release.artifactVersion} · 应用 {release.application} · {formatTime(release.createdAt)}</p>
    <div className="host-software-scroll"><table className="sys-admin-table">
      <thead><tr><th>主机</th><th>状态</th><th>进度</th><th>最新结果</th></tr></thead>
      <tbody>{release.nodes.map(item => <tr key={item.id}><td>{item.nodeName}</td>
        <td><State value={item.status} /></td><td>{item.progress}%</td>
        <td>{item.resultUncertain ? "结果待确认。 " : ""}{item.message || "—"}</td></tr>)}</tbody>
    </table></div>
    <div className="host-software-detail-control">
      <Field label="日志主机"><select value={node} onChange={event => setNode(event.target.value)}>
        <option value="">全部主机</option>{release.nodes.map(item => <option value={item.nodeId} key={item.id}>{item.nodeName}</option>)}
      </select></Field>
      {canWrite && active(release.status) && !release.cancelRequested ? <button className="sys-admin-button" onClick={() => act("cancel")}>取消安装</button> : null}
      {canWrite && !protectedTarget && !active(release.status) && ["failed", "cancelled"].includes(release.status) ?
        <button className="sys-admin-button" onClick={() => act("retry")}>重试失败节点</button> : null}
      {canWrite && !protectedTarget && !active(release.status) && release.nodes.some(item => item.status === "succeeded") ?
        <button className="sys-admin-button" onClick={() => act("rollback")}>回退</button> : null}
    </div>
    <ol className="host-software-logs">{release.events.filter(item => !node || item.nodeId === node).map(item =>
      <li key={item.seq}><time>{formatTime(item.createdAt)}</time>
        <strong>{release.nodes.find(row => row.nodeId === item.nodeId)?.nodeName || "发布"}</strong>
        <span>{item.message || statusLabel(item.status)}</span></li>)}</ol>
  </>;
}

function ChangeDetail({ plan, canWrite, admin, userId, act, openRelease }) {
  const differentActor = userId && plan.requester !== userId;
  const allowed = [];
  if (admin && differentActor && plan.state === "submitted") allowed.push("approve", "reject");
  if (canWrite && ["approved", "paused"].includes(plan.state)) allowed.push("start");
  if (canWrite && ["submitted", "approved", "paused"].includes(plan.state)) allowed.push("cancel");
  if (canWrite && plan.state === "running" && plan.activeStatus && !active(plan.activeStatus)) allowed.push("check");
  if (admin && differentActor && plan.state === "review") allowed.push("accept");
  return <>
    <p className="host-software-muted">申请人 {plan.requesterName} · 修订 {plan.revision}</p>
    <dl className="host-software-evidence"><div><dt>变更理由</dt><dd>{plan.spec.rationale}</dd></div>
      <div><dt>验收标准</dt><dd>{plan.spec.acceptance}</dd></div></dl>
    <div className="host-software-detail-control">
      {plan.activeRelease ? <button className="sys-admin-button" onClick={() => openRelease(plan.activeRelease)}>查看本批逐主机日志</button> : null}
      {allowed.map(action => <button key={action} className="sys-admin-button" onClick={() => act(action)}>{actions[action]}</button>)}
    </div>
  </>;
}

function Confirmation({ action, change, close, run, busy, error, target }) {
  const key = useRef(null);
  return <Modal title={actions[action]} className="sys-admin-modal" close={() => { if (!busy) close(); }}>
    <form className="sys-admin-form" onSubmit={event => {
      event.preventDefault();
      const reason = new FormData(event.currentTarget).get("reason")?.trim() || "";
      if (key.current?.reason !== reason) key.current = { reason, value: keyForRequest() };
      run(reason, key.current.value);
    }}>
      <p>目标环境 {target.name} · {target.slug}</p>
      {change ? <Field label="操作说明"><textarea name="reason" rows={3} maxLength={500} required /></Field> : null}
      <Notice error={error} />
      <footer><button type="button" className="sys-admin-button" onClick={close} disabled={busy}>返回</button>
        <button className="sys-admin-button is-primary" disabled={busy}>确认{actions[action]}</button></footer>
    </form>
  </Modal>;
}

function EnvironmentSoftware({ membership, user, switching, enrollment, cmdbAsset, navigate }) {
  const base = "/environments/" + pathFor(membership.id);
  const [revision, refresh] = useState(0);
  const refreshSoftware = useCallback(() => refresh(value => value + 1), []);
  const [targetSlug, setTarget] = useState("");
  const [topologyOpen, setTopologyOpen] = useState(false);
  const [notice, setNotice] = useState("");
  const [focus, setFocus] = useState(null);
  const [confirmation, setConfirmation] = useState("");
  const [actionError, setActionError] = useState("");
  const [busy, setBusy] = useState(false);
  const operation = useRef(null);
  const settings = useRead(base + "/settings", revision);
  const nodes = useRead(base + "/nodes", revision);
  const configs = useRead(base + "/configs", revision);
  const artifacts = useRead(base + "/artifacts", revision);
  const releases = useRead(base + "/releases", revision, 5000);
  const changes = useRead(base + "/changes", revision, 5000);
  const detail = useRead(focus ? base + "/" + focus.kind + "/" + pathFor(focus.id) : null, revision, 3500);
  useEffect(() => () => {
    if (operation.current) { operation.current.abort(); switching(false); }
  }, [switching]);
  const target = settings?.data?.environments.find(item => item.slug === targetSlug);
  const canWrite = ["operator", "admin"].includes(membership.role);
  const canEnroll = membership.role === "admin";
  const transfer = {
    start() {
      if (operation.current) return null;
      const controller = new AbortController();
      operation.current = controller;
      setBusy(true);
      switching(true);
      return controller;
    },
    finish(controller) {
      if (operation.current !== controller) return;
      operation.current = null;
      if (controller.signal.aborted) return;
      setBusy(false);
      switching(false);
    },
  };

  function choose(slug) {
    setTarget(slug);
    setTopologyOpen(false);
    setFocus(null);
    setNotice("");
    setConfirmation("");
    setActionError("");
  }

  function saved(result, change) {
    setFocus({ kind: change ? "changes" : "releases", id: result.id });
    setNotice(change ? "变更单已提交，等待独立审批。" : "安装已提交，可查看逐主机日志。");
    refresh(value => value + 1);
  }

  async function act(reason, key) {
    const request = transfer.start();
    if (!request) return;
    setActionError("");
    try {
      const change = focus.kind === "changes";
      const url = base + "/" + focus.kind + "/" + pathFor(focus.id);
      const plan = detail.data?.plan || detail.data;
      const result = await api(url + "/" + (change ? "actions" : confirmation), {
        method: "POST", signal: request.signal, headers: { "Idempotency-Key": key },
        body: change ? { action: confirmation, reason, revision: plan.revision } : undefined,
      });
      if (request.signal.aborted) return;
      if (!change) setFocus({ kind: "releases", id: result.id });
      setConfirmation("");
      setNotice(actions[confirmation] + "已提交。");
      refresh(value => value + 1);
    } catch (failure) {
      if (!request.signal.aborted) setActionError(failure.message);
    } finally {
      transfer.finish(request);
    }
  }

  const catalog = [settings, nodes, configs, artifacts];
  const catalogError = catalog.find(item => item?.error)?.error;
  const available = catalog.every(item => item?.data);
  const records = (releases?.data || []).filter(item => item.environment === targetSlug && installed(item));
  const plans = (changes?.data || []).filter(item => item.spec.environment === targetSlug && installed(item.spec));
  const record = focus?.kind === "changes" ? (detail?.data?.plan || detail?.data) : detail?.data;
  const protectedTarget = target?.protected || target?.slug === "production";
  return <>
    <div className="sys-admin-panel host-software-environment">
      {settings?.data ? <Field label="目标环境"><select value={targetSlug} disabled={busy} onChange={event => choose(event.target.value)}>
        <option value="">请选择目标环境</option>
        {settings.data.environments.map(item => <option key={item.slug} value={item.slug}>{item.name} · {item.slug}{item.protected ? "（需审批）" : ""}</option>)}
      </select></Field> : null}
      <button className="sys-admin-button" disabled={busy} onClick={refreshSoftware}><RefreshCw size={15} aria-hidden="true" />刷新</button>
      {canEnroll && !enrollment ? <button type="button" className="sys-admin-button"
        onClick={() => navigate(hostSoftwareLink(membership.id, true))}>接入已有主机</button> : null}
      {canEnroll && target && nodes?.data ? <button type="button" className="sys-admin-button" disabled={busy}
        onClick={() => setTopologyOpen(true)}>设置 Agent 归属</button> : null}
    </div>
    {canEnroll && topologyOpen && target && nodes?.data ? <AgentTopology key={target.slug} base={base} environmentId={membership.id}
      target={target} nodes={nodes.data.items} transfer={transfer} busy={busy} close={() => setTopologyOpen(false)} /> : null}
    {enrollment ? <section className="sys-admin-panel host-software-panel" aria-labelledby="host-enrollment-title">
      <div className="host-enrollment-heading">
        <h2 id="host-enrollment-title">接入已有主机</h2>
        <button type="button" className="sys-admin-button" onClick={() => navigate(hostSoftwareLink(membership.id))}>关闭接入</button>
      </div>
      {canEnroll ? target
        ? <HostEnrollment key={JSON.stringify([target.slug, cmdbAsset])} path={base + "/node-enrollments"}
          target={target} cmdbAsset={cmdbAsset} environmentID={membership.id} onOnline={refreshSoftware} />
        : <p className="host-software-muted">请先选择上方的目标环境。</p>
        : <p className="host-software-muted" role="status">接入已有主机需要所属环境的管理员权限。</p>}
    </section> : null}
    <Notice error={catalogError} status={!available && !catalogError ? "正在读取环境目录…" : notice} />
    {target && available ? <>
      <InstalledHostServices key={target.slug} base={base} target={target} revision={revision}
        admin={membership.role === "admin"} transfer={transfer} busy={busy} />
      {canWrite ? <section className="sys-admin-panel host-software-panel">
        <h2><Package size={18} aria-hidden="true" />安装软件</h2>
        {protectedTarget ? <p className="host-software-muted">此目标环境的安装须经其他环境管理员审批。</p> : null}
        <InstallForm key={target.slug} base={base} target={target} transfer={transfer} busy={busy}
          catalog={{ revision, settings: settings.data, nodes: nodes.data, configs: configs.data, artifacts: artifacts.data }} saved={saved} />
      </section> : <p className="host-software-muted">当前账号可查看安装记录和主机日志。</p>}
      <section className="sys-admin-panel host-software-panel">
        <h2>安装记录</h2>
        <Notice error={releases?.error || changes?.error} />
        <div className="host-software-scroll"><table className="sys-admin-table">
          <thead><tr><th>名称</th><th>软件</th><th>主机数</th><th>状态</th><th>创建时间</th></tr></thead>
          <tbody>{records.map(row => <tr key={row.id}>
            <td><button className="sys-admin-link" onClick={() => setFocus({ kind: "releases", id: row.id })}>{row.name}</button></td>
            <td>{softwareLabel(row)} · {row.artifactVersion}</td><td>{row.nodeCount}</td><td><State value={row.status} /></td><td>{formatTime(row.createdAt)}</td>
          </tr>)}
          {!records.length && releases?.data ? <tr><td colSpan={5}>此环境暂无安装记录。</td></tr> : null}</tbody>
        </table></div>
        {protectedTarget ? <>
          <h3>变更审批</h3>
          <div className="host-software-scroll"><table className="sys-admin-table">
            <thead><tr><th>变更名称</th><th>软件</th><th>状态</th><th>创建时间</th></tr></thead>
            <tbody>{plans.map(row => <tr key={row.id}>
              <td><button className="sys-admin-link" onClick={() => setFocus({ kind: "changes", id: row.id })}>{row.spec.name}</button></td>
              <td>{softwareLabel(row.spec)}</td><td><State value={row.state} /></td><td>{formatTime(row.createdAt)}</td>
            </tr>)}
            {!plans.length && changes?.data ? <tr><td colSpan={4}>此环境暂无主机软件变更。</td></tr> : null}</tbody>
          </table></div>
        </> : null}
      </section>
      {focus ? <section className="sys-admin-panel host-software-panel">
        <h2>{record?.name || record?.spec?.name || "执行详情"} {record ? <State value={record.status || record.state} /> : null}</h2>
        <Notice error={detail?.error} status={!detail ? "正在读取详情…" : ""} />
        {record && focus.kind === "releases" ? <ReleaseDetail key={record.id} release={record} canWrite={canWrite}
          protectedTarget={protectedTarget} act={setConfirmation} /> : null}
        {record && focus.kind === "changes" ? <ChangeDetail plan={record} canWrite={canWrite} admin={membership.role === "admin"}
          userId={user.id} act={setConfirmation} openRelease={id => setFocus({ kind: "releases", id })} /> : null}
      </section> : null}
      {confirmation && record ? <Confirmation action={confirmation} change={focus.kind === "changes"} busy={busy} error={actionError}
        target={target} close={() => { setConfirmation(""); setActionError(""); }} run={act} /> : null}
    </> : null}
  </>;
}

export function HostSoftware({ route, navigate, user }) {
  const catalog = useRead("/environments", 0, route.enrollment ? 5000 : 0);
  const [busy, setBusy] = useState(false);
  const joined = catalog?.data || [];
  const current = route.environment === null ? joined.find(item => item.selected) : joined.find(item => item.id === route.environment);
  return <div className="host-software">
    <div className="sys-admin-panel host-software-environment">
      <Field label="所属环境"><select value={current?.id || ""} disabled={busy || !catalog?.data} onChange={event => {
        navigate(hostSoftwareLink(event.target.value, route.enrollment));
      }}>
        <option value="">请选择环境</option>
        {joined.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
      </select></Field>
    </div>
    <Notice error={catalog?.error} status={!catalog ? "正在读取可访问环境…" :
      !current && route.environment !== null ? "此环境不存在或您没有访问权限。" : ""} />
    {current ? <EnvironmentSoftware key={current.id} membership={current} user={user} switching={setBusy}
      enrollment={route.enrollment} cmdbAsset={route.cmdbAsset} navigate={navigate} /> : null}
  </div>;
}
