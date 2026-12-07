import React, { useState } from "react";
import { api, Field, Modal } from "./shared";
import { useRead } from "./host-software-requests";

function masterLabel(master) {
  const name = master.name || master.hostName;
  const host = master.hostName && master.hostName !== name ? " · " + master.hostName : "";
  return name + host + " · Router " + (master.routerName || master.routerId);
}

function ParentSelection({ path, environmentId, node, transfer, busy }) {
  const [revision, reload] = useState(0);
  const [choice, select] = useState(null);
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");
  const [removing, setRemoving] = useState(false);
  const record = useRead(path, revision);
  const data = record?.revision === revision ? record.data : null;
  const masters = data?.masters || [];
  const current = data?.masterId == null ? "" : String(data.masterId);
  const selected = choice ?? current;
  const available = masters.some(master => String(master.masterId) === selected);
  const directory = "/liveops/nodemanage/?viewEnvironment=" + encodeURIComponent(environmentId) + "#/nodemanage/agent";

  async function save(remove) {
    if (!data || busy || (!remove && !available)) return;
    const request = transfer.start();
    if (!request) return;
    setError("");
    setNotice("");
    try {
      await api(path, remove ? {method:"DELETE",signal:request.signal} :
        {method:"PUT",signal:request.signal,body:{masterId:Number(selected)}});
      if (request.signal.aborted) return;
      select(null);
      setRemoving(false);
      setNotice(remove ? "已解除这台主机的上级归属。" : "已保存归属。同步 Agent 目录后可查看该主机的上级。");
      reload(value => value + 1);
    } catch (failure) {
      if (!request.signal.aborted) setError(failure.message);
    } finally {
      transfer.finish(request);
    }
  }

  return <>
    {record?.error ? <p className="sys-admin-error" role="alert">{record.error}</p> : null}
    {!data && !record?.error ? <p className="host-software-muted" role="status">正在读取所选主机的归属…</p> : null}
    {data ? <>
      <Field label="上级主节点"><select disabled={busy || removing} value={selected}
        onChange={event => { select(event.target.value); setError(""); setNotice(""); }}>
        <option value="">请选择 Master</option>
        {current && !masters.some(master => String(master.masterId) === current)
          ? <option value={current} disabled>已登记的 Master {current}（当前不可用）</option> : null}
        {masters.map(master => <option key={master.masterId} value={String(master.masterId)}>{masterLabel(master)}</option>)}
      </select></Field>
      {!masters.length ? <p className="host-software-muted">该部署目标暂无能确认运行的 Master 与父 Router。</p> : null}
      {data.directoryMasterId ? <p className="host-software-muted">目录当前记录：Master {data.directoryMasterId} · Router {data.directoryRouterId || "—"}</p> : null}
      {removing ? <p>解除 {node.name} 的上级归属？这台主机仍可接收软件部署。</p> : null}
      <div className="host-software-detail-control">
        {removing ? <>
          <button type="button" className="sys-admin-button" disabled={busy} onClick={() => setRemoving(false)}>返回</button>
          <button type="button" className="sys-admin-button" disabled={busy} onClick={() => save(true)}>确认解除</button>
        </> : <>
          <button type="button" className="sys-admin-button is-primary" disabled={busy || !available || selected === current && data.status === "bound"}
            onClick={() => save(false)}>保存归属</button>
          {current ? <button type="button" className="sys-admin-button" disabled={busy} onClick={() => setRemoving(true)}>解除归属</button> : null}
        </>}
      </div>
    </> : null}
    {error ? <p className="sys-admin-error" role="alert">{error}</p> : null}
    {notice ? <p className="sys-admin-status" role="status">{notice} <a href={directory}>打开 Agent 列表</a></p> : null}
  </>;
}

export function AgentTopology({ base, environmentId, target, nodes, close, transfer, busy }) {
  const [nodeId, choose] = useState("");
  const visible = nodes.filter(item => item.environment === target.slug && !item.disabledAt);
  const node = visible.find(item => item.id === nodeId);
  return <Modal title="设置 Agent 归属" className="sys-admin-modal" close={() => { if (!busy) close(); }}>
    <div className="sys-admin-form">
      <p>在 {target.name} 中选择已有主机，再指定节点目录中的上级 Master。直连平台的主机可以保持未绑定。</p>
      <Field label="已有主机"><select value={node?.id || ""} disabled={busy} onChange={event => choose(event.target.value)}>
        <option value="">请选择主机</option>
        {visible.map(item => <option key={item.id} value={item.id}>{item.name} · {item.address}</option>)}
      </select></Field>
      {!visible.length ? <p className="host-software-muted">此部署目标暂无已启用的主机。</p> : null}
      {node ? <ParentSelection key={node.id} path={base + "/nodes/" + encodeURIComponent(node.id) + "/agent-topology"}
        environmentId={environmentId} node={node} transfer={transfer} busy={busy} /> : null}
    </div>
  </Modal>;
}

