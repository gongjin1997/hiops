// 个人账号（页面设计「个人账号」，对象详情模式）：左栏对象面板（姓名、登录名、平台角色）和分区导航；
// 分区：基本资料；安全（修改密码，双因素认证的开启与恢复码，DESIGN.md「一次性凭证」只显示一次）；登录设备（退出其他全部设备是普通确认）；
// 访问令牌（名称、有效期、最后使用；新建后只显示一次；吊销走普通确认；令牌继承本人权限，不单独选范围）。
import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { useNavigate, useParams } from '@/lib/router'
import { useQueryClient } from '@tanstack/react-query'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { PasswordRules, passwordValid } from '@/domain/Password/PasswordRules'
import { authApi, useMe } from '@/lib/auth'
import { formatTime } from '@/lib/format'
import { usePageCrumbs } from '@/lib/page/meta'
import { ENV_CLASS_TONE, normalizeEnvClass, useEnvironments, type Environment } from '@/lib/env'
import { useAction, errorText } from '@/lib/query/action'
import { broadcastAuthzSync, resetLastPermVersion } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { hueOf } from '@/lib/kind'
import { labelOf } from '@/lib/status'
import { deviceName } from '@/lib/format/device'
import {
  accountApi,
  accountKeys,
  tokenState,
  useMfa,
  useSessions,
  useTokens,
  type SessionItem,
  type TokenItem,
} from './api'
import s from './account.module.css'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  Form,
  FormActions,
  FormModal,
  Hint,
  Input,
  internalError,
  Mono,
  NotFound,
  Notice,
  NumberInput,
  ObjectSummary,
  OneTimeSecret,
  PasswordInput,
  RowActions,
  SectionNav,
  SectionTitle,
  Spinner,
  SplitPanel,
  Status,
  StatusDot,
  StatusTag,
  Tag,
  Time,
  TIME_WIDTH,
  toast,
  useConfirm,
} from '@/kit'

const T = msg.account
const SECTIONS = ['profile', 'security', 'sessions', 'tokens'] as const
type Section = (typeof SECTIONS)[number]

/** 422/400 已由 useAction 映射到已知表单字段时，不再在表单顶部或底部重复同一条提示条。 */
function hasFieldErrorsFor(e: unknown, fields: readonly string[]): boolean {
  return isApiError(e) && !internalError(e) && e.fieldErrors.some((f) => fields.includes(f.field))
}

export function AccountPage() {
  const { section = 'profile' } = useParams()
  const me = useMe()
  const user = me.data?.user
  const known = SECTIONS.includes(section as Section)
  usePageCrumbs([known && { label: T.sections[section as Section] }])
  if (!known) return <NotFound />
  return (
    <SplitPanel
      side={
        <>
          <ObjectSummary
            name={user?.name ?? msg.common.empty}
            meta={<Mono>{user?.username}</Mono>}
            facts={[{ label: T.platformRole, value: user?.isAdmin ? T.platformAdmin : T.member }]}
          />
          <SectionNav
            label={T.navLabel}
            active={section}
            groups={[
              {
                items: SECTIONS.map((k) => ({ key: k, label: T.sections[k], to: `/account/${k}` })),
              },
            ]}
          />
        </>
      }
    >
      {section === 'profile' && <Profile />}
      {section === 'security' && <Security />}
      {section === 'sessions' && <Sessions />}
      {section === 'tokens' && <Tokens key={user?.id} />}
    </SplitPanel>
  )
}

/** 姓名、登录名和平台角色在左栏，这里只列能进入的环境。 */
function Profile() {
  const envs = useEnvironments()
  const columns: Column<Environment>[] = [
    {
      key: 'name',
      title: T.envName,
      render: (_, e) => <span className="font-medium">{e.name}</span>,
    },
    {
      key: 'class',
      title: T.envClass,
      width: 160,
      render: (_, e) => {
        const cls = normalizeEnvClass(e.class)
        return (
          <StatusTag tone={ENV_CLASS_TONE[cls]} icon={false}>
            {msg.shell.envClass[cls]}
          </StatusTag>
        )
      },
    },
    {
      key: 'level',
      title: T.envLevel,
      width: 160,
      render: (_, e) => (
        <Tag hue={hueOf('level', e.level)}>
          {labelOf(msg.common.envLevels, e.level, 'common.envLevels')}
        </Tag>
      ),
    },
  ]
  return (
    <DataTable<Environment>
      variant="bare"
      noFoot
      ariaLabel={T.environments}
      columns={columns}
      data={envs.data}
      query={envs}
      rowKey={(e) => e.id}
      empty={{ title: T.noEnvironments }}
    />
  )
}

