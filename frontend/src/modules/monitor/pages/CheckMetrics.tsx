import { DataTable, NameLink, RowActions, type Column } from '@/kit'
import { msg } from '@/i18n'
import { envHref } from '@/lib/env'
import { formatNumber } from '@/lib/format'
import { enc } from '@/lib/request/client'
import type { CheckMetricSummary, CheckMetricsReport } from '@/api/schema'
import type { useCheckMetrics } from '../api'
import T from '../incidentMessages.json'

export function CheckMetrics({
  env,
  hours,
  report,
  query,
}: {
  env: string
  hours: number
  report?: CheckMetricsReport
  query: ReturnType<typeof useCheckMetrics>
}) {
  const K = msg.monitor.metrics
  const C = msg.monitor.checks
  const columns: Column<CheckMetricSummary>[] = [
    {
      key: 'name',
      title: C.cols.name,
      render: (_, r) => (
        <NameLink to={envHref(env, 'monitor/checks') + '?check=' + enc(r.checkId)}>
          {r.checkName || r.checkId}
        </NameLink>
      ),
    },
    {
      key: 'runs',
      title: T.checkRuns,
      width: 84,
      align: 'right',
      render: (_, r) => formatNumber(r.runs),
    },
    {
      key: 'failed',
      title: K.chartFailed,
      width: 64,
      align: 'right',
      render: (_, r) => formatNumber(r.failed),
    },
    {
      key: 'timeout',
      title: T.checkTimeout,
      width: 64,
      align: 'right',
      defaultHidden: true,
      render: (_, r) => formatNumber(r.timedOut),
    },
    {
      key: 'rate',
      title: T.checkRate,
      width: 84,
      align: 'right',
      render: (_, r) => formatNumber(r.passRate) + '%',
    },
    {
      key: 'alerts',
      title: C.cols.actions,
      width: 94,
      render: (_, r) => (
        <RowActions
          actions={[
            {
              key: 'alerts',
              label: T.checkHistory,
              to: envHref(env, 'monitor/alerts') + '?checkId=' + enc(r.checkId),
            },
          ]}
        />
      ),
    },
  ]
  return (
    <DataTable<CheckMetricSummary>
      id="monitor.metrics.checks"
      panel={{ title: T.checkStats, subtitle: K.hoursOptions[String(hours)] }}
      rowKey={(r) => r.checkId}
      columns={columns}
      noFoot
      data={report?.checks}
      query={query}
      empty={{ title: T.checkEmpty }}
    />
  )
}
