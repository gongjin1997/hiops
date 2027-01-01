// 登录与首次改密（页面设计「登录」）：
// - 布局：宽度 ≥ 1024 时左侧是动画（D31，stage/），右侧是标志和表单；更窄时只有表单一列。动画在切换步骤时不重播。
// - 登录：登录名、密码（可显示）、撑满的大号主按钮；配置了单点登录时下面是“或”和“使用单点登录”。不写“第一次登录”之类的说明。
// - 双因素：第二步在同一张卡片里，6 位验证码或恢复码；返回第一步时登录名保留。
// - 首次改密与密码过期：用临时密码登录后 /me 返回须改密，前端只放行这一页；保存后服务端结束全部会话，回到登录页并提示。
// 登录成功后按返回地址跳转（DESIGN.md「地址」，只接受同源白名单路径）。
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { useLocation, useNavigate, useSearchParams } from '@/lib/router'
import { useQuery, useQueryClient } from '@tanstack/react-query'

import { Lock, ShieldCheck, User } from 'lucide-react'
import { msg } from '@/i18n'
import { Logo } from '@/domain/Logo/Logo'
import { PasswordRules, passwordValid } from '@/domain/Password/PasswordRules'
import { api, broadcastAuthzSync, resetLastPermVersion } from '@/lib/request/client'
import { applyFormFieldErrors, isApiError } from '@/lib/request/errors'
import { errorText } from '@/lib/query/action'
import { authApi, safeReturnTo, type Me, type SsoProvider } from '@/lib/auth'
import { LoginStage } from './stage/LoginStage'
import s from './auth.module.css'
import { Button, Form, Input, internalError, Notice, PasswordInput, Spinner } from '@/kit'

const T = msg.auth

type Step = 'login' | 'mfa' | 'password'
type NoticeState = { type: 'error' | 'success' | 'warning'; text: string } | null

/** 表单卡片和卡片下方的辅助说明（只有改密步骤有）。 */
function Card({ children, help }: { children: ReactNode; help?: ReactNode }) {
  return (
    <>
      <section className={s.card}>{children}</section>
      {help && <div className={s.help}>{help}</div>}
    </>
  )
}

/** 登录失败的说明：锁定、限流、双因素、普通错误。 */
function loginError(e: unknown): string {
  if (!isApiError(e)) return msg.common.errors.network
  if (e.status === 423) return T.locked
  if (e.status === 429) return T.rateLimited
  // 临时密码已过期（24 小时内有效）：用服务端的说明，请管理员重设（页面设计「首次改密」）
  if (e.code === 'temporary_password_expired') return T.tempExpired
  if (e.status === 401) return T.badCredentials
  return errorText(e)
}

/** 显式传入且通过同源白名单的返回地址（仅用于 OIDC 发起链接；无参数或非法地址返回 null）。 */
function explicitSafeReturnTo(raw: string | null | undefined): string | null {
  if (!raw) return null
  const trimmed = raw.trim()
  if (!trimmed || !trimmed.startsWith('/') || trimmed.startsWith('//') || trimmed.includes('\\'))
    return null
  try {
    const u = new URL(trimmed, window.location.origin)
    if (u.origin !== window.location.origin) return null
    if (!/^\/(console|account)(\/|$)/.test(u.pathname)) return null
    return safeReturnTo(u.pathname + u.search)
  } catch {
    return null
  }
}

/** 为 OIDC 入口附带显式合法 returnTo；无参数或非 OIDC 场景保持原地址。 */
function oidcLoginHref(url: string | undefined, explicitTarget: string | null): string | undefined {
  if (!url) return undefined
  if (!explicitTarget) return url
  const sep = url.includes('?') ? '&' : '?'
  return `${url}${sep}returnTo=${encodeURIComponent(explicitTarget)}`
}

/** 仅按固定枚举把回调 ssoError 映射为本地文案，绝不直接展示 URL 或服务端原文。 */
function ssoErrorNotice(raw: string | null): NoticeState {
  const code = raw?.trim()
  if (!code) return null
  const text = Object.prototype.hasOwnProperty.call(T.ssoErrors, code)
    ? T.ssoErrors[code]
    : T.ssoErrorFallback
  return { type: code === 'cancelled' ? 'warning' : 'error', text }
}

