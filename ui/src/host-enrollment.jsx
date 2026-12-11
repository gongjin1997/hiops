import React, { useEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";
import { api, Field, Modal } from "./shared";

const enrollmentStates = {
  issued: "待接入",
  claimed: "待启动",
  online: "已确认",
  revoked: "已失效（已撤销）",
  expired: "已失效（已过期）",
};
const ticketFile = "hiops-enrollment.json";
const accessDenied = "当前账号已无接入权限，请确认登录状态和所属环境的管理员权限。";
const denied = failure => [401, 403].includes(failure.status);

async function installAsset(environmentID, name, address, target, signal) {
  const response = await fetch("/liveops/cmdb/api/host/installAgent", {
    method: "POST", credentials: "same-origin", signal, cache: "no-store",
    headers: { "Content-Type": "application/json", "X-HiOPS-Environment": environmentID },
    body: JSON.stringify({ hostName: name, hostIp: address, environment: target }),
  });
  const result = await response.json().catch(() => ({}));
  if (!response.ok || result.code !== 200) {
    const errMsg = typeof result.error === "object" ? result.error?.message : result.error;
    const error = new Error(result.msg || errMsg || "资产接入请求失败。");
    error.status = response.status;
    throw error;
  }
  return result.data;
}

function createTicket(row) {
  return {
    version: 1,
    server: location.origin,
    id: row.id,
    nodeId: row.nodeId,
    name: row.name,
    address: row.address,
    environment: row.environment,
    expiresAt: row.expiresAt,
    token: row.token,
  };
}

function Ticket({ ticket, agentPath, dismiss }) {
  const json = JSON.stringify(ticket, null, 2) + "\n";
  const httpFlag = location.protocol === "http:" ? " --allow-http" : "";
  const command = "/opt/hiops-agent/hiops-agent enroll" + httpFlag;

  function download() {
    const url = URL.createObjectURL(new Blob([json], { type: "application/json" }));
    const link = document.createElement("a");
    link.href = url;
    link.download = ticketFile;
    link.click();
    setTimeout(() => URL.revokeObjectURL(url), 0);
  }

  return <div className="host-enrollment-ticket" aria-labelledby="host-enrollment-ticket-title">
    <h3 id="host-enrollment-ticket-title">一次性凭证</h3>
    <p>凭证仅在此处显示，{new Date(ticket.expiresAt).toLocaleString("zh-CN")} 到期。</p>
    <p>登录目标 Linux 主机，进入发行包的解压目录。也可下载 Go Agent，在目标机执行 <code>install -D -m 0755 hiops-agent /opt/hiops-agent/hiops-agent</code>。</p>
    <p>将凭证安全传送到目标机后，在该目录执行。</p>
    <pre><code>{"chmod 600 " + ticketFile + "\n" + command + " --ticket-file " + ticketFile}</code></pre>
    <p>也可使用 <code>{command + " < " + ticketFile}</code> 从私密文件重定向标准输入。请保护凭证文件，避免将凭证写入命令参数、网址或日志，使用后删除文件。{httpFlag ? "明文 HTTP 仅用于可信局域网。" : ""}</p>
    <Field label="凭证 JSON"><textarea value={json} rows={4} readOnly autoComplete="off" spellCheck={false} /></Field>
    <div className="host-enrollment-actions">
      <a className="sys-admin-button" href={agentPath} download="hiops-agent">下载 Go Agent</a>
      <button className="sys-admin-button" type="button" onClick={download}>下载凭证 JSON</button>
      <button className="sys-admin-button" type="button" onClick={dismiss}>收起凭证</button>
    </div>
  </div>;
}

export function HostEnrollment({ path, target, cmdbAsset, environmentID, onOnline }) {
  const [rows, setRows] = useState(null);
  const [revision, refresh] = useState(0);
  const [ticket, setTicket] = useState(null);
  const [pending, setPending] = useState(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [readError, setReadError] = useState("");
  const [status, setStatus] = useState("");
  const operation = useRef(null);
  const online = useRef(null);

  useEffect(() => {
    function hide() {
      operation.current?.abort();
      operation.current = null;
      flushSync(() => { setTicket(null); setBusy(false); setPending(null); });
    }
    window.addEventListener("pagehide", hide);
    return () => {
      window.removeEventListener("pagehide", hide);
      operation.current?.abort();
      operation.current = null;
    };
  }, []);

  useEffect(() => {
    if (!ticket) return;
    const timer = setTimeout(() => setTicket(null), Math.max(0, Date.parse(ticket.expiresAt) - Date.now()));
    return () => clearTimeout(timer);
  }, [ticket]);

  useEffect(() => {
    const controller = new AbortController();
    let timer;

    async function read() {
      try {
        const result = await api(path, { signal: controller.signal, cache: "no-store" });
        if (controller.signal.aborted) return;
        const scoped = (result.items || []).filter(item => item.environment === target.slug);
        const onlineIDs = new Set(scoped.filter(item => item.status === "online").map(item => item.id));
        if (online.current && [...onlineIDs].some(id => !online.current.has(id))) onOnline();
        online.current = onlineIDs;
        setRows(scoped);
        setReadError("");
        setTicket(current => {
          if (!current) return null;
          const updated = scoped.find(item => item.id === current.id);
          return updated && updated.status !== "issued" ? null : current;
        });
      } catch (failure) {
        if (controller.signal.aborted) return;
        setRows(null);
        setTicket(null);
        if (denied(failure)) {
          operation.current?.abort();
          operation.current = null;
          setBusy(false);
          setPending(null);
        }
        setReadError(denied(failure) ? accessDenied : "读取接入记录失败，请稍候重试。");
      } finally {
        if (!controller.signal.aborted) timer = setTimeout(read, 4000);
      }
    }

    read();
    return () => { controller.abort(); clearTimeout(timer); };
  }, [path, target.slug, onOnline, revision]);

  async function submit(event) {
    event.preventDefault();
    if (operation.current || !rows) return;
    const form = event.currentTarget;
    const values = new FormData(form);
    const name = values.get("name").trim();
    const address = values.get("address").trim();
    if (!name || !address) {
      setError("请输入目标主机的实际主机名和 IP 地址。");
      return;
    }
    await mutate(signal => cmdbAsset
      ? installAsset(environmentID, name, address, target.slug, signal)
      : api(path, { method: "POST", body: { name, address, environment: target.slug }, signal, cache: "no-store" }), row => {
      if (cmdbAsset && row.status === "online") {
        setStatus("主机已纳管，无需重复安装。");
        onOnline();
        return;
      }
      if (cmdbAsset && row.status === "queued") {
        setStatus("已提交节点安装，等待实际回执。请求单号 " + row.requestId);
        return;
      }
      if (!row.token || row.status !== "issued" || row.environment !== target.slug) {
        throw new Error("凭证签发响应无效，请查看接入记录。");
      }
      setTicket(createTicket(row));
      form.reset();
    });
  }

  async function mutate(request, after) {
    if (operation.current) return;
    const controller = new AbortController();
    operation.current = controller;
    setBusy(true);
    setError("");
    setStatus("");
    setTicket(null);
    try {
      const row = await request(controller.signal);
      if (!controller.signal.aborted) {
        after(row);
        refresh(value => value + 1);
      }
    } catch (failure) {
      if (!controller.signal.aborted) {
        setError(denied(failure) ? accessDenied : failure.message);
        if (denied(failure)) {
          setRows(null);
          setPending(null);
        }
        refresh(value => value + 1);
      }
    } finally {
      if (operation.current === controller) {
        operation.current = null;
        setBusy(false);
      }
    }
  }

  return <>
    <p className="host-software-muted">{cmdbAsset ? "正在接入选中的 CMDB 资产。Agent 首次上报后，可在“安装软件”中选择此主机。" :
      "输入目标主机的实际主机名和网卡 IP。Agent 首次上报后，可在“安装软件”中选择此主机。"}</p>
    {readError ? <p className="sys-admin-error" role="alert">{readError}</p> : null}
    {error && !pending ? <p className="sys-admin-error" role="alert">{error}</p> : null}
    {status ? <p className="sys-admin-status" role="status">{status}</p> : null}
    <form className="host-software-form" onSubmit={submit} autoComplete="off">
      <fieldset className="host-software-fieldset" disabled={!rows || busy}>
        <div className="host-software-fields">
          <Field label="主机名"><input name="name" defaultValue={cmdbAsset?.name} readOnly={Boolean(cmdbAsset)} maxLength={253} required /></Field>
          <Field label="主机 IP"><input name="address" defaultValue={cmdbAsset?.address} readOnly={Boolean(cmdbAsset)} maxLength={45} required /></Field>
        </div>
        <button type="submit" className="sys-admin-button is-primary">{cmdbAsset ? "接入选中资产" : "签发一次性凭证"}</button>
      </fieldset>
    </form>
    {ticket ? <Ticket ticket={ticket} agentPath={"/api/v1" + path + "/agent"} dismiss={() => setTicket(null)} /> : null}
    <h3>接入记录</h3>
    {rows ? <div className="host-software-scroll">
      <table className="sys-admin-table host-enrollment-table">
        <thead><tr><th scope="col">主机</th><th scope="col">状态</th><th scope="col">凭证到期</th><th scope="col">操作</th></tr></thead>
        <tbody>{rows.map(row => <tr key={row.id}>
          <td>{row.name}<small>{row.address}</small></td>
          <td><span className={"host-software-state state-" + row.status}>{enrollmentStates[row.status] || row.status}</span>
            <time className="host-enrollment-compact-time" dateTime={row.expiresAt}>{new Date(row.expiresAt).toLocaleString("zh-CN")}</time>
          </td>
          <td><time dateTime={row.expiresAt}>{new Date(row.expiresAt).toLocaleString("zh-CN")}</time></td>
          <td>{row.status === "issued"
            ? <button type="button" className="sys-admin-link" disabled={busy} aria-label={"撤销 " + row.name}
                onClick={() => { setError(""); setPending(row); }}>撤销</button>
            : "—"}</td>
        </tr>)}
        {!rows.length ? <tr><td colSpan={4}>此目标环境暂无接入记录。</td></tr> : null}</tbody>
      </table>
    </div> : !readError ? <p className="host-software-muted" role="status">正在读取接入记录…</p> : null}
    {pending ? <Modal title="撤销接入凭证" className="sys-admin-dialog" close={() => { if (!busy) setPending(null); }}>
      <form className="sys-admin-form" onSubmit={event => {
        event.preventDefault();
        mutate(signal => api(path + "/" + encodeURIComponent(pending.id) + "/revoke", {
          method: "POST", signal, cache: "no-store",
        }), () => setPending(null));
      }}>
        <p>{pending.name}（{pending.address}）的凭证将失效。</p>
        {error ? <p className="sys-admin-error" role="alert">{error}</p> : null}
        <footer>
          <button type="button" className="sys-admin-button" disabled={busy} onClick={() => setPending(null)}>返回</button>
          <button className="sys-admin-button is-primary" disabled={busy}>确认撤销</button>
        </footer>
      </form>
    </Modal> : null}
  </>;
}
