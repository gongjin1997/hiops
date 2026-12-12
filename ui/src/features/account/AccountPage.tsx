// 个人账号（DESIGN.md 7.10 个人账号，P3）：左栏对象面板（姓名、登录名、平台角色）和分区导航；
// 分区：基本资料；安全（修改密码，双因素认证的开启与恢复码，5.32 只显示一次）；登录设备（退出其他全部设备是 L2）；
// 访问令牌（名称、有效期、最后使用；新建后只显示一次；吊销 L2；令牌继承本人权限，不单独选范围）。
import { useEffect, useMemo, useRef, useState } from "react";
import { useNavigate, useParams } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { App, Button, Form, Input, InputNumber, Popconfirm } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { SplitCard, Pane } from "@/components/Card/Card";
import { ObjectPanel, SectionNav, Descriptions } from "@/components/Info/Info";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { StatusDot, StatusTag, Tag } from "@/components/Status/Status";
import { Time, Mono, CopyText } from "@/components/Display/Display";
import { Notice } from "@/components/Notice/Notice";
import { RowAction } from "@/components/IconButton/IconButton";
import { FormActions, FormModal } from "@/components/Overlay/Forms";
import { OneTimeSecret } from "@/components/Overlay/OneTimeSecret";
import { useConfirm } from "@/components/Overlay/Confirm";
import { PasswordRules, passwordValid } from "@/components/Password/PasswordRules";
import { NotFound } from "@/components/Guard/Guard";
import { authApi, useMe } from "@/lib/auth";
import { usePageCrumbs } from "@/lib/page/meta";
import { useEnvironments } from "@/lib/env";
import { useAction, errorText } from "@/lib/query/action";
import { isApiError } from "@/lib/request/errors";
import type { Tone } from "@/lib/status";
import { accountApi, accountKeys, deviceName, tokenState, useMfa, useSessions, useTokens, type SessionItem, type TokenItem } from "./api";
import s from "./account.module.css";

const T = msg.account;
const SECTIONS = ["profile", "security", "sessions", "tokens"] as const;
type Section = (typeof SECTIONS)[number];

export function AccountPage() {
  const { section = "profile" } = useParams();
  const me = useMe();
  const user = me.data?.user;
  const known = SECTIONS.includes(section as Section);
  usePageCrumbs([known && { label: T.sections[section as Section] }]);
  if (!known) return <NotFound />;
  return (
    <SplitCard>
      <Pane width="side">
        <ObjectPanel
          name={user?.name ?? msg.common.empty}
          meta={<Mono>{user?.username}</Mono>}
          facts={[{ label: T.platformRole, value: user?.isAdmin ? T.platformAdmin : T.member }]}
        />
        <SectionNav
          label={T.navLabel}
          active={section}
          groups={[{ items: SECTIONS.map((k) => ({ key: k, label: T.sections[k], to: `/account/${k}` })) }]}
        />
      </Pane>
      <Pane>
        {section === "profile" && <Profile />}
        {section === "security" && <Security />}
        {section === "sessions" && <Sessions />}
        {section === "tokens" && <Tokens />}
      </Pane>
    </SplitCard>
  );
}

function Profile() {
  const me = useMe();
  const envs = useEnvironments();
  const u = me.data?.user;
  return (
    <div className={s.section}>
      <Descriptions
        columns={1}
        items={[
          { label: T.name, value: u?.name },
          { label: T.username, value: <Mono>{u?.username}</Mono> },
          { label: T.platformRole, value: u?.isAdmin ? T.platformAdmin : T.member },
          {
            label: T.environments,
            value: envs.data?.length ? (
              <span className={s.envList}>
                {envs.data.map((e) => <Tag key={e.id}>{`${e.name}${msg.common.titleSep}${T.level[e.role] ?? e.role}`}</Tag>)}
              </span>
            ) : T.noEnvironments,
          },
        ]}
      />
    </div>
  );
}

