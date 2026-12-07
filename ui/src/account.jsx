import React, { useState } from "react";
import { Modal, api, Field } from "./shared";

export default function Account({ mode, close, onSessionEnded }) {
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const password = mode === "password";
  const title = password ? "修改密码" : "退出全部设备";

  async function submit(e) {
    e.preventDefault();
    setBusy(true);
    setErr("");
    try {
      await api("/account/" + mode, {
        method: "POST",
        body: password ? Object.fromEntries(new FormData(e.currentTarget)) : undefined,
      });
      onSessionEnded();
    } catch (x) {
      setErr(x.message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal title={title} className="account-modal" close={() => { if (!busy) close(); }}>
      <div className="account-dialog">
        <form onSubmit={submit}>
          {password ? (
            <>
              <Field label="当前密码">
                <input type="password" name="current" autoComplete="current-password" required autoFocus />
              </Field>
              <Field label="新密码">
                <input type="password" name="new" autoComplete="new-password" minLength={15} placeholder="至少 15 个字符" required />
              </Field>
            </>
          ) : (
            <p>确认撤销此账号的所有已登录会话？</p>
          )}
          {err ? <p className="account-error" role="alert">{err}</p> : null}
          <footer>
            <button type="button" className="account-secondary" disabled={busy} onClick={close}>取消</button>
            <button className="account-primary" disabled={busy}>确认并重新登录</button>
          </footer>
        </form>
      </div>
    </Modal>
  );
}
