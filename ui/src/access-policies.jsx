import React, { useEffect, useState } from "react";
import { api, Field, Modal } from "./shared";

async function policy(path, method = "GET", body, signal) {
  const result = await api(path, { method, body, signal });
  if (result.status !== "0000") throw new Error(result.message || "权限操作未完成");
  return result;
}
async function pages(path, signal) {
  const rows = [];
  for (let page = 1; ; page++) {
    const data = await policy(path + "?pageNum=" + page + "&pageSize=100", "GET", undefined, signal);
    rows.push(...data.list);
    if (!data.list.length || rows.length >= data.total) return rows;
  }
}
function ErrorText({ value }) {
  return value ? <p role="alert" className="sys-admin-error">{value}</p> : null;
}
const forms = {
  roles: { title: "权限组", path: "rolesmanager", id: "roleId", code: "roleCode", name: "roleName" },
  perms: { title: "权限项", path: "permmanager", id: "permId", code: "permCode", name: "permName" },
  sources: { title: "环境来源", path: "projectAuth", id: "id", code: "enterprise", name: "enterpriseName" },
};
function RecordEditor({ base, kind, row, remove, close, saved }) {
  const def = forms[kind];
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  async function submit(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const input = row ? { [def.id]: row[def.id] } : {};
    if (!remove) {
      input[def.code] = fields.get("code").trim();
      input[def.name] = fields.get("name").trim();
      if (kind === "sources") input.isLiveops = fields.has("enabled") ? 1 : 0;
      else input.description = fields.get("description").trim();
      if (kind === "roles") input.enabled = fields.has("enabled");
    }
    setBusy(true);
    setError("");
    try {
      await policy(base + def.path, remove ? "DELETE" : row ? "PUT" : "POST", input);
      saved();
    } catch (e) { setError(e.message); setBusy(false); }
  }
  return <Modal className="sys-admin-modal" title={(remove ? "删除" : row ? "编辑" : "新建") + def.title} close={() => { if (!busy) close(); }}>
    <form onSubmit={submit}>
      {remove ? <p>删除{def.title}“{row[def.name]}”？{kind === "roles" && "该组的成员授权将同时撤销。"}</p> : <>
        <Field label="名称"><input name="name" defaultValue={row?.[def.name]} required maxLength={kind === "sources" ? 64 : 32} autoFocus /></Field>
        <Field label="编码"><input name="code" defaultValue={row?.[def.code]} required maxLength={kind === "sources" ? 64 : 32} readOnly={!!row && kind !== "perms"} /></Field>
        {kind !== "sources" && <Field label="说明"><input name="description" defaultValue={row?.description} /></Field>}
        {kind !== "perms" && <label className="sys-policy-check"><input type="checkbox" name="enabled" defaultChecked={row ? (kind === "sources" ? !!row.isLiveops : row.enabled) : true} />启用{def.title}</label>}
      </>}
      <ErrorText value={error} />
      <footer><button type="button" onClick={close} disabled={busy}>取消</button><button className="is-primary" disabled={busy}>{remove ? "确认删除" : "保存"}</button></footer>
    </form>
  </Modal>;
}

