import { useState } from 'react'
import { Link } from '@/lib/router'

import { useQueryClient } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { envHref, useEnvironments } from '@/lib/env'
import { errorText, useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import {
  Button,
  type Column,
  DataTable,
  Form,
  FormDrawer,
  FormModal,
  Notice,
  Panel,
  StatusDot,
  Switch,
  Textarea,
  Time,
  TIME_WIDTH,
} from '@/kit'
import { adminApi, adminKeys, useUpgradeLeftovers, type UpgradeLeftoverItem as Item } from './api'
import L from './upgradeMessages.json'

const LF = msg.admin.upgrade.leftovers
// The previous-version migrator and older reports use different names for the same categories.
const labels: Record<string, string> = {
  ...LF.categories,
  ...L.categories,
  sendapi_reauth: LF.categories.api_call_auth,
  referenced_legacy_builtin: LF.categories.legacy_builtin,
  unsupported_kitting_format: LF.categories.kitting_format,
}
const categoryName = (key: string) =>
  Object.hasOwn(labels, key) ? labels[key] : LF.categories.general
const safeId = (value?: string) =>
  value && value !== '.' && value !== '..' && !/[/\\?#\s]/.test(value)

// Migration reports sometimes aggregate several templates in one environment.
// Only the original environment and explicitly recorded target may drive a link.
function destination(item: Item) {
  if (item.category === 'pending_account') {
    return item.source === 'iam_users' && safeId(item.itemKey)
      ? `/console/admin/users/${enc(item.itemKey)}/profile`
      : '/console/admin/users'
  }
  const env = item.environmentId
  if (!env || !safeId(env)) return
  const base = envHref(env)
  switch (item.category) {
    case 'sendapi_reauth':
    case 'api_call_auth': {
      const id = item.payload?.templateId
      return typeof id === 'string' && safeId(id)
        ? `${base}/apps/templates/${enc(id)}/edit`
        : `${base}/apps/templates`
    }
    case 'legacy_builtin':
    case 'referenced_legacy_builtin':
      return `${base}/config/dictionary`
    case 'unsupported_kitting_format':
    case 'kitting_format':
      return `${base}/delivery/projects`
    case 'iam_membership_conflict':
      return `/console/admin/environments/${enc(env)}/members`
    case 'version_table_rename':
      return `/console/admin/environments/${enc(env)}/database-connections`
  }
}

type Props = { actorId: string; canWrite: boolean; stillAuthorized: () => boolean }

export function UpgradeLeftovers({ actorId, canWrite, stillAuthorized }: Props) {
  const client = useQueryClient()
  const [filter, setFilter] = useState<string>()
  const [history, setHistory] = useState<number[]>([])
  const [includeResolved, setIncludeResolved] = useState(false)
  const [selected, setSelected] = useState<Item>()
  const [note, setNote] = useState('')
  const before = history.at(-1)
  const query = useUpgradeLeftovers(actorId, includeResolved, filter || undefined, before)
  const data = query.error ? undefined : query.data
  const envs = useEnvironments()
  const items = data?.items ?? []
  const count = data?.unresolvedCount ?? 0
  const next = data?.nextCursor
  const more =
    data?.hasMore &&
    next &&
    Number.isSafeInteger(next) &&
    next > 0 &&
    (!before || next < before) &&
    next === items.at(-1)?.id
      ? next
      : undefined
  const current =
    selected &&
    items.find(
      (row) =>
        row.id === selected.id &&
        row.itemKey === selected.itemKey &&
        row.category === selected.category &&
        row.environmentId === selected.environmentId &&
        !row.resolvedAt,
    )
  const resolve = useAction(
    async (row: Item) => {
      if (!stillAuthorized()) throw new Error(L.denied)
      try {
        const result = await adminApi.resolveLeftover(row.id, note.trim())
        if (result?.id !== row.id || !result.resolvedAt) throw new Error(L.unconfirmed)
      } catch (error) {
        await client.invalidateQueries({ queryKey: adminKeys.leftovers(actorId) })
        throw error
      }
    },
    {
      invalidate: [adminKeys.leftovers(actorId), adminKeys.upgrades],
      success: LF.resolvedMsg,
      errorToast: false,
      onSuccess: () => {
        setSelected(undefined)
        setHistory([])
      },
    },
  )
  const open = (category?: string) => {
    setFilter(category)
    setHistory([])
    setSelected(undefined)
    setIncludeResolved(false)
  }
  const actions = (row: Item) => {
    if (row.resolvedAt) return null
    const to = destination(row)
    return (
      <div className="flex items-center gap-2">
        {to && <Link to={to}>{L.process}</Link>}
        {canWrite && !query.isFetching && row.category !== 'pending_account' && (
          <Button
            variant="outline"
            size="sm"
            onClick={() => {
              resolve.reset()
              setNote('')
              setSelected(row)
            }}
          >
            {LF.resolve}
          </Button>
        )}
      </div>
    )
  }
  const columns: Column<Item>[] = [
    {
      key: 'category',
      title: LF.cols.category,
      width: 198,
      render: (_, row) => categoryName(row.category),
    },
    {
      key: 'environment',
      title: L.environment,
      width: 110,
      render: (_, row) =>
        row.environmentId
          ? (envs.data?.find((env) => env.id === row.environmentId)?.name ?? L.unknown)
          : L.platform,
    },
    {
      key: 'reason',
      title: LF.cols.reason,
      render: (_, row) => <span title={row.reason}>{row.reason}</span>,
    },
    {
      key: 'at',
      title: LF.cols.recordedAt,
      width: TIME_WIDTH,
      render: (_, row) => <Time value={row.recordedAt} />,
    },
    {
      key: 'status',
      title: LF.cols.status,
      width: 88,
      render: (_, row) => (
        <StatusDot tone={row.resolvedAt ? 'success' : 'warning'}>
          {row.resolvedAt ? LF.resolved : LF.unresolved}
        </StatusDot>
      ),
    },
    { key: 'actions', title: LF.cols.actions, width: 168, render: (_, row) => actions(row) },
  ]

  if (query.error)
    return (
      <Notice
        type="error"
        action={
          <Button variant="outline" onClick={() => void query.refetch()}>
            {L.retry}
          </Button>
        }
      >
        {isApiError(query.error) && query.error.status === 403 ? L.denied : L.read}
      </Notice>
    )
  const single = count === 1 && filter === undefined ? items[0] : undefined
  const groups = Object.entries(data?.categoryCounts ?? {}).map(([key, n]) => (
    <Button variant="outline" size="sm" key={key} onClick={() => open(key)}>
      {categoryName(key)} {n}
    </Button>
  ))
  const compact = !single && groups.length <= 3
  return (
    <>
      {count > 0 && (
        <Panel
          height={compact ? 'auto' : 'fit'}
          padding={compact ? 'none' : 'default'}
          title={LF.title(count)}
          extra={
            <div className="flex items-center gap-2">
              {compact && groups}
              <Button variant="outline" onClick={() => open('')}>
                {L.leftoverAll}
              </Button>
            </div>
          }
        >
          {!compact && (
            <div className="flex flex-wrap items-center gap-2">
              {groups}
              {single && (
                <>
                  <span>{single.reason}</span>
                  {actions(single)}
                </>
              )}
            </div>
          )}
        </Panel>
      )}
      {filter !== undefined && (
        <FormDrawer
          open
          readOnly
          size={960}
          title={filter ? categoryName(filter) : L.leftoverTitle}
          onClose={() => open()}
          onSubmit={() => open()}
        >
          <div className="flex items-center justify-between gap-2">
            <span className="text-muted-foreground">{LF.desc}</span>
            <div className="flex items-center gap-2">
              <span>{LF.showResolved}</span>
              <Switch
                aria-label={LF.showResolved}
                size="sm"
                checked={includeResolved}
                onChange={(value) => {
                  setHistory([])
                  setIncludeResolved(value)
                }}
              />
            </div>
          </div>
          {items.some((row) => row.category === 'pending_account' && !row.resolvedAt) && (
            <Notice>{L.accountTip}</Notice>
          )}
          {data?.hasMore && !more && (
            <Notice
              type="error"
              action={
                <Button variant="outline" onClick={() => void query.refetch()}>
                  {L.retry}
                </Button>
              }
            >
              {L.leftoverInvalid}
            </Notice>
          )}
          <DataTable<Item>
            variant="inset"
            rowKey={(row) => String(row.id)}
            columns={columns}
            data={data?.items}
            query={query}
            empty={{ title: L.leftoverEmpty }}
            ariaLabel={L.leftoverTitle}
            cursor={{
              hasPrev: !!before && !query.isFetching,
              hasNext: !!more && !query.isFetching,
              onPrev: () => setHistory(history.slice(0, -1)),
              onNext: () => more && setHistory([...history, more]),
            }}
          />
        </FormDrawer>
      )}
      {current && canWrite && (
        <FormModal
          open
          width={520}
          title={LF.resolveTitle}
          submitText={LF.resolve}
          submitting={resolve.isPending}
          onClose={() => setSelected(undefined)}
          onSubmit={() => resolve.mutate(current)}
        >
          <Form>
            <p>{current.reason}</p>
            {!!resolve.error && <Notice type="error">{errorText(resolve.error)}</Notice>}
            <Form.Item label={LF.noteLabel} htmlFor="upgrade-note">
              <Textarea
                id="upgrade-note"
                rows={3}
                value={note}
                onChange={(e) => setNote(e.target.value)}
                placeholder={LF.notePlaceholder}
                maxLength={1000}
              />
            </Form.Item>
          </Form>
        </FormModal>
      )}
    </>
  )
}
