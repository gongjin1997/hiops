// 登录与账号激活页（DESIGN.md 7.9 / 17-login.png，P9 认证页：左侧主张与能力、右侧可见标签表单，支持 OIDC/LDAP 条件显示与双因素码）。
import React, { useEffect, useState } from "react";
import { Alert, Button, FormField, Icon, Input, Tabs } from "../../components";
import { BrandLogo } from "../../app/AppShell";
import { api } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useRouter } from "../../lib/router";
import { brand } from "../../i18n/zh-CN";

export default function LoginPage({ mode = "login" }) {
  const { navigate, search } = useRouter();
  const { loadSession } = useAuth();
  const [tab, setTab] = useState(mode === "activate" ? "activate" : "login");
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [totpCode, setTotpCode] = useState("");
  const [needMfa, setNeedMfa] = useState(false);
  const [showPwd, setShowPwd] = useState(false);

  // 激活表单
  const [code, setCode] = useState("");
  const [newPwd, setNewPwd] = useState("");
  const [confirmPwd, setConfirmPwd] = useState("");

  // SSO 提供商（按条件显示，DESIGN.md 2.7）
  const [sso, setSso] = useState({ oidc: false, ldap: false });
  const [ldapMode, setLdapMode] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const sp = new URLSearchParams(search);
  const activated = sp.get("activated") === "1";

  useEffect(() => {
    setTab(mode === "activate" ? "activate" : "login");
    setError("");
  }, [mode]);

  useEffect(() => {
    api.get("/sso/providers")
      .then((res) => {
        const list = Array.isArray(res) ? res : res?.providers || [];
        const oidc = Boolean(res?.oidcEnabled || list.some((p) => (p.kind || p.type) === "oidc" && p.enabled !== false));
        const ldap = Boolean(res?.ldapEnabled || list.some((p) => (p.kind || p.type) === "ldap" && p.enabled !== false));
        setSso({ oidc, ldap });
      })
      .catch(() => {});
  }, []);

  async function handleLogin(e) {
    e.preventDefault();
    if (!username.trim() || !password) {
      setError("请输入登录名和密码");
      return;
    }
    setBusy(true);
    setError("");
    try {
      const endpoint = ldapMode ? "/sso/ldap/login" : "/login";
      const payload = { username: username.trim(), password };
      if (needMfa && totpCode.trim()) payload.totpCode = totpCode.trim();
      await api.post(endpoint, payload);
      const loaded = await loadSession();
      const next = sp.get("next");
      if (next && next.startsWith("/") && !next.startsWith("//")) {
        navigate(next, { replace: true });
        return;
      }
      const envs = loaded?.envs || [];
      const selected = envs.find((en) => en.selected) || envs[0];
      if (selected) {
        navigate(`/console/env/${encodeURIComponent(selected.id)}/home`, { replace: true });
      } else if (loaded?.me?.isAdmin) {
        navigate("/console/admin/environments", { replace: true });
      } else {
        navigate("/account/profile", { replace: true });
      }
    } catch (err) {
      if (err?.code === "mfa_required" || /双因素|TOTP|验证码/i.test(err?.message || "")) {
        setNeedMfa(true);
      }
      setError(err.message || "登录失败");
    } finally {
      setBusy(false);
    }
  }

  async function handleActivate(e) {
    e.preventDefault();
    if (!code.trim()) {
      setError("请输入管理员签发的一次性码");
      return;
    }
    if (newPwd.length < 15 || newPwd.length > 128) {
      setError("新密码长度须在 15 至 128 个字符之间");
      return;
    }
    if (newPwd !== confirmPwd) {
      setError("两次输入的新密码不一致");
      return;
    }
    setBusy(true);
    setError("");
    try {
      await api.post("/account/activate", { code: code.trim(), password: newPwd });
      navigate("/login?activated=1", { replace: true });
    } catch (err) {
      setError(err.message || "激活失败");
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="auth-page">
      <aside className="auth-aside" aria-label="平台简介">
        <div className="auth-aside-inner">
          <div className="auth-brand" style={{ marginBottom: 0 }}>
            <BrandLogo />
            <span>{brand.fullName}</span>
          </div>
          <h2>{brand.claim}</h2>
          <div className="auth-aside-list">
            {brand.highlights.map((item) => (
              <div key={item.title} className="auth-aside-item">
                <span className="tile"><Icon name="shield" size={20} /></span>
                <div>
                  <div className="title">{item.title}</div>
                  <div className="desc-text">{item.desc}</div>
                </div>
              </div>
            ))}
          </div>
        </div>
      </aside>

      <section className="auth-main" aria-label={tab === "login" ? "登录" : "账号激活"}>
        <div className="auth-brand">
          <BrandLogo />
          <span>{brand.shortName}</span>
        </div>

        <Tabs
          activeKey={tab}
          onChange={(k) => {
            setTab(k);
            setError("");
            navigate(k === "activate" ? "/activate" : "/login", { replace: true });
          }}
          items={[
            { key: "login", label: "账号登录" },
            { key: "activate", label: "账号激活" },
          ]}
        />

        <div style={{ marginTop: 24 }}>
          {activated && tab === "login" ? (
            <Alert tone="success" className="field">密码已设置完成，请使用新密码登录。</Alert>
          ) : null}
          {error ? (
            <Alert tone="error" className="field">{error}</Alert>
          ) : null}

          {tab === "login" ? (
            <form onSubmit={handleLogin}>
              <FormField label="登录名" required>
                <Input
                  size="lg"
                  name="username"
                  autoComplete="username"
                  placeholder="请输入登录名"
                  value={username}
                  onChange={(e) => setUsername(e.target.value)}
                />
              </FormField>
              <FormField label="密码" required>
                <Input
                  size="lg"
                  name="password"
                  type={showPwd ? "text" : "password"}
                  autoComplete="current-password"
                  placeholder="请输入密码"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  suffix={(
                    <button
                      type="button"
                      className="btn icon sm"
                      aria-label={showPwd ? "隐藏密码" : "显示密码"}
                      onClick={() => setShowPwd((v) => !v)}
                    >
                      <Icon name={showPwd ? "eye-off" : "eye"} size={16} />
                    </button>
                  )}
                />
              </FormField>
              {needMfa ? (
                <FormField label="双因素验证码" required help="请输入身份验证器中的 6 位动态码或恢复码。">
                  <Input
                    size="lg"
                    name="totpCode"
                    autoComplete="one-time-code"
                    placeholder="6 位验证码"
                    value={totpCode}
                    onChange={(e) => setTotpCode(e.target.value)}
                  />
                </FormField>
              ) : null}
              <div style={{ marginTop: 24 }}>
                <Button type="submit" variant="primary" size="lg" loading={busy} style={{ width: "100%" }}>
                  {ldapMode ? "LDAP 登录" : "登录"}
                </Button>
              </div>
              {sso.oidc || sso.ldap ? (
                <div style={{ marginTop: 12, display: "flex", gap: 8 }}>
                  {sso.oidc ? (
                    <a href="/api/v1/sso/oidc/start" className="btn lg" style={{ flex: 1 }}>
                      单点登录（OIDC）
                    </a>
                  ) : null}
                  {sso.ldap ? (
                    <Button size="lg" style={{ flex: 1 }} onClick={() => setLdapMode((v) => !v)}>
                      {ldapMode ? "切换为本地账号登录" : "使用 LDAP 登录"}
                    </Button>
                  ) : null}
                </div>
              ) : null}
              <div className="auth-footer-links">
                <span>忘记密码请联系平台管理员签发一次性码</span>
                <Button variant="link" onClick={() => navigate("/activate")}>重设密码</Button>
              </div>
            </form>
          ) : (
            <form onSubmit={handleActivate}>
              <Alert tone="info" className="field">
                输入管理员交给你的一次性码，用于激活新账号或重设密码。
              </Alert>
              <FormField label="一次性码" required>
                <Input
                  size="lg"
                  name="code"
                  autoComplete="one-time-code"
                  placeholder="请输入一次性码"
                  value={code}
                  onChange={(e) => setCode(e.target.value)}
                />
              </FormField>
              <FormField
                label="新密码"
                required
                help={`长度 15–128 个字符（当前 ${newPwd.length} 个字符），需包含大小写字母、数字与符号。`}
              >
                <Input
                  size="lg"
                  type="password"
                  name="newPassword"
                  autoComplete="new-password"
                  placeholder="至少 15 个字符"
                  value={newPwd}
                  onChange={(e) => setNewPwd(e.target.value)}
                />
              </FormField>
              <FormField label="确认新密码" required>
                <Input
                  size="lg"
                  type="password"
                  name="confirmPassword"
                  autoComplete="new-password"
                  placeholder="再次输入新密码"
                  value={confirmPwd}
                  onChange={(e) => setConfirmPwd(e.target.value)}
                />
              </FormField>
              <div style={{ marginTop: 24 }}>
                <Button type="submit" variant="primary" size="lg" loading={busy} style={{ width: "100%" }}>
                  保存密码
                </Button>
              </div>
            </form>
          )}
        </div>
      </section>
    </main>
  );
}