function Security() {
  const me = useMe();
  const sec = me.data?.security;
  return (
    <div className={s.section}>
      {sec?.passwordExpiringSoon && <Notice type="warning">{T.expiringSoon(sec.passwordExpiresInDays)}</Notice>}
      <PasswordBlock username={me.data?.user.username ?? ""} />
      <MfaBlock />
    </div>
  );
}

function PasswordBlock({ username }: { username: string }) {
  const [form] = Form.useForm<{ current: string; next: string; confirm: string }>();
  const next = Form.useWatch("next", form) ?? "";
  const navigate = useNavigate();
  const qc = useQueryClient();
  const [error, setError] = useState("");
  const change = useAction((v: { current: string; next: string }) => authApi.changePassword({ current: v.current, new: v.next }), {
    errorToast: false,
    onSuccess: () => {
      qc.clear();
      navigate("/login", { replace: true });
    },
    success: T.passwordChanged,
  });
  const submit = (v: { current: string; next: string }) => {
    setError("");
    change.mutate(v, {
      onError: (e) => {
        if (isApiError(e) && e.status === 403) form.setFields([{ name: "current", errors: [e.message] }]);
        else setError(errorText(e));
      },
    });
  };
  return (
    <section className={s.block} aria-labelledby="pw-title">
      <div className={s.blockHead}><h2 className={s.blockTitle} id="pw-title">{T.password}</h2></div>
      <p className="hi-muted">{T.passwordDesc}</p>
      {error && <Notice type="error">{error}</Notice>}
      <Form form={form} layout="vertical" requiredMark={false} className={s.form} onFinish={submit}>
        <input type="text" name="username" autoComplete="username" value={username} readOnly className="hi-visually-hidden" tabIndex={-1} aria-hidden />
        <Form.Item name="current" label={T.currentPassword} rules={[{ required: true, message: msg.auth.currentRequired }]}>
          <Input.Password autoComplete="current-password" />
        </Form.Item>
        <Form.Item name="next" label={T.newPassword} extra={<PasswordRules value={next} id="acc-pw-rules" />}
          rules={[
            { validator: (_, v: string) => (passwordValid(v ?? "") ? Promise.resolve() : Promise.reject(new Error(msg.auth.newInvalid))) },
            ({ getFieldValue }) => ({ validator: (_, v: string) => (v && v === getFieldValue("current") ? Promise.reject(new Error(msg.auth.sameAsCurrent)) : Promise.resolve()) }),
          ]}>
          <Input.Password autoComplete="new-password" aria-describedby="acc-pw-rules" />
        </Form.Item>
        <Form.Item name="confirm" label={T.confirmPassword} dependencies={["next"]}
          rules={[({ getFieldValue }) => ({ validator: (_, v: string) => (v && v === getFieldValue("next") ? Promise.resolve() : Promise.reject(new Error(msg.auth.confirmMismatch))) })]}>
          <Input.Password autoComplete="new-password" />
        </Form.Item>
        <FormActions>
          <Button type="primary" htmlType="submit" loading={change.isPending}>{T.savePassword}</Button>
        </FormActions>
      </Form>
    </section>
  );
}

function MfaBlock() {
  const mfa = useMfa();
  const qc = useQueryClient();
  const [setupOpen, setSetupOpen] = useState(false);
  const [disableOpen, setDisableOpen] = useState(false);
  const st = mfa.data;
  return (
    <section className={s.block} aria-labelledby="mfa-title">
      <div className={s.blockHead}>
        <h2 className={s.blockTitle} id="mfa-title">{T.mfa}</h2>
        {st && <StatusDot tone={st.enabled ? "success" : st.required ? "warning" : "neutral"}>{st.enabled ? T.mfaOn : st.required ? T.mfaRequired : T.mfaOff}</StatusDot>}
      </div>
      <p className="hi-muted">{T.mfaDesc}</p>
      {st?.enabled ? (
        <>
          <Descriptions columns={2} items={[
            { label: T.mfaVerifiedAt, value: <Time value={st.verifiedAt} /> },
            { label: T.mfaRecovery, value: T.mfaRecoveryLeft(st.recoveryRemaining) },
          ]} />
          <div><Button danger onClick={() => setDisableOpen(true)}>{T.mfaDisable}</Button></div>
        </>
      ) : (
        <div><Button type="primary" onClick={() => setSetupOpen(true)} disabled={!st}>{T.mfaEnable}</Button></div>
      )}
      {setupOpen && <MfaSetupModal onClose={() => { setSetupOpen(false); void qc.invalidateQueries({ queryKey: accountKeys.mfa }); }} />}
      {disableOpen && <MfaDisableModal onClose={() => setDisableOpen(false)} />}
    </section>
  );
}

