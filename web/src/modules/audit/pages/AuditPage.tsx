// 环境审计日志（docs/design/页面设计.md 7.10、7.16，P1）：环境内全部业务写操作审计，游标翻页、只读、敏感字段服务端脱敏、展示签名校验状态。
import { startTransition, useState } from 'react'

import { useMe, useNavigation, useSiteTimezone } from '@/lib/auth'
import { isApiError } from '@/lib/request/errors'
import { dropdowns, textFields } from '../filters'
import { ExportButton } from '../ExportButton'
import L from '../messages.json'
import { msg } from '@/i18n'
import { CodeViewer } from '@/domain/Code/Code'
import { useRequiredEnvId } from '@/lib/env'
import { useCursorPager, useListState, useWindowQuery } from '@/lib/list'
import { labelOf } from '@/lib/status'
import {
  formatAuditAction,
  formatAuditActor,
  formatAuditObject,
  formatAuditResourceType,
  isLongAuditId,
} from '@/lib/audit/format'
import { identity, useEnvAuditLogs, type EnvAuditEntry, type Scope } from '../api'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  ForbiddenState,
  FormDrawer,
  Hint,
  Mono,
  NameLink,
  Notice,
  PageLoading,
  Person,
  rangeToQuery,
  SectionTitle,
  Status,
  StatusBadge,
  Time,
  TIME_WIDTH,
  TimeRangeFilter,
  toast,
} from '@/kit'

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
  detail?: { row: EnvAuditEntry; page: string }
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

  const columns: Column<EnvAuditEntry>[] = [
    {
      key: 'time',
      title: T.cols.time,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.occurredAt} />,
    },
    {
      key: 'actor',
      title: T.cols.actor,
      width: 140,
      render: (_, r) => (
        <Person
          name={formatAuditActor(r.actorName, r.actorId)}
          username={
            r.actorType !== 'user'
              ? labelOf(T.actorType, r.actorType, 'audit.actorType')
              : undefined
          }
        />
      ),
    },
    {
      key: 'eventAction',
      title: T.cols.action,
      width: 180,
      render: (_, r) => (
        <NameLink onClick={() => patch({ detail: { row: r, page: list.before } })}>
          <span title={r.action}>{formatAuditAction(r.action)}</span>
        </NameLink>
      ),
    },
    {
      key: 'object',
      title: T.cols.object,
      render: (_, r) => {
        const obj = formatAuditObject(r.resourceType, r.resourceId)
        return obj.title ? <span title={obj.title}>{obj.text}</span> : msg.common.empty
      },
    },
    {
      key: 'outcome',
      title: T.cols.outcome,
      width: 96,
      render: (_, r) => <Status domain="auditOutcome" value={r.outcome} />,
    },
    {
      key: 'source',
      title: T.cols.source,
      width: 136,
      defaultHidden: true,
      render: (_, r) => <Mono>{r.sourceIp || msg.common.empty}</Mono>,
    },
  ]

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
      <DataTable<EnvAuditEntry>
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
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: logs.dataUpdatedAt,
          onRefresh: refresh,
          refreshing: logs.isFetching,
          children: (
            <TimeRangeFilter
              allowAll
              timezone={zone}
              range={relative ? range : 'custom'}
              from={list.filters.from}
              to={list.filters.to}
              onChange={(v) => change({ range: v.range, from: v.from, to: v.to })}
            />
          ),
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
        columns={columns}
        rowKey={(r) => String(r.id)}
        data={data?.items}
        query={{ ...logs, error: logs.error ? new Error(L.readFailed) : null }}
        cursor={pager}
        empty={{ title: T.emptyTitle, description: T.emptyDesc }}
        noMatch={list.filtered && { title: T.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav.audit}
      />
      <FormDrawer
        open={!!open}
        title={open ? T.drawerTitle(formatAuditAction(open.action)) : ''}
        onClose={() => patch({ detail: undefined })}
        onSubmit={() => patch({ detail: undefined })}
        readOnly
      >
        {open && (
          <div className="flex flex-col gap-6">
            <DescriptionList
              columns={2}
              items={[
                { label: T.cols.time, value: <Time value={open.occurredAt} /> },
                {
                  label: T.cols.actor,
                  value:
                    open.actorId && isLongAuditId(open.actorId) ? (
                      <div className="flex flex-wrap items-center gap-2">
                        <Person name={formatAuditActor(open.actorName, open.actorId)} />
                        <CopyText value={open.actorId} head={8} />
                      </div>
                    ) : (
                      <Person
                        name={formatAuditActor(open.actorName, open.actorId)}
                        username={open.actorId}
                      />
                    ),
                },
                {
                  label: T.cols.action,
                  value: (
                    <div className="flex flex-wrap items-center gap-2">
                      <span>{formatAuditAction(open.action)}</span>
                      <Mono>{open.action}</Mono>
                    </div>
                  ),
                },
                {
                  label: T.cols.outcome,
                  value: <Status domain="auditOutcome" value={open.outcome} />,
                },
                {
                  label: T.cols.object,
                  value:
                    open.resourceType || open.resourceId ? (
                      <div className="flex flex-wrap items-center gap-2">
                        {open.resourceType && (
                          <span>{formatAuditResourceType(open.resourceType)}</span>
                        )}
                        {open.resourceId &&
                          (isLongAuditId(open.resourceId) ? (
                            <CopyText value={open.resourceId} head={8} />
                          ) : (
                            <Mono>{open.resourceId}</Mono>
                          ))}
                      </div>
                    ) : (
                      msg.common.empty
                    ),
                },
                { label: T.cols.source, value: <Mono>{open.sourceIp}</Mono> },
                { label: L.count, value: <CopyText value={String(open.id)} /> },
                {
                  label: T.requestId,
                  value: open.requestId ? (
                    <CopyText
                      value={open.requestId}
                      head={isLongAuditId(open.requestId) ? 8 : undefined}
                    />
                  ) : (
                    msg.common.empty
                  ),
                },
                {
                  label: T.sign,
                  value: <StatusBadge domain="auditSign" value={open.verificationStatus} />,
                },
              ]}
            />
            <div className="flex flex-col gap-3">
              <SectionTitle>{T.data}</SectionTitle>
              {Object.keys(open.detail ?? {}).length ? (
                <>
                  <Hint>{T.redactedNote}</Hint>
                  <CodeViewer
                    value={JSON.stringify(open.detail, null, 2)}
                    language="json"
                    ariaLabel={T.data}
                    minHeight={160}
                  />
                </>
              ) : (
                <Hint>{T.noData}</Hint>
              )}
            </div>
          </div>
        )}
      </FormDrawer>
    </>
  )
}
