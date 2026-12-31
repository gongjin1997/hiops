// 访问令牌管理（页面设计「访问令牌」，列表模式）：平台视角查看并吊销全部访问令牌，展示用户姓名而非原始 ID。
import { useMemo } from 'react'
import { Link } from '@/lib/router'

import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { useListState, localPage } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { adminApi, adminKeys, useAdminAccounts, useAdminTokens, type AdminTokenView } from '../api'
import { computeTokenHealth } from '../util'
import {
  type Column,
  DataTable,
  Digits,
  Hint,
  Mono,
  RowActions,
  Status,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

const TK = msg.admin.tokens

export function TokensPage() {
  const perms = usePermissions(undefined)
  const confirm = useConfirm()
  const canRevoke = perms.has('system.user:write')
  const list = useListState({ filterKeys: ['status'] })

  const tokens = useAdminTokens()
  const accounts = useAdminAccounts(perms.has('system.user:read'))

  const ownerMap = useMemo(() => {
    const m = new Map<string, { name: string; username: string }>()
    for (const a of accounts.data ?? []) {
      m.set(a.id, { name: a.name, username: a.username })
    }
    return m
  }, [accounts.data])

  const rows = useMemo(() => {
    const kw = list.q.toLowerCase()
    const st = list.filters.status
    return tokens.data?.items.filter((t) => {
      const h = computeTokenHealth(t.expiresAt, t.revokedAt)
      if (st && h !== st) return false
      if (!kw) return true
      const owner = ownerMap.get(t.ownerId)
      return (
        t.name.toLowerCase().includes(kw) ||
        t.tokenPrefix.toLowerCase().includes(kw) ||
        (owner?.name.toLowerCase().includes(kw) ?? false) ||
        (owner?.username.toLowerCase().includes(kw) ?? false)
      )
    })
  }, [tokens.data, list.q, list.filters.status, ownerMap])

  const revoke = useAction(
    ({ id }: Pick<AdminTokenView, 'id' | 'ownerId'>) => adminApi.revokeToken(id),
    {
      invalidate: (_, token) => [adminKeys.tokens(), adminKeys.tokens(token.ownerId)],
      success: TK.revoked,
    },
  )

  const columns: Column<AdminTokenView>[] = [
    {
      key: 'name',
      sort: 'name',
      title: TK.cols.name,
      render: (_, r) => <span className="font-medium">{r.name}</span>,
    },
    {
      key: 'owner',
      title: TK.cols.owner,
      width: 164,
      render: (_, r) => {
        const owner = ownerMap.get(r.ownerId)
        if (!owner) return msg.common.empty
        return (
          <Link
            to={`/console/admin/users/${enc(r.ownerId)}/tokens`}
            title={`${owner.name} (${owner.username})`}
          >
            <span>{owner.name}</span> <Hint>{owner.username}</Hint>
          </Link>
        )
      },
    },
    {
      key: 'prefix',
      title: TK.cols.prefix,
      width: 152,
      showFrom: 1120,
      render: (_, r) => <Mono>{r.tokenPrefix}</Mono>,
    },
    {
      key: 'created',
      sort: '-createdAt',
      title: TK.cols.createdAt,
      width: TIME_WIDTH,
      showFrom: 1360,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    {
      key: 'expires',
      sort: 'expiresAt',
      title: TK.cols.expiresAt,
      width: TIME_WIDTH,
      showFrom: 940,
      render: (_, r) => <Time value={r.expiresAt} />,
    },
    {
      key: 'lastUsed',
      sort: '-lastUsedAt',
      title: TK.cols.lastUsed,
      width: TIME_WIDTH,
      render: (_, r) =>
        r.lastUsedAt ? (
          <Time value={r.lastUsedAt} />
        ) : (
          <span className="text-13 text-muted-foreground">{TK.neverUsed}</span>
        ),
    },
    {
      key: 'lastIp',
      title: TK.cols.lastIp,
      width: 140,
      showFrom: 1100,
      render: (_, r) => (r.lastUsedIp ? <Digits>{r.lastUsedIp}</Digits> : msg.common.empty),
    },
    {
      key: 'status',
      title: TK.cols.status,
      width: 104,
      render: (_, r) => (
        <Status domain="tokenHealth" value={computeTokenHealth(r.expiresAt, r.revokedAt)} />
      ),
    },
    {
      key: 'ops',
      title: TK.cols.actions,
      width: 88,
      render: (_, r) =>
        // 过期的已经用不了，不再给“吊销”
        canRevoke &&
        ['active', 'expiring'].includes(computeTokenHealth(r.expiresAt, r.revokedAt)) ? (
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
                    onOk: () => revoke.mutateAsync({ id: r.id, ownerId: r.ownerId }),
                  }),
              },
            ]}
          />
        ) : null,
    },
  ]

  return (
    <DataTable<AdminTokenView>
      id="admin.tokens"
      rowKey={(r) => r.id}
      columns={columns}
      {...localPage(
        list,
        tokens.isError ? undefined : rows,
        {
          name: (r) => r.name,
          createdAt: (r) => r.createdAt,
          expiresAt: (r) => r.expiresAt,
          lastUsedAt: (r) => r.lastUsedAt,
        },
        '-createdAt',
      )}
      query={tokens}
      noMatch={list.filtered && { title: TK.noMatch, onClear: list.reset }}
      empty={{ title: TK.emptyTitle, description: TK.emptyDesc }}
      toolbar={{
        search: { value: list.q, onChange: list.setQ, placeholder: TK.search },
        filters: [
          {
            key: 'status',
            label: TK.statusFilter,
            value: list.filters.status,
            onChange: (v) => list.setFilter('status', v),
            options: Object.entries(TK.statuses).map(([value, label]) => ({ value, label })),
          },
        ],
        filtered: list.filtered,
        onReset: list.reset,
        updatedAt: tokens.dataUpdatedAt || undefined,
        onRefresh: () => void tokens.refetch(),
        refreshing: tokens.isFetching,
      }}
    />
  )
}
