import React, { useState } from "react";
import { api } from "./shared";
import { authLink } from "./entry-path";
import "./login-skin.css";

// Outline icons used by the released account and password fields.
const userIcon = "M858.5 763.6a374 374 0 00-80.6-119.5 375.63 375.63 0 00-119.5-80.6c-.4-.2-.8-.3-1.2-.5C719.5 518 760 444.7 760 362c0-137-111-248-248-248S264 225 264 362c0 82.7 40.5 156 102.8 201.1-.4.2-.8.3-1.2.5-44.8 18.9-85 46-119.5 80.6a375.63 375.63 0 00-80.6 119.5A371.7 371.7 0 00136 901.8a8 8 0 008 8.2h60c4.4 0 7.9-3.5 8-7.8 2-77.2 33-149.5 87.8-204.3 56.7-56.7 132-87.9 212.2-87.9s155.5 31.2 212.2 87.9C779 752.7 810 825 812 902.2c.1 4.4 3.6 7.8 8 7.8h60a8 8 0 008-8.2c-1-47.8-10.9-94.3-29.5-138.2zM512 534c-45.9 0-89.1-17.9-121.6-50.4S340 407.9 340 362c0-45.9 17.9-89.1 50.4-121.6S466.1 190 512 190s89.1 17.9 121.6 50.4S684 316.1 684 362c0 45.9-17.9 89.1-50.4 121.6S557.9 534 512 534z";
const lockIcon = "M832 464H332V240c0-30.9 25.1-56 56-56h248c30.9 0 56 25.1 56 56v68c0 4.4 3.6 8 8 8h56c4.4 0 8-3.6 8-8v-68c0-70.7-57.3-128-128-128H388c-70.7 0-128 57.3-128 128v224h-68c-17.7 0-32 14.3-32 32v384c0 17.7 14.3 32 32 32h640c17.7 0 32-14.3 32-32V496c0-17.7-14.3-32-32-32zm-40 376H232V536h560v304zM484 701v53c0 4.4 3.6 8 8 8h40c4.4 0 8-3.6 8-8v-53a48.01 48.01 0 10-56 0z";

function AuthField({ label, name, placeholder, password, autoComplete, minLength }) {
  return (
    <label className="auth-control">
      <svg aria-hidden="true" viewBox="64 64 896 896">
        <path d={password ? lockIcon : userIcon} />
      </svg>
      <input aria-label={label} name={name} type={password ? "password" : "text"}
        placeholder={placeholder} required autoComplete={autoComplete} minLength={minLength} />
    </label>
  );
}

function AuthFrame({ activation, children }) {
  return (
    <main className="published-auth" aria-label="LiveOps 账号">
      <div className="auth-layout">
        <div className="auth-art" aria-hidden="true">
          <img src="/liveops/ui/login-illustration.png" width="547" height="495" alt="" />
        </div>
        <section aria-label={activation ? "激活账号或重设密码" : "登录"}
          className={activation ? "auth-card is-activation" : "auth-card"}>
          <nav aria-label="账号服务" className="auth-tabs">
            <a href={authLink("/liveops/login")} aria-current={!activation ? "page" : undefined}>账号登录</a>
            <a href={authLink("/liveops/activate")} aria-current={activation ? "page" : undefined}>账号激活</a>
          </nav>
          {children}
          <div className="auth-secondary">
            <a href={authLink(activation ? "/liveops/login" : "/liveops/activate")}>{activation ? "返回登录" : "重设密码"}</a>
          </div>
        </section>
      </div>
    </main>
  );
}

export function SignIn({ onUser, issue }) {
  const [error, setError] = useState(issue || "");
  const [busy, setBusy] = useState(false);

  async function submit(event) {
    event.preventDefault();
    const body = Object.fromEntries(new FormData(event.currentTarget));
    setBusy(true);
    setError("");
    try {
      const user = await api("/login", { method: "POST", body });
      await onUser(user);
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <AuthFrame>
      <form onSubmit={submit} className="auth-form-body">
        <AuthField name="username" label="账号" placeholder="用户账号" autoComplete="username" />
        <AuthField name="password" label="密码" placeholder="登录密码" password autoComplete="current-password" />
        {error && <p role="alert" className="auth-error">{error}</p>}
        {new URLSearchParams(location.search).get("activated") === "1" &&
          <p role="status" className="auth-note">密码已设置，请登录。</p>}
        <button className="auth-submit" type="submit" aria-label="登录" disabled={busy}>登 录</button>
      </form>
    </AuthFrame>
  );
}

export function Activate() {
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  async function submit(event) {
    event.preventDefault();
    const { code, password, confirm } = Object.fromEntries(new FormData(event.currentTarget));
    if (password !== confirm) {
      setError("两次输入的密码不同");
      return;
    }
    setBusy(true);
    setError("");
    try {
      await api("/account/activate", { method: "POST", body: { code: code.trim(), password } });
      const next = new URL(authLink("/liveops/login"), location.origin);
      next.searchParams.set("activated", "1");
      location.replace(next.pathname + next.search);
    } catch (err) {
      setError(err.message);
      setBusy(false);
    }
  }

  return (
    <AuthFrame activation>
      <form onSubmit={submit} className="auth-form-body">
        <p className="auth-note">输入管理员交给你的一次性码，激活账号或重设密码。</p>
        <AuthField name="code" label="一次性码" placeholder="一次性码" autoComplete="one-time-code" />
        <AuthField name="password" label="新密码" placeholder="新密码（至少 15 个字符）" password autoComplete="new-password" minLength={15} />
        <AuthField name="confirm" label="确认密码" placeholder="确认密码" password autoComplete="new-password" />
        {error && <p role="alert" className="auth-error">{error}</p>}
        <button className="auth-submit" type="submit" disabled={busy}>保存密码</button>
      </form>
    </AuthFrame>
  );
}