function Security() {
  const me = useMe()
  const sec = me.data?.security
  return (
    <div className={s.section}>
      {sec?.passwordExpiringSoon && (
        <Notice type="warning">{T.expiringSoon(sec.passwordExpiresInDays)}</Notice>
      )}
      <div className="grid grid-cols-12 gap-x-6 gap-y-8">
        <div className="col-span-12 min-w-0 lg:col-span-6">
          <PasswordBlock username={me.data?.user.username ?? ''} />
        </div>
        <div className="col-span-12 min-w-0 lg:col-span-6">
          <MfaBlock />
        </div>
      </div>
    </div>
  )
}

function PasswordBlock({ username }: { username: string }) {
  const [form] = Form.useForm<{ current: string; next: string; confirm: string }>()
  const next = Form.useWatch('next', form) ?? ''
  const navigate = useNavigate()
  const qc = useQueryClient()
  const [error, setError] = useState('')
  const change = useAction(
    (v: { current: string; next: string }) =>
      authApi.changePassword({ current: v.current, new: v.next }),
    {
      form,
      fieldMap: { new: 'next' },
      errorToast: false,
      onSuccess: () => {
        resetLastPermVersion()
        qc.clear()
        broadcastAuthzSync('authz-changed')
        navigate('/login', { replace: true })
      },
      success: T.passwordChanged,
    },
  )
  const submit = (v: { current: string; next: string }) => {
    setError('')
    change.mutate(v, {
      onError: (e) => {
        if (isApiError(e) && e.status === 403) {
          form.setFields([{ name: 'current', errors: [e.message] }])
          if (typeof form.scrollToField === 'function') {
            try {
              form.scrollToField('current', { focus: true, block: 'center' })
            } catch {
              // 忽略无布局测试环境中的滚动异常，保留字段错误绑定
            }
          }
        } else if (!hasFieldErrorsFor(e, ['current', 'new', 'next', 'confirm'])) {
          setError(errorText(e))
        }
      },
    })
  }
  return (
    <section className="flex flex-col gap-4" aria-labelledby="pw-title">
      <SectionTitle id="pw-title" topic="auth">
        {T.password}
      </SectionTitle>
      <p className="text-muted-foreground">{T.passwordDesc}</p>
      {error && <Notice type="error">{error}</Notice>}
      <Form form={form} requiredMark={false} onFinish={submit}>
        {/* eslint-disable-next-line hiops/no-raw-control -- 给密码管理器识别账号的隐藏字段，不可见也不可聚焦 */}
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
          label={T.currentPassword}
          rules={[{ required: true, message: msg.auth.currentRequired }]}
        >
          <PasswordInput autoComplete="current-password" />
        </Form.Item>
        <Form.Item
          name="next"
          label={T.newPassword}
          extra={<PasswordRules value={next} id="acc-pw-rules" />}
          rules={[
            {
              validator: (_, v: string) =>
                passwordValid(v ?? '')
                  ? Promise.resolve()
                  : Promise.reject(new Error(msg.auth.newInvalid)),
            },
            ({ getFieldValue }) => ({
              validator: (_, v: string) =>
                v && v === getFieldValue('current')
                  ? Promise.reject(new Error(msg.auth.sameAsCurrent))
                  : Promise.resolve(),
            }),
          ]}
        >
          <PasswordInput autoComplete="new-password" aria-describedby="acc-pw-rules" />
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
                  : Promise.reject(new Error(msg.auth.confirmMismatch)),
            }),
          ]}
        >
          <PasswordInput autoComplete="new-password" />
        </Form.Item>
        <FormActions>
          <Button type="submit" loading={change.isPending}>
            {T.savePassword}
          </Button>
        </FormActions>
      </Form>
    </section>
  )
}

