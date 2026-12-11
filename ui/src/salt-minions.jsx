import React, { useEffect, useRef, useState } from "react";
import { saltMinionLink, systemHome } from "./entry-path";
import { useRead } from "./host-software-requests";
import { Field, Modal } from "./shared";

const bindingsPath = "/liveops/system/api/saltMasterConfig/minionBindings";
const saltPath = "/liveops/opsSalt/api/salt";
const validMinion = /^[A-Za-z0-9._-]{1,128}$/;

async function scopedRequest(environment, path, { method = "GET", body, signal, token, idempotencyKey } = {}) {
  const headers = { "X-HiOPS-Environment": environment };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  if (token) headers["X-Auth-Token"] = token;
  if (idempotencyKey) headers["Idempotency-Key"] = idempotencyKey;
  const response = await fetch(path, { method, body: JSON.stringify(body), credentials: "same-origin",
    cache: "no-store", redirect: "error", headers, signal });
  const result = await response.json().catch(() => null);
  if (!response.ok || !result || ("code" in result && result.code !== "200")) {
    const errMsg = typeof result?.error === "object" ? result.error?.message : result?.error;
    throw new Error(result?.message || result?.msg || errMsg || (response.status === 403 ? "需要当前环境管理员权限。" : "请求失败（" + response.status + "）"));
  }
  return result;
}

async function bindingRequest(environment, path, options) {
  const result = await scopedRequest(environment, bindingsPath + path, options);
  if (result.status !== "0000" || result.code !== "200") throw new Error("未收到有效的归属回执。");
  return result.data;
}

function useBindingRead(environment, query) {
  const [answer, setAnswer] = useState(null);
  useEffect(() => {
    if (!query) return;
    const request = new AbortController();
    bindingRequest(environment, query.path, { signal: request.signal })
      .then(data => { if (!request.signal.aborted) setAnswer({ environment, query, data }); })
      .catch(error => { if (!request.signal.aborted) setAnswer({ environment, query, error: error.message }); });
    return () => request.abort();
  }, [environment, query]);
  return answer?.environment === environment && answer.query === query ? answer : null;
}

function useActionRequest() {
  const pending = useRef(null);
  useEffect(() => () => pending.current?.abort(), []);
  return () => {
    pending.current?.abort();
    pending.current = new AbortController();
    return pending.current.signal;
  };
}

function DialogActions({ close, disabled, label }) {
  return <footer>
    <button type="button" className="sys-admin-button" onClick={close}>取消</button>
    <button type="submit" className="sys-admin-button is-primary" disabled={disabled}>{label}</button>
  </footer>;
}

const hostQuery = value => ({ path: "?" + new URLSearchParams({ host: value }) });