export function LoginPage() {
  const [params] = useSearchParams()
  const reauthenticate = useLocation().state?.reauthenticate === true
  const navigate = useNavigate()
  const qc = useQueryClient()
  const rawReturnTo = params.get('returnTo')
  const returnTo = safeReturnTo(rawReturnTo)
  const explicitReturnTo = explicitSafeReturnTo(rawReturnTo)
  const ssoErrorParam = params.get('ssoError')
  const [step, setStep] = useState<Step>('login')
  const [username, setUsername] = useState('')
  const [expired, setExpired] = useState(false)
  const [notice, setNotice] = useState<NoticeState>(
    () =>
      ssoErrorNotice(ssoErrorParam) ??
      (reauthenticate ? { type: 'warning', text: T.reauthenticate } : null),
  )
  // 双因素第二步要连同登录名、密码一起提交；只放在内存里
  const secret = useRef({ password: '', ldap: false })

  useEffect(() => {
    const next = ssoErrorNotice(ssoErrorParam)
    if (next) setNotice(next)
  }, [ssoErrorParam])

  const session = useQuery({
    queryKey: ['auth', 'login-session'],
    // 先问 /bootstrap（未登录也是 200），有会话再读 /me 的改密状态，避免未登录时控制台出现 401
    queryFn: async () =>
      (await authApi.bootstrap()).user ? api.get<Me>('/me', { skipAuthRedirect: true }) : null,
    retry: false,
    staleTime: 0,
    gcTime: 0,
  })
  const sso = useQuery({
    queryKey: ['auth', 'sso'],
    queryFn: authApi.ssoProvider,
    retry: false,
    staleTime: 5 * 60_000,
  })

  const finish = () => {
    resetLastPermVersion()
    qc.clear()
    broadcastAuthzSync('authz-changed')
    navigate(returnTo, { replace: true })
  }

  useEffect(() => {
    const me = session.data
    if (!me) return
    if (me.security?.mustChangePassword || me.security?.passwordExpired) {
      setUsername(me.user.username)
      setExpired(!me.security.mustChangePassword && me.security.passwordExpired)
      setStep('password')
    } else if (!reauthenticate) {
      qc.clear()
      navigate(returnTo, { replace: true })
    }
  }, [session.data, navigate, qc, returnTo, reauthenticate])

  const afterLogin = (
    r: { username?: string; mustChangePassword?: boolean; passwordExpired?: boolean },
    name: string,
  ) => {
    if (r.mustChangePassword || r.passwordExpired) {
      setUsername(r.username || name)
      setExpired(!r.mustChangePassword && !!r.passwordExpired)
      setNotice(null)
      setStep('password')
      return
    }
    secret.current.password = ''
    finish()
  }

  const resetToLogin = (nextNotice: NoticeState) => {
    secret.current = { password: '', ldap: false }
    resetLastPermVersion()
    qc.clear()
    qc.setQueryData(['auth', 'login-session'], null)
    broadcastAuthzSync('authz-changed')
    setExpired(false)
    setNotice(nextNotice)
    setStep('login')
  }

  let body: ReactNode
  if (session.isLoading) {
    body = (
      <Card>
        <div className="flex justify-center px-0 py-6" role="status" aria-label={T.checking}>
          <Spinner />
        </div>
      </Card>
    )
  } else if (step === 'password') {
    body = (
      <PasswordStep
        username={username}
        expired={expired}
        prefill={secret.current.password}
        onDone={() => resetToLogin({ type: 'success', text: T.changed })}
        onSessionExpired={() =>
          resetToLogin({ type: 'error', text: msg.common.errors.sessionEnded })
        }
        onLogout={async () => {
          await authApi.logout().catch(() => undefined)
          resetToLogin(null)
        }}
      />
    )
  } else if (step === 'mfa') {
    body = (
      <MfaStep
        onBack={() => {
          setNotice(null)
          setStep('login')
        }}
        onSubmit={async (code) => {
          const req = { username, password: secret.current.password, ...code }
          const r = secret.current.ldap ? await authApi.ldapLogin(req) : await authApi.login(req)
          afterLogin(r, username)
        }}
      />
    )
  } else {
    body = (
      <LoginStep
        username={username}
        notice={notice}
        sso={sso.data}
        explicitReturnTo={explicitReturnTo}
        onSubmit={async (name, password, ldap) => {
          setUsername(name)
          secret.current = { password, ldap }
          try {
            const r = ldap
              ? await authApi.ldapLogin({ username: name, password })
              : await authApi.login({ username: name, password })
            afterLogin(r, name)
          } catch (e) {
            if (isApiError(e) && e.status === 401 && e.code === 'MFA_REQUIRED') {
              setNotice(null)
              setStep('mfa')
              return
            }
            secret.current.password = ''
            setNotice({ type: 'error', text: loginError(e) })
          }
        }}
      />
    )
  }

  return (
    <main className={s.canvas}>
      <LoginStage active={!session.isLoading} />
      <div className={s.panel}>
        <div className={s.column}>
          <div className={s.brand}>
            <Logo size={48} />
            <h1 className="mx-0 mb-0 mt-3 text-2xl font-semibold text-foreground">
              {msg.common.product}
            </h1>
            <p className="mx-0 mb-0 mt-1 text-muted-foreground">{T.subtitle}</p>
          </div>
          {body}
        </div>
      </div>
    </main>
  )
}

