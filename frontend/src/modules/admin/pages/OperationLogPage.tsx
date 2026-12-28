// 操作日志（页面设计「操作日志」，列表模式）：全平台的系统操作日志、登录与账号事件；敏感字段已脱敏；游标翻页；只对平台管理员显示。
import { useMemo, useState } from 'react'
import { msg } from '@/i18n'
import { useSiteTimezone } from '@/lib/auth'
import { useCursorPager, useListState, useWindowQuery } from '@/lib/list'
import { statusOptions } from '@/lib/status'
import { type AuditEntry, auditColumns, AuditDrawer } from '@/domain/Audit/Audit'
import { useOperationLogs } from '../api'
import { DataTable } from '@/kit'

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
  const zone = useSiteTimezone()
  const change = useWindowQuery(false)
  const logs = useOperationLogs(query, zone)
  const items = logs.data?.items ?? []
  const next = logs.data?.hasMore ? String(items[items.length - 1]?.id ?? '') : undefined
  const pager = useCursorPager(list, next)
  const [open, setOpen] = useState<AuditEntry | null>(null)
  const columns = useMemo(() => auditColumns(setOpen), [])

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
              label: msg.audit.outcome,
              value: list.filters.outcome,
              onChange: (v) => list.setFilter('outcome', v),
              options: OUTCOME_OPTIONS,
            },
          ],
          range: {
            allowAll: true,
            timezone: zone,
            range: list.filters.range,
            from: list.filters.from,
            to: list.filters.to,
            onChange: (v) => change({ range: v.range, from: v.from, to: v.to }),
          },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: logs.dataUpdatedAt,
          onRefresh: () => void logs.refetch(),
          refreshing: logs.isFetching,
        }}
      />
      <AuditDrawer entry={open} title={T.drawerTitle} onClose={() => setOpen(null)} />
    </>
  )
}