function BindingEditor({ environment, initial, close, saved }) {
  const [host, setHost] = useState(initial?.hostName || "");
  const [query, setQuery] = useState(() => initial ? hostQuery(initial.hostName) : null);
  const read = useBindingRead(environment, query);
  const asset = read?.data;
  const [selected, setSelected] = useState(null);
  const [minion, setMinion] = useState(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const newRequest = useActionRequest();
  const masters = asset?.masters || [];
  const master = selected ?? (masters.some(item => item.masterId === asset?.binding?.masterId)
    ? String(asset.binding.masterId) : masters.length === 1 ? String(masters[0].masterId) : "");
  const minionId = minion ?? asset?.binding?.minionId ?? "";
  const stale = initial && asset && (initial.assetId !== asset.assetId || initial.bindingVersion !== asset.binding?.bindingVersion);
  const dismiss = () => { if (!saving) close(); };

  function lookup(event) {
    event.preventDefault();
    if (!host.trim()) return;
    setError(""); setSelected(null); setMinion(null); setQuery(hostQuery(host.trim()));
  }

  async function submit(event) {
    event.preventDefault();
    if (!asset?.canBind || stale || !master || !validMinion.test(minionId) || saving) return;
    const signal = newRequest();
    setSaving(true); setError("");
    try {
      await bindingRequest(environment, "", { method: "PUT", signal, body: {
        assetId: asset.assetId, masterId: Number(master), minionId, expectedVersion: asset.binding?.bindingVersion || "",
      } });
      if (!signal.aborted) saved("已保存 " + asset.hostName + " 的 Minion 归属。");
    } catch (failure) {
      if (!signal.aborted) { setError(failure.message); setSaving(false); }
    }
  }

  return <Modal className="sys-admin-modal" title={initial ? "编辑 Minion 归属" : "登记 Minion 归属"} close={dismiss}>
    {!initial && <form className="sys-admin-form" onSubmit={lookup}>
      <Field label="CMDB 主机名或 IP"><input autoComplete="off" value={host} disabled={saving} onChange={event => {
        setHost(event.target.value); setQuery(null); setSelected(null); setMinion(null); setError("");
      }} /></Field>
      <button className="sys-admin-button" disabled={!host.trim() || saving}>查找主机</button>
    </form>}
    <form className="sys-admin-form" onSubmit={submit}>
      {query && !read && <p role="status">正在查找主机…</p>}
      {read?.error && <p role="alert" className="sys-admin-error">{read.error}</p>}
      {asset && <>
        <p><strong>{asset.hostName}</strong> · {asset.hostIp}</p>
        {stale && <p role="alert" className="sys-admin-error">归属已变更，请关闭窗口并刷新列表。</p>}
        {!asset.canBind ? <p role="status">{asset.reason || "此主机当前无法绑定。"}</p> : <>
          <Field label="Salt 主控"><select value={master} disabled={saving} onChange={event => setSelected(event.target.value)}>
            <option value="">选择主控</option>
            {masters.map(item => <option key={item.masterId} value={item.masterId}>{item.masterIp}（编号 {item.masterId}）</option>)}
          </select></Field>
          <Field label="Minion ID"><input value={minionId} disabled={saving} maxLength={128} autoComplete="off"
            aria-describedby="salt-minion-format" onChange={event => setMinion(event.target.value)} /></Field>
          <small id="salt-minion-format">填写主控已接受的 Minion ID。可使用字母、数字、点、下划线及短横线。</small>
        </>}
      </>}
      {error && <p role="alert" className="sys-admin-error">{error}</p>}
      <DialogActions close={dismiss} disabled={saving || stale || !asset?.canBind || !master || !validMinion.test(minionId)} label={saving ? "保存中…" : "保存归属"} />
    </form>
  </Modal>;
}

function Unbind({ environment, row, close, saved }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const newRequest = useActionRequest();
  const dismiss = () => { if (!busy) close(); };
  async function remove(event) {
    event.preventDefault();
    if (busy) return;
    const signal = newRequest();
    setBusy(true); setError("");
    try {
      await bindingRequest(environment, "", { method: "DELETE", body: {assetId: row.assetId, expectedVersion: row.bindingVersion}, signal });
      if (!signal.aborted) saved("已解除 " + row.hostName + " 的 Minion 归属。");
    } catch (failure) {
      if (!signal.aborted) { setError(failure.message); setBusy(false); }
    }
  }
  return <Modal className="sys-admin-modal" title="解除 Minion 归属" close={dismiss}>
    <form className="sys-admin-form" onSubmit={remove}>
      <p>解除主机 <strong>{row.hostName}</strong>（{row.hostIp}）与主控 {row.masterId} 上 <strong>{row.minionId}</strong> 的关联？</p>
      {error && <p role="alert" className="sys-admin-error">{error}</p>}
      <DialogActions close={dismiss} disabled={busy} label={busy ? "解除中…" : "确认解除"} />
    </form>
  </Modal>;
}

function BindingTable({ environment }) {
  const [query, setQuery] = useState({ path: "" });
  const read = useBindingRead(environment.id, query);
  const rows = read?.data?.list;
  const [dialog, setDialog] = useState(null);
  const [feedback, setFeedback] = useState("");
  const [ping, setPing] = useState(null);
  const pingRequest = useActionRequest();
  function refresh(message) {
    setDialog(null); setFeedback(message); setPing(null); pingRequest(); setQuery({path: ""});
  }
  async function check(row) {
    const signal = pingRequest();
    setFeedback(""); setPing({ id: row.assetId, busy: true });
    try {
      const response = await scopedRequest(environment.id, saltPath + "/login", {method: "POST", signal, body: {
        type: "salt", hostList: [row.hostName], expectedBindingVersion: row.bindingVersion,
      }});
      const token = response.return?.[0]?.token;
      if (typeof token !== "string" || !token) throw new Error("未取得当前主机的查询票据。");
      const result = await scopedRequest(environment.id, saltPath, {method: "POST", signal, token, body: {
        type: "salt", client: "local", fun: "test.ping", tgt: [row.hostName],
      }});
      const online = result.data?.[0]?.[row.hostName];
      if (typeof online !== "boolean") throw new Error("主控没有返回此主机的应答。");
      if (!signal.aborted) setPing({ id: row.assetId, message: online ? "已应答" : "未应答" });
    } catch (error) {
      if (!signal.aborted) setPing({id: row.assetId, error: error.message});
    }
  }
  return <>
    <div className="sys-admin-toolbar">
      <button className="sys-admin-button is-primary" onClick={() => setDialog({type: "edit"})}>登记 Minion</button>
      <button className="sys-admin-button" onClick={() => refresh("")}>刷新列表</button>
      <a className="sys-admin-link" href={systemHome + "?" + new URLSearchParams({viewEnvironment: environment.id}) + "#/admin/saltManage"}>管理 Salt 主控</a>
    </div>
    {feedback && <p role="status" className="sys-admin-status">{feedback}</p>}
    {!read && <p role="status">正在读取归属…</p>}
    {read?.error && <p role="alert" className="sys-admin-error">{read.error}</p>}
    {Array.isArray(rows) && <div className="sys-admin-table-wrap"><table className="sys-admin-table salt-minion-table" aria-label="已登记的 Minion 归属">
      <thead><tr><th scope="col">CMDB 主机</th><th scope="col">Salt 主控</th><th scope="col">Minion ID</th><th scope="col">操作</th></tr></thead>
      <tbody>{rows.map(row => <tr key={row.assetId}>
        <td><strong>{row.hostName}</strong><div>{row.hostIp}</div><small className="sys-admin-compact-detail sys-admin-phone-detail">主控 {row.masterIp || row.masterId} · {row.minionId}</small></td>
        <td>{row.masterIp ? row.masterIp + "（编号 " + row.masterId + "）" : "编号 " + row.masterId}</td><td>{row.minionId}</td>
        <td><div className="sys-admin-actions">
          <button className="sys-admin-link" onClick={() => check(row)} disabled={ping?.id === row.assetId && ping.busy}>检查应答</button>
          <button className="sys-admin-link" onClick={() => setDialog({type: "files", row})}>配置文件</button>
          <button className="sys-admin-link" onClick={() => setDialog({type: "edit", row})}>编辑</button>
          <button className="sys-admin-link" onClick={() => setDialog({type: "remove", row})}>解除</button>
        </div>{ping?.id === row.assetId && <span role={ping.error ? "alert" : "status"} className={ping.error ? "sys-admin-error" : ""}>
          {ping.error || (ping.busy ? "正在等待主控应答…" : ping.message)}
        </span>}</td>
      </tr>)}
      {rows.length === 0 && <tr><td colSpan={4} className="sys-admin-empty">当前环境尚未登记 Minion 归属。</td></tr>}</tbody>
    </table></div>}
    {dialog?.type === "edit" && <BindingEditor environment={environment.id} initial={dialog.row} close={() => setDialog(null)} saved={refresh} />}
    {dialog?.type === "files" && <FileRules key={environment.id+"/"+dialog.row.assetId} environment={environment.id} row={dialog.row} close={() => setDialog(null)} />}
    {dialog?.type === "remove" && <Unbind environment={environment.id} row={dialog.row} close={() => setDialog(null)} saved={refresh} />}
  </>;
}

export function SaltMinions({ route, navigate }) {
  const catalog = useRead("/environments");
  const environments = catalog?.data || [];
  const current = route.environment === null ? environments.find(item => item.selected) : environments.find(item => item.id === route.environment);
  return <section className="sys-admin-panel">
    {!catalog && <p role="status">正在读取环境…</p>}
    {catalog?.error && <p role="alert" className="sys-admin-error">{catalog.error}</p>}
    {!!environments.length && <div className="sys-admin-toolbar">
      <Field label="环境"><select value={current?.id || ""} onChange={event => navigate(saltMinionLink(event.target.value))}>
        {!current && <option value="">选择环境</option>}
        {environments.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
      </select></Field>
    </div>}
    {catalog?.data && !current && <p role="status">{route.environment === null ? (environments.length ? "请选择有权管理的环境。" : "您暂无可访问的环境。") : "链接中的环境不存在或您没有访问权限。"}</p>}
    {current && (current.role === "admin" ? <BindingTable key={current.id} environment={current} /> : <p role="status">此操作需要当前环境管理员权限。</p>)}
  </section>;
}

const minionFilesPath = "/liveops/system/api/saltMasterConfig/minionFiles";
const fileJobStates = {pending:"等待回执",succeeded:"分发成功",failed:"分发失败",unknown:"结果待核对"};
const backupStates = {copying:"备份中",succeeded:"已确认",failed:"备份失败",unknown:"待核对"};
const emptyFileRule = {source:"salt://file/",destination:"/opt/hiops/files/",sha256:""};

function newBackupVersion(path) {
  const now = new Date();
  const parts = [now.getMonth() + 1, now.getDate(), now.getHours(), now.getMinutes(), now.getSeconds()];
  return path + "." + now.getFullYear() + parts.map(value => String(value).padStart(2,"0")).join("");
}

function FileRules({environment,row,close}) {
  const [catalog, setCatalog] = useState(null);
  const rules = catalog?.list;
  const recentJobs = catalog?.recentJobs || [];
  const [draft,setDraft] = useState(emptyFileRule);
  const [editing,setEditing] = useState(null);
  const [removal,setRemoval] = useState(null);
  const [busy,setBusy] = useState(false);
  const [error,setError] = useState("");
  const [jid,setJid] = useState("");
  const [job,setJob] = useState(null);
  const [confirmFile,setConfirmFile] = useState(null);
  const [presence,setPresence] = useState(null);
  const [backup,setBackup] = useState(null);
  const [backupResult,setBackupResult] = useState(null);
  const [revision,refresh] = useState(0);
  const request = useActionRequest();
  const inFlight = useRef(false);
  const retryKeys = useRef(new Map());

  useEffect(() => {
    const controller = new AbortController();
    const query = new URLSearchParams({assetId:row.assetId});
    scopedRequest(environment,minionFilesPath+"?"+query,{signal:controller.signal})
      .then(reply => {
        if (!Array.isArray(reply.data?.list)) throw new Error("未收到此主机的文件登记清单。");
        if (!controller.signal.aborted) setCatalog(reply.data);
      })
      .catch(failure => { if (!controller.signal.aborted) setError(failure.message); });
    return () => controller.abort();
  },[environment,row.assetId,revision]);

  async function run(work) {
    if (inFlight.current) return;
    const signal = request();
    inFlight.current = true;
    setBusy(true);
    setError("");
    try { await work(signal); }
    catch (failure) { if (!signal.aborted) setError(failure.message); }
    finally { if (!signal.aborted) { inFlight.current=false; setBusy(false); } }
  }

  function select(rule) {
    setEditing(rule);
    setDraft(rule ? {source:rule.source,destination:rule.destination,sha256:rule.sha256} : emptyFileRule);
    setRemoval(null);
    setConfirmFile(null);
    setPresence(null);
    setBackup(null);
    setBackupResult(null);
  }

  function save(event) {
    event.preventDefault();
    run(async signal => {
      await scopedRequest(environment,minionFilesPath,{method:"PUT",signal,body:{
        assetId:row.assetId,...draft,bindingVersion:row.bindingVersion,expectedVersion:editing?.ruleVersion || "",
      }});
      if (!signal.aborted) { select(null); refresh(value=>value+1); }
    });
  }

  function remove(rule) {
    run(async signal => {
      await scopedRequest(environment,minionFilesPath,{method:"DELETE",signal,body:{
        assetId:row.assetId,source:rule.source,destination:rule.destination,expectedVersion:rule.ruleVersion,
      }});
      if (!signal.aborted) { select(null); refresh(value=>value+1); }
    });
  }

  async function ticket(signal) {
    const prior = await scopedRequest(environment,saltPath+"/login",{method:"POST",signal,body:{
      type:"salt",hostList:[row.hostName],expectedBindingVersion:row.bindingVersion,
    }});
    const token = prior.return?.[0]?.token;
    if (!token) throw new Error("未收到当前主机的会话票据。");
    return token;
  }

  function chooseBackup(rule, version, existing) {
    setConfirmFile(null);
    setRemoval(null);
    setBackupResult(null);
    setBackup({rule, version, existing});
  }

  function backupFile({rule, version, existing}) {
    run(async signal => {
      try {
        const token = await ticket(signal);
        const reply = await scopedRequest(environment,saltPath,{method:"POST",signal,token,body:{
          type:"salt",client:"local",fun:"file.copy",tgt:[row.hostName],arg:[rule.destination,version],
          expectedBindingVersion:row.bindingVersion,expectedRuleVersion:rule.ruleVersion,verifyOnly:existing,
        }});
        const value = reply.return?.[0]?.[row.hostName];
        if (value !== "true" && value !== "false") throw new Error("未取得此主机的备份回执。");
        if (!signal.aborted) {
          setBackupResult({rule:rule.ruleVersion, error:value === "false", message:(value === "true" ? "版本备份已确认" : "版本备份失败") + " · " + version});
          setBackup(null);
        }
      } catch (failure) {
        if (!signal.aborted) {
          setBackupResult({rule:rule.ruleVersion, error:true, message:failure.message});
          if (!existing) setBackup({rule,version,existing:true});
        }
      } finally {
        if (!signal.aborted) refresh(value => value + 1);
      }
    });
  }

  function checkFile(rule) {
    run(async signal => {
      setPresence({version: rule.ruleVersion, message: "正在检查目标文件…"});
      try {
        const token = await ticket(signal);
        const response = await scopedRequest(environment, saltPath, {method: "POST", signal, token, body: {
          type: "salt", client: "local", fun: "file.file_exists", tgt: [row.hostName], arg: [rule.destination],
          expectedBindingVersion: row.bindingVersion, expectedRuleVersion: rule.ruleVersion,
        }});
        const value = response.return?.[0]?.[row.hostName];
        if (value !== "true" && value !== "false") throw new Error("主控未确认目标文件状态。");
        if (!signal.aborted) setPresence({version: rule.ruleVersion, message: value === "true" ? "目标文件已存在" : "目标文件不存在"});
      } catch (failure) {
        if (!signal.aborted) setPresence({version: rule.ruleVersion, error: true, message: failure.message});
      }
    });
  }

  function submitFile({rule, makeDirs}) {
    run(async signal => {
      const token = await ticket(signal);
      const intent = rule.ruleVersion + "/" + makeDirs;
      if (!retryKeys.current.has(intent)) {
        const bytes = crypto.getRandomValues(new Uint8Array(16));
        retryKeys.current.set(intent, Array.from(bytes,b=>b.toString(16).padStart(2,"0")).join(""));
      }
      const args = [rule.source, rule.destination];
      if (makeDirs) args.push("makedirs=True");
      const response = await scopedRequest(environment,saltPath,{method:"POST",signal,token,idempotencyKey:retryKeys.current.get(intent),body:{
        type:"salt",client:"local_async",fun:"cp.get_file",tgt:[row.hostName],arg:args,
        expectedBindingVersion:row.bindingVersion,expectedRuleVersion:rule.ruleVersion,
      }});
      const reply = response.return?.[0];
      if (typeof reply?.jid !== "string" || !reply.minions?.includes(row.hostName)) throw new Error("未收到此主机的受理作业号。");
      if (!signal.aborted) {
        setJid(reply.jid); setJob({state:"pending"}); setConfirmFile(null); setPresence(null); retryKeys.current.delete(intent);
        refresh(value => value + 1);
      }
    });
  }

  function lookup(event) {
    event.preventDefault();
    const value = jid.trim();
    if (!value) return;
    setJob(null);
    run(async signal => {
      const token = await ticket(signal);
      const response = await scopedRequest(environment,saltPath,{method:"POST",signal,token,body:{
        type:"salt",client:"runner",fun:"jobs.lookup_jid",jid:value,expectedBindingVersion:row.bindingVersion,
      }});
      const item = response.jobs?.[row.hostName];
      const result = response.return?.[0]?.[row.hostName];
      const state = item?.state==="succeeded" && (typeof result!=="string" || !result) ? "unknown" : item?.state;
      const detail = typeof item?.reason === "string" ? item.reason : result;
      if (!signal.aborted) setJob({state:fileJobStates[state]?state:"unknown",result:typeof detail==="string"?detail:""});
    });
  }

  return <Modal className="sys-admin-modal" title="配置文件" close={()=>{ if (!busy) close(); }}>
    <div className="sys-admin-form">
      <p><strong>{row.hostName}</strong> · {row.hostIp} · 主控 {row.masterId}</p>
      <p>只分发 Salt 主控已登记的数据文件。填写来源文件的 SHA-256 以核对目标内容。</p>
      {!rules && !error && <p role="status">正在读取规则…</p>}
      {rules?.length===0 && <p>未登记配置文件。</p>}
      {rules?.map(rule => <section key={rule.ruleVersion}>
        <p style={{overflowWrap:"anywhere"}}><strong>{rule.destination}</strong><br/>{rule.source}<br/>{rule.sha256}<br/>{rule.current?"规则已生效":"规则需重新核对归属或主控版本"}</p>
        <div className="sys-admin-actions salt-file-actions">
        <button type="button" className="sys-admin-link" disabled={busy} onClick={()=>select(rule)}>编辑规则</button>
        <button type="button" className="sys-admin-link" disabled={busy} onClick={()=>{setBackup(null);setConfirmFile(null);setRemoval(rule);}}>删除规则</button>
        <button type="button" className="sys-admin-link" disabled={busy || !rule.current || rule.bindingVersion!==row.bindingVersion}
          onClick={()=>checkFile(rule)}>检查目标文件</button>
        <button type="button" className="sys-admin-link" disabled={busy || !rule.current || rule.bindingVersion!==row.bindingVersion}
          onClick={()=>chooseBackup(rule,newBackupVersion(rule.destination),false)}>备份现有文件</button>
        <button type="button" className="sys-admin-link" disabled={busy || !rule.current || rule.bindingVersion!==row.bindingVersion}
          onClick={()=>{setBackup(null);setRemoval(null);setConfirmFile({rule, makeDirs:false});}}>分发文件</button>
        </div>
        {presence?.version === rule.ruleVersion && <p role={presence.error ? "alert" : "status"}
          className={presence.error ? "sys-admin-error" : undefined}>{presence.message}</p>}
        {backupResult?.rule === rule.ruleVersion && <p role={backupResult.error ? "alert" : "status"}
          className={backupResult.error ? "sys-admin-error" : undefined} style={{overflowWrap:"anywhere"}}>{backupResult.message}</p>}
        {catalog?.recentBackups?.some(item => item.ruleVersion===rule.ruleVersion) && <details>
          <summary>最近版本备份</summary>
          <ul>{catalog.recentBackups.filter(item => item.ruleVersion===rule.ruleVersion).map(item => <li key={item.versionPath} style={{overflowWrap:"anywhere"}}>
            {item.versionPath} · {backupStates[item.state] || "待核对"}
            {item.state !== "failed" && <button type="button" className="sys-admin-link" disabled={busy || !rule.current}
              onClick={()=>chooseBackup(rule,item.versionPath,true)}>核对该版本</button>}
          </li>)}</ul>
        </details>}
      </section>)}
      {removal && <section aria-label="确认删除">
        <p>删除 {removal.destination} 的登记规则？</p>
        <button type="button" className="sys-admin-button" disabled={busy} onClick={()=>setRemoval(null)}>取消删除</button>
        <button type="button" className="sys-admin-button" disabled={busy} onClick={()=>remove(removal)}>确认删除</button>
      </section>}
      {confirmFile && <section aria-label="确认分发">
        <p>将登记的文件分发到 {row.hostName} 的 {confirmFile.rule.destination}？</p>
        <label className="salt-file-dirs"><input type="checkbox" checked={confirmFile.makeDirs} disabled={busy}
          onChange={event=>setConfirmFile({...confirmFile, makeDirs:event.target.checked})}/>创建缺少的父目录</label>
        <button type="button" className="sys-admin-button" disabled={busy} onClick={()=>setConfirmFile(null)}>取消分发</button>
        <button type="button" className="sys-admin-button is-primary" disabled={busy} onClick={()=>submitFile(confirmFile)}>确认分发</button>
      </section>}
      {backup && <section aria-label="版本备份确认">
        <p style={{overflowWrap:"anywhere"}}>{backup.existing ? "核对已有版本" : "备份当前文件为"} {backup.version}</p>
        <button type="button" className="sys-admin-button" disabled={busy} onClick={()=>setBackup(null)}>取消</button>
        <button type="button" className="sys-admin-button is-primary" disabled={busy} onClick={()=>backupFile(backup)}>
          {backup.existing ? "核对备份" : "确认备份"}</button>
      </section>}
    </div>
    <form className="sys-admin-form" onSubmit={save}>
      <h3>{editing?"更新配置文件规则":"登记配置文件规则"}</h3>
      <Field label="来源"><input value={draft.source} spellCheck={false} maxLength={512} disabled={busy || !!editing} required
        onChange={event=>setDraft({...draft,source:event.target.value})}/></Field>
      <Field label="目标路径"><input value={draft.destination} spellCheck={false} maxLength={512} disabled={busy || !!editing} required
        onChange={event=>setDraft({...draft,destination:event.target.value})}/></Field>
      <Field label="SHA-256"><input value={draft.sha256} spellCheck={false} pattern="[0-9a-f]{64}" maxLength={64} disabled={busy} required
        onChange={event=>setDraft({...draft,sha256:event.target.value})}/></Field>
      {editing && <button type="button" className="sys-admin-button" disabled={busy} onClick={()=>select(null)}>取消编辑</button>}
      <button type="submit" className="sys-admin-button" disabled={busy || !rules}>保存规则</button>
    </form>
    <form className="sys-admin-form" onSubmit={lookup}>
      <h3>查询分发作业</h3>
      {recentJobs.length > 0 && <Field label="最近作业">
        <select disabled={busy} value={recentJobs.some(item => item.jid === jid) ? jid : ""}
          onChange={event => { setJid(event.target.value); setJob(null); }}>
          <option value="">选择已有作业</option>
          {recentJobs.map(item => <option key={item.jid} value={item.jid}>
            {new Date(item.submittedAt).toLocaleString()} · {item.destination} · {item.jid.slice(0, 8)}
          </option>)}
        </select>
      </Field>}
      <Field label="本地作业号"><input value={jid} maxLength={128} required disabled={busy} onChange={event=>{setJid(event.target.value);setJob(null);}}/></Field>
      <button type="submit" className="sys-admin-button" disabled={busy || !jid.trim()}>查询作业</button>
      {job && <p role="status" style={{overflowWrap:"anywhere"}}>{fileJobStates[job.state]}{job.result&&" · "+job.result}</p>}
      {error && <p role="alert" className="sys-admin-error">{error}</p>}
    </form>
  </Modal>;
}

