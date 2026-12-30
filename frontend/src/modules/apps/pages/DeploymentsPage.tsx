import { ConfigRevisionLink } from '@/domain/RepositoryFiles/ConfigRevisionLink'
// 部署记录（页面设计「部署记录」）。列表和筛选只发一次请求，变更仍由对应的部署动作处理。
import type { DeploymentRecord } from '@/api/schema'
import { useNavigate, useSearchParams } from '@/lib/router'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { formatActorName } from '@/lib/format'
import { useCursorPager, useListState } from '@/lib/list'
import { retryLabel, useStackActions } from './useStackActions'
import { enc } from '@/lib/request/client'
import { isRunning } from '@/lib/executions/state'
import { useRecords } from '../records'
import { useAccess, type Access } from '../publish/catalog/access'
import { useReleaseActions } from '../publish/records/Actions'
import { QuickRelease } from '../publish/pages/QuickRelease'
import { labelOf } from '@/lib/status'
import L from '../publish/catalog/messages.json'
import { BindingSummary } from '../versions/Bindings'
import { deployHref } from '../versions/requests'
import {
  Button,
  ConfirmProvider,
  ForbiddenState,
  PageLoading,
  Notice,
  Tag,
  Mono,
  type Column,
  DataTable,
  NameLink,
  Person,
  RowActions,
  Status,
  Time,
  TIME_WIDTH,
} from '@/kit'

const S = msg.apps.stacks
const R = msg.release.releases
const ST = {
  ...msg.apps.status,
  queued: msg.status.release.queued,
  unavailable: msg.status.execution.unavailable,
}

export function DeploymentsPage() {
  const { loading, scope: s } = useAccess(useRequiredEnvId())
  if (loading) return <PageLoading />
  if (!s) return <ForbiddenState />
  return (
    <ConfirmProvider key={s.key}>
      <DeploymentList s={s} />
    </ConfirmProvider>
  )
}

