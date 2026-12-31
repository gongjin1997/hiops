// 执行记录（页面设计「执行记录」，列表模式）：统一汇聚运维作业、应用堆栈、发布、交付与编排的跨引擎执行记录。
import { useMemo } from 'react'

import type { ExecutionRecordView } from '@/api/schema'
import { msg } from '@/i18n'
import { useBootstrapInfo, usePermissions } from '@/lib/auth'
import { useRequiredEnvId } from '@/lib/env'
import { formatActorName, secondsBetween } from '@/lib/format'
import { siteTimezone, zoneId } from '@/lib/format/calendar'
import { hueOf } from '@/lib/kind'
import { useListState, useWindowQuery } from '@/lib/list'
import { executionHref } from '@/lib/executions/links'
import { labelOf, statusOptions } from '@/lib/status'
import { useUnifiedExecutions } from '../api'
import {
  type Column,
  DataTable,
  Duration,
  ErrorState,
  PageLoading,
  NameLink,
  Panel,
  Person,
  rangeToQuery,
  Status,
  Tag,
  Time,
  TIME_WIDTH,
} from '@/kit'

const R = msg.ops.runs
const TP = msg.ops.execType
const RUN_STATUS_OPTIONS = statusOptions('execution', [
  'queued',
  'pending',
  'running',
  'pending_config',
  'cancelling',
  'unconfirmed',
  'manual_intervention',
  'succeeded',
  'succeeded_with_warnings',
  'failed',
  'skipped',
  'cancelled',
])

const needsReason = new Set([
  'failed',
  'unconfirmed',
  'manual_intervention',
  'succeeded_with_warnings',
])

export function RunsPage() {
  const env = useRequiredEnvId()
  const boot = useBootstrapInfo()
  const zone = siteTimezone(boot.data?.site?.timezone)
  if (boot.isPending || boot.isFetching) return <PageLoading />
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
      sort: list.sort || undefined,
      limit: list.pageSize,
      offset: (list.page - 1) * list.pageSize,
    },
    zone,
  )
  // 起止时间成对更新，避免产生只有一个日期或沿用原页码的中间请求
  const change = useWindowQuery(false)
  // 筛出没成功的，就是来找原因的：原因占一列，让出每行都一样的状态、结束时间和窄屏上的目标对象
  const failing = needsReason.has(status ?? '')
  const targetHref = (record: ExecutionRecordView) => executionHref(env, record, has)

  const cols: Column<ExecutionRecordView>[] = [
    {
      key: 'name',
      sort: 'name',
      title: R.cols.name,
      width: 196,
      maxWidth: failing ? undefined : 320,
      render: (_, r) => {
        const to = targetHref(r)
        return to ? <NameLink to={to}>{r.name}</NameLink> : r.name
      },
    },
    {
      key: 'type',
      title: R.cols.type,
      width: 116,
      render: (_, r) => (
        <Tag hue={hueOf('execution', r.type)}>
          {r.typeLabel || labelOf(TP, r.type, 'ops.execType')}
        </Tag>
      ),
    },
    {
      key: 'obj',
      title: R.cols.object,
      width: failing ? 200 : undefined,
      ellipsis: true,
      showFrom: failing ? 1440 : undefined,
      render: (_, r) => r.object || msg.common.empty,
    },
    failing
      ? {
          key: 'reason',
          title: R.cols.reason,
          ellipsis: true,
          render: (_, r) => r.reason || msg.common.empty,
        }
      : {
          key: 'st',
          title: R.cols.status,
          width: 124,
          render: (_, r) => (
            <span title={r.reason}>
              <Status domain="execution" value={r.status} />
            </span>
          ),
        },
    {
      key: 'actor',
      title: R.cols.actor,
      width: 96,
      render: (_, r) => <Person name={formatActorName(r.actor)} />,
    },
    {
      key: 'start',
      sort: '-startedAt',
      title: R.cols.startedAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.startedAt} />,
    },
    ...(failing
      ? []
      : [
          {
            key: 'end',
            title: R.cols.finishedAt,
            width: TIME_WIDTH,
            showFrom: 1240,
            render: (_: unknown, r: ExecutionRecordView) => <Time value={r.finishedAt} />,
          },
        ]),
    {
      key: 'dur',
      sort: '-duration',
      title: R.cols.duration,
      width: 112,
      align: 'right',
      render: (_, r) =>
        r.finishedAt ? (
          <Duration seconds={secondsBetween(r.startedAt, r.finishedAt)} />
        ) : ['running', 'cancelling'].includes(r.status) ? (
          <Duration since={r.startedAt} />
        ) : (
          msg.common.empty
        ),
    },
    // 名称就是详情链接，不再另设“详情”行操作（DESIGN.md「表格」）
  ]

  return (
    <DataTable<ExecutionRecordView>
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
      sort={{ ...list.sorting, initial: '-startedAt' }}
      rowKey={(r) => `${r.type}:${r.id}:${r.detailPath}`}
      query={query}
      empty={{ title: R.empty, description: R.emptyDesc }}
      noMatch={list.filtered && { title: R.noMatch, onClear: list.reset }}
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
        range: {
          allowAll: true,
          defaultRange: 'all',
          timezone: zone,
          range,
          from,
          to,
          onChange: (v) => change({ range: v.range, from: v.from, to: v.to }),
        },
        filtered: list.filtered,
        onReset: list.reset,
        updatedAt: query.dataUpdatedAt,
        onRefresh: () => void query.refetch(),
        refreshing: query.isFetching,
      }}
    />
  )
}
