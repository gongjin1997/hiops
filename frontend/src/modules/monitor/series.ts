import { executionTrend, type OverviewDay } from '@/lib/executions/overview'
import { formatTime } from '@/lib/format'
import { msg } from '@/i18n'
import type { CheckReport, TelemetryReport } from './api'
import T from './incidentMessages.json'

const K = msg.monitor.metrics
type JobDay = OverviewDay & { jobTotal?: number; jobDone?: number; jobFailed?: number }

// Older servers only expose totals for all executions. Never label these as jobs.
export function jobTrend(days: JobDay[]) {
  if (
    !days.length ||
    !days.every(
      ({ total, jobTotal, jobDone, jobFailed }) =>
        jobTotal != null &&
        jobDone != null &&
        jobFailed != null &&
        [jobTotal, jobDone, jobFailed].every((n) => Number.isSafeInteger(n) && n >= 0) &&
        jobTotal <= total &&
        jobDone + jobFailed <= jobTotal,
    )
  )
    return
  return executionTrend(
    days.map((d) => ({
      day: d.day,
      total: d.jobTotal!,
      done: d.jobDone!,
      failed: d.jobFailed!,
    })),
  )
}

export function jobRates(days: OverviewDay[]) {
  return days.map(({ total, done }) => (total ? Math.round((done * 10000) / total) / 100 : null))
}

export function hourly(report: TelemetryReport | undefined, chart: string, zone: string) {
  const pts = report?.timeline ?? []
  if (chart === 'online') {
    const nodes = (report?.nodeTimeline ?? []).filter((p) => p.samples > 0)
    return {
      x: nodes.map((p) => formatTime(p.hour, zone)),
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
    x: pts.map((p) => formatTime(p.hour, zone)),
    series:
      chart === 'latency'
        ? [
            { name: T.average, data: pts.map((p) => p.averageMs ?? null) },
            { name: T.peak, data: pts.map((p) => p.maxMs ?? null) },
          ]
        : [
            { name: K.chartCalls, data: pts.map((p) => p.calls) },
            // 错误比调用少得多，共用一根轴会一直贴着 0，单独画在下半张
            {
              name: K.routeCols.clientErrors,
              color: 'warning-dot',
              lower: true,
              data: pts.map((p) => p.clientErrors ?? null),
            },
            {
              name: K.routeCols.serverErrors,
              color: 'destructive',
              lower: true,
              data: pts.map((p) => p.serverErrors ?? p.errors),
            },
          ],
  }
}

export function checkSeries(report: CheckReport | undefined, zone: string) {
  const points = report?.timeline ?? []
  return {
    x: points.map((p) => formatTime(p.hour, zone)),
    series: [
      { name: T.checkRuns, data: points.map((p) => p.runs) },
      { name: K.chartDone, color: 'success-dot', data: points.map((p) => p.passed) },
      { name: K.chartFailed, color: 'destructive', data: points.map((p) => p.failed) },
      { name: T.checkTimeout, color: 'warning-dot', data: points.map((p) => p.timedOut) },
    ],
  }
}
