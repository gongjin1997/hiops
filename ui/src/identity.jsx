import "./account-center.css";
import React, { useEffect, useState } from "react";
import { ArrowRight, Home, Plus, ShieldCheck, UserRound } from "lucide-react";
import { api, Field, Modal } from "./shared";
import Account from "./account";
import { Activate, SignIn } from "./login-skin";
import { accountHome, environmentHome, landingPage, loginTarget, portalHome, systemHome } from "./entry-path";

const states = { active: "已启用", pending: "待设密码", disabled: "已停用" };
async function resume(user, options) {
  const target = loginTarget();
  const path = new URL(target, location.origin).pathname;
  if (path === accountHome || (user.isAdmin && path === systemHome)) {
    location.replace(target);
    return;
  }
  const environments = await api("/environments", options);
  const allowed = path === systemHome ? environments.some(env => env.role === "admin") : environments.length > 0;
  location.replace(target && allowed ? target : landingPage(user, environments));
}

export function Directory({ user }) {
  const [accounts, setAccounts] = useState(null);
  const [credential, setCredential] = useState(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [pending, setPending] = useState(null);

  useEffect(() => {
    let active = true;
    api("/accounts")
      .then(result => { if (active) setAccounts(result); })
      .catch(e => { if (active) setError(e.message); });
    return () => { active = false; };
  }, []);

  async function commit(path, method, body) {
    setBusy(true);
    setError("");
    try {
      const result = await api(path, { method, body });
      setCredential(result.code ? result : null);
      try {
        setAccounts(await api("/accounts"));
      } catch (e) {
        setError(e.message);
      }
      setPending(null);
      return true;
    } catch (e) {
      setError(e.message);
      return false;
    } finally {
      setBusy(false);
    }
  }

  async function create(event) {
    event.preventDefault();
    const form = event.currentTarget;
    const { username, name, platformAdmin } = Object.fromEntries(new FormData(form));
    if (await commit("/accounts", "POST", { username, name, isAdmin: !!platformAdmin })) form.reset();
  }

  function requestChange(account, { label, description, method, suffix = "", body }) {
    const path = "/accounts/" + encodeURIComponent(account.id) + suffix;
    setError("");
    setPending({ account, label, description, request: [path, method, body] });
  }

  return (
    <section id="platform-accounts" className="account-panel" aria-labelledby="platform-accounts-title">
      <h2 id="platform-accounts-title" className="account-table-title">平台账号</h2>
      <form onSubmit={create} className="account-create">
        <Field label="登录名"><input name="username" required autoComplete="off" /></Field>
        <Field label="显示姓名"><input name="name" required /></Field>
        <label className="account-checkbox"><input type="checkbox" name="platformAdmin" />平台管理员</label>
        <button className="account-primary" disabled={busy || (!accounts && !error)}>
          <Plus size={16} aria-hidden="true" />开通账号
        </button>
      </form>
      {error && !pending ? <p role="alert" className="account-error">{error}</p> : null}
      {credential ? (
        <aside className="account-code" aria-label="一次性码">
          <strong>{credential.account.username} 的一次性码</strong>
          <code>{credential.code}</code>
          <p>有效至 {new Date(credential.expiresAt).toLocaleString()}。将此码单独交给本人，在「激活账号或重设密码」中使用。</p>
          <button type="button" className="account-action" onClick={() => setCredential(null)}>收起</button>
        </aside>
      ) : null}
      <div className="account-table">
        <table aria-labelledby="platform-accounts-title">
          <thead><tr>
            <th scope="col"><span className="account-table-wide-label">登录名</span><span className="account-table-compact-label">账号</span></th>
            <th scope="col" className="account-table-detail">姓名</th>
            <th scope="col" className="account-table-detail">平台角色</th>
            <th scope="col" className="account-table-detail">状态</th>
            <th scope="col">操作</th>
          </tr></thead>
          <tbody>
            {accounts?.length ? accounts.map(account => {
              const disabled = account.status === "disabled";
              const platformRole = account.isAdmin ? "平台管理员" : "成员";
              const status = <span className="account-status" data-status={account.status}>{states[account.status] || "—"}</span>;
              return (
                <tr key={account.id}>
                  <td>
                    <strong>{account.username}</strong>
                    <div className="account-table-compact-detail">
                      <span>{account.name}</span>
                      <span>{platformRole}</span>
                      {status}
                    </div>
                  </td>
                  <td className="account-table-detail">{account.name}</td>
                  <td className="account-table-detail">{platformRole}</td>
                  <td className="account-table-detail">{status}</td>
                  <td>
                    {account.id !== user.id ? (
                      <div className="account-actions">
                        <button type="button" className="account-action" aria-haspopup="dialog" disabled={busy} onClick={() => requestChange(account, {
                          label: disabled ? "恢复账号" : "停用账号",
                          description: disabled ? "允许本人重新登录或完成激活。" : "当前会话和未使用的一次性码将立即失效。",
                          method: "PATCH",
                          body: { enabled: disabled },
                        })}>{disabled ? "恢复" : "停用"}</button>
                        {!disabled ? (
                          <button type="button" className="account-action" aria-haspopup="dialog" disabled={busy} onClick={() => requestChange(account, {
                            label: "签发一次性码",
                            description: "旧码、当前口令及现有会话将失效。",
                            method: "POST",
                            suffix: "/credential",
                          })}>签发一次性码</button>
                        ) : null}
                        <button type="button" className="account-action" aria-haspopup="dialog" disabled={busy} onClick={() => requestChange(account, {
                          label: account.isAdmin ? "撤销平台管理员权限" : "授予平台管理员权限",
                          description: account.isAdmin ? "此账号将失去平台账号管理权限。" : "此账号可以管理平台账号。",
                          method: "PATCH",
                          body: { isAdmin: !account.isAdmin },
                        })}>{account.isAdmin ? "撤销平台管理员" : "设为平台管理员"}</button>
                      </div>
                    ) : "—"}
                  </td>
                </tr>
              );
            }) : !error ? (
              <tr><td colSpan="5" className="account-table-message" role="status">{accounts ? "暂无平台账号" : "正在读取平台账号…"}</td></tr>
            ) : null}
          </tbody>
        </table>
      </div>
      {pending ? (
        <Modal title="确认账号操作" className="account-modal" close={() => { if (!busy) setPending(null); }}>
          <div className="account-dialog">
            <strong>{pending.label} · {pending.account.username}</strong>
            <p>{pending.description}</p>
            {error ? <p role="alert" className="account-error">{error}</p> : null}
            <footer>
              <button type="button" className="account-secondary" disabled={busy} onClick={() => setPending(null)}>取消</button>
              <button type="button" className="account-primary" disabled={busy} onClick={() => commit(...pending.request)}>确认操作</button>
            </footer>
          </div>
        </Modal>
      ) : null}
    </section>
  );
}

export default function Identity() {
  const [state, setState] = useState({ loading: true });
  const [environments, setEnvironments] = useState(null);
  const [accountAction, setAccountAction] = useState("");
  const activation = location.pathname === "/liveops/activate";
  const account = [accountHome, accountHome + "/"].includes(location.pathname);
  useEffect(() => {
    document.title = (activation ? "账号激活" : account ? "账号中心" : "账号登录") + " · LiveOps";
    if (activation) return;
    const request = new AbortController();
    const options = { signal: request.signal };
    api("/bootstrap", options).then(async ({ user }) => {
      if (user && !account) {
        await resume(user, options);
        return;
      }
      if (!user && account) {
        location.replace("/liveops/login?returnTo=" + encodeURIComponent(accountHome));
        return;
      }
      setState({ user });
      if (user) setEnvironments(await api("/environments", options));
    }).catch(error => {
      if (error.name !== "AbortError") setState(current => ({ ...current, loading: false, error: error.message }));
    });
    return () => request.abort();
  }, [account, activation]);
  if (activation) return <Activate />;
  if (state.loading) return <main className="splash" role="status">正在读取账号…</main>;
  if (!state.user) return <SignIn onUser={resume} issue={state.error} />;
  async function logout() {
    try {
      await api("/logout", { method: "POST" });
      location.replace("/liveops/login");
    } catch (error) {
      setState(current => ({ ...current, error: error.message }));
    }
  }
  const user = state.user;
  const home = environments ? landingPage(user, environments) : portalHome;
  return (
    <div className="account-center">
      <header className="account-header">
        <a className="account-home" href={home === accountHome ? portalHome : home}>
          <span className="account-logo"><img src="/liveops/common/header/images/HORIZ_icon.svg" alt="" width="40" height="26" /></span>
          <span className="account-home-label">{home === environmentHome ? "系统管理" : "运维门户"} <ArrowRight size={15} aria-hidden="true" /></span>
        </a>
        <div className="account-session">
          <span className="account-session-user" title={user.username}><UserRound size={16} aria-hidden="true" /><span>{user.username}</span></span>
          <button type="button" onClick={logout}>退出登录</button>
        </div>
      </header>
      <div className="account-layout">
        <aside className="account-sidebar">
          <div className="account-sidebar-title"><Home size={16} aria-hidden="true" />账号设置</div>
          <nav aria-label="账号导航">
            <a href={accountHome} aria-current="page"><UserRound size={16} aria-hidden="true" />个人账号</a>
            {user.isAdmin ? <a href={systemHome + "#/admin/user"}><ShieldCheck size={16} aria-hidden="true" />账号与权限管理</a> : null}
          </nav>
        </aside>
        <main className="account-main">
          <h1>账号中心</h1>
          {state.error ? <p className="account-panel account-error" role="alert">{state.error}</p> : null}
          {home === accountHome ? <section className="account-panel" aria-labelledby="account-environment-title">
            <h2 id="account-environment-title">尚未获得环境授权</h2>
            <p>请联系平台管理员或对应的环境管理员开通访问权限。</p>
            <a className="account-action account-portal-retry" href={portalHome}>重新尝试进入运维门户</a>
          </section> : null}
          <section className="account-panel" aria-labelledby="account-details-title">
            <h2 id="account-details-title">账号资料</h2>
            <dl className="account-details">
              <dt>姓名</dt><dd>{user.name}</dd>
              <dt>登录名</dt><dd>{user.username}</dd>
            </dl>
          </section>
          <section className="account-panel" aria-labelledby="account-security-title">
            <h2 id="account-security-title">账号安全</h2>
            <div className="account-security-actions">
              <button type="button" className="account-primary" aria-haspopup="dialog" onClick={() => setAccountAction("password")}>修改密码</button>
              <button type="button" className="account-secondary" aria-haspopup="dialog" onClick={() => setAccountAction("revoke")}>退出全部设备</button>
            </div>
          </section>
        </main>
      </div>
      {accountAction ? <Account mode={accountAction} close={() => setAccountAction("")} onSessionEnded={() => location.replace("/liveops/login")} /> : null}
    </div>
  );
}