function MfaBlock() {
  const mfa = useMfa()
  const qc = useQueryClient()
  const [setupOpen, setSetupOpen] = useState(false)
  const [disableOpen, setDisableOpen] = useState(false)
  const st = mfa.data
  let content: ReactNode
  if (mfa.isLoading) {
    content = (
      <div role="status" aria-label={msg.common.loading}>
        <Spinner />
      </div>
    )
  } else if (mfa.isError) {
    content =
      isApiError(mfa.error) && mfa.error.status === 403 ? (
        <Notice type="warning">{mfa.error.message}</Notice>
      ) : (
        <Notice
          type="error"
          action={
            <Button variant="outline" onClick={() => void mfa.refetch()}>
              {msg.common.retry}
            </Button>
          }
        >
          {errorText(mfa.error)}
        </Notice>
      )
  } else if (st?.enabled) {
    content = (
      <>
        <DescriptionList
          columns={1}
          items={[
            { label: T.mfaVerifiedAt, value: <Time value={st.verifiedAt} /> },
            { label: T.mfaRecovery, value: T.mfaRecoveryLeft(st.recoveryRemaining) },
          ]}
        />
        <div>
          <Button variant="destructive-outline" onClick={() => setDisableOpen(true)}>
            {T.mfaDisable}
          </Button>
        </div>
      </>
    )
  } else {
    content = (
      <div>
        <Button variant="outline" onClick={() => setSetupOpen(true)} disabled={!st}>
          {T.mfaEnable}
        </Button>
      </div>
    )
  }
  return (
    <section className="flex flex-col gap-4" aria-labelledby="mfa-title">
      <SectionTitle
        id="mfa-title"
        topic="mfa"
        extra={
          st && (
            <StatusDot tone={st.enabled ? 'success' : st.required ? 'warning' : 'neutral'}>
              {st.enabled ? T.mfaOn : st.required ? T.mfaRequired : T.mfaOff}
            </StatusDot>
          )
        }
      >
        {T.mfa}
      </SectionTitle>
      <p className="text-muted-foreground">{T.mfaDesc}</p>
      {content}
      {setupOpen && (
        <MfaSetupModal
          onClose={() => {
            setSetupOpen(false)
            void qc.invalidateQueries({ queryKey: accountKeys.mfa })
          }}
        />
      )}
      {disableOpen && <MfaDisableModal onClose={() => setDisableOpen(false)} />}
    </section>
  )
}

function MfaSetupModal({ onClose }: { onClose: () => void }) {
  const [form] = Form.useForm<{ code: string }>()
  const [setup, setSetup] = useState<{ secret: string; otpauthUri: string } | null>(null)
  const [codes, setCodes] = useState<string[] | null>(null)
  const [error, setError] = useState('')
  const begin = useAction(() => accountApi.mfaSetup(), {
    errorToast: false,
    onSuccess: (r) => setSetup(r),
  })
  const enable = useAction((code: string) => accountApi.mfaEnable(code), {
    form,
    errorToast: false,
    onSuccess: (r) => {
      setCodes(r.recoveryCodes)
      void toast.success(T.mfaEnabled)
    },
  })
  const started = useRef(false)
  useEffect(() => {
    if (started.current) return
    started.current = true
    begin.mutate()
  }, [begin])
  useEffect(() => {
    if (!setup) return
    const raf = window.requestAnimationFrame(() => {
      try {
        ;(form.getFieldInstance('code') as { focus?: () => void } | null)?.focus?.()
      } catch {
        // 忽略无布局测试环境中的聚焦异常
      }
    })
    return () => window.cancelAnimationFrame(raf)
  }, [setup, form])
  if (codes) {
    return (
      <FormModal
        open
        title={T.recoveryTitle}
        onClose={onClose}
        onSubmit={onClose}
        submitText={T.recoveryDone}
        cancelText={msg.common.close}
      >
        <OneTimeSecret
          secret={codes.join('\n')}
          warning={T.recoveryWarn}
          filename="recovery-codes.txt"
        />
        <div className="mx-0 mb-0 mt-4 grid grid-cols-[repeat(2,max-content)] gap-x-8 gap-y-2 font-mono text-xs">
          {codes.map((c) => (
            <span key={c}>{c}</span>
          ))}
        </div>
      </FormModal>
    )
  }
  return (
    <FormModal
      open
      title={T.mfaSetupTitle}
      onClose={onClose}
      readOnly={!setup}
      submitText={T.mfaConfirm}
      submitting={enable.isPending}
      error={error}
      onSubmit={() =>
        void form.validateFields().then((v) => {
          setError('')
          enable.mutate(v.code.trim(), {
            onError: (e) => {
              if (!hasFieldErrorsFor(e, ['code'])) setError(errorText(e))
            },
          })
        })
      }
    >
      {begin.isPending && !setup ? (
        <div role="status" aria-label={msg.common.loading}>
          <Spinner />
        </div>
      ) : begin.isError && !setup ? (
        <Notice
          type="error"
          action={
            <Button
              variant="outline"
              onClick={() => {
                setError('')
                begin.mutate()
              }}
            >
              {msg.common.retry}
            </Button>
          }
        >
          {errorText(begin.error)}
        </Notice>
      ) : (
        setup && (
          <>
            <p>{T.mfaStep1}</p>
            <DescriptionList
              columns={1}
              items={[
                { label: T.mfaSecret, value: <CopyText value={setup.secret} head={64} tail={0} /> },
                {
                  label: T.mfaUri,
                  value: (
                    <span className="break-all">
                      <CopyText value={setup.otpauthUri} head={36} tail={8} />
                    </span>
                  ),
                },
              ]}
            />
            <p>{T.mfaStep2}</p>
            <Form form={form} requiredMark={false}>
              <Form.Item
                name="code"
                label={T.mfaCode}
                rules={[{ required: true, pattern: /^\d{6}$/, message: T.mfaCodeInvalid }]}
              >
                <Input inputMode="numeric" autoComplete="one-time-code" maxLength={6} autoFocus />
              </Form.Item>
            </Form>
          </>
        )
      )}
    </FormModal>
  )
}

