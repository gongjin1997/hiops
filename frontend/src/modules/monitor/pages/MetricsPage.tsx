// 运行指标（页面设计「运行指标」，总览模式）：关键指标卡 + 两列（接口趋势与路由统计、近 14 天执行趋势与现网版本分布）。
import { lazy, Suspense, useMemo, useState } from 'react'

import { hueOf } from '@/lib/kind'
import { useNavigate, useSearchParams } from '@/lib/router'
import T from '../incidentMessages.json'
import { msg } from '@/i18n'
import { TimeSeries } from '@/domain/Chart/TimeSeries'
import { executionTrend, failedTile, useExecutionOverview } from '@/lib/executions/overview'
import { useMe, useNavigation, usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { formatNumber } from '@/lib/format'
import { labelOf } from '@/lib/status'
import {
  useBusinessMetrics,
  useCheckMetrics,
  useTelemetry,
  type TelemetryRoute,
  type VersionDistributionItem,
} from '../api'
import { CheckMetrics } from './CheckMetrics'
import { checkSeries, hourly, jobRates, jobTrend } from '../series'
import { formatMetricRoute } from '@/lib/format/routeName'
import s from '../monitor.module.css'
import {
  Button,
  type Column,
  DataTable,
  EmptyState,
  ErrorState,
  ForbiddenState,
  Loading,
  Mono,
  PageLoading,
  Panel,
  PanelColumn,
  PanelRow,
  RefreshButton,
  Segmented,
  Select,
  StatRow,
  StatTile,
  Tag,
  Trend,
} from '@/kit'

const ExecutionBars = lazy(() => import('./ExecutionBars'))
const M = msg.monitor
const K = M.metrics

export function MetricsPage() {
  const env = useRequiredEnvId()
  const me = useMe()
  const nav = useNavigation(env)
  const envMatched = !nav.error && nav.data?.environmentId === env
  if (me.isLoading || (nav.isFetching && !envMatched)) return <PageLoading />
  if (
    !envMatched ||
    me.error ||
    !me.data?.user?.id ||
    !nav.data?.permissions?.includes('observe.metric:read')
  )
    return <ForbiddenState />
  const scope = JSON.stringify([
    env,
    me.data.user.id,
    me.data.user.subjectType,
    nav.data.permissions,
  ])
  return <MetricsContent key={scope} env={env} scope={scope} />
}

function MetricsContent({ env, scope }: { env: string; scope: string }) {
  const navigate = useNavigate()
  const [params, setParams] = useSearchParams()
  const route = params.get('route')
  const [chart, setChart] = useState('traffic')
  const [daily, setDaily] = useState('all')
  const [hours, setHours] = useState<number>(24)
  const [view, setView] = useState<'chart' | 'table'>('chart')

  const perms = usePermissions(env)
  const canRead = perms.has('ops.record:read')
  const canObserve = perms.has('observe.metric:read')
  const overview = useExecutionOverview(env, canObserve)
  const all = executionTrend(canObserve && !overview.error ? overview.data?.days : undefined)
  const jobs = jobTrend(all.days)
  const rates = daily === 'jobs' && !!jobs
  const trend = rates ? jobs : all
  const failed = failedTile(env, jobs ?? all, canRead)
  const delta = (jobs ?? all).delta
  const business = useBusinessMetrics(env, canObserve, scope)
  const telemetry = useTelemetry(env, hours, canObserve, scope)

  const showChecks = chart === 'checks'
  const checks = useCheckMetrics(env, hours, canObserve && showChecks, scope)
  const report =
    showChecks && !checks.error && checks.data?.hours === hours ? checks.data : undefined
  const chartQuery = showChecks ? checks : telemetry
  const refreshing =
    overview.isFetching || business.isFetching || telemetry.isFetching || checks.isFetching
  const refreshAll = () => {
    void overview.refetch()
    void business.refetch()
    void telemetry.refetch()
    if (showChecks) void checks.refetch()
  }

  const tm =
    canObserve && !telemetry.error && (!telemetry.data?.hours || telemetry.data.hours === hours)
      ? telemetry.data
      : undefined
  const totals = tm?.routes?.reduce(
    (acc, row) => ({
      calls: acc.calls + row.calls,
      errors: acc.errors + row.clientErrors + row.serverErrors,
    }),
    { calls: 0, errors: 0 },
  )
  const apiChart = useMemo(
    () => (showChecks ? checkSeries(report, overview.zone) : hourly(tm, chart, overview.zone)),
    [showChecks, report, tm, chart, overview.zone],
  )
  const apiTitle = showChecks
    ? T.checkStats
    : chart === 'online'
      ? T.online
      : chart === 'latency'
        ? T.latency
        : T.throughput
  const alertKind = showChecks ? 'service_check' : chart === 'online' ? 'node' : 'api'
  const apiChartEmpty =
    !apiChart.x.length || apiChart.series.every((sr) => sr.data.every((v) => v === null || v === 0))

  const routeCols: Column<TelemetryRoute>[] = [
    {
      key: 'route',
      title: K.routeCols.route,
      ellipsis: true,
      render: (_, r) => <span title={r.route}>{formatMetricRoute(r.route)}</span>,
    },
    {
      key: 'calls',
      title: K.routeCols.calls,
      width: 72,
      align: 'right',
      render: (_, r) => formatNumber(r.calls),
    },
    {
      key: 'cErr',
      title: K.routeCols.clientErrors,
      width: 96,
      align: 'right',
      defaultHidden: true,
      render: (_, r) => formatNumber(r.clientErrors),
    },
    {
      key: 'sErr',
      title: K.routeCols.serverErrors,
      width: 104,
      align: 'right',
      render: (_, r) => formatNumber(r.serverErrors),
    },
    {
      key: 'avg',
      title: K.routeCols.averageMs,
      width: 84,
      align: 'right',
      render: (_, r) => K.ms(Math.round(r.averageMs)),
    },
    {
      key: 'max',
      title: K.routeCols.maxMs,
      width: 88,
      align: 'right',
      defaultHidden: true,
      render: (_, r) => K.ms(Math.round(r.maxMs)),
    },
  ]

  const versionCols: Column<VersionDistributionItem>[] = [
    { key: 'service', title: K.versionCols.service, width: 148, render: (_, r) => r.serviceName },
    {
      key: 'product',
      title: K.versionCols.product,
      width: 120,
      defaultHidden: true,
      render: (_, r) => <span className="font-medium">{r.product || msg.common.empty}</span>,
    },
    {
      key: 'version',
      title: K.versionCols.version,
      width: 112,
      render: (_, r) => (r.version ? <Mono>{r.version}</Mono> : msg.common.empty),
    },
    {
      key: 'kind',
      title: K.versionCols.kind,
      width: 80,
      render: (_, r) => (
        <Tag hue={hueOf('target', r.targetKind)}>
          {labelOf(K.targetKinds, r.targetKind, 'monitor.targetKind')}
        </Tag>
      ),
    },
    {
      key: 'instances',
      title: K.versionCols.instances,
      width: 76,
      align: 'right',
      render: (_, r) => formatNumber(r.instanceCount),
    },
    {
      key: 'replicas',
      title: K.versionCols.replicas,
      width: 76,
      align: 'right',
      defaultHidden: true,
      render: (_, r) => formatNumber(r.totalReplicas),
    },
  ]

  const ov = canObserve && !overview.error ? overview.data : undefined
  const bm =
    canObserve &&
    !business.error &&
    business.data &&
    (!business.data.envId || business.data.envId === env)
      ? business.data
      : undefined
  const attentionTotal =
    (bm?.unconfirmedCount ?? 0) +
    (bm?.manualInterventionCount ?? 0) +
    (bm?.failedPrecheckCount ?? 0)
  const queueTotal = (bm?.pendingExecutions ?? 0) + (bm?.runningExecutions ?? 0)
  const openAlerts = bm?.openIncidentsCount ?? 0

  return (
    <>
      <StatRow>
        <StatTile
          label={T.online}
          value={
            ov?.nodes
              ? `${formatNumber(Math.round((ov.online * 1000) / ov.nodes) / 10)}%`
              : msg.common.empty
          }
          sub={
            ov
              ? `${formatNumber(ov.online)} / ${formatNumber(ov.nodes)} ${K.unitNode}`
              : msg.common.empty
          }
          to={perms.has('node.agent:read') ? envHref(env, 'assets/nodes') : undefined}
        />
        <StatTile
          {...failed}
          label={jobs ? T.failedJobs : T.failedRuns}
          to={jobs && failed.to ? failed.to + '&type=ops_job' : failed.to}
          sub={
            delta !== undefined ? (
              <Trend bad={delta > 0}>{msg.home.stats.failedCompare(delta)}</Trend>
            ) : (
              msg.common.empty
            )
          }
        />
        <StatTile
          label={T.errorRate}
          value={
            totals?.calls
              ? `${formatNumber(Math.round((totals.errors * 10000) / totals.calls) / 100)}%`
              : msg.common.empty
          }
          sub={totals ? K.errorSub(K.hoursOptions[String(hours)], totals.errors) : msg.common.empty}
          to={envHref(env, 'monitor/alerts?kind=api')}
        />
        <StatTile
          label={K.statQueue}
          value={bm ? formatNumber(queueTotal) : msg.common.empty}
          unit={K.unitCount}
          sub={
            bm ? (
              <span
                title={
                  bm.pendingExecutions
                    ? K.queueWait(Math.round(bm.maxPendingWaitSeconds))
                    : undefined
                }
              >
                {K.queueSub(bm.runningExecutions, bm.pendingExecutions)}
              </span>
            ) : (
              msg.common.empty
            )
          }
        />
        <StatTile
          label={K.statAttention}
          value={bm ? formatNumber(attentionTotal) : msg.common.empty}
          unit={K.unitCount}
          sub={
            bm ? (
              attentionTotal > 0 ? (
                <Trend bad>
                  {K.attentionSub(
                    bm.unconfirmedCount,
                    bm.manualInterventionCount,
                    bm.failedPrecheckCount,
                  )}
                </Trend>
              ) : (
                K.attentionSub(
                  bm.unconfirmedCount,
                  bm.manualInterventionCount,
                  bm.failedPrecheckCount,
                )
              )
            ) : (
              msg.common.empty
            )
          }
        />
        <StatTile
          label={K.statAlerts}
          value={bm ? formatNumber(openAlerts) : msg.common.empty}
          unit={K.unitCount}
          sub={bm ? openAlerts ? <Trend bad>{T.activeScope}</Trend> : T.noActive : msg.common.empty}
          to={envHref(env, 'monitor/alerts?state=active')}
        />
      </StatRow>

      <PanelRow>
        <PanelColumn>
          <Panel
            height="fit"
            title={T.hourly}
            extra={
              <div className="flex flex-wrap items-center gap-2">
                <Select
                  size="sm"
                  className="w-32"
                  aria-label={T.hourly}
                  value={chart}
                  onChange={setChart}
                  options={[
                    { value: 'traffic', label: T.throughput },
                    { value: 'latency', label: T.latency },
                    { value: 'online', label: T.online },
                    { value: 'checks', label: msg.shell.nav['monitor.checks'] },
                  ]}
                />
                <Select
                  size="sm"
                  className="w-28"
                  aria-label={K.hoursLabel}
                  value={String(hours)}
                  onChange={(v) => setHours(Number(v) || 24)}
                  options={Object.entries(K.hoursOptions).map(([value, label]) => ({
                    value,
                    label,
                  }))}
                />
                <Button
                  variant="link"
                  onClick={() => navigate(envHref(env, 'monitor/alerts?kind=' + alertKind))}
                >
                  {T.relatedAlerts}
                </Button>
                <RefreshButton onRefresh={refreshAll} refreshing={refreshing} />
              </div>
            }
          >
            <div className={view === 'table' ? s.tableBody : s.chartBody}>
              {chartQuery.isLoading ? (
                <Loading rows={2} title={false} />
              ) : chartQuery.error ? (
                <ErrorState
                  compact
                  error={chartQuery.error}
                  onRetry={() => void chartQuery.refetch()}
                />
              ) : apiChartEmpty ? (
                <EmptyState compact title={msg.common.chartEmpty} />
              ) : (
                <TimeSeries
                  x={apiChart.x}
                  series={apiChart.series}
                  unit={chart === 'online' ? '%' : chart === 'latency' ? T.ms : K.unitCall}
                  ariaLabel={apiTitle}
                  kind={apiChart.x.length === 1 ? 'bar' : 'line'}
                  asTable={view === 'table'}
                  height="100%"
                />
              )}
            </div>
          </Panel>
          {showChecks ? (
            <CheckMetrics env={env} hours={hours} report={report} query={checks} />
          ) : (
            <DataTable<TelemetryRoute>
              id="monitor.metrics.routes"
              panel={{
                title: K.routesTitle,
                subtitle: route ? formatMetricRoute(route) : K.hoursOptions[String(hours)],
                extra: route && (
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => {
                      const next = new URLSearchParams(params)
                      next.delete('route')
                      setParams(next, { replace: true })
                    }}
                  >
                    {T.seeAll}
                  </Button>
                ),
              }}
              noFoot
              rowKey={(r) => r.route}
              columns={routeCols}
              data={tm?.routes?.filter((r) => !route || r.route === route)}
              query={telemetry}
              empty={{ title: K.emptyRoutes }}
            />
          )}
        </PanelColumn>

        <PanelColumn>
          <Panel
            height="fit"
            title={jobs ? T.daily : K.chartReleaseTitle}
            extra={
              <div className="flex flex-wrap items-center gap-2">
                {jobs && (
                  <Select
                    size="sm"
                    className="w-32"
                    aria-label={T.daily}
                    value={daily}
                    onChange={setDaily}
                    options={[
                      { value: 'all', label: T.activity },
                      { value: 'jobs', label: T.jobs },
                    ]}
                  />
                )}
                <Segmented
                  size="sm"
                  value={view}
                  onChange={(v) => setView(v as 'chart' | 'table')}
                  options={[
                    { value: 'chart', label: M.common.asChart },
                    { value: 'table', label: M.common.asTable },
                  ]}
                />
              </div>
            }
          >
            <div className={view === 'table' ? s.tableBody : undefined}>
              {overview.isLoading ? (
                <Loading rows={2} title={false} />
              ) : overview.error ? (
                <ErrorState
                  compact
                  error={overview.error}
                  onRetry={() => void overview.refetch()}
                />
              ) : !trend.days.length ? (
                <EmptyState compact title={msg.common.chartEmpty} />
              ) : !trend.total ? (
                <EmptyState compact title={msg.home.trend.emptyTitle} />
              ) : view === 'table' ? (
                <TimeSeries
                  x={trend.days.map((d) => d.day)}
                  series={[
                    ...(rates ? [{ name: T.jobsPercent, data: jobRates(trend.days) }] : []),
                    { name: K.chartTotal, data: trend.days.map((d) => d.total) },
                    { name: K.chartDone, data: trend.days.map((d) => d.done ?? null) },
                    { name: K.chartFailed, data: trend.days.map((d) => d.failed ?? null) },
                  ]}
                  ariaLabel={rates ? T.jobs : K.chartReleaseTitle}
                  asTable
                />
              ) : (
                <Suspense fallback={<Loading />}>
                  <ExecutionBars env={env} days={trend.days} canRead={canRead} rates={rates} />
                </Suspense>
              )}
            </div>
          </Panel>
          <DataTable<VersionDistributionItem>
            id="monitor.metrics.versions"
            panel={{ title: K.versionsTitle }}
            noFoot
            rowKey={(r) =>
              `${r.envId ?? env}:${r.product}:${r.serviceName}:${r.version}:${r.targetKind}`
            }
            columns={versionCols}
            data={
              bm
                ? (bm.versionDistribution ?? []).filter((r) => !r.envId || r.envId === env)
                : undefined
            }
            query={business}
            empty={{ title: K.emptyVersions }}
          />
        </PanelColumn>
      </PanelRow>
    </>
  )
}