function MfaSetupModal({ onClose }: { onClose: () => void }) {
  const { message } = App.useApp();
  const [form] = Form.useForm<{ code: string }>();
  const [setup, setSetup] = useState<{ secret: string; otpauthUri: string } | null>(null);
  const [codes, setCodes] = useState<string[] | null>(null);
  const [error, setError] = useState("");
  const begin = useAction(() => accountApi.mfaSetup(), { errorToast: false, onSuccess: (r) => setSetup(r) });
  const enable = useAction((code: string) => accountApi.mfaEnable(code), {
    errorToast: false,
    onSuccess: (r) => { setCodes(r.recoveryCodes); void message.success(T.mfaEnabled); },
  });
  const started = useRef(false);
  useEffect(() => {
    if (started.current) return;
    started.current = true;
    begin.mutate();
  }, [begin]);
  if (codes) {
    return (
      <FormModal open title={T.recoveryTitle} onClose={onClose} onSubmit={onClose} submitText={T.recoveryDone} cancelText={msg.common.close}>
        <OneTimeSecret secret={codes.join("\n")} warning={T.recoveryWarn} filename="recovery-codes.txt" />
        <div className={s.codes}>{codes.map((c) => <span key={c}>{c}</span>)}</div>
      </FormModal>
    );
  }
  return (
    <FormModal open title={T.mfaSetupTitle} onClose={onClose} submitText={T.mfaConfirm} submitting={enable.isPending}
      error={error || (begin.error ? errorText(begin.error) : "")}
      onSubmit={() => void form.validateFields().then((v) => { setError(""); enable.mutate(v.code.trim(), { onError: (e) => setError(errorText(e)) }); })}>
      <p>{T.mfaStep1}</p>
      {setup && (
        <Descriptions columns={1} items={[
          { label: T.mfaSecret, value: <CopyText value={setup.secret} head={64} tail={0} /> },
          { label: T.mfaUri, value: <span className={s.uri}><CopyText value={setup.otpauthUri} head={36} tail={8} /></span> },
        ]} />
      )}
      <p>{T.mfaStep2}</p>
      <Form form={form} layout="vertical" requiredMark={false}>
        <Form.Item name="code" label={T.mfaCode} rules={[{ required: true, pattern: /^\d{6}$/, message: T.mfaCodeInvalid }]}>
          <Input inputMode="numeric" autoComplete="one-time-code" maxLength={6} />
        </Form.Item>
      </Form>
    </FormModal>
  );
}