function GroupSettings({ base, row, perms, close }) {
  const [snapshot, setSnapshot] = useState(null);
  const [chosen, setChosen] = useState([]);
  const [user, setUser] = useState("");
  const [error, setError] = useState("");
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const [version, setVersion] = useState(0);
  useEffect(() => {
    const request = new AbortController();
    const signal = request.signal;
    Promise.all([
      policy(base + "rolepermmanager/searchByRole", "POST", { id: row.roleId }, signal),
      policy(base + "userrolemanager/searchone", "POST", { roleId: row.roleId }, signal),
      api(base.slice(0, -"policies/".length) + "members", { signal }),
    ]).then(([rights, grants, members]) => {
      const assigned = rights.list.map(item => item.permId);
      setChosen(assigned);
      setSnapshot({ assigned, grants: grants.list, members });
      setUser("");
    }).catch(e => { if (!signal.aborted) setError(e.message); });
    return () => request.abort();
  }, [base, row.roleId, version]);
  async function save(path, method, body, confirmation) {
    setBusy(true); setError(""); setMessage("");
    try {
      await policy(base + path, method, body);
      setMessage(confirmation); setSnapshot(null); setVersion(v => v + 1);
    } catch (e) { setError(e.message); }
    finally { setBusy(false); }
  }
  const available = snapshot?.members.filter(m => m.status !== "disabled" && !snapshot.grants.some(g => g.userUuid === m.id)) || [];
  return <Modal className="sys-admin-modal sys-policy-dialog" title={"配置权限组 · " + row.roleName} close={() => { if (!busy) close(); }}>
    {snapshot ? <>
      <h3>组内权限项</h3>
      <div className="sys-policy-checks">{perms.map(p => <label className="sys-policy-check" key={p.permId}>
        <input type="checkbox" checked={chosen.includes(p.permId)} onChange={e => setChosen(ids => e.target.checked ? [...ids, p.permId] : ids.filter(id => id !== p.permId))} />{p.permName}
      </label>)}</div>
      {!perms.length && <p>请先创建权限项。</p>}
      <button type="button" disabled={busy} onClick={() => save("rolepermmanager/updatePermListForRole", "POST", {
        id: row.roleId, rolePermList: chosen.map(permId => ({ permId })), expectedPermIds: snapshot.assigned,
      }, "已保存组内权限。")}>保存权限项</button>
      <h3>组内成员</h3>
      <ul className="sys-policy-items">{snapshot.grants.map(g => <li key={g.userRoleId}><span>{g.userName}（{g.w3Account}）</span>
        <button type="button" className="sys-admin-link" disabled={busy} onClick={() => save("userrolemanager", "DELETE", { id: g.userRoleId }, "已移除成员。")}>移除</button></li>)}</ul>
      {!snapshot.grants.length && <p>此组暂无成员。</p>}
      <form className="sys-policy-inline" onSubmit={e => { e.preventDefault(); save("userrolemanager", "POST", { roleId: row.roleId, userId: user }, "已添加成员。"); }}>
        <Field label="环境成员"><select aria-label="环境成员" value={user} onChange={e => setUser(e.target.value)} required><option value="">选择成员</option>{available.map(m => <option key={m.id} value={m.id}>{m.name}（{m.username}）</option>)}</select></Field>
        <button disabled={busy || !user}>添加成员</button>
      </form>
    </> : !error && <p>正在读取权限组…</p>}
    <ErrorText value={error} /><p role="status">{message}</p>
  </Modal>;
}
function Rules({ base, row, close }) {
  const [data, setData] = useState(null);
  const [edit, setEdit] = useState(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [version, setVersion] = useState(0);
  useEffect(() => {
    const request = new AbortController();
    policy(base + "authManager/query", "POST", { type: "perm", permId: row.permId }, request.signal)
      .then(result => setData(result.data.filter(rule => rule.auth)))
      .catch(e => { if (!request.signal.aborted) setError(e.message); });
    return () => request.abort();
  }, [base, row.permId, version]);
  async function change(path, verb, body) {
    setBusy(true); setError("");
    try {
      await policy(base + "authManager/" + path, verb, { ...body, permId: row.permId });
      setEdit(null); setVersion(v => v + 1);
    } catch (e) { setError(e.message); } finally { setBusy(false); }
  }
  return <Modal className="sys-admin-modal sys-policy-dialog" title={"接口规则 · " + row.permName} close={() => { if (!busy) close(); }}>
    <p>匹配的业务接口仅向获授权的成员和环境管理员开放。</p>
    {data?.length ? <ul className="sys-policy-items">{data.map(rule => <li key={rule.id}><span>{rule.method} {rule.uriPattern}</span>
      <div className="sys-admin-actions"><button className="sys-admin-link" onClick={() => setEdit(rule)}>编辑</button>
        <button className="sys-admin-link" disabled={busy} onClick={() => setEdit({ ...rule, removing: true })}>删除</button></div></li>)}</ul>
      : <p>{data ? "此权限项暂无接口规则。" : "正在读取接口规则…"}</p>}
    {edit?.removing ? <div><p>移除 {edit.method} {edit.uriPattern} 的这条访问限制？</p>
      <button disabled={busy} onClick={() => change("delete", "DELETE", { ids: [edit.id] })}>确认移除规则</button> <button onClick={() => setEdit(null)}>取消</button></div>
      : <form className="sys-policy-inline" key={edit?.id || "new"} onSubmit={e => {
        e.preventDefault(); const fields = new FormData(e.currentTarget);
        change(edit ? "edit" : "add", "POST", { id: edit?.id, uriPattern: fields.get("path").trim(), method: fields.get("method") });
      }}>
        <Field label="请求方法"><select name="method" defaultValue={edit?.method || "GET"}>{["GET","POST","PUT","PATCH","DELETE","OPTIONS"].map(v => <option key={v}>{v}</option>)}</select></Field>
        <Field label="业务接口路径"><input name="path" defaultValue={edit?.uriPattern || ""} placeholder="/liveops/model/api/env" required maxLength={256} /></Field>
        <button disabled={busy}>{edit ? "保存规则" : "添加规则"}</button>
        {edit && <button type="button" onClick={() => setEdit(null)}>取消编辑</button>}
      </form>}
    <ErrorText value={error} />
  </Modal>;
}
function PolicyDirectory({ environment, kind, choose }) {
  const base = "/system/environments/" + encodeURIComponent(environment.id) + "/policies/";
  const [catalog, setCatalog] = useState(null);
  const [error, setError] = useState("");
  const [activeDialog, setDialog] = useState(null);
  const dialog = activeDialog?.kind === kind ? activeDialog : null;
  const [version, setVersion] = useState(0);
  const def = forms[kind];
  useEffect(() => setDialog(null), [kind]);
  useEffect(() => {
    const request = new AbortController();
    Promise.all(Object.entries(forms).map(async ([key, f]) => [key, await pages(base + f.path, request.signal)]))
      .then(entries => { setCatalog(Object.fromEntries(entries)); setError(""); })
      .catch(e => { if (!request.signal.aborted) setError(e.message); });
    return () => request.abort();
  }, [base, version]);
  const close = () => setDialog(null);
  return <>
    <div className="sys-admin-toolbar">
      <Field label="管理内容"><select value={kind} onChange={e => choose(e.target.value)}>{Object.entries(forms).map(([key, value]) => <option key={key} value={key}>{value.title}</option>)}</select></Field>
      <button type="button" className="sys-admin-button is-primary" disabled={!catalog} onClick={() => setDialog({ kind, action: "edit" })}>新建{def.title}</button>
    </div>
    <ErrorText value={error} />
    {kind === "sources" && <p>登记来源可控制本环境的原业务入口。有来源记录时，至少启用一个来源才能让普通成员访问。</p>}
    {catalog?.[kind]?.length ? <ul className="sys-policy-items">{catalog[kind].map(row => <li key={row[def.id]}>
      <span><strong>{row[def.name]}</strong>（{row[def.code]}）{(row.enabled === false || row.isLiveops === 0) && " · 已停用"}</span>
      <div className="sys-admin-actions">
        {kind !== "sources" && <button className="sys-admin-link" onClick={() => setDialog({ kind, action: kind, row })}>{kind === "roles" ? "配置权限组" : "接口规则"}</button>}
        <button className="sys-admin-link" onClick={() => setDialog({ kind, action: "edit", row })}>编辑</button>
        <button className="sys-admin-link" onClick={() => setDialog({ kind, action: "delete", row })}>删除</button>
      </div>
    </li>)}</ul> : !error && <p>{catalog ? "暂无" + def.title : "正在读取业务授权…"}</p>}
    {dialog?.action === "roles" && <GroupSettings base={base} row={dialog.row} perms={catalog.perms} close={close} />}
    {dialog?.action === "perms" && <Rules base={base} row={dialog.row} close={close} />}
    {(dialog?.action === "edit" || dialog?.action === "delete") && <RecordEditor base={base} kind={kind} row={dialog.row} remove={dialog.action === "delete"} close={close} saved={() => { close(); setVersion(v => v + 1); }} />}
  </>;
}
export function AccessPolicies({ environment, kind, choose }) {
  return <section className="sys-admin-panel sys-policy" aria-labelledby="sys-admin-policy-title">
    <h2 id="sys-admin-policy-title">业务访问规则</h2>
    <PolicyDirectory environment={environment} kind={kind} choose={choose} />
  </section>;
}
