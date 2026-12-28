// 操作日志（页面设计「操作日志」，列表模式）：全平台的系统操作日志、登录与账号事件；敏感字段已脱敏；游标翻页；只对平台管理员显示。
import { msg } from '@/i18n'
import { useAuditList, useAuditPager } from '@/domain/Audit/useAuditList'
import { useDisplayedPage } from '@/lib/list'
import { statusOptions } from '@/lib/status'
import { type AuditEntry, auditColumns, AuditDrawer } from '@/domain/Audit/Audit'
import { useOperationLogs } from '../api'
import { Button, DataTable } from '@/kit'

const T = msg.admin.opLog
const OUTCOME_OPTIONS = statusOptions('auditOutcome', ['success', 'failure', 'denied'])

export function OperationLogPage() {
  const audit = useAuditList()
  const { list, query, fields, change, view, patch, controls } = audit
  const logs = useOperationLogs(query, list.before, audit.generation, audit.first)
  const data = logs.error || logs.isFetching ? undefined : logs.data
  const display = useDisplayedPage(view.key, data, logs.isFetching && !logs.error)
  const pager = useAuditPager(audit, data)
  const open = view.detail && data?.items.includes(view.detail) ? view.detail : null

  return (
    <>
      <DataTable<AuditEntry>
        id="admin.operationLog"
        columns={auditColumns((detail) => patch({ detail }), !data)}
        rowKey={(r) => String(r.id)}
        data={display?.items}
        query={logs}
        notice={
          logs.error &&
          list.before && (
            <Button variant="outline" onClick={audit.refresh}>
              {msg.audit.firstPage}
            </Button>
          )
        }
        cursor={pager}
        empty={{ title: T.emptyTitle, description: T.emptyDesc }}
        noMatch={controls.filtered && { title: T.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav['admin.operationLog']}
        toolbar={{
          ...controls,
          search: {
            value: list.q,
            onChange: (q) => change({ q: q.trim() }),
            placeholder: T.search,
          },
          filters: [
            {
              key: 'outcome',
              label: msg.audit.outcome,
              value: fields.outcome,
              onChange: (outcome) => change({ outcome }),
              options: OUTCOME_OPTIONS,
            },
          ],
          updatedAt: logs.dataUpdatedAt,
          refreshing: logs.isFetching,
        }}
      />
      <AuditDrawer
        entry={open}
        title={T.drawerTitle}
        onClose={() => patch({ detail: undefined })}
      />
    </>
  )
}
