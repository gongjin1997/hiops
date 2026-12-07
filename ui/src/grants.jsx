import React, { useEffect, useState } from "react";
import { api, Modal } from "./shared";

export default function Grants({ environmentID, app, close, saved }) {
  const endpoint =
    "/system/environments/" + encodeURIComponent(environmentID) + "/apps/" + encodeURIComponent(app.slug) + "/access";
  const [form, set] = useState(null),
    [err, setErr] = useState(""),
    [busy, setBusy] = useState(false);
  const operators = form?.members.filter(member => member.role === "operator") || [];
  useEffect(() => {
    let alive = true;
    api(endpoint)
      .then((v) => alive && set(v))
      .catch((e) => alive && setErr(e.message));
    return () => {
      alive = false;
    };
  }, [endpoint]);
  async function save(e) {
    e.preventDefault();
    setBusy(true);
    setErr("");
    try {
      const result = await api(endpoint, {
        method: "PUT",
        body: {
          revision: form.revision,
          restricted: form.restricted,
          users: operators.filter(member => member.granted).map(member => member.id),
        },
      });
      saved({ ...app, restricted: form.restricted, revision: result.revision });
      close();
    } catch (e) {
      setErr(e.message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal className="sys-admin-modal" title={app.name + " · 部署授权"} close={() => { if (!busy) close(); }}>
      {form ? (
        <form className="sys-admin-form" onSubmit={save}>
          <label className="check">
            <input
              type="checkbox"
              checked={form.restricted}
              disabled={busy}
              onChange={event => set(current => ({ ...current, restricted: event.target.checked }))}
            />
            仅指定环境操作员可部署
          </label>
          <p>环境管理员有部署权限。调整后的授权适用于新任务。</p>
          {form.restricted ? (
            <fieldset className="sys-admin-grant-members" disabled={busy}>
              <legend>获准部署的环境操作员</legend>
              {operators.length ? operators.map(member => (
                <label key={member.id} className="check">
                  <input type="checkbox" checked={member.granted} onChange={event => {
                    const granted = event.target.checked;
                    set(current => ({
                      ...current,
                      members: current.members.map(item => item.id === member.id ? { ...item, granted } : item),
                    }));
                  }} />
                  {member.username ? member.name + "（" + member.username + "）" : member.name}
                </label>
              )) : <p>当前环境暂无操作员。</p>}
            </fieldset>
          ) : null}
          {err ? <p role="alert" className="sys-admin-error">{err}</p> : null}
          <footer>
            <button type="button" className="sys-admin-button" onClick={close} disabled={busy}>取消</button>
            <button className="sys-admin-button is-primary" disabled={busy}>保存授权</button>
          </footer>
        </form>
      ) : (
        <div className="sys-admin-form">
          {err ? <p role="alert" className="sys-admin-error">{err}</p> : <p role="status">正在读取部署授权…</p>}
        </div>
      )}
    </Modal>
  );
}
