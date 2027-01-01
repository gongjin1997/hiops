// 用户详情（页面设计「用户管理」，对象详情模式）：基本资料、活跃会话、访问令牌（不含已下线的用户组/服务账号/角色）。
import { deviceName } from '@/lib/format/device'
import { ENV_CLASS_TONE, normalizeEnvClass } from '@/lib/env'
import { useParams } from '@/lib/router'

import type { AccountEnvironment } from '@/api/schema'
import { msg } from '@/i18n'
import { useMe, usePermissions } from '@/lib/auth'
import { usePageCrumbs } from '@/lib/page/meta'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { labelOf } from '@/lib/status'
import {
  adminApi,
  adminKeys,
  useAccountEnvironments,
  useAccountSessions,
  useAdminAccounts,
  useAdminTokens,
  type AdminAccount,
  type AdminSessionView,
  type AdminTokenView,
} from '../api'
import { AccountStatus } from '../sections/AccountStatus'
import { accountDisplayStatus, computeTokenHealth } from '../util'
import s from '../admin.module.css'
import {
  Button,
  type Column,
  DataTable,
  DescriptionList,
  Digits,
  ErrorState,
  Mono,
  NameLink,
  NotFound,
  ObjectSummary,
  PageLoading,
  Panel,
  RowActions,
  SectionNav,
  SectionTitle,
  SplitPanel,
  Status,
  StatusTag,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

const U = msg.admin.users
const TK = msg.admin.tokens

const SECTIONS = ['profile', 'sessions', 'tokens'] as const
type UserSection = (typeof SECTIONS)[number]

export function UserDetailPage() {
  const { id = '', section = 'profile' } = useParams()
  const accounts = useAdminAccounts()
  const user = (accounts.data ?? []).find((a) => a.id === id)
  const known = SECTIONS.includes(section as UserSection)
  const sec = section as UserSection

  usePageCrumbs([
    user && { label: user.name, to: `/console/admin/users/${enc(user.id)}/profile` },
    known && { label: U.sections[sec] },
  ])

  if (!known) return <NotFound />
  if (accounts.isLoading) return <PageLoading split />
  if (accounts.error)
    return (
      <Panel padding="none">
        <ErrorState error={accounts.error} onRetry={() => void accounts.refetch()} />
      </Panel>
    )
  if (!user) return <NotFound />

  const base = `/console/admin/users/${enc(user.id)}`

  return (
    <SplitPanel
      side={
        <>
          <ObjectSummary
            name={user.name}
            meta={user.username}
            facts={[
              { label: U.cols.status, value: <AccountStatus account={user} /> },
              { label: U.roleFilter, value: user.isAdmin ? U.platformAdmin : U.member },
              {
                label: U.cols.source,
                value: labelOf(U.sources, user.credentialType, 'admin.userSource'),
              },
            ]}
          />
          <SectionNav
            label={U.navLabel}
            active={sec}
            groups={[
              {
                items: SECTIONS.map((k) => ({ key: k, label: U.sections[k], to: `${base}/${k}` })),
              },
            ]}
          />
        </>
      }
    >
      {sec === 'profile' && <UserProfileSection user={user} />}
      {sec === 'sessions' && <UserSessionsSection user={user} />}
      {sec === 'tokens' && <UserTokensSection user={user} />}
    </SplitPanel>
  )
}

function UserProfileSection({ user }: { user: AdminAccount }) {
  const me = useMe()
  const perms = usePermissions(undefined)
  const confirm = useConfirm()
  const canWrite = perms.has('system.user:write')
  const isSelf = me.data?.user.id === user.id

  const unlock = useAction(() => adminApi.unlockAccount(user.id), {
    invalidate: [adminKeys.accounts],
    success: U.unlocked,
  })

  const resetMfa = useAction(() => adminApi.resetAccountMfa(user.id), {
    success: U.mfaReset,
  })

  const toggle = useAction(
    () => adminApi.updateAccount(user.id, { enabled: user.status === 'disabled' }),
    {
      invalidate: [adminKeys.accounts],
      success: user.status === 'disabled' ? U.enabledMsg : U.disabledMsg,
    },
  )

  return (
    <div className={s.section}>
      <SectionTitle
        extra={
          canWrite && (
            <>
              {accountDisplayStatus(user) === 'locked' && (
                <Button
                  variant="outline"
                  onClick={() => unlock.mutate()}
                  loading={unlock.isPending}
                >
                  {U.unlock}
                </Button>
              )}
              <Button
                variant="outline"
                onClick={() =>
                  void confirm({
                    title: U.resetMfaTitle(user.name),
                    content: U.resetMfaBody,
                    okText: U.resetMfa,
                    warning: true,
                    onOk: () => resetMfa.mutateAsync(),
                  })
                }
              >
                {U.resetMfa}
              </Button>
              {!isSelf && (
                <Button
                  variant={user.status !== 'disabled' ? 'destructive-outline' : 'outline'}
                  onClick={() =>
                    void confirm({
                      title:
                        user.status === 'disabled'
                          ? U.enableTitle(user.name)
                          : U.disableTitle(user.name),
                      content: user.status === 'disabled' ? U.enableBody : U.disableBody,
                      okText: user.status === 'disabled' ? U.enable : U.disable,
                      danger: user.status !== 'disabled',
                      warning: user.status === 'disabled',
                      onOk: () => toggle.mutateAsync(),
                    })
                  }
                >
                  {user.status === 'disabled' ? U.enable : U.disable}
                </Button>
              )}
            </>
          )
        }
      >
        {U.sections.profile}
      </SectionTitle>
      <DescriptionList
        columns={3}
        items={[
          { label: U.form.email, value: user.email },
          { label: U.cols.lastLogin, value: <Time value={user.lastLoginAt} /> },
          { label: U.cols.createdAt, value: <Time value={user.createdAt} /> },
        ]}
      />
      <UserEnvironments user={user} canOpen={perms.has('system.environment:read')} />
    </div>
  )
}

function UserEnvironments({ user, canOpen }: { user: AdminAccount; canOpen: boolean }) {
  const list = useAccountEnvironments(user.id)
  const E = U.envs
  const hint = user.isAdmin ? E.adminHint : canOpen ? E.hint : undefined
  return (
    <>
      <SectionTitle hint={list.data?.items.length ? hint : undefined}>{E.title}</SectionTitle>
      <DataTable<AccountEnvironment>
        variant="inset"
        noFoot
        rowKey={(r) => r.id}
        columns={[
          {
            key: 'name',
            title: E.name,
            render: (_, r) =>
              canOpen ? (
                <NameLink to={`/console/admin/environments/${enc(r.id)}/members`}>
                  {r.name}
                </NameLink>
              ) : (
                r.name
              ),
          },
          {
            key: 'class',
            title: E.class,
            width: 120,
            render: (_, r) => {
              const cls = normalizeEnvClass(r.class)
              return (
                <StatusTag tone={ENV_CLASS_TONE[cls]} icon={false}>
                  {msg.shell.envClass[cls]}
                </StatusTag>
              )
            },
          },
          {
            key: 'level',
            title: E.level,
            width: 120,
            render: (_, r) => labelOf(msg.common.envLevels, r.level, 'common.envLevels'),
          },
        ]}
        data={list.data?.items}
        query={list}
        empty={{ title: E.empty, description: E.emptyHint }}
        ariaLabel={E.title}
      />
    </>
  )
}

function UserSessionsSection({ user }: { user: AdminAccount }) {
  const perms = usePermissions(undefined)
  const confirm = useConfirm()
  const canWrite = perms.has('system.user:write')
  const sessions = useAccountSessions(user.id)

  const revokeOne = useAction((sid: string) => adminApi.revokeSession(user.id, sid), {
    invalidate: [adminKeys.accountSessions(user.id)],
    success: U.revokeOneDone,
  })

  const revokeAll = useAction(() => adminApi.revokeAllSessions(user.id), {
    invalidate: [adminKeys.accountSessions(user.id)],
    success: U.sessionsRevoked,
  })

  const columns: Column<AdminSessionView>[] = [
    {
      key: 'ua',
      title: U.sessionCols.device,
      // 和个人页写法一样：“Chrome · macOS”，原文放在提示里
      render: (_, r) => (
        <span title={r.userAgent}>{deviceName(r.userAgent ?? '') || msg.common.empty}</span>
      ),
    },
    {
      key: 'ip',
      title: U.sessionCols.ip,
      width: 148,
      render: (_, r) => <Digits>{r.ipAddress || msg.common.empty}</Digits>,
    },
    {
      key: 'created',
      title: U.sessionCols.createdAt,
      width: TIME_WIDTH,
      showFrom: 900,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    {
      key: 'seen',
      title: U.sessionCols.lastSeenAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.lastSeenAt} />,
    },
    {
      key: 'exp',
      title: U.sessionCols.expiresAt,
      width: TIME_WIDTH,
      showFrom: 1080,
      render: (_, r) => <Time value={r.expiresAt} />,
    },
    {
      key: 'ops',
      title: U.sessionCols.actions,
      width: 92,
      render: (_, r) =>
        canWrite ? (
          <RowActions
            actions={[
              {
                key: 'revoke',
                label: U.revokeOne,
                danger: true,
                onClick: () =>
                  void confirm({
                    title: U.revokeOneTitle(user.name),
                    content: U.revokeOneBody,
                    okText: U.revokeOne,
                    danger: true,
                    onOk: () => revokeOne.mutateAsync(r.id),
                  }),
              },
            ]}
          />
        ) : null,
    },
  ]

  const items = sessions.data?.items ?? []

  return (
    <>
      <DataTable<AdminSessionView>
        id="admin.userSessions"
        toolbar={{
          updatedAt: sessions.dataUpdatedAt || undefined,
          onRefresh: () => void sessions.refetch(),
          refreshing: sessions.isFetching,
          actions: canWrite && items.length > 0 && (
            <Button
              variant="destructive-outline"
              onClick={() =>
                void confirm({
                  title: U.revokeTitle(user.name),
                  content: U.revokeBody,
                  okText: U.revokeSessions,
                  danger: true,
                  onOk: () => revokeAll.mutateAsync(),
                })
              }
            >
              {U.revokeSessions}
            </Button>
          ),
        }}
        variant="bare"
        rowKey={(r) => r.id}
        columns={columns}
        data={items}
        query={sessions}
        empty={{ title: U.noSessions }}
      />
    </>
  )
}

function UserTokensSection({ user }: { user: AdminAccount }) {
  const perms = usePermissions(undefined)
  const confirm = useConfirm()
  const canRevoke = perms.has('system.user:write')
  const tokens = useAdminTokens(user.id)

  const revoke = useAction((id: string) => adminApi.revokeToken(id), {
    invalidate: [adminKeys.tokens(user.id), adminKeys.tokens()],
    success: TK.revoked,
  })

  const columns: Column<AdminTokenView>[] = [
    {
      key: 'name',
      title: TK.cols.name,
      render: (_, r) => <span className="font-medium">{r.name}</span>,
    },
    {
      key: 'prefix',
      title: TK.cols.prefix,
      width: 176,
      render: (_, r) => <Mono>{r.tokenPrefix}</Mono>,
    },
    {
      key: 'created',
      title: TK.cols.createdAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    {
      key: 'expires',
      title: TK.cols.expiresAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.expiresAt} />,
    },
    {
      key: 'status',
      title: TK.cols.status,
      width: 112,
      render: (_, r) => (
        <Status domain="tokenHealth" value={computeTokenHealth(r.expiresAt, r.revokedAt)} />
      ),
    },
    {
      key: 'ops',
      title: TK.cols.actions,
      width: 96,
      render: (_, r) =>
        canRevoke && !r.revokedAt ? (
          <RowActions
            actions={[
              {
                key: 'revoke',
                label: TK.revoke,
                danger: true,
                onClick: () =>
                  void confirm({
                    title: TK.revokeTitle(r.name),
                    content: TK.revokeBody,
                    okText: TK.revoke,
                    danger: true,
                    onOk: () => revoke.mutateAsync(r.id),
                  }),
              },
            ]}
          />
        ) : null,
    },
  ]

  return (
    <>
      <DataTable<AdminTokenView>
        id="admin.userTokens"
        toolbar={{
          updatedAt: tokens.dataUpdatedAt || undefined,
          onRefresh: () => void tokens.refetch(),
          refreshing: tokens.isFetching,
        }}
        variant="bare"
        rowKey={(r) => r.id}
        columns={columns}
        data={tokens.isError ? undefined : tokens.data?.items}
        query={tokens}
        empty={{ title: U.noTokens }}
      />
    </>
  )
}