function DeploymentList({ s }: { s: Access }) {
  const { env } = s
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const canExec = perms.has('deploy.stack:execute')
  const canPublish = perms.has('release.release:execute')
  const canRollback = perms.has('release.release:rollback') || canPublish
  const list = useListState({ filterKeys: ['kind', 'status', 'application', 'serviceName'] })
  const records = useRecords(s, list)
  const pager = useCursorPager(
    list,
    records.isFetching || records.error ? undefined : records.data?.nextCursor,
  )
  const rows = records.error ? undefined : records.data?.items
  const releases = useReleaseActions(s)
  const [query, setQuery] = useSearchParams()
  const publishing = query.get('publish') === '1'
  const setPublishing = (open: boolean) =>
    setQuery(
      (prev) => {
        const next = new URLSearchParams(prev)
        if (open) next.set('publish', '1')
        else next.delete('publish')
        return next
      },
      { replace: true },
    )
  const canRead = perms.has('deploy.template:read')

  const act = useStackActions(env, canExec ? rows?.filter((r) => r.kind !== 'release') : undefined)

  const opsColumn: Column<DeploymentRecord> = {
    key: 'ops',
    title: S.cols.actions,
    width: canExec && canRead ? 184 : 110,
    render: (_, r) =>
      r.kind === 'release' ? (
        <RowActions
          actions={[
            canPublish && (r.status === 'queued' || r.status === 'running')
              ? {
                  key: 'cancel',
                  label: R.cancel,
                  danger: true,
                  disabled: releases.busy,
                  disabledReason: S.waiting,
                  onClick: () => releases.cancel(r),
                }
              : false,
            canPublish && (r.status === 'failed' || r.status === 'cancelled')
              ? {
                  key: 'retry',
                  label: R.retry,
                  disabled: releases.busy,
                  disabledReason: S.waiting,
                  onClick: () => releases.derive(r.id, 'retry'),
                }
              : false,
            canRollback && r.status === 'succeeded'
              ? {
                  key: 'rollback',
                  label: R.rollback,
                  danger: true,
                  disabled: releases.busy,
                  disabledReason: S.waiting,
                  onClick: () => releases.derive(r.id, 'rollback'),
                }
              : false,
          ]}
        />
      ) : r.status === 'unavailable' ? null : (
        <RowActions
          max={2}
          actions={[
            canExec && canRead && r.sourceId && r.sourceVersion
              ? {
                  key: 'again',
                  label: S.deployAgain,
                  onClick: () =>
                    navigate(
                      deployHref(
                        env,
                        r.sourceId,
                        r.sourceVersion,
                        r.kind === 'run-group' ? 'group' : undefined,
                      ),
                    ),
                }
              : false,
            canExec && r.canRetry
              ? {
                  key: 'retry',
                  disabled: act.isPending || records.isError,
                  disabledReason: records.isError ? S.refreshToAct : S.waiting,
                  label: retryLabel(r),
                  onClick: () => act.retry(r),
                }
              : false,
            canExec && isRunning(r.status)
              ? {
                  key: 'cancel',
                  disabled: act.isPending || records.isError,
                  disabledReason: records.isError ? S.refreshToAct : S.waiting,
                  label: S.cancel,
                  danger: true,
                  onClick: () => act.cancel(r),
                }
              : false,
          ]}
        />
      ),
  }

  const cols: Column<DeploymentRecord>[] = [
    {
      key: 'name',
      title: S.cols.name,
      render: (_, r) =>
        r.status === 'unavailable' ? (
          r.name
        ) : (
          <NameLink
            to={envHref(
              env,
              `apps/records/${r.kind === 'release' ? 'releases' : 'stacks'}/${enc(r.id)}`,
            )}
          >
            {r.name}
          </NameLink>
        ),
    },
    {
      key: 'kind',
      title: S.kind,
      width: 114,
      render: (_, r) =>
        r.kind === 'release' ? (
          <Tag>
            {r.operation === 'deploy'
              ? S.kinds.release
              : labelOf(R.op, r.operation ?? '', 'release.operation')}
          </Tag>
        ) : (
          S.kinds[r.kind]
        ),
    },
    {
      key: 'source',
      title: S.cols.template,
      ellipsis: true,
      render: (_, r) =>
        r.kind === 'release' ? (
          <Mono>
            {r.sourceName}@{r.sourceVersion}
          </Mono>
        ) : (
          <BindingSummary env={env} stack={r} />
        ),
    },
    {
      key: 'target',
      title: S.cols.service,
      width: 150,
      maxWidth: 220,
      showFrom: 1360,
      render: (_, r) => r.application || r.serviceName || msg.common.empty,
    },
    {
      key: 'configuration',
      title: L.configId,
      width: 136,
      showFrom: 1640,
      render: (_, r) => (
        <ConfigRevisionLink env={env} id={r.configVersionId} head={6} canRead={s.config} />
      ),
    },
    {
      key: 'nodes',
      title: R.cols.nodes,
      width: 72,
      showFrom: 1560,
      align: 'right',
      render: (_, r) => (r.kind === 'release' ? r.nodeCount : msg.common.empty),
    },
    {
      key: 'status',
      title: S.cols.status,
      width: 136,
      render: (_, r) => (
        <Status domain={r.kind === 'release' ? 'release' : 'execution'} value={r.status} />
      ),
    },
    {
      key: 'by',
      title: S.cols.creator,
      width: 120,
      showFrom: 1440,
      render: (_, r) => <Person name={formatActorName(r.createdBy)} />,
    },
    {
      key: 'at',
      title: S.cols.createdAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    ...(canExec || canRollback ? [opsColumn] : []),
  ]

  const table = (
    <DataTable<DeploymentRecord>
      id="apps.records"
      columns={cols}
      data={rows}
      rowKey={(r) => r.kind + ':' + r.id}
      query={records}
      notice={
        <>
          {canPublish && !s.create && <Notice>{L.access}</Notice>}
          {list.before && (records.isError || (!records.isFetching && !rows?.length)) && (
            <Button variant="outline" onClick={() => list.setBefore(undefined)}>
              {L.first}
            </Button>
          )}
        </>
      }
      cursor={pager}
      noMatch={list.filtered && { title: S.noMatch, onClear: list.reset }}
      empty={{ title: S.empty, description: S.emptyDesc }}
      toolbar={{
        // 类型代替原来的两个页签，要常驻工具栏：搜索框收窄到 220，1280 宽下两个筛选都不进“更多筛选”
        search: { value: list.q, onChange: list.setQ, placeholder: S.search, width: 220 },
        moreFields: [
          {
            key: 'application',
            label: L.appFilter,
            value: list.filters.application ?? '',
            onChange: (v) => {
              list.setFilter('application', v.trim())
              if (v.trim()) {
                list.setFilter('serviceName', undefined)
                list.setFilter('kind', 'release')
              }
            },
          },
          {
            key: 'serviceName',
            label: S.createPage.serviceName,
            value: list.filters.serviceName ?? '',
            onChange: (v) => {
              list.setFilter('serviceName', v.trim())
              if (v.trim()) {
                list.setFilter('application', undefined)
                if (list.filters.kind === 'release') list.setFilter('kind', undefined)
              }
            },
          },
        ],
        filters: [
          {
            key: 'kind',
            label: S.kind,
            value: list.filters.kind,
            onChange: (v) => {
              list.setFilter('kind', v)
              if (v && v !== 'release') list.setFilter('application', undefined)
              if (v === 'release') list.setFilter('serviceName', undefined)
            },
            options: Object.entries(S.kinds).map(([value, label]) => ({ value, label })),
          },
          {
            key: 'status',
            label: S.cols.status,
            value: list.filters.status,
            onChange: (v) => list.setFilter('status', v),
            options: Object.entries(ST).map(([value, label]) => ({ value, label })),
          },
        ],
        filtered: list.filtered,
        onReset: list.reset,
        updatedAt: records.dataUpdatedAt,
        onRefresh: () => void records.refetch(),
        refreshing: records.isFetching,
        actions: (s.create || (canExec && canRead)) && (
          <div className="flex items-center gap-2">
            {s.create && (
              <Button variant="outline" onClick={() => setPublishing(true)}>
                {R.create}
              </Button>
            )}
            {canExec && canRead && (
              <Button onClick={() => navigate(envHref(env, 'apps/records/new'))}>
                <Plus />
                {S.create}
              </Button>
            )}
          </div>
        ),
      }}
    />
  )
  // 工具栏会随屏宽切换，发布表单和上传草稿跟随页面。
  return (
    <>
      {table}
      {s.create && publishing && <QuickRelease s={s} onClose={() => setPublishing(false)} />}
    </>
  )
}