function MfaDisableModal({ onClose }: { onClose: () => void }) {
  const [form] = Form.useForm<{ password: string; code?: string; recoveryCode?: string }>();
  const [error, setError] = useState("");
  const disable = useAction((v: { password: string; code?: string; recoveryCode?: string }) => accountApi.mfaDisable(v), {
    errorToast: false, invalidate: [accountKeys.mfa], success: T.mfaDisabled, onSuccess: onClose,
  });
  return (
    <FormModal open title={T.mfaDisableTitle} onClose={onClose} danger submitText={T.mfaDisable} submitting={disable.isPending} error={error}
      onSubmit={() => void form.validateFields().then((v) => {
        setError("");
        const body = { password: v.password, ...(v.code ? { code: v.code.trim() } : {}), ...(v.recoveryCode ? { recoveryCode: v.recoveryCode.trim() } : {}) };
        disable.mutate(body, { onError: (e) => setError(errorText(e)) });
      })}>
      <p>{T.mfaDisableDesc}</p>
      <Form form={form} layout="vertical" requiredMark={false}>
        <Form.Item name="password" label={T.currentPassword} rules={[{ required: true, message: msg.auth.currentRequired }]}>
          <Input.Password autoComplete="current-password" />
        </Form.Item>
        <Form.Item name="code" label={T.mfaCode}><Input inputMode="numeric" autoComplete="one-time-code" maxLength={6} /></Form.Item>
        <Form.Item name="recoveryCode" label={T.mfaRecoveryCode}><Input autoComplete="off" /></Form.Item>
      </Form>
    </FormModal>
  );
}

function Sessions() {
  const sessions = useSessions();
  const confirm = useConfirm();
  const { message } = App.useApp();
  const qc = useQueryClient();
  const revoke = useAction((id: string) => accountApi.revokeSession(id), { invalidate: [accountKeys.sessions], success: T.sessionRevoked });
  const items = sessions.data?.items ?? [];
  const others = items.filter((x) => !x.current);
  const columns: Column<SessionItem>[] = [
    { key: "device", title: T.cols.device, render: (_, r) => <span>{deviceName(r.userAgent) || T.unknownDevice}{r.current && <> <StatusTag tone="success" icon={false}>{T.current}</StatusTag></>}</span> },
    { key: "ip", title: T.cols.ip, render: (_, r) => <Mono>{r.ipAddress || msg.common.empty}</Mono> },
    { key: "createdAt", title: T.cols.createdAt, render: (_, r) => <Time value={r.createdAt} /> },
    { key: "lastSeenAt", title: T.cols.lastSeenAt, render: (_, r) => <Time value={r.lastSeenAt} relative /> },
    { key: "expiresAt", title: T.cols.expiresAt, render: (_, r) => <Time value={r.expiresAt} /> },
    {
      key: "ops", title: T.cols.actions, render: (_, r) => r.current ? null : (
        <Popconfirm title={T.revokeSessionTitle} description={T.revokeSessionBody} okText={T.revokeSession} okButtonProps={{ danger: true }} onConfirm={() => revoke.mutateAsync(r.id)}>
          <RowAction>{T.revokeSession}</RowAction>
        </Popconfirm>
      ),
    },
  ];
  const revokeOthers = () => void confirm({
    title: T.revokeOthersTitle,
    content: T.revokeOthersBody(others.length),
    okText: T.revokeOthers,
    danger: true,
    onOk: async () => {
      for (const o of others) await accountApi.revokeSession(o.id);
      await qc.invalidateQueries({ queryKey: accountKeys.sessions });
      void message.success(T.revokedOthers(others.length));
    },
  });
  return (
    <>
      <Toolbar
        updatedAt={sessions.dataUpdatedAt}
        onRefresh={() => void sessions.refetch()}
        refreshing={sessions.isFetching}
        actions={<Button danger disabled={others.length === 0} onClick={revokeOthers}>{T.revokeOthers}</Button>}
      />
      <DataTable<SessionItem> columns={columns} rowKey={(r) => r.id} data={sessions.data?.items} query={sessions} empty={{ title: T.sessionsEmpty }} ariaLabel={T.sections.sessions} />
    </>
  );
}

const TOKEN_TONE: Record<string, Tone> = { active: "success", expiring: "warning", expired: "neutral", revoked: "neutral" };