function MfaDisableModal({ onClose }: { onClose: () => void }) {
  const [form] = Form.useForm<{ password: string; code?: string; recoveryCode?: string }>()
  const [error, setError] = useState('')
  const disable = useAction(
    (v: { password: string; code?: string; recoveryCode?: string }) => accountApi.mfaDisable(v),
    {
      form,
      errorToast: false,
      invalidate: [accountKeys.mfa],
      success: T.mfaDisabled,
      onSuccess: onClose,
    },
  )
  return (
    <FormModal
      open
      title={T.mfaDisableTitle}
      onClose={onClose}
      danger
      submitText={T.mfaDisable}
      submitting={disable.isPending}
      error={error}
      onSubmit={() =>
        void form.validateFields().then((v) => {
          setError('')
          const code = v.code?.trim()
          const recoveryCode = v.recoveryCode?.trim()
          if (!code && !recoveryCode) {
            form.setFields([{ name: 'code', errors: [T.mfaDisableNeedCode] }])
            if (typeof form.scrollToField === 'function') {
              try {
                form.scrollToField('code', { focus: true, block: 'center' })
              } catch {
                // 忽略无布局测试环境中的滚动异常
              }
            }
            return
          }
          const body = {
            password: v.password,
            ...(code ? { code } : {}),
            ...(recoveryCode ? { recoveryCode } : {}),
          }
          disable.mutate(body, {
            onError: (e) => {
              if (!hasFieldErrorsFor(e, ['password', 'code', 'recoveryCode']))
                setError(errorText(e))
            },
          })
        })
      }
    >
      <p>{T.mfaDisableDesc}</p>
      <Form form={form} requiredMark={false}>
        <Form.Item
          name="password"
          label={T.currentPassword}
          rules={[{ required: true, message: msg.auth.currentRequired }]}
        >
          <PasswordInput autoComplete="current-password" />
        </Form.Item>
        <Form.Item
          name="code"
          label={T.mfaCode}
          rules={[
            {
              validator: (_, val?: string) => {
                const trimmed = val?.trim() ?? ''
                return !trimmed || /^\d{6}$/.test(trimmed)
                  ? Promise.resolve()
                  : Promise.reject(new Error(T.mfaCodeInvalid))
              },
            },
          ]}
        >
          <Input inputMode="numeric" autoComplete="one-time-code" maxLength={6} />
        </Form.Item>
        <Form.Item name="recoveryCode" label={T.mfaRecoveryCode}>
          <Input autoComplete="off" />
        </Form.Item>
      </Form>
    </FormModal>
  )
}

