import React, { useEffect, useState } from "react";
import { Plus, RefreshCw, ShieldCheck } from "lucide-react";
import { api, Field, Modal } from "./shared";

async function obsRequest(path, { environment, body, signal } = {}) {
  const headers = { "Content-Type": "application/json" };
  if (environment) headers["X-LiveOps-Environment"] = environment;
  const response = await fetch(path, {
    method: "POST",
    credentials: "same-origin",
    headers,
    body: JSON.stringify(body ?? {}),
    signal,
  });
  const text = await response.text();
  let data = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    throw new Error("服务响应格式异常");
  }
  if (!response.ok) {
    throw new Error(data?.msg || data?.message || data?.error || "请求失败（HTTP " + response.status + "）");
  }
  if (data && data.code != null && String(data.code) !== "200" && String(data.code) !== "0000") {
    throw new Error(data.msg || data.message || "操作失败");
  }
  return data;
}

function OBSRepositoryModal({ item, environment, close, saved }) {
  const isEdit = Boolean(item?.id);
  const [sigVer, setSigVer] = useState(item?.signatureVersion || "v4");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function submit(event) {
    event.preventDefault();
    const values = new FormData(event.currentTarget);
    const body = {
      name: values.get("name").trim(),
      host: values.get("host").trim(),
      signatureVersion: sigVer,
      region: values.get("region").trim(),
      cachePath: values.get("cachePath").trim() || "/srv/salt/image/",
      accessKeyId: values.get("accessKeyId").trim(),
      secretAccesskey: values.get("secretAccesskey").trim(),
    };
    if (isEdit) body.id = item.id;

    setBusy(true);
    setError("");
    try {
      await obsRequest("/liveops/foundation/api/obsconfig/" + (isEdit ? "update" : "save"), {
        environment,
        body,
      });
      saved();
    } catch (failure) {
      setError(failure.message);
      setBusy(false);
    }
  }

  return <Modal className="sys-admin-modal" title={isEdit ? "编辑对象存储仓库 · " + item.name : "新建对象存储仓库（MinIO / OBS）"} close={() => { if (!busy) close(); }}>
    <form className="sys-admin-form" onSubmit={submit}>
      <Field label="仓库名称"><input name="name" defaultValue={item?.name || ""} maxLength={64} required autoFocus /></Field>
      <Field label="协议签名版本">
        <select value={sigVer} onChange={e => setSigVer(e.target.value)}>
          <option value="v4">AWS SigV4（推荐：自建 MinIO / 现代 S3，支持局域网私有 IP HTTP）</option>
          <option value="v2">OBS SigV2（兼容老华为云 OBS，要求 HTTPS）</option>
          <option value="">跟随实例全局环境变量（LIVEOPS_OBS_SIGNATURE）</option>
        </select>
      </Field>
      <Field label="端点地址（Endpoint）">
        <input name="host" defaultValue={item?.host || ""} placeholder={sigVer === "v4" ? "http://192.168.x.x:9000 或 https://minio.local" : "https://obs.cn-north-4.myhuaweicloud.com"} maxLength={512} required />
      </Field>
      <Field label="区域（Region，可选）">
        <input name="region" defaultValue={item?.region || (sigVer === "v4" ? "us-east-1" : "")} placeholder="例如 us-east-1 或 cn-north-4" maxLength={64} />
      </Field>
      <Field label="本地缓存目录">
        <input name="cachePath" defaultValue={item?.cachePath || "/srv/salt/image/"} maxLength={512} />
      </Field>
      <Field label="Access Key ID">
        <input name="accessKeyId" type="password" autoComplete="new-password" placeholder={isEdit ? "留空保持原凭据不变" : "请输入 AK"} required={!isEdit} maxLength={512} />
      </Field>
      <Field label="Secret Access Key">
        <input name="secretAccesskey" type="password" autoComplete="new-password" placeholder={isEdit ? "留空保持原凭据不变" : "请输入 SK"} required={!isEdit} maxLength={512} />
      </Field>
      {error ? <p role="alert" className="sys-admin-error">{error}</p> : null}
      <footer>
        <button type="button" className="sys-admin-button" disabled={busy} onClick={close}>取消</button>
        <button className="sys-admin-button is-primary" disabled={busy}>保存仓库</button>
      </footer>
    </form>
  </Modal>;
}