function Tokens() {
  const tokens = useTokens();
  const confirm = useConfirm();
  const [createOpen, setCreateOpen] = useState(false);
  const revoke = useAction((id: string) => accountApi.revokeToken(id), { invalidate: [accountKeys.tokens], success: T.revoked });
  const columns: Column<TokenItem>[] = useMemo(() => [
    { key: "name", title: T.cols.name, render: (_, r) => <b>{r.name}</b> },
    { key: "prefix", title: T.cols.prefix, render: (_, r) => <Mono>{r.tokenPrefix}</Mono> },
    { key: "created", title: T.cols.tokenCreated, render: (_, r) => <Time value={r.createdAt} /> },
    { key: "expires", title: T.cols.tokenExpires, render: (_, r) => <Time value={r.expiresAt} /> },
    { key: "used", title: T.cols.lastUsed, render: (_, r) => r.lastUsedAt ? <span><Time value={r.lastUsedAt} relative />{r.lastUsedIp ? ` ${T.usedFrom(r.lastUsedIp)}` : ""}</span> : <span className="hi-muted">{T.never}</span> },
    { key: "status", title: T.cols.status, render: (_, r) => { const st = tokenState(r); return <StatusDot tone={TOKEN_TONE[st] ?? "neutral"}>{T.tokenStatus[st]}</StatusDot>; } },
    {
      key: "ops", title: T.cols.actions, render: (_, r) => r.revokedAt ? null : (
        <RowActions actions={[{
          key: "revoke", label: T.revoke, danger: true,
          onClick: () => void confirm({ title: T.revokeTitle(r.name), content: T.revokeBody, okText: T.revoke, danger: true, onOk: () => revoke.mutateAsync(r.id) }),
        }]} />
      ),
    },
  ], [confirm, revoke]);
  return (
    <>
      <Toolbar
        updatedAt={tokens.dataUpdatedAt}
        onRefresh={() => void tokens.refetch()}
        refreshing={tokens.isFetching}
        actions={<Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setCreateOpen(true)}>{T.newToken}</Button>}
      />
      <DataTable<TokenItem> columns={columns} rowKey={(r) => r.id} data={tokens.data?.items} query={tokens}
        empty={{ title: T.tokensEmpty, description: T.tokensEmptyDesc, action: <Button type="primary" onClick={() => setCreateOpen(true)}>{T.newToken}</Button> }}
        ariaLabel={T.sections.tokens} />
      {createOpen && <CreateTokenModal onClose={() => setCreateOpen(false)} />}
    </>
  );
}

function CreateTokenModal({ onClose }: { onClose: () => void }) {
  const [form] = Form.useForm<{ name: string; days: number }>();
  const [token, setToken] = useState<string | null>(null);
  const [error, setError] = useState("");
  const create = useAction((v: { name: string; expiresInDays: number }) => accountApi.createToken(v), {
    errorToast: false, invalidate: [accountKeys.tokens], onSuccess: (r) => setToken(r.token),
  });
  if (token) {
    return (
      <FormModal open title={T.tokenCreated} onClose={onClose} onSubmit={onClose} submitText={T.tokenDone} cancelText={msg.common.close}>
        <OneTimeSecret secret={token} warning={T.tokenWarn} />
      </FormModal>
    );
  }
  return (
    <FormModal open title={T.newToken} onClose={onClose} submitText={T.newToken} submitting={create.isPending} error={error}
      onSubmit={() => void form.validateFields().then((v) => { setError(""); create.mutate({ name: v.name.trim(), expiresInDays: v.days }, { onError: (e) => setError(errorText(e)) }); })}>
      <Form form={form} layout="vertical" requiredMark={false} initialValues={{ days: 90 }}>
        <Form.Item name="name" label={T.tokenName} extra={T.tokenNameHelp} rules={[{ required: true, whitespace: true, message: T.tokenNameRequired }]}>
          <Input maxLength={150} autoFocus />
        </Form.Item>
        <Form.Item name="days" label={T.tokenExpiry} extra={T.tokenExpiryHelp} rules={[{ required: true }]}>
          <InputNumber min={1} max={365} precision={0} suffix={T.dayUnit} />
        </Form.Item>
      </Form>
      <Notice type="info">{T.tokenInherit}</Notice>
    </FormModal>
  );
}
