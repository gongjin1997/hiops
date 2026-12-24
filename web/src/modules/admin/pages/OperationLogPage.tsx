// 操作日志（docs/design/页面设计.md 7.10，P1）：全平台的系统操作日志、登录与账号事件；敏感字段已脱敏；游标翻页；只对平台管理员显示。
import { useMemo, useState } from 'react'
import { msg } from '@/i18n'
import { CodeViewer } from '@/domain/Code/Code'
import { useCursorPager, useListState } from '@/lib/list'
import { labelOf, statusOptions } from '@/lib/status'
import {
  formatAuditAction,
  formatAuditActor,
  formatAuditObject,
  formatAuditResourceType,
  isLongAuditId,
} from '@/lib/audit/format'
import { useOperationLogs, type AuditEntry } from '../api'
import {
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  FormDrawer,
  Hint,
  Mono,
  NameLink,
  Person,
  SectionTitle,
  Status,
  StatusBadge,
  Time,
  TIME_WIDTH,
} from '@/kit'

const T = msg.admin.opLog
const OUTCOME_OPTIONS = statusOptions('auditOutcome', ['success', 'failure', 'denied'])

export function OperationLogPage() {
  const list = useListState({ filterKeys: ['outcome', 'range', 'from', 'to'] })
  const query = {
    q: list.q || undefined,
    outcome: list.filters.outcome,
    range: list.filters.range,
    from: list.filters.from,
    to: list.filters.to,
    before: list.before || undefined,
  }
  const logs = useOperationLogs(query)
  const items = logs.data?.items ?? []
  const next = logs.data?.hasMore ? String(items[items.length - 1]?.id ?? '') : undefined
  const pager = useCursorPager(list, next)
  const [open, setOpen] = useState<AuditEntry | null>(null)

  const columns: Column<AuditEntry>[] = useMemo(
    () => [
      {
        key: 'time',
        title: T.cols.time,
        width: TIME_WIDTH,
        keepWidth: true,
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
                ? labelOf(T.actorType, r.actorType, 'admin.opLog.actorType')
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
          <NameLink onClick={() => setOpen(r)}>
            <span title={r.action}>{formatAuditAction(r.action)}</span>
          </NameLink>
        ),
      },
      {
        // 不写宽度：余下的宽度给对象，不给时间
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
    ],
    [],
  )

  return (
    <>
      <DataTable<AuditEntry>
        id="admin.operationLog"
        columns={columns}
        rowKey={(r) => String(r.id)}
        data={logs.data?.items}
        query={logs}
        cursor={pager}
        empty={{ title: T.emptyTitle, description: T.emptyDesc }}
        noMatch={list.filtered && { title: T.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav['admin.operationLog']}
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: T.search },
          filters: [
            {
              key: 'outcome',
              label: T.outcome,
              value: list.filters.outcome,
              onChange: (v) => list.setFilter('outcome', v),
              options: OUTCOME_OPTIONS,
            },
          ],
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: logs.dataUpdatedAt,
          onRefresh: () => void logs.refetch(),
          refreshing: logs.isFetching,
        }}
      />
      <FormDrawer
        open={!!open}
        title={open ? T.drawerTitle(formatAuditAction(open.action)) : ''}
        onClose={() => setOpen(null)}
        onSubmit={() => setOpen(null)}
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
