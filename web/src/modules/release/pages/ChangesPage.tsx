// 变更管理（docs/design/页面设计.md 7.12，P1 / W06）：历史分批发布变更记录的只读查询视图。名称进入详情，没有行内操作；只读说明写在空状态里，不常驻提示条。
import { useMemo } from 'react'
import { msg } from '@/i18n'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useListState } from '@/lib/list'
import { enc } from '@/lib/request/client'
import { statusOptions } from '@/lib/status'
import type { ChangePlan } from '../api'
import { useAccess, type Access } from '../catalog/access'
import { batchProgress, matches, values } from '../changeHistory/model'
import { usePlans } from '../changeHistory/read'
import M from '../changeHistory/messages.json'
import {
  type Column,
  CopyText,
  DataTable,
  ForbiddenState,
  Mono,
  NameLink,
  Person,
  Status,
  Tag,
  Time,
  TIME_WIDTH,
} from '@/kit'

const C = msg.release.changes

export function ChangesPage() {
  const env = useRequiredEnvId()
  const scope = useAccess(env)
  return scope ? <Plans key={scope.key} scope={scope} /> : <ForbiddenState />
}

function Plans({ scope }: { scope: Access }) {
  const { env } = scope
  const list = useListState({ filterKeys: ['state', 'application', 'environment'] })
  const query = usePlans(scope)
  const plans = useMemo(() => (query.error ? [] : (query.data ?? [])), [query.data, query.error])
  const rows = useMemo(
    () => plans.filter((row) => matches(row, list.filters, list.q)),
    [plans, list.filters, list.q],
  )

  const cols: Column<ChangePlan>[] = [
    {
      key: 'name',
      title: C.cols.name,
      ellipsis: true,
      render: (_, r) => (
        <NameLink to={envHref(env, `release/changes/${enc(r.id)}`)}>
          {r.spec?.name || r.id}
        </NameLink>
      ),
    },
    {
      key: 'id',
      title: M.id,
      width: 144,
      defaultHidden: true,
      render: (_, r) => <CopyText value={r.id} head={6} />,
    },
    {
      key: 'app',
      title: C.cols.app,
      width: 120,
      ellipsis: true,
      render: (_, r) =>
        r.spec?.application ? <Mono>{r.spec.application}</Mono> : msg.common.empty,
    },
    {
      key: 'env',
      title: C.cols.targetEnv,
      width: 104,
      render: (_, r) => (r.spec?.environment ? <Tag>{r.spec.environment}</Tag> : msg.common.empty),
    },
    {
      key: 'bat',
      title: C.cols.batches,
      width: 96,
      align: 'right',
      render: (_, r) => batchProgress(r) ?? msg.common.empty,
    },
    {
      key: 'st',
      title: C.cols.state,
      width: 136,
      render: (_, r) => <Status domain="change" value={r.state} />,
    },
    {
      key: 'artifact',
      title: M.artifact,
      width: 148,
      defaultHidden: true,
      render: (_, r) => <CopyText value={r.spec?.artifactId} head={8} />,
    },
    {
      key: 'config',
      title: M.config,
      width: 148,
      defaultHidden: true,
      render: (_, r) => <CopyText value={r.spec?.configVersionId} head={8} />,
    },
    {
      key: 'req',
      title: C.cols.requester,
      width: 112,
      ellipsis: true,
      render: (_, r) => <Person name={r.requesterName || r.requester} />,
    },
    {
      key: 'at',
      title: C.cols.createdAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
  ]

  return (
    <DataTable<ChangePlan>
      id="release.changes"
      toolbar={{
        search: { value: list.q, onChange: list.setQ, placeholder: C.search, width: 202 },
        filters: [
          {
            key: 'application',
            label: C.cols.app,
            value: list.filters.application,
            options: values(plans, 'application'),
            onChange: (v) => list.setFilter('application', v),
          },
          {
            key: 'environment',
            label: C.cols.targetEnv,
            width: 160,
            value: list.filters.environment,
            options: values(plans, 'environment'),
            onChange: (v) => list.setFilter('environment', v),
          },
          {
            key: 'state',
            label: C.cols.state,
            value: list.filters.state,
            onChange: (v) => list.setFilter('state', v),
            options: statusOptions('change', [
              'submitted',
              'approved',
              'running',
              'paused',
              'review',
              'accepted',
              'rejected',
              'cancelled',
              'failed',
            ]),
          },
        ],
        filtered: list.filtered,
        onReset: list.reset,
        updatedAt: query.dataUpdatedAt,
        onRefresh: () => void query.refetch(),
        refreshing: query.isFetching,
      }}
      columns={cols}
      data={
        query.data && !query.error
          ? rows.slice((list.page - 1) * list.pageSize, list.page * list.pageSize)
          : undefined
      }
      total={rows.length}
      page={list.page}
      pageSize={list.pageSize}
      onPageChange={list.setPage}
      noMatch={list.filtered && { title: C.noMatch, onClear: list.reset }}
      rowKey={(r) => r.id}
      query={query}
      empty={list.filtered ? { title: C.noMatch } : { title: C.empty, description: C.emptyDesc }}
      ariaLabel={msg.shell.nav['release.changes']}
    />
  )
}