function LoginStep({
  username,
  notice,
  sso,
  explicitReturnTo,
  onSubmit,
}: {
  username: string
  notice: NoticeState
  sso: SsoProvider | undefined
  explicitReturnTo: string | null
  onSubmit: (username: string, password: string, ldap: boolean) => Promise<void>
}) {
  const [form] = Form.useForm<{ username: string; password: string }>()
  const [busy, setBusy] = useState(false)
  const [ldap, setLdap] = useState(false)
  const ssoOn = !!sso?.enabled
  const oidcHref =
    sso?.kind === 'oidc' ? oidcLoginHref(sso.loginUrl, explicitReturnTo) : sso?.loginUrl
  const initialFocus = useRef<'username' | 'password'>(username ? 'password' : 'username')

  useEffect(() => {
    const raf = window.requestAnimationFrame(() => {
      try {
        const active = document.activeElement
        if (active && active !== document.body && active.closest('form')) return
        ;(form.getFieldInstance(initialFocus.current) as { focus?: () => void } | null)?.focus?.()
      } catch {
        // 忽略无布局测试环境中的聚焦异常
      }
    })
    return () => window.cancelAnimationFrame(raf)
  }, [form])

  const submit = async (v: { username: string; password: string }) => {
    setBusy(true)
    try {
      await onSubmit(v.username.trim(), v.password, ldap)
    } finally {
      setBusy(false)
      form.setFieldValue('password', '')
    }
  }

  return (
    <Card>
      {notice && (
        <div className="mb-6">
          <Notice type={notice.type}>{notice.text}</Notice>
        </div>
      )}
      <Form
        form={form}
        requiredMark={false}
        initialValues={{ username }}
        onFinish={(v) => void submit(v)}
      >
        <Form.Item
          name="username"
          label={T.username}
          rules={[{ required: true, whitespace: true, message: T.usernameRequired }]}
        >
          <Input
            size="lg"
            leading={<User aria-hidden />}
            autoComplete="username"
            autoFocus={!username}
            spellCheck={false}
          />
        </Form.Item>
        <Form.Item
          name="password"
          label={T.password}
          rules={[{ required: true, message: T.passwordRequired }]}
        >
          <PasswordInput
            size="lg"
            leading={<Lock aria-hidden />}
            autoComplete="current-password"
            autoFocus={!!username}
          />
        </Form.Item>
        <Button size="lg" className="mt-2 w-full" type="submit" loading={busy}>
          {ldap ? T.ldapMode : T.login}
        </Button>
      </Form>
      {ssoOn && (
        <>
          <div className={s.divider}>{T.or}</div>
          {sso.kind === 'ldap' ? (
            <Button variant="outline" size="lg" className="w-full" onClick={() => setLdap(!ldap)}>
              <ShieldCheck aria-hidden />
              {ldap ? T.localMode : sso.name ? T.ssoNamed(sso.name) : T.sso}
            </Button>
          ) : (
            <Button variant="outline" size="lg" className="w-full" asChild>
              <a href={oidcHref}>
                <ShieldCheck aria-hidden />
                {sso.name ? T.ssoNamed(sso.name) : T.sso}
              </a>
            </Button>
          )}
        </>
      )}
    </Card>
  )
}