export function SystemIntegrationsWorkbench() {
  const [environments, setEnvironments] = useState([]);
  const [selectedEnv, setSelectedEnv] = useState("");
  const [status, setStatus] = useState({ loading: true, data: null, error: "" });
  const [repos, setRepos] = useState({ loading: false, items: [], error: "" });
  const [editingRepo, setEditingRepo] = useState(null);
  const [refreshTick, setRefreshTick] = useState(0);
  const [feedback, setFeedback] = useState({ message: "", error: "" });

  useEffect(() => {
    const controller = new AbortController();
    api("/environments", { signal: controller.signal })
      .then(list => {
        const envs = Array.isArray(list) ? list : [];
        setEnvironments(envs);
        const preferred = envs.find(e => e.selected) || envs[0];
        if (preferred) setSelectedEnv(preferred.id);
      })
      .catch(() => {});
    return () => controller.abort();
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    setStatus(prev => ({ ...prev, loading: true, error: "" }));
    api("/system/integrations/status", { signal: controller.signal })
      .then(data => setStatus({ loading: false, data, error: "" }))
      .catch(err => {
        if (err.name !== "AbortError") setStatus({ loading: false, data: null, error: err.message });
      });
    return () => controller.abort();
  }, [refreshTick]);

  useEffect(() => {
    if (!selectedEnv) return;
    const controller = new AbortController();
    setRepos(prev => ({ ...prev, loading: true, error: "" }));
    obsRequest("/liveops/foundation/api/obsconfig/query", {
      environment: selectedEnv,
      body: { pageNum: 1, pageSize: 50 },
      signal: controller.signal,
    })
      .then(res => {
        const list = Array.isArray(res?.data?.list) ? res.data.list : Array.isArray(res?.data) ? res.data : [];
        setRepos({ loading: false, items: list, error: "" });
      })
      .catch(err => {
        if (err.name !== "AbortError") setRepos({ loading: false, items: [], error: err.message });
      });
    return () => controller.abort();
  }, [selectedEnv, refreshTick]);

  async function deleteRepo(item) {
    setFeedback({ message: "", error: "" });
    try {
      await obsRequest("/liveops/foundation/api/obsconfig/delete", {
        environment: selectedEnv,
        body: { id: item.id },
      });
      setFeedback({ message: "已删除对象存储仓库「" + item.name + "」", error: "" });
      setRefreshTick(n => n + 1);
    } catch (err) {
      setFeedback({ message: "", error: err.message });
    }
  }

  const info = status.data;

  return <section className="sys-admin-panel">
    <div className="sys-admin-toolbar">
      {environments.length > 0 ? <label className="sys-admin-env-select">
        <span>当前环境</span>
        <select value={selectedEnv} onChange={e => setSelectedEnv(e.target.value)} aria-label="切换目标环境">
          {environments.map(env => <option key={env.id} value={env.id}>{env.name}（{env.id}）</option>)}
        </select>
      </label> : null}
      <button type="button" className="sys-admin-button" onClick={() => setRefreshTick(n => n + 1)}>
        <RefreshCw size={15} aria-hidden="true" />刷新状态
      </button>
      {selectedEnv ? <button type="button" className="sys-admin-button is-primary" onClick={() => setEditingRepo({})}>
        <Plus size={15} aria-hidden="true" />新建 MinIO / OBS 仓库
      </button> : null}
    </div>

    {status.error ? <p role="alert" className="sys-admin-error">{status.error}</p> : null}
    {feedback.error ? <p role="alert" className="sys-admin-error">{feedback.error}</p> : null}
    {feedback.message ? <p role="status" className="sys-admin-registry-note">{feedback.message}</p> : null}

    {info ? <div className="sys-admin-registry-note" style={{ marginBottom: 16 }}>
      <div style={{ display: "flex", alignItems: "center", gap: 6, marginBottom: 6 }}>
        <ShieldCheck size={16} aria-hidden="true" />
        <strong>运行模式与 C 类安全基线（Schema v{info.schemaVersion}）</strong>
      </div>
      <div>
        CSB 开关：<strong>{info.csb?.disabled ? "已禁用（去 CSB 模式）" : "按需开启"}</strong> ·
        出站 SSRF 防护：<strong>{info.outboundSecurity?.strictMode ? "严格白名单模式" : "默认局域网兼容 + 阻断云元数据"}</strong>（已接入 {Array.isArray(info.outboundSecurity?.guardWired) ? info.outboundSecurity.guardWired.join(" / ") : ""}）·
        操作日志加密：<strong>{info.securityPosture?.operationLogAESGCMEnabled ? "脱敏 + AES-GCM 静态加密" : "已开启脱敏"}</strong> ·
        Salt 跨主控复制上限：<strong>{Math.round((info.securityPosture?.saltRemoteCopyMaxBytes || 0) / (1024 * 1024))} MiB</strong>
      </div>
    </div> : null}

    <h2 style={{ fontSize: 16, margin: "12px 0 8px" }}>对象存储仓库（支持同实例混用自建 MinIO SigV4 与历史 OBS SigV2）</h2>
    {repos.error ? <p role="alert" className="sys-admin-error">{repos.error}</p> : null}
    <div className="sys-admin-table-wrap" style={{ marginBottom: 20 }}>
      <table className="sys-admin-table">
        <thead>
          <tr>
            <th>仓库名称</th>
            <th>地址与签名版本</th>
            <th className="sys-admin-wide-cell">区域 / 缓存路径</th>
            <th>操作</th>
          </tr>
        </thead>
        <tbody>
          {repos.loading ? <tr><td colSpan={4} className="sys-admin-empty">正在读取对象存储仓库…</td></tr> :
            repos.items.length === 0 ? <tr><td colSpan={4} className="sys-admin-empty">当前环境尚未登记单仓库对象存储，点击「新建 MinIO / OBS 仓库」即可配置（或沿用全局环境变量）。</td></tr> :
              repos.items.map(item => <tr key={item.id}>
                <td><strong>{item.name}</strong></td>
                <td>
                  <div>{item.host}</div>
                  <div className="sys-admin-compact-detail">签名：{item.signatureVersion || "跟随全局"} · 区域：{item.region || "默认"}</div>
                </td>
                <td className="sys-admin-wide-cell">{item.region || "默认"} · {item.cachePath || "/srv/salt/image/"}</td>
                <td className="sys-admin-actions">
                  <button type="button" className="sys-admin-link" onClick={() => setEditingRepo(item)}>编辑</button>
                  <button type="button" className="sys-admin-link" onClick={() => deleteRepo(item)}>删除</button>
                </td>
              </tr>)}
        </tbody>
      </table>
    </div>

    <h2 style={{ fontSize: 16, margin: "12px 0 8px" }}>自建平替与可选第三方集成状态（Gaia / HWC / XAC / IaC / CSB 均按需可选）</h2>
    <div className="sys-admin-table-wrap">
      <table className="sys-admin-table">
        <thead>
          <tr>
            <th>提供方</th>
            <th>分类与状态</th>
            <th className="sys-admin-wide-cell">说明与平替方案</th>
          </tr>
        </thead>
        <tbody>
          {status.loading ? <tr><td colSpan={3} className="sys-admin-empty">正在读取外部集成诊断…</td></tr> :
            (info?.externalProviders || []).map(p => <tr key={p.key}>
              <td>
                <strong>{p.name}</strong>
                <div className="sys-admin-compact-detail">{p.note}</div>
              </td>
              <td>{p.category} · <strong>{p.configured ? "已配置" : p.mode === "disabled" ? "已禁用" : p.mode === "self-hosted-ready" ? "自建就绪" : "暂不启用（可选）"}</strong></td>
              <td className="sys-admin-wide-cell">{p.note}</td>
            </tr>)}
        </tbody>
      </table>
    </div>

    {editingRepo ? <OBSRepositoryModal
      item={editingRepo}
      environment={selectedEnv}
      close={() => setEditingRepo(null)}
      saved={() => {
        setEditingRepo(null);
        setFeedback({ message: "对象存储仓库已保存。", error: "" });
        setRefreshTick(n => n + 1);
      }}
    /> : null}
  </section>;
}