function Sessions() {
  const sessions = useSessions()
  const confirm = useConfirm()
  const qc = useQueryClient()
  const revoke = useAction((id: string) => accountApi.revokeSession(id), {
    invalidate: [accountKeys.sessions],
    success: T.sessionRevoked,
  })
  const items = sessions.data?.items ?? []
  const others = items.filter((x) => !x.current)
  const columns: Column<SessionItem>[] = [
    {
      key: 'device',
      title: T.cols.device,
      width: 220,
      ellipsis: true,
      render: (_, r) => (
        <span>
          {deviceName(r.userAgent) || T.unknownDevice}
          {r.current && (
            <>
              {' '}
              <StatusTag tone="success" icon={false}>
                {T.current}
              </StatusTag>
            </>
          )}
        </span>
      ),
    },
    {
      key: 'ip',
      title: T.cols.ip,
      width: 132,
      render: (_, r) => <Mono>{r.ipAddress || msg.common.empty}</Mono>,
    },
    {
      key: 'createdAt',
      title: T.cols.createdAt,
      width: TIME_WIDTH,
      showFrom: 900,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    {
      key: 'lastSeenAt',
      title: T.cols.lastSeenAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.lastSeenAt} relative />,
    },
    {
      key: 'expiresAt',
      title: T.cols.expiresAt,
      width: TIME_WIDTH,
      showFrom: 1080,
      render: (_, r) => <Time value={r.expiresAt} />,
    },
    {
      key: 'ops',
      title: T.cols.actions,
      width: 80,
      render: (_, r) =>
        r.current ? null : (
          <RowActions
            actions={[
              {
                key: 'revoke',
                label: T.revokeSession,
                danger: true,
                onClick: () =>
                  void confirm({
                    title: T.revokeSessionTitle,
                    content: T.revokeSessionBody,
                    okText: T.revokeSession,
                    danger: true,
                    onOk: () => revoke.mutateAsync(r.id),
                  }),
              },
            ]}
          />
        ),
    },
  ]
  const revokeOthers = () =>
    void confirm({
      title: T.revokeOthersTitle,
      content: T.revokeOthersBody(others.length),
      okText: T.revokeOthers,
      danger: true,
      onOk: async () => {
        try {
          for (const o of others) await accountApi.revokeSession(o.id)
          void toast.success(T.revokedOthers(others.length))
        } finally {
          await qc.invalidateQueries({ queryKey: accountKeys.sessions })
        }
      },
    })
  return (
    <>
      <DataTable<SessionItem>
        id="account.sessions"
        variant="bare"
        toolbar={{
          updatedAt: sessions.dataUpdatedAt,
          onRefresh: () => void sessions.refetch(),
          refreshing: sessions.isFetching,
          actions: (
            <Button
              variant="destructive-outline"
              disabled={others.length === 0}
              onClick={revokeOthers}
            >
              {T.revokeOthers}
            </Button>
          ),
        }}
        columns={columns}
        rowKey={(r) => r.id}
        data={sessions.data?.items}
        query={sessions}
        empty={{ title: T.sessionsEmpty }}
        ariaLabel={T.sections.sessions}
      />
    </>
  )
}

function Tokens() {
  const tokens = useTokens()
  const confirm = useConfirm()
  const [createOpen, setCreateOpen] = useState(false)
  const revoke = useAction((id: string) => accountApi.revokeToken(id), {
    invalidate: [accountKeys.tokens],
    success: T.revoked,
  })
  const columns: Column<TokenItem>[] = useMemo(
    () => [
      {
        key: 'name',
        title: T.cols.name,
        ellipsis: true,
        render: (_, r) => <span className="font-medium">{r.name}</span>,
      },
      {
        key: 'prefix',
        title: T.cols.prefix,
        width: 176,
        showFrom: 1080,
        render: (_, r) => <Mono>{r.tokenPrefix}</Mono>,
      },
      {
        key: 'created',
        title: T.cols.tokenCreated,
        width: TIME_WIDTH,
        showFrom: 900,
        render: (_, r) => <Time value={r.createdAt} />,
      },
      {
        key: 'expires',
        title: T.cols.tokenExpires,
        width: TIME_WIDTH,
        render: (_, r) => <Time value={r.expiresAt} />,
      },
      {
        key: 'used',
        title: T.cols.lastUsed,
        width: 212,
        ellipsis: true,
        render: (_, r) =>
          r.lastUsedAt ? (
            <span>
              <Time value={r.lastUsedAt} relative />
              {r.lastUsedIp ? ` ${T.usedFrom(r.lastUsedIp)}` : ''}
            </span>
          ) : (
            <span className="text-muted-foreground">{T.never}</span>
          ),
      },
      {
        key: 'status',
        title: T.cols.status,
        width: 96,
        render: (_, r) => <Status domain="tokenHealth" value={tokenState(r)} />,
      },
      {
        key: 'ops',
        title: T.cols.actions,
        width: 80,
        render: (_, r) =>
          !['active', 'expiring'].includes(tokenState(r)) ? null : (
            <RowActions
              actions={[
                {
                  key: 'revoke',
                  label: T.revoke,
                  danger: true,
                  onClick: () =>
                    void confirm({
                      title: T.revokeTitle(r.name),
                      content: T.revokeBody,
                      okText: T.revoke,
                      danger: true,
                      onOk: () => revoke.mutateAsync(r.id),
                    }),
                },
              ]}
            />
          ),
      },
    ],
    [confirm, revoke],
  )
  return (
    <>
      <DataTable<TokenItem>
        id="account.tokens"
        variant="bare"
        flexMinWidth={144}
        toolbar={{
          updatedAt: tokens.dataUpdatedAt,
          onRefresh: () => void tokens.refetch(),
          refreshing: tokens.isFetching,
          actions: (
            <Button onClick={() => setCreateOpen(true)}>
              <Plus aria-hidden />
              {T.newToken}
            </Button>
          ),
        }}
        columns={columns}
        rowKey={(r) => r.id}
        data={tokens.isError ? undefined : tokens.data?.items}
        query={tokens}
        empty={{
          title: T.tokensEmpty,
          description: T.tokensEmptyDesc,
          action: (
            <Button variant="outline" onClick={() => setCreateOpen(true)}>
              {T.newToken}
            </Button>
          ),
        }}
        ariaLabel={T.sections.tokens}
      />
      {createOpen && <CreateTokenModal onClose={() => setCreateOpen(false)} />}
    </>
  )
}

