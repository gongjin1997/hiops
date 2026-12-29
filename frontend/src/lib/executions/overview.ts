// 首页和运行指标共用服务端返回的现场日历标签和筛选口径。
import { useQuery } from '@tanstack/react-query'
import type { KeyboardEvent } from 'react'
import { msg } from '@/i18n'
import { useBootstrapInfo } from '@/lib/auth'
import { calendarDay, siteTimezone, zoneId } from '@/lib/format/calendar'
import { envApi, envHref } from '@/lib/env'
import { api } from '@/lib/request/client'
import { formatNumber } from '@/lib/format'

import type { Day, EnvironmentOverview } from '@/api/schema'

export type OverviewDay = Pick<Day, 'day' | 'total' | 'done'> & Partial<Pick<Day, 'failed'>>

export function useExecutionOverview(env: string, enabled: boolean, scope: string) {
  const bootstrap = useBootstrapInfo(enabled)
  const zone = siteTimezone(bootstrap.data?.site?.timezone)
  const ready = enabled && !!bootstrap.data && !bootstrap.error && !bootstrap.isFetching
  const query = useQuery({
    queryKey: [env, 'overview', 14, zone, scope],
    gcTime: 0,
    queryFn: async ({ signal }) => {
      const data = await api.get<EnvironmentOverview>(envApi(env, '/overview'), {
        query: { days: 14 },
        signal,
        get skipAuthRedirect() {
          return signal.aborted
        },
      })
      // 现场设置可能刚被另一会话修改，不能把新时区的结果装入旧时区缓存。
      if (data.timezone && zoneId(data.timezone) !== zoneId(zone)) {
        await bootstrap.refetch()
        throw new Error(msg.common.siteTimeChanged)
      }
      if (data.business?.envId !== env || !Array.isArray(data.days))
        throw new Error(msg.common.invalidOverview)
      return data
    },
    enabled: ready,
    staleTime: 20_000,
  })
  return {
    data: ready ? query.data : undefined,
    error: bootstrap.error ?? query.error,
    isError: bootstrap.isError || query.isError,
    isLoading: bootstrap.isLoading || bootstrap.isFetching || query.isLoading,
    isFetching: bootstrap.isFetching || query.isFetching,
    dataUpdatedAt: query.dataUpdatedAt,
    refetch: () => (!enabled ? undefined : ready ? query.refetch() : bootstrap.refetch()),
    zone,
  }
}

function failures(days: OverviewDay[]) {
  if (days.length !== 7) return
  let count = 0
  for (const { failed } of days) {
    if (failed == null || !Number.isInteger(failed) || failed < 0) return
    count += failed
  }
  return count
}

export function executionTrend(input: OverviewDay[] = []) {
  // 标签不转瞬时。缺日、重复、乱序或无效日期都不能拼成连续七天。
  const days =
    Array.isArray(input) &&
    input.every(
      (d, i) =>
        d &&
        typeof d.day === 'string' &&
        calendarDay(d.day) === d.day &&
        Number.isInteger(d.total) &&
        d.total >= 0 &&
        (!i || calendarDay(input[i - 1].day, 1) === d.day),
    )
      ? input
      : []
  const last = days.slice(-7)
  const failed = failures(last)
  const previous = failures(days.slice(-14, -7))
  return {
    days,
    total: days.reduce((n, d) => n + d.total, 0),
    done: days.every((d) => Number.isInteger(d.done) && d.done >= 0)
      ? days.reduce((n, d) => n + d.done, 0)
      : undefined,
    from: last[0]?.day,
    to: last.at(-1)?.day,
    failed,
    delta: failed !== undefined && previous !== undefined ? failed - previous : undefined,
  }
}

export function activateSpace(e: KeyboardEvent) {
  if (
    e.key !== ' ' ||
    !(e.target instanceof HTMLAnchorElement) ||
    e.altKey ||
    e.ctrlKey ||
    e.metaKey ||
    e.shiftKey
  )
    return
  e.preventDefault()
  if (!e.repeat) e.target.click()
}

export function failedTile(
  env: string,
  trend: ReturnType<typeof executionTrend>,
  canRead: boolean,
) {
  const { failed, from, to } = trend
  return {
    label: msg.home.stats.failed7d,
    value: failed !== undefined ? formatNumber(failed) : msg.common.empty,
    unit: msg.home.stats.unitCount,
    to:
      canRead && failed !== undefined
        ? envHref(env, `ops/runs?from=${from}&to=${to}&status=failed`)
        : undefined,
  }
}

export function dayLink(env: string, d: OverviewDay) {
  const K = msg.monitor.metrics
  const label = [
    d.day,
    K.chartTotal + d.total,
    K.chartDone + (d.done ?? msg.common.empty),
    K.chartFailed + (d.failed ?? msg.common.empty),
  ].join(' · ')
  return {
    to: envHref(env, `ops/runs?from=${d.day}&to=${d.day}`),
    'aria-label': label,
    onKeyDown: activateSpace,
  }
}
