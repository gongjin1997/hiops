import { executionTrend, type OverviewDay } from '@/lib/executions/overview'
import { formatTime } from '@/lib/format'
import { utcOffset } from '@/lib/format/calendar'
import { msg } from '@/i18n'
import type { CheckMetricsReport, Day, TelemetryReport } from '@/api/schema'
import T from './incidentMessages.json'

const K = msg.monitor.metrics
type JobDay = OverviewDay & Partial<Pick<Day, 'jobTotal' | 'jobDone' | 'jobFailed'>>

// 作业只是全部执行中的一部分，缺项或计数矛盾时不展示作业统计。
export function jobTrend(days: JobDay[]) {
  const jobs: OverviewDay[] = []
  for (const { day, total, done, failed, jobTotal, jobDone, jobFailed } of days) {
    if (
      failed == null ||
      jobTotal == null ||
      jobDone == null ||
      jobFailed == null ||
      ![total, done, failed, jobTotal, jobDone, jobFailed].every(
        (n) => Number.isSafeInteger(n) && n >= 0,
      ) ||
      jobDone > done ||
      jobFailed > failed ||
      jobDone + jobFailed > jobTotal ||
      jobTotal - jobDone - jobFailed > total - done - failed
    )
      return
    jobs.push({ day, total: jobTotal, done: jobDone, failed: jobFailed })
  }
  if (jobs.length) return executionTrend(jobs)
}

export function jobRate({ total, done }: OverviewDay) {
  return total ? Math.round((done * 10000) / total) / 100 : null
}

// 零高度的柱子不画出来，只在有作业的那一天标出 0%。
export function jobBar(day: OverviewDay) {
  const value = jobRate(day)
  return value === 0 ? { value, label: { show: true, position: 'top', formatter: '{c}%' } } : value
}

// 夏令时回拨会产生相同的现场时刻。只为这些标签标明偏移。
function hourLabels(points: { hour: string }[], zone: string) {
  const labels = points.map(({ hour }) => formatTime(hour, zone))
  if (new Set(labels).size === labels.length) return labels
  return labels.map((label, i) =>
    labels.indexOf(label) === labels.lastIndexOf(label)
      ? label
      : `${label} ${utcOffset(Date.parse(points[i].hour), zone)}`,
  )
}

export function hourly(report: TelemetryReport | undefined, chart: string, zone: string) {
  const pts = report?.timeline ?? []
  if (chart === 'online') {
    const nodes = (report?.nodeTimeline ?? []).filter((p) => p.samples > 0)
    return {
      x: hourLabels(nodes, zone),
      series: [
        { name: T.online, color: 'success-dot', data: nodes.map((p) => p.onlineRate) },
        {
          name: T.offline,
          color: 'destructive',
          data: nodes.map((p) => Math.round((100 - p.onlineRate) * 100) / 100),
        },
      ],
    }
  }
  return {
    x: hourLabels(pts, zone),
    series:
      chart === 'latency'
        ? [
            { name: T.average, data: pts.map((p) => p.averageMs) },
            { name: T.peak, data: pts.map((p) => p.maxMs) },
          ]
        : [
            { name: K.chartCalls, data: pts.map((p) => p.calls) },
            // 错误比调用少得多，共用一根轴会一直贴着 0，单独画在下半张
            {
              name: K.routeCols.clientErrors,
              color: 'warning-dot',
              lower: true,
              data: pts.map((p) => p.clientErrors),
            },
            {
              name: K.routeCols.serverErrors,
              color: 'destructive',
              lower: true,
              data: pts.map((p) => p.serverErrors),
            },
          ],
  }
}

export function checkSeries(report: CheckMetricsReport | undefined, zone: string) {
  const points = report?.timeline ?? []
  return {
    x: hourLabels(points, zone),
    series: [
      { name: T.checkRuns, data: points.map((p) => p.runs) },
      { name: K.chartDone, color: 'success-dot', data: points.map((p) => p.passed) },
      { name: K.chartFailed, color: 'destructive', data: points.map((p) => p.failed) },
      { name: T.checkTimeout, color: 'warning-dot', data: points.map((p) => p.timedOut) },
    ],
  }
}
