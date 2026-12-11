import React, { useEffect, useRef, useState } from "react";
import { ChevronRight, Download, File, Folder, RefreshCw, Upload } from "lucide-react";
import { api, Field, Modal } from "./shared";
import "./delivery-files.css";

const fileName = key => key.replace(/\/$/, "").split("/").at(-1);
const quoteHash = sha256 => `"${sha256}"`;

function displaySize(size) {
  if (size < 1024) return `${size} B`;
  if (size < 1024 * 1024) return `${(size / 1024).toFixed(1)} KiB`;
  return `${(size / 1024 / 1024).toFixed(1)} MiB`;
}

function contentPath(base, key) {
  return base + "/content?" + new URLSearchParams({ key }).toString();
}

export function DeliveryFiles({ environment, close }) {
  const base = "/system/environments/" + encodeURIComponent(environment.id) + "/delivery-files";
  const [location, setLocation] = useState({ prefix: "", page: 1 });
  const [revision, refresh] = useState(0);
  const [view, setView] = useState(null);
  const [operation, setOperation] = useState(null);
  const [formState, setFormState] = useState({ file: null, name: "" });
  const [feedback, setFeedback] = useState({ error: "", status: "" });
  const [busy, setBusy] = useState(false);
  const transfer = useRef(null);
  const { prefix, page } = location;
  const current = view?.prefix === prefix && view?.page === page && view?.revision === revision ? view : null;
  const segments = prefix.split("/").filter(Boolean);

  useEffect(() => {
    const request = new AbortController();
    const query = new URLSearchParams({ prefix, page });
    api(base + "?" + query, { signal: request.signal })
      .then(data => {
        if (!request.signal.aborted) setView({ prefix, page, revision, data });
      })
      .catch(error => {
        if (!request.signal.aborted) setView({ prefix, page, revision, error: error.message });
      });
    return () => request.abort();
  }, [base, page, prefix, revision]);

  useEffect(() => () => transfer.current?.abort(), []);

  function navigate(folder, nextPage = 1) {
    setLocation({ prefix: folder, page: nextPage });
    setOperation(null);
    setFeedback({ error: "", status: "" });
  }

  function begin(next) {
    setOperation(next);
    setFormState({ file: null, name: next.kind === "replace" ? fileName(next.entry.key) : "" });
    setFeedback({ error: "", status: "" });
  }

  async function submit(event) {
    event.preventDefault();
    const deleting = operation.kind === "delete";
    const replacing = operation.kind === "replace";
    const key = operation.entry?.key ?? (prefix + formState.name);
    const file = formState.file;
    if (deleting ? formState.name !== fileName(key) : !file || !formState.name) return;
    if (file && file.size > current.data.maxBytes) {
      setFeedback({ error: `文件超过当前环境的上限 ${current.data.maxBytes.toLocaleString("zh-CN")} 字节。`, status: "" });
      return;
    }
    const headers = operation.entry ? { "If-Match": quoteHash(operation.entry.sha256) } : { "If-None-Match": "*" };
    const request = new AbortController();
    transfer.current = request;
    setBusy(true);
    setFeedback({ error: "", status: "" });
    try {
      const response = await fetch("/api/v1" + contentPath(base, key), {
        credentials: "same-origin",
        method: deleting ? "DELETE" : "PUT",
        headers: deleting ? headers : { ...headers, "Content-Type": "application/octet-stream", "X-File-Size": String(file.size) },
        body: deleting ? undefined : file,
        signal: request.signal,
      });
      if (!response.ok) {
        const detail = await response.json().catch(() => ({}));
        if (response.status === 412) {
          setOperation(null);
          refresh(value => value + 1);
        }
        const errMsg = typeof detail.error === "object" ? detail.error?.message : detail.error;
        throw new Error(errMsg || "交付文件操作失败 " + response.status);
      }
      setOperation(null);
      if (!deleting && !replacing) setLocation({ prefix: key.slice(0, key.lastIndexOf("/") + 1), page: 1 });
      setFeedback({ error: "", status: deleting ? "文件已删除。" : replacing ? "文件已替换。" : "文件已上传。" });
      refresh(value => value + 1);
    } catch (error) {
      if (request.signal.aborted) {
        setFeedback({ error: "", status: "上传已中止，列表正在刷新。" });
        refresh(value => value + 1);
      } else {
        setFeedback({ error: error.message, status: "" });
      }
    } finally {
      setBusy(false);
      transfer.current = null;
    }
  }

  const data = current?.data;
  const entries = data?.entries ?? [];
  const canWrite = data?.canWrite;
  const error = current?.error || feedback.error;

  return <Modal className="sys-admin-modal delivery-library" title={"交付文件 · " + environment.name} close={() => {
    if (!busy) close();
  }}>
    <div className="delivery-library-content">
    {!current && !feedback.status && !error ? <p role="status" className="delivery-library-notice">正在读取交付文件…</p> : null}
    {error ? <p role="alert" className="sys-admin-error">{error}</p> : null}
    {feedback.status ? <p role="status" className="sys-admin-status">{feedback.status}</p> : null}
    {data?.mode === "external" ? <p className="delivery-library-notice">此环境配置了外部 {data.source} 来源。请在该来源中管理交付文件。</p> : null}
    {data?.mode === "unavailable" ? <p className="delivery-library-notice">此环境的内置交付文件库暂不可用。</p> : null}
    {data?.mode === "native" ? <>
      <div className="delivery-library-toolbar">
        <nav aria-label="文件目录" className="delivery-library-crumbs">
          <button type="button" className="sys-admin-link" disabled={busy || !prefix} onClick={() => navigate("")}>交付目录</button>
          {segments.map((name, index) => {
            const folder = segments.slice(0, index + 1).join("/") + "/";
            return <span key={folder}>
              <ChevronRight size={14} aria-hidden="true" />
              {folder === prefix ? <strong aria-current="location">{name}</strong> :
                <button type="button" className="sys-admin-link" disabled={busy} onClick={() => navigate(folder)}>{name}</button>}
            </span>;
          })}
        </nav>
        <div className="delivery-library-buttons">
          <button type="button" className="sys-admin-button" disabled={busy} onClick={() => {
            setOperation(null);
            setFeedback({ error: "", status: "" });
            refresh(value => value + 1);
          }}><RefreshCw size={15} aria-hidden="true" />刷新</button>
          {canWrite ? <button type="button" className="sys-admin-button is-primary" disabled={busy} onClick={() => begin({ kind: "upload" })}>
            <Upload size={15} aria-hidden="true" />上传文件
          </button> : null}
        </div>
      </div>
      {operation && canWrite ? <form className="delivery-library-form" onSubmit={submit}>
        <h3>{operation.kind === "delete" ? "删除文件" : operation.kind === "replace" ? "替换文件" : "上传到当前目录"}</h3>
        {operation.entry ? <p className="delivery-library-version">
          <strong>{operation.entry.key}</strong><span>SHA-256 <code>{operation.entry.sha256}</code></span>
        </p> : null}
        {operation.kind !== "delete" ? <Field label="选择文件">
          <input aria-label="选择文件" type="file" required disabled={busy} onChange={event => {
            const file = event.target.files?.[0] ?? null;
            setFormState(state => ({ ...state, file, name: operation.kind === "upload" ? (file?.name || "") : state.name }));
          }} />
        </Field> : null}
        {operation.kind !== "replace" ? <Field label={operation.kind === "delete" ? "输入完整文件名" : "保存路径（相对当前目录）"}>
          <input value={formState.name} maxLength={4095} required disabled={busy} onChange={event => {
            const name = event.target.value;
            setFormState(state => ({ ...state, name }));
          }} />
        </Field> : null}
        <div className="delivery-library-buttons">
          <button type="button" className="sys-admin-button" onClick={() => {
            if (busy) transfer.current?.abort();
            else setOperation(null);
          }} disabled={busy && operation.kind === "delete"}>{busy && operation.kind !== "delete" ? "中止上传" : "取消"}</button>
          <button type="submit" className="sys-admin-button is-primary" disabled={busy || (
            operation.kind === "delete" ? formState.name !== fileName(operation.entry.key) : !formState.file || !formState.name
          )}>{busy ? "处理中…" : operation.kind === "delete" ? "确认删除" : operation.kind === "replace" ? "确认替换" : "开始上传"}</button>
        </div>
      </form> : null}
      {entries.length ? <ul className="delivery-library-list" aria-label="交付文件列表">
        {entries.map(entry => <li key={entry.key} className="delivery-library-row">
          {entry.folder ? <button type="button" className="delivery-library-name sys-admin-link" disabled={busy} onClick={() => navigate(entry.key)}>
            <Folder size={18} aria-hidden="true" /><span>{fileName(entry.key)}</span>
          </button> : <>
            <div className="delivery-library-name"><File size={18} aria-hidden="true" />
              <div><span>{fileName(entry.key)}</span><small>{displaySize(entry.size)} · {new Date(entry.modified).toLocaleString("zh-CN")}</small></div>
            </div>
            <div className="delivery-library-buttons" role="group" aria-label={fileName(entry.key) + " 操作"}>
              <a className="sys-admin-button" href={"/api/v1" + contentPath(base, entry.key)} download={fileName(entry.key)}>
                <Download size={15} aria-hidden="true" />下载
              </a>
              {canWrite ? <>
                <button type="button" className="sys-admin-button" disabled={busy} onClick={() => begin({ kind: "replace", entry })}>替换</button>
                <button type="button" className="sys-admin-button delivery-library-danger" disabled={busy} onClick={() => begin({ kind: "delete", entry })}>删除</button>
              </> : null}
            </div>
          </>}
        </li>)}
      </ul> : <p className="delivery-library-notice">{page > 1 ? "本页已无文件。" : "此目录暂无交付文件。"}</p>}
      {page > 1 || data.hasMore ? <nav className="delivery-library-buttons delivery-library-page" aria-label="文件分页">
        <button type="button" className="sys-admin-button" disabled={busy || page === 1} onClick={() => navigate(prefix, page - 1)}>上一页</button>
        <span>第 {page} 页</span>
        <button type="button" className="sys-admin-button" disabled={busy || !data.hasMore} onClick={() => navigate(prefix, page + 1)}>下一页</button>
      </nav> : null}
    </> : null}
    </div>
  </Modal>;
}
