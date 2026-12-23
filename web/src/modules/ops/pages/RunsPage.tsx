// 执行记录（docs/design/页面设计.md 7.10，P1）：统一汇聚运维作业、应用堆栈、发布、交付与编排的跨引擎执行记录。
import { useMemo } from 'react'
import { useSearchParams } from '@/lib/router'

import { msg } from '@/i18n'
import { useBootstrapInfo, usePermissions } from '@/lib/auth'
import { useRequiredEnvId } from '@/lib/env'
import { formatActorName } from '@/lib/format'
import { siteTimezone, zoneId } from '@/lib/format/calendar'
import { useListState } from '@/lib/list'
import { executionHref } from '@/lib/executions/links'
import { labelOf, statusOptions } from '@/lib/status'
import { useUnifiedExecutions, type UnifiedExecutionRecord } from '../api'
import {
  type Column,
  DataTable,
  ErrorState,
  Loading,
  Mono,
  NameLink,
  Panel,
  Person,
  rangeToQuery,
  Status,
  Tag,
  Time,
  TIME_WIDTH,
  TimeRangeFilter,
} from '@/kit'

const R = msg.ops.runs
const TP = msg.ops.execType
const RUN_STATUS_OPTIONS = statusOptions('execution', [
  'queued',
  'pending',
  'running',
  'paused',
  'unconfirmed',
  'manual_intervention',
  'succeeded',
  'succeeded_with_warnings',
  'failed',
  'cancelled',
])

export function RunsPage() {
  const env = useRequiredEnvId()
  const boot = useBootstrapInfo()
  const zone = siteTimezone(boot.data?.site?.timezone)
  if (boot.isPending || boot.isFetching)
    return (
      <Panel padding="none">
        <Loading />
      </Panel>
    )
  if (boot.error || !zoneId(zone)) {
    return (
      <Panel padding="none">
        <ErrorState
          error={boot.error ?? new Error(msg.shell.site.invalidHint)}
          onRetry={() => void boot.refetch()}
        />
      </Panel>
    )
  }
  return <RunList key={JSON.stringify([env, zone])} env={env} zone={zone} />
}

function RunList({ env, zone }: { env: string; zone: string }) {
  const { has } = usePermissions(env)
  const [params, setParams] = useSearchParams()
  const list = useListState({ filterKeys: ['type', 'status', 'range', 'from', 'to'] })
  const { type, status, range, from, to } = list.filters
  const bounds = useMemo(() => rangeToQuery(range, from, to, 'all', zone), [zone, range, from, to])
  const query = useUnifiedExecutions(
    env,
    {
      type,
      status,
      ...bounds,
      q: list.q || undefined,
      limit: list.pageSize,
      offset: (list.page - 1) * list.pageSize,
    },
    zone,
  )
  // 筛选成对更新，避免产生只有一个日期或沿用原页码的中间请求。每次导航都能前进、后退。
  function change(values: Record<string, string | undefined>) {
    const next = new URLSearchParams(params)
    next.delete('page')
    next.delete('before')
    for (const [key, value] of Object.entries(values)) {
      if (value) next.set(key, value)
      else next.delete(key)
    }
    setParams(next)
  }
  const reset = () =>
    change({
      type: undefined,
      status: undefined,
      range: undefined,
      from: undefined,
      to: undefined,
      q: undefined,
    })
  const targetHref = (record: UnifiedExecutionRecord) => executionHref(env, record, has)

  const cols: Column<UnifiedExecutionRecord>[] = [
    {
      key: 'name',
      title: R.cols.name,
      render: (_, r) => {
        const to = targetHref(r)
        return to ? <NameLink to={to}>{r.name}</NameLink> : r.name
      },
    },
    {
      key: 'type',
      title: R.cols.type,
      width: 132,
      render: (_, r) => <Tag>{r.typeLabel || labelOf(TP, r.type, 'ops.execType')}</Tag>,
    },
    {
      key: 'obj',
      title: R.cols.object,
      ellipsis: true,
      render: (_, r) => (r.object ? <Mono>{r.object}</Mono> : msg.common.empty),
    },
    {
      key: 'st',
      title: R.cols.status,
      width: 124,
      render: (_, r) => <Status domain="execution" value={r.status} />,
    },
    {
      key: 'actor',
      title: R.cols.actor,
      width: 116,
      render: (_, r) => <Person name={formatActorName(r.actor)} />,
    },
    {
      key: 'start',
      title: R.cols.startedAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.startedAt} />,
    },
    {
      key: 'end',
      title: R.cols.finishedAt,
      width: TIME_WIDTH,
      defaultHidden: true,
      render: (_, r) => <Time value={r.finishedAt} />,
    },
    // 名称就是详情链接，不再另设“详情”行操作（DESIGN.md 5.6）
  ]

  return (
    <DataTable<UnifiedExecutionRecord>
      id="ops.runs"
      columns={cols}
      data={query.data?.items}
      total={query.data?.total}
      page={list.page}
      pageSize={list.pageSize}
      onPageChange={(page, size) =>
        change({
          page: page > 1 ? String(page) : undefined,
          pageSize: size !== 20 ? String(size) : undefined,
        })
      }
      rowKey={(r) => `${r.type}:${r.id}:${r.detailPath}`}
      query={query}
      empty={{ title: R.empty, description: R.emptyDesc }}
      noMatch={list.filtered && { title: R.noMatch, onClear: reset }}
      toolbar={{
        search: { value: list.q, onChange: (q) => change({ q: q.trim() }), placeholder: R.search },
        filters: [
          {
            key: 'type',
            width: 112,
            label: R.type,
            value: type,
            onChange: (v) => change({ type: v }),
            options: Object.entries(TP).map(([value, label]) => ({ value, label })),
          },
          {
            key: 'status',
            width: 112,
            label: R.status,
            value: status,
            onChange: (v) => change({ status: v }),
            options: RUN_STATUS_OPTIONS,
          },
        ],
        children: (
          <TimeRangeFilter
            allowAll
            defaultRange="all"
            timezone={zone}
            range={range}
            from={from}
            to={to}
            onChange={(v) => change({ range: v.range, from: v.from, to: v.to })}
          />
        ),
        filtered: list.filtered,
        onReset: reset,
        updatedAt: query.dataUpdatedAt,
        onRefresh: () => void query.refetch(),
        refreshing: query.isFetching,
      }}
    />
  )
}
