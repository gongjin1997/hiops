// 环境审计日志（页面设计「审计日志」，列表模式）：环境内全部业务写操作审计，游标翻页、只读、敏感字段服务端脱敏、展示签名校验状态。
import { useState } from 'react'

import { useMe, useNavigation } from '@/lib/auth'
import { isApiError } from '@/lib/request/errors'
import { dropdowns, textFields } from '../filters'
import { ExportButton } from '../ExportButton'
import L from '../messages.json'
import { msg } from '@/i18n'
import { useRequiredEnvId } from '@/lib/env'
import { useDisplayedPage } from '@/lib/list'
import { useAuditList, useAuditPager } from '@/domain/Audit/useAuditList'
import { type AuditEntry, auditColumns, AuditDrawer } from '@/domain/Audit/Audit'
import { identity, useEnvAuditLogs, type Scope } from '../api'
import { Button, DataTable, ForbiddenState, Notice, PageLoading, toast } from '@/kit'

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

function AuditScope({ scope }: { scope: Scope }) {
  const [revoked, revoke] = useState(false)
  if (revoked) return <ForbiddenState description={L.denied} />
  return <Results scope={scope} revoke={() => revoke(true)} />
}

function Results({ scope, revoke }: { scope: Scope; revoke: () => void }) {
  const audit = useAuditList(['actor', 'actorType', 'action', 'object', 'resourceType'])
  const { list, fields, view, patch, generation, query, change, refresh, controls, first } = audit
  const { key, detail, exportStatus } = view
  const setExportStatus = (exportStatus: string) => patch({ exportStatus })
  const logs = useEnvAuditLogs(scope, query, list.before, generation, first)
  const data = logs.error || logs.isFetching ? undefined : logs.data
  const display = useDisplayedPage(scope.actor, data, logs.isFetching && !logs.error)
  const pager = useAuditPager(audit, data)
  const open = detail && data?.items.includes(detail) ? detail : null

  const denied = isApiError(logs.error) && [401, 403, 404].includes(logs.error.status)
  const canRestart = typeof data?.first === 'string' && !!data.first.trim()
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
              disabled={!data?.items.length}
            />
          ),
          ...controls,
          updatedAt: logs.dataUpdatedAt,
          refreshing: logs.isFetching,
        }}
        notice={
          <>
            {exportStatus && (
              <Notice type={exportStatus === L.failed ? 'error' : 'info'}>{exportStatus}</Notice>
            )}
            {!!data?.items.length && !canRestart && <Notice type="warning">{L.noExport}</Notice>}
            {logs.error && list.before && (
              <Button variant="outline" onClick={refresh}>
                {T.firstPage}
              </Button>
            )}
          </>
        }
        columns={auditColumns((detail) => patch({ detail }), !data)}
        rowKey={(r) => String(r.id)}
        data={display?.items}
        query={{ ...logs, error: logs.error ? new Error(L.readFailed) : null }}
        cursor={pager}
        empty={{ title: T.emptyTitle, description: T.emptyDesc }}
        noMatch={controls.filtered && { title: T.noMatch, onClear: list.reset }}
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
