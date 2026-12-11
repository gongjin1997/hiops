// 个人账号页（/account/{profile|security|sessions|tokens}，DESIGN.md 7.10 P3 对象详情页）。
import React, { useState } from "react";
import {
  Alert,
  Button,
  ConfirmDanger,
  DataTable,
  Descriptions,
  FormField,
  Input,
  Modal,
  ObjectPanel,
  OneTimeSecret,
  SplitCard,
  StatusDot,
  Tag,
  useToast,
} from "../../components";
import { api } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { useRouter } from "../../lib/router";
import { formatTime, normalizeList } from "../../lib/format";

const SECTIONS = [
  { key: "profile", label: "基本资料" },
  { key: "security", label: "安全与双因素" },
  { key: "sessions", label: "登录设备" },
  { key: "tokens", label: "访问令牌" },
];

export default function AccountPage({ section = "profile" }) {
  const { user, logout, environments } = useAuth();
  const { navigate } = useRouter();
  const toast = useToast();

  // 修改密码
  const [curPwd, setCurPwd] = useState("");
  const [newPwd, setNewPwd] = useState("");
  const [pwdBusy, setPwdBusy] = useState(false);

  // MFA
  const [mfaSetup, setMfaSetup] = useState(null);
  const [mfaCode, setMfaCode] = useState("");
  const [mfaBusy, setMfaBusy] = useState(false);
  const [recoveryCodes, setRecoveryCodes] = useState("");

  // 令牌
  const [tokenModal, setTokenModal] = useState(false);
  const [tokenName, setTokenName] = useState("");
  const [tokenDays, setTokenDays] = useState("90");
  const [createdToken, setCreatedToken] = useState(null);
  const [revokeTarget, setRevokeTarget] = useState(null);

  const mfaQ = useQuery(["me-mfa"], () => api.get("/me/mfa"), { enabled: section === "security" });
  const sessionsQ = useQuery(["me-sessions"], () => api.get("/me/sessions"), { enabled: section === "sessions" });
  const tokensQ = useQuery(["me-tokens"], () => api.get("/me/tokens"), { enabled: section === "tokens" });

  async function submitPassword(e) {
    e.preventDefault();
    if (newPwd.length < 15) {
      toast.warning("新密码至少需要 15 个字符");
      return;
    }
    setPwdBusy(true);
    try {
      await api.post("/me/password", { currentPassword: curPwd, newPassword: newPwd });
      toast.success("密码已修改，请重新登录");
      await logout();
    } catch (err) {
      toast.error(err.message);
    } finally {
      setPwdBusy(false);
    }
  }

  async function startMfaSetup() {
    setMfaBusy(true);
    try {
      const res = await api.post("/me/mfa/setup", {});
      setMfaSetup(res);
    } catch (err) {
      toast.error(err.message);
    } finally {
      setMfaBusy(false);
    }
  }

  async function enableMfa() {
    if (!mfaCode.trim()) {
      toast.warning("请输入 6 位动态验证码");
      return;
    }
    setMfaBusy(true);
    try {
      const res = await api.post("/me/mfa/enable", { code: mfaCode.trim() });
      toast.success("双因素认证已启用");
      setMfaSetup(null);
      setMfaCode("");
      if (Array.isArray(res?.recoveryCodes)) {
        setRecoveryCodes(res.recoveryCodes.join("\n"));
      }
      mfaQ.refetch();
    } catch (err) {
      toast.error(err.message);
    } finally {
      setMfaBusy(false);
    }
  }

  async function disableMfa() {
    setMfaBusy(true);
    try {
      await api.post("/me/mfa/disable", { code: mfaCode.trim() || undefined });
      toast.success("双因素认证已停用");
      setMfaCode("");
      mfaQ.refetch();
    } catch (err) {
      toast.error(err.message);
    } finally {
      setMfaBusy(false);
    }
  }

  async function revokeAllSessions() {
    try {
      await api.post("/account/revoke", {});
      toast.success("已退出全部登录设备");
      await logout();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function createToken() {
    if (!tokenName.trim()) {
      toast.warning("请填写令牌名称");
      return;
    }
    try {
      const res = await api.post("/me/tokens", {
        name: tokenName.trim(),
        expiresInDays: Number(tokenDays) || 90,
      });
      setCreatedToken(res);
      setTokenModal(false);
      setTokenName("");
      tokensQ.refetch();
      toast.success("已签发个人访问令牌");
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function deleteToken(t) {
    try {
      await api.del(`/me/tokens/${encodeURIComponent(t.id)}`);
      setRevokeTarget(null);
      tokensQ.refetch();
      toast.success("已吊销访问令牌");
    } catch (err) {
      toast.error(err.message);
    }
  }

  const sessions = normalizeList(sessionsQ.data);
  const tokens = normalizeList(tokensQ.data);

  return (
    <SplitCard>
      <div className="pane pane-left">
        <ObjectPanel
          title={user?.name || user?.username || "个人账号"}
          badges={<Tag tone={user?.isAdmin ? "info" : "neutral"}>{user?.isAdmin ? "平台管理员" : "普通成员"}</Tag>}
          facts={[
            { label: "登录名", value: user?.username, mono: true },
            { label: "可访问环境", value: `${environments.length} 个` },
          ]}
        />
        <nav className="subnav" aria-label="个人账号分区">
          {SECTIONS.map((s) => (
            <button
              key={s.key}
              type="button"
              className={section === s.key ? "is-on" : ""}
              onClick={() => navigate(`/account/${s.key}`)}
            >
              {s.label}
            </button>
          ))}
        </nav>
      </div>

      <div className="pane fill">
        <div className="step-head line">
          <h2 className="title">{SECTIONS.find((s) => s.key === section)?.label || "基本资料"}</h2>
          {section === "sessions" ? (
            <div className="extra">
              <Button variant="danger-outline" onClick={revokeAllSessions}>退出全部设备</Button>
            </div>
          ) : null}
          {section === "tokens" ? (
            <div className="extra">
              <Button variant="primary" icon="plus" onClick={() => setTokenModal(true)}>新建访问令牌</Button>
            </div>
          ) : null}
        </div>

        <div className="scroll fill card-pad">
          {section === "profile" ? (
            <div className="col" style={{ gap: 24 }}>
              <Descriptions
                items={[
                  { label: "显示姓名", value: user?.name },
                  { label: "登录名", value: user?.username, mono: true },
                  { label: "账号编号", value: user?.id, mono: true },
                  { label: "平台角色", value: user?.isAdmin ? "平台管理员" : "成员" },
                ]}
              />
              <div>
                <h3 className="form-section" style={{ marginTop: 0 }}>已加入的环境</h3>
                <DataTable
                  compact
                  inset
                  rows={environments}
                  emptyTitle="尚未分配环境"
                  columns={[
                    { key: "name", title: "环境名称", render: (r) => <span className="name">{r.name || r.id}</span> },
                    { key: "id", title: "环境标识", mono: true },
                    { key: "class", title: "类型" },
                    { key: "role", title: "我的角色" },
                  ]}
                />
              </div>
            </div>
          ) : null}

          {section === "security" ? (
            <div className="col" style={{ gap: 24, maxWidth: 640 }}>
              <form onSubmit={submitPassword}>
                <h3 className="form-section" style={{ marginTop: 0 }}>修改登录密码</h3>
                <FormField label="当前密码" required>
                  <Input type="password" value={curPwd} onChange={(e) => setCurPwd(e.target.value)} />
                </FormField>
                <FormField label="新密码" required help="至少 15 个字符，修改后需重新登录。">
                  <Input type="password" value={newPwd} onChange={(e) => setNewPwd(e.target.value)} />
                </FormField>
                <div className="form-actions">
                  <Button type="submit" variant="primary" loading={pwdBusy}>保存新密码</Button>
                </div>
              </form>

              <div style={{ borderTop: "1px solid var(--hi-color-border)", paddingTop: 20 }}>
                <h3 className="form-section" style={{ marginTop: 0 }}>双因素认证（TOTP）</h3>
                <div style={{ display: "flex", alignItems: "center", gap: 12, marginBottom: 16 }}>
                  <StatusDot status={mfaQ.data?.enabled ? "enabled" : "disabled"} />
                  {mfaQ.data?.enabled ? (
                    <Button variant="danger-outline" loading={mfaBusy} onClick={disableMfa}>停用双因素认证</Button>
                  ) : (
                    <Button variant="primary" loading={mfaBusy} onClick={startMfaSetup}>配置双因素认证</Button>
                  )}
                </div>
                {mfaSetup ? (
                  <div className="col" style={{ gap: 12 }}>
                    <OneTimeSecret
                      title="TOTP 密钥（仅展示本次）"
                      secret={mfaSetup.secret || mfaSetup.otpauthUrl}
                      warning="请将密钥或 otpauth 地址录入手机身份验证器，然后输入 6 位动态码完成绑定。"
                    />
                    <FormField label="6 位动态验证码" required>
                      <div style={{ display: "flex", gap: 8 }}>
                        <Input value={mfaCode} placeholder="输入 6 位验证码" onChange={(e) => setMfaCode(e.target.value)} />
                        <Button variant="primary" loading={mfaBusy} onClick={enableMfa}>确认启用</Button>
                      </div>
                    </FormField>
                  </div>
                ) : null}
                {recoveryCodes ? (
                  <OneTimeSecret
                    title="双因素恢复码（仅展示本次）"
                    secret={recoveryCodes}
                    onClose={() => setRecoveryCodes("")}
                  />
                ) : null}
              </div>
            </div>
          ) : null}

          {section === "sessions" ? (
            <DataTable
              loading={sessionsQ.loading}
              error={sessionsQ.error}
              onRetry={sessionsQ.refetch}
              rows={sessions}
              emptyTitle="暂无活跃登录设备"
              columns={[
                { key: "id", title: "会话编号", mono: true },
                { key: "sourceIp", title: "来源地址", mono: true, render: (r) => r.sourceIp || r.ip || "—" },
                { key: "createdAt", title: "登录时间", num: true, render: (r) => formatTime(r.createdAt) },
                { key: "expiresAt", title: "有效期至", num: true, render: (r) => formatTime(r.expiresAt) },
                {
                  key: "actions",
                  title: "操作",
                  render: (r) => (
                    <Button
                      variant="link"
                      className="danger-text"
                      onClick={async () => {
                        try {
                          await api.del(`/me/sessions/${encodeURIComponent(r.id)}`);
                          sessionsQ.refetch();
                          toast.success("已撤销该设备会话");
                        } catch (err) {
                          toast.error(err.message);
                        }
                      }}
                    >
                      撤销
                    </Button>
                  ),
                },
              ]}
            />
          ) : null}

          {section === "tokens" ? (
            <div className="col" style={{ gap: 16 }}>
              {createdToken ? (
                <OneTimeSecret
                  title={`新访问令牌 · ${createdToken.name || ""}`}
                  secret={createdToken.token || createdToken.secret}
                  expiresAt={createdToken.expiresAt}
                  onClose={() => setCreatedToken(null)}
                />
              ) : null}
              <Alert tone="info">个人访问令牌受持有者有效权限约束，新建后仅显示一次。</Alert>
              <DataTable
                loading={tokensQ.loading}
                error={tokensQ.error}
                onRetry={tokensQ.refetch}
                rows={tokens}
                emptyTitle="暂无个人访问令牌"
                columns={[
                  { key: "name", title: "令牌名称", render: (r) => <span className="name">{r.name}</span> },
                  { key: "prefix", title: "前缀", mono: true, render: (r) => r.tokenPrefix || r.prefix || "—" },
                  { key: "lastUsedAt", title: "最近使用", num: true, render: (r) => formatTime(r.lastUsedAt) },
                  { key: "expiresAt", title: "到期时间", num: true, render: (r) => formatTime(r.expiresAt) },
                  {
                    key: "actions",
                    title: "操作",
                    render: (r) => (
                      <Button variant="link" className="danger-text" onClick={() => setRevokeTarget(r)}>吊销</Button>
                    ),
                  },
                ]}
              />
            </div>
          ) : null}
        </div>
      </div>

      <Modal
        open={tokenModal}
        title="新建个人访问令牌"
        onClose={() => setTokenModal(false)}
        footer={(
          <>
            <Button onClick={() => setTokenModal(false)}>取消</Button>
            <Button variant="primary" onClick={createToken}>创建令牌</Button>
          </>
        )}
      >
        <FormField label="令牌名称" required>
          <Input value={tokenName} placeholder="例如：本地 CLI 脚本" onChange={(e) => setTokenName(e.target.value)} />
        </FormField>
        <FormField label="有效期（天）" required>
          <Input type="number" min="1" max="365" value={tokenDays} onChange={(e) => setTokenDays(e.target.value)} />
        </FormField>
      </Modal>

      <ConfirmDanger
        open={Boolean(revokeTarget)}
        title={`吊销令牌“${revokeTarget?.name || ""}”`}
        description="吊销后使用该令牌的调用将立即返回 401，无法恢复。"
        confirmLabel="确认吊销"
        onClose={() => setRevokeTarget(null)}
        onConfirm={() => deleteToken(revokeTarget)}
      />
    </SplitCard>
  );
}
