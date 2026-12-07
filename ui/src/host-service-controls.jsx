import React, { useRef, useState } from "react";
import { api, Modal } from "./shared";
import { keyForRequest, useRead } from "./host-software-requests";

const actions = { status: "查询状态", start: "启动", stop: "停止", restart: "重启" };
const statuses = {
  queued: "等待节点领取", leased: "节点执行中", succeeded: "已完成", failed: "失败",
  unknown: "结果待确认", expired: "未领取，已过期",
};
const states = {
  active: "运行中", inactive: "已停止", activating: "启动中", deactivating: "停止中",
  failed: "故障", reloading: "重载中", maintenance: "维护中",
};
const health = { healthy: "健康", unhealthy: "不健康", "not-running": "服务未运行", unknown: "未确认" };
const reasons = {
  "installation-changed": "安装版本已变化",
  "policy-unavailable": "主机的服务策略不可用",
  "service-unavailable": "无法核实本地服务",
  "health-check-failed": "业务健康检查未通过",
  "action-unconfirmed": "未收到可确认的操作结果",
};
const packageNames = { executable: "Linux 可执行程序", "elasticsearch-tar": "Elasticsearch" };
const inProgress = row => row?.status === "queued" || row?.status === "leased";
const formatTime = value => new Date(value).toLocaleString("zh-CN");

function ServiceHistory({ rows, currentTask }) {
  if (!rows.length) return <p className="host-software-muted">此服务暂无操作记录。</p>;
  return <ol className="host-software-logs host-service-history" aria-label="服务操作记录">
    {rows.map(row => <li key={row.id}>
      <strong>{actions[row.action] || row.action}</strong>
      <span>{statuses[row.status] || row.status}</span>
      {row.state ? <span>进程：{states[row.state] || row.state}</span> : null}
      {row.health ? <span>业务健康：{health[row.health] || row.health}</span> : null}
      {row.reason ? <span>{reasons[row.reason] || row.reason}</span> : null}
      {row.taskId !== currentTask ? <span>历史安装版本</span> : null}
      <time dateTime={row.finishedAt || row.createdAt}>{formatTime(row.finishedAt || row.createdAt)}</time>
    </li>)}
  </ol>;
}

function ServiceOperations({ base, item, admin, transfer, busy }) {
  const url = base + "/host-services/" + encodeURIComponent(item.nodeId) + "/operations";
  const [revision, refresh] = useState(0);
  const [confirm, setConfirm] = useState("");
  const [accepted, setAccepted] = useState("");
  const [error, setError] = useState("");
  const retry = useRef(null);
  const history = useRead(url + "?application=" + encodeURIComponent(item.application), revision, 2500);
  const rows = history?.data?.items;
  const collecting = accepted && rows && !rows.some(row => row.id === accepted);
  const disabled = busy || !rows || collecting || rows.some(inProgress);

  async function submit(action) {
    if (disabled) return;
    const request = transfer.start();
    if (!request) return;
    if (retry.current?.action !== action) retry.current = { action, key: keyForRequest() };
    setError("");
    try {
      const result = await api(url, {
        method: "POST", signal: request.signal, headers: { "Idempotency-Key": retry.current.key },
        body: { application: item.application, releaseId: item.releaseId, taskId: item.taskId, action },
      });
      if (request.signal.aborted) return;
      retry.current = null;
      setAccepted(result.id);
      setConfirm("");
      refresh(value => value + 1);
    } catch (failure) {
      if (!request.signal.aborted) setError(failure.message);
    } finally {
      transfer.finish(request);
    }
  }

  function close() {
    if (!busy) { setConfirm(""); setError(""); }
  }

  return <div className="host-service-operations">
    {history?.error ? <p className="sys-admin-error" role="alert">{history.error}</p> : null}
    {!history ? <p className="host-software-muted" role="status">正在读取操作记录…</p> : null}
    {admin ? <div className="host-software-detail-control" aria-label="服务操作">
      {Object.entries(actions).map(([action, label]) => <button key={action} type="button" className="sys-admin-button"
        disabled={disabled} onClick={() => {
          setError("");
          if (action === "status") submit(action);
          else setConfirm(action);
        }}>{label}</button>)}
    </div> : <p className="host-software-muted">当前权限可查看操作记录。</p>}
    {error && !confirm ? <p className="sys-admin-error" role="alert">{error}</p> : null}
    {collecting ? <p role="status" className="host-software-muted">操作已提交，正在读取节点回执。</p> : null}
    {rows ? <ServiceHistory rows={rows} currentTask={item.taskId} /> : null}
    {confirm ? <Modal title={actions[confirm] + "服务"} className="sys-admin-modal" close={close}>
      <div className="sys-admin-form">
        <p>确认{actions[confirm]} {item.nodeName} 上的 {item.application}？</p>
        <dl className="host-software-evidence"><div><dt>目标环境</dt><dd>{item.environment}</dd></div>
          <div><dt>当前安装版本</dt><dd>{item.version}</dd></div></dl>
        {error ? <p className="sys-admin-error" role="alert">{error}</p> : null}
        <footer><button className="sys-admin-button" type="button" disabled={busy} onClick={close}>返回</button>
          <button className="sys-admin-button is-primary" type="button" disabled={disabled}
            onClick={() => submit(confirm)}>确认{actions[confirm]}</button></footer>
      </div>
    </Modal> : null}
  </div>;
}

export function InstalledHostServices({ base, target, revision, admin, transfer, busy }) {
  const [selection, select] = useState("");
  const directory = useRead(base + "/host-services", revision, 5000);
  const items = directory?.data?.items?.filter(item => item.environment === target.slug);
  return <section className="sys-admin-panel host-software-panel" aria-labelledby="installed-host-services">
    <h2 id="installed-host-services">已安装服务</h2>
    {directory?.error ? <p className="sys-admin-error" role="alert">{directory.error}</p> : null}
    {!directory ? <p className="host-software-muted" role="status">正在读取已安装服务…</p> : null}
    {items?.length === 0 ? <p className="host-software-muted">此目标环境暂无已确认安装的主机服务。</p> : null}
    {items?.length ? <ul className="host-service-list">
      {items.map(item => {
        const key = JSON.stringify([item.nodeId, item.application]);
        const expanded = selection === key;
        return <li key={key}>
          <div className="host-service-row">
            <div><strong>{item.application}</strong><div className="host-software-muted">{item.nodeName}</div></div>
            <span>{packageNames[item.packageFormat]} · {item.version}</span>
            <button className="sys-admin-link" type="button" aria-expanded={expanded} disabled={busy}
              onClick={() => select(expanded ? "" : key)}>{expanded ? "收起" : admin ? "管理服务" : "查看记录"}</button>
          </div>
          {expanded ? <ServiceOperations key={item.taskId} base={base} item={item} admin={admin}
            transfer={transfer} busy={busy} /> : null}
        </li>;
      })}
    </ul> : null}
  </section>;
}