function MfaStep({
  onBack,
  onSubmit,
}: {
  onBack: () => void
  onSubmit: (code: { totpCode?: string; recoveryCode?: string }) => Promise<void>
}) {
  const [recovery, setRecovery] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [form] = Form.useForm<{ code: string }>()

  const submit = async ({ code }: { code: string }) => {
    setBusy(true)
    setError('')
    try {
      await onSubmit(recovery ? { recoveryCode: code.trim() } : { totpCode: code.trim() })
    } catch (e) {
      setError(isApiError(e) && e.status === 401 ? T.mfaInvalid : loginError(e))
      form.setFieldValue('code', '')
    } finally {
      setBusy(false)
    }
  }

  return (
    <Card>
      <h2 className="m-0 text-lg font-semibold text-foreground">
        {recovery ? T.recoveryTitle : T.mfaTitle}
      </h2>
      <p className={s.cardDesc}>{recovery ? T.recoveryDesc : T.mfaDesc}</p>
      {error && (
        <div className="mb-6">
          <Notice type="error">{error}</Notice>
        </div>
      )}
      <Form
        form={form}
        requiredMark={false}
        onFinish={(v) => void submit(v)}
        key={recovery ? 'r' : 't'}
      >
        {recovery ? (
          <Form.Item
            name="code"
            label={T.recoveryCode}
            rules={[{ required: true, whitespace: true, message: T.recoveryRequired }]}
          >
            <Input size="lg" autoComplete="off" spellCheck={false} autoFocus />
          </Form.Item>
        ) : (
          <Form.Item
            name="code"
            label={T.mfaCode}
            rules={[{ required: true, pattern: /^\d{6}$/, message: T.mfaCodeRequired }]}
          >
            <Input
              size="lg"
              inputMode="numeric"
              autoComplete="one-time-code"
              maxLength={6}
              autoFocus
            />
          </Form.Item>
        )}
        <Button size="lg" className="mt-2 w-full" type="submit" loading={busy}>
          {T.verify}
        </Button>
      </Form>
      <div className="mt-4 flex items-center justify-between">
        <Button variant="link" onClick={onBack}>
          {T.backToLogin}
        </Button>
        <Button
          variant="link"
          onClick={() => {
            form.resetFields()
            setRecovery(!recovery)
            setError('')
          }}
        >
          {recovery ? T.useTotp : T.useRecovery}
        </Button>
      </div>
    </Card>
  )
}