function CreateTokenModal({ onClose }: { onClose: () => void }) {
  const [form] = Form.useForm<{ name: string; days: number }>()
  const confirm = useConfirm()
  const [issued, setIssued] = useState<{ token: string; expiresAt: string } | null>(null)
  const [error, setError] = useState('')
  const create = useAction(
    async (v: { name: string; days: number }) => {
      const { token, item } = await accountApi.createToken({
        name: v.name.trim(),
        expiresInDays: v.days,
      })
      // 明文只交给当前弹窗，不能作为写请求的结果进入缓存。
      setIssued({ token, expiresAt: item.expiresAt })
    },
    {
      form,
      fieldMap: { expiresInDays: 'days', expiresAt: 'days' },
      errorToast: false,
      invalidate: [accountKeys.tokens],
    },
  )
  if (issued) {
    const confirmClose = async () => {
      if (
        await confirm({
          title: msg.common.confirmSavedTitle,
          content: msg.common.confirmSavedBody,
          okText: msg.common.confirmSavedOk,
          warning: true,
        })
      )
        onClose()
    }
    return (
      <FormModal
        open
        title={T.tokenCreated}
        onClose={confirmClose}
        onSubmit={onClose}
        submitText={T.tokenDone}
        cancelText={msg.common.close}
      >
        <OneTimeSecret
          secret={issued.token}
          warning={T.tokenWarn(formatTime(issued.expiresAt))}
          expiresAt={Date.parse(issued.expiresAt)}
          filename="access-token.txt"
        />
      </FormModal>
    )
  }
  return (
    <FormModal
      open
      title={T.newToken}
      onClose={() => {
        if (!create.isPending) onClose()
      }}
      submitText={msg.common.create}
      submitting={create.isPending}
      error={error}
      onSubmit={() => form.submit()}
    >
      <Form
        form={form}
        requiredMark={false}
        initialValues={{ days: 90 }}
        onFinish={(values) => {
          if (create.isPending) return
          setError('')
          create.mutate(values, {
            onError: (e) => {
              if (!hasFieldErrorsFor(e, ['name', 'expiresInDays', 'expiresAt', 'days']))
                setError(errorText(e))
            },
          })
        }}
      >
        <Form.Item
          name="name"
          label={T.tokenName}
          extra={T.tokenNameHelp}
          rules={[{ required: true, whitespace: true, message: T.tokenNameRequired }]}
        >
          <Input maxLength={150} autoFocus />
        </Form.Item>
        <Form.Item
          name="days"
          label={T.tokenExpiry}
          extra={T.tokenExpiryHelp}
          rules={[{ required: true }]}
        >
          <NumberInput min={1} max={365} precision={0} unit={T.dayUnit} />
        </Form.Item>
      </Form>
      <Hint>{T.tokenInherit}</Hint>
    </FormModal>
  )
}
