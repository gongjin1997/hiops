// 环境审计日志（页面设计「审计日志」，列表模式）：环境内全部业务写操作审计，游标翻页、只读、敏感字段服务端脱敏、展示签名校验状态。
import { startTransition, useState } from 'react'

import { useMe, useNavigation, useSiteTimezone } from '@/lib/auth'
import { isApiError } from '@/lib/request/errors'
import { dropdowns, textFields } from '../filters'
import { ExportButton } from '../ExportButton'
import L from '../messages.json'
import { msg } from '@/i18n'
import { useRequiredEnvId } from '@/lib/env'
import { useCursorPager, useDisplayedPage, useListState, useWindowQuery } from '@/lib/list'
import { type AuditEntry, auditColumns, AuditDrawer } from '@/domain/Audit/Audit'
import { identity, useEnvAuditLogs, type Scope } from '../api'
import { Button, DataTable, ForbiddenState, Notice, PageLoading, rangeToQuery, toast } from '@/kit'

const T = msg.audit

export function AuditPage() {
  const env = useRequiredEnvId()
  const me = useMe()
  const nav = useNavigation(env)
  const actor = identity(env, me.data, nav.data)
  if (me.isFetching || nav.isFetching) return <PageLoading />
  if (!actor || me.error || nav.error) return <ForbiddenState description={L.denied} />
  return <AuditScope scope={{ env, actor }} key={actor} />
}

const filterKeys = [
  'actor',
  'actorType',
  'action',
  'object',
  'resourceType',
  'outcome',
  'range',
  'from',
  'to',
]

function AuditScope({ scope }: { scope: Scope }) {
  const [revoked, revoke] = useState(false)
  if (revoked) return <ForbiddenState description={L.denied} />
  return <Results scope={scope} revoke={() => revoke(true)} />
}

interface View {
  key: string
  /** 首次读取时冻结的时间范围：翻页、导出都用它，刷新和换条件才重算 */
  window: { from?: string; to?: string }
  first?: string
  detail?: { row: AuditEntry; page: string }
  exportStatus: string
}

function Results({ scope, revoke }: { scope: Scope; revoke: () => void }) {
  const list = useListState({ filterKeys })
  const zone = useSiteTimezone()
  const [generation, setGeneration] = useState(0)
  const { range, from, to, ...fields } = list.filters
  const relative = range !== 'custom' && (!!range || !(from || to))
  const key = JSON.stringify([
    list.q,
    fields,
    range ?? (relative ? '7d' : 'custom'),
    !relative && from,
    !relative && to,
    zone,
    generation,
  ])

  const fresh = (): View => {
    if (!relative || (list.before && from && to))
      return { key, window: rangeToQuery('custom', from, to, '7d', zone), exportStatus: '' }
    if (range === 'all') return { key, window: {}, exportStatus: '' }
    const start = rangeToQuery(range, undefined, undefined, '7d', zone).from
    return { key, window: { from: start, to: new Date().toJSON() }, exportStatus: '' }
  }
  // 换条件或刷新时在渲染期重置这一组状态，不重建整页：重建会让正在输入的搜索框失去焦点、把“更多筛选”关掉。
  const [stored, setView] = useState(fresh)
  let view = stored
  if (view.key !== key) {
    view = fresh()
    setView(view)
  }
  const patch = (next: Partial<View>) => setView((v) => (v.key === key ? { ...v, ...next } : v))
  const setExportStatus = (exportStatus: string) => patch({ exportStatus })
  const { window, first, detail, exportStatus } = view

  const query = { q: list.q || undefined, ...fields, ...window }
  const change = useWindowQuery(relative)
  const logs = useEnvAuditLogs(
    scope,
    query,
    list.before,
    generation,
    list.before ? undefined : first,
  )
  const data = logs.error || logs.isFetching ? undefined : logs.data
  const display = useDisplayedPage(scope.actor, data, logs.isFetching && !logs.error)
  const next = data?.next
  const pager = useCursorPager(
    {
      ...list,
      setBefore: (before) => {
        patch({ exportStatus: '', ...(before ? {} : { first: data?.first }) })
        change({ before, ...window, range: range ?? (relative ? '7d' : 'custom') }, true)
      },
    },
    next,
  )
  const open =
    detail && detail.page === list.before && data?.items.includes(detail.row) ? detail.row : null

  const denied = isApiError(logs.error) && [401, 403, 404].includes(logs.error.status)
  const incomplete = data?.hasMore && !next
  const canRestart = typeof data?.first === 'string' && !!data.first.trim()
  // 清游标和重建时间范围应同时生效，避免先重读一次旧页。
  const refresh = () =>
    startTransition(() => {
      change({})
      setGeneration((n) => n + 1)
    })
  if (denied) return <ForbiddenState description={L.denied} />
  return (
    <>
      <DataTable<AuditEntry>
        id="audit.logs"
        toolbar={{
          search: {
            value: list.q,
            onChange: (q) => change({ q: q.trim() }),
            placeholder: T.search,
          },
          filters: dropdowns(fields, change),
          moreFields: textFields(fields, change),
          actions: (
            <ExportButton
              key={key + list.before}
              scope={scope}
              query={query}
              first={canRestart ? data?.first : undefined}
              setStatus={setExportStatus}
              saved={(text) => {
                setExportStatus('')
                void toast.success(text)
              }}
              revoke={revoke}
              disabled={!data?.items.length || !!incomplete}
            />
          ),
          // 翻页时写进地址的“近 7 天”是默认范围，不算筛选
          filtered: !!(list.q || Object.values(fields).some(Boolean) || (range ?? '7d') !== '7d'),
          onReset: list.reset,
          updatedAt: logs.dataUpdatedAt,
          onRefresh: refresh,
          refreshing: logs.isFetching,
          range: {
            allowAll: true,
            timezone: zone,
            range: relative ? range : 'custom',
            // 相对时段翻页时冻结在地址里的起止不算用户选的
            from: relative ? undefined : from,
            to: relative ? undefined : to,
            onChange: (v) => change({ range: v.range, from: v.from, to: v.to }),
          },
        }}
        notice={
          <>
            {exportStatus && (
              <Notice type={exportStatus === L.failed ? 'error' : 'info'}>{exportStatus}</Notice>
            )}
            {!!data?.items.length && !canRestart && !incomplete && (
              <Notice type="warning">{L.noExport}</Notice>
            )}
            {incomplete && <Notice type="warning">{L.legacy}</Notice>}
            {logs.error && list.before && (
              <Button variant="outline" onClick={refresh}>
                {L.firstPage}
              </Button>
            )}
          </>
        }
        columns={auditColumns((row) => patch({ detail: { row, page: list.before } }), !data)}
        rowKey={(r) => String(r.id)}
        data={display?.items}
        query={{ ...logs, error: logs.error ? new Error(L.readFailed) : null }}
        cursor={data ? pager : { ...pager, hasPrev: false, hasNext: false }}
        empty={{ title: T.emptyTitle, description: T.emptyDesc }}
        noMatch={list.filtered && { title: T.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav.audit}
      />
      <AuditDrawer
        entry={open}
        title={T.drawerTitle}
        onClose={() => patch({ detail: undefined })}
      />
    </>
  )
}