function PasswordStep({
  username,
  expired,
  prefill,
  onDone,
  onSessionExpired,
  onLogout,
}: {
  username: string
  expired: boolean
  prefill: string
  onDone: () => void
  onSessionExpired: () => void
  onLogout: () => Promise<void>
}) {
  const [form] = Form.useForm<{ current: string; next: string; confirm: string }>()
  const next = Form.useWatch('next', form) ?? ''
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const desc = expired ? T.expiredDesc(username) : T.setDesc(username)

  const submit = async (v: { current: string; next: string }) => {
    setBusy(true)
    setError('')
    try {
      await authApi.changePassword({ current: v.current, new: v.next })
      onDone()
    } catch (e) {
      if (isApiError(e) && e.status === 401) {
        onSessionExpired()
        return
      }
      if (isApiError(e) && e.status === 403) {
        form.setFields([{ name: 'current', errors: [expired ? e.message : T.wrongCurrent] }])
        if (typeof form.scrollToField === 'function') {
          try {
            form.scrollToField('current', { focus: true, block: 'center' })
          } catch {
            // 忽略无布局测试环境中的滚动异常，保留字段错误绑定
          }
        }
      } else {
        const failure = internalError(e)
        const mapped = !failure
          ? applyFormFieldErrors(
              (fields) => form.setFields(fields as Parameters<typeof form.setFields>[0]),
              e,
              { fieldMap: { new: 'next' } },
            )
          : { applied: 0, fields: [] as (string | number)[][], firstField: undefined }
        const known = new Set(['current', 'next', 'confirm'])
        const firstKnown = mapped.fields.find(
          (path) => typeof path[0] === 'string' && known.has(path[0]),
        )
        if (firstKnown) {
          if (typeof form.scrollToField === 'function') {
            try {
              form.scrollToField(firstKnown as Parameters<typeof form.scrollToField>[0], {
                focus: true,
                block: 'center',
              })
            } catch {
              // 忽略无布局测试环境中的滚动异常，保留字段错误绑定
            }
          }
        } else {
          setError(errorText(e))
        }
      }
    } finally {
      setBusy(false)
    }
  }

  return (
    <Card
      help={
        <>
          <p>{T.afterSave}</p>
          <p>
            {T.notYou}
            <Button variant="link" onClick={() => void onLogout()}>
              {T.logout}
            </Button>
          </p>
        </>
      }
    >
      <h2 className="m-0 text-lg font-semibold text-foreground">
        {expired ? T.expiredTitle : T.setTitle}
      </h2>
      <p className={s.cardDesc}>
        {desc[0]}
        <b>{desc[1]}</b>
        {desc[2]}
        <br />
        {desc[3]}
      </p>
      {error && (
        <div className="mb-6">
          <Notice type="error">{error}</Notice>
        </div>
      )}
      <Form
        form={form}
        requiredMark={false}
        initialValues={{ current: prefill }}
        onFinish={(v) => void submit(v)}
      >
        {/* eslint-disable-next-line hiops/no-raw-control -- 让浏览器的密码管理器把新密码记到这个账号上，不可见也不可聚焦 */}
        <input
          type="text"
          name="username"
          autoComplete="username"
          value={username}
          readOnly
          className="sr-only"
          tabIndex={-1}
          aria-hidden
        />
        <Form.Item
          name="current"
          label={expired ? T.currentPassword : T.tempPassword}
          rules={[{ required: true, message: T.currentRequired }]}
        >
          <PasswordInput
            size="lg"
            leading={<Lock aria-hidden />}
            autoComplete="current-password"
            autoFocus={!prefill}
          />
        </Form.Item>
        <Form.Item
          name="next"
          label={T.newPassword}
          extra={<PasswordRules value={next} id="hi-password-rules" />}
          rules={[
            {
              validator: (_, v: string) =>
                passwordValid(v ?? '')
                  ? Promise.resolve()
                  : Promise.reject(new Error(T.newInvalid)),
            },
            ({ getFieldValue }) => ({
              validator: (_, v: string) =>
                v && v === getFieldValue('current')
                  ? Promise.reject(new Error(T.sameAsCurrent))
                  : Promise.resolve(),
            }),
          ]}
        >
          <PasswordInput
            size="lg"
            leading={<Lock aria-hidden />}
            autoComplete="new-password"
            aria-describedby="hi-password-rules"
            autoFocus={!!prefill}
          />
        </Form.Item>
        <Form.Item
          name="confirm"
          label={T.confirmPassword}
          dependencies={['next']}
          rules={[
            ({ getFieldValue }) => ({
              validator: (_, v: string) =>
                v && v === getFieldValue('next')
                  ? Promise.resolve()
                  : Promise.reject(new Error(T.confirmMismatch)),
            }),
          ]}
        >
          <PasswordInput size="lg" leading={<Lock aria-hidden />} autoComplete="new-password" />
        </Form.Item>
        <Button size="lg" className="mt-2 w-full" type="submit" loading={busy}>
          {T.saveNew}
        </Button>
      </Form>
    </Card>
  )
}
