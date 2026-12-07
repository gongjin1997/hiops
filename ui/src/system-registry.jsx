import React, { useState } from "react";
import { api, Field, Modal } from "./shared";

const modes = {
  anonymous: "匿名",
  basic: "Basic 用户名和密码",
  bearer: "Bearer 访问令牌",
  swr: "SWR 访问密钥",
};

const credentialFields = {
  anonymous: [],
  basic: [{ name: "username", label: "仓库用户名" }, { name: "password", label: "仓库密码" }],
  bearer: [{ name: "token", label: "访问令牌" }],
  swr: [{ name: "regionalProject", label: "SWR 区域项目" }, { name: "accessKey", label: "访问密钥 AK" }, { name: "secretKey", label: "秘密密钥 SK" }],
};

export function RegistryEditor({ environment, settings, close, saved }) {
  const [mode, setMode] = useState(settings.mode || "anonymous");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const canReuse = settings.source === "environment" && settings.hasCredentials && mode === settings.mode;

  async function submit(event) {
    event.preventDefault();
    const values = new FormData(event.currentTarget);
    const credentials = Object.fromEntries(credentialFields[mode].map(({ name }) => [name, values.get(name)]));
    const body = {
      revision: settings.revision,
      url: values.get("url").trim(),
      namespace: values.get("namespace").trim(),
      tokenRealm: values.get("tokenRealm").trim(),
      caCertPem: values.get("caCertPem").trim(),
      allowInsecureHttp: values.get("allowInsecureHttp") === "on",
      mode,
    };
    if (Object.values(credentials).some(Boolean)) body.credentials = credentials;
    setBusy(true);
    setError("");
    try {
      await api("/system/environments/" + encodeURIComponent(environment.id) + "/registry", { method: "PUT", body });
      saved();
    } catch (failure) {
      setError(failure.message);
      setBusy(false);
    }
  }

  return <Modal className="sys-admin-modal" title={environment.name + " · 镜像仓库"} close={() => { if (!busy) close(); }}>
    <form className="sys-admin-form" onSubmit={submit}>
      {settings.source === "installation" ? <p className="sys-admin-registry-note">当前使用安装配置。保存后，此环境将使用新登记的仓库。</p> : null}
      <Field label="仓库根地址"><input name="url" defaultValue={settings.url} placeholder="https://harbor.example.com 或 http://192.168.x.x:5000" maxLength={1024} autoFocus required /></Field>
      <Field label="命名空间"><input name="namespace" defaultValue={settings.namespace} maxLength={255} required /></Field>
      <Field label="认证方式">
        <select name="mode" value={mode} onChange={event => setMode(event.target.value)}>
          {Object.entries(modes).map(([value, label]) => <option key={value} value={value}>{label}</option>)}
        </select>
      </Field>
      <Field label="固定令牌地址（可选）"><input name="tokenRealm" type="url" defaultValue={settings.tokenRealm} maxLength={1024} /></Field>
      <Field label="私有仓库自签 CA 证书（PEM，可选）">
        <textarea name="caCertPem" defaultValue={settings.caCertPem || ""} placeholder="-----BEGIN CERTIFICATE-----&#10;...&#10;-----END CERTIFICATE-----" rows={3} spellCheck={false} />
      </Field>
      <label className="check">
        <input type="checkbox" name="allowInsecureHttp" defaultChecked={Boolean(settings.allowInsecureHttp)} />
        <span>允许私有内网 HTTP 仓库（例如局域网自建 Harbor / Registry）</span>
      </label>
      {credentialFields[mode].map(({ name, label }) => <Field key={mode + name} label={label}>
        <input name={name} type={name === "regionalProject" ? "text" : "password"} autoComplete="new-password" maxLength={4096} required={!canReuse} />
      </Field>)}
      {canReuse ? <p className="sys-admin-registry-note">仓库范围和认证方式相同时，凭据可留空。更改地址、命名空间或令牌地址后需重新输入。</p> : null}
      {error ? <p role="alert" className="sys-admin-error">{error}</p> : null}
      <footer>
        <button type="button" className="sys-admin-button" disabled={busy} onClick={close}>取消</button>
        <button className="sys-admin-button is-primary" disabled={busy}>保存仓库</button>
      </footer>
    </form>
  </Modal>;
}
