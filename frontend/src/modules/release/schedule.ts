// 定时任务的 localStart 是计划时区的日历值，不是时间戳。只在显示真实时刻时做时区转换。
import dayjs, { type Dayjs } from 'dayjs'
import utc from 'dayjs/plugin/utc'
import { msg } from '@/i18n'
import type { ScheduleInput, ScheduleOccurrence } from './api'

dayjs.extend(utc)
const S = msg.release.schedules
export const localFormat = 'YYYY-MM-DDTHH:mm'

export interface ScheduleFormValues {
  name: string
  templateKey: string
  kind: ScheduleInput['kind']
  timezone: string
  localStart: Dayjs
  missedPolicy: ScheduleInput['missedPolicy']
}

// 用 UTC 模式存放年月日时分，避免浏览器所在时区的夏令时把合法的现场时间改写。
export function parseLocalStart(raw: string): Dayjs | null {
  const value = dayjs.utc(raw)
  return value.isValid() && value.format(localFormat) === raw ? value : null
}

const formatters = new Map<string, Intl.DateTimeFormat>()

export function localTimeAt(instant: Date, timeZone: string, addMinutes = 0): Dayjs | null {
  if (!timeZone || !Number.isFinite(instant.getTime())) return null
  try {
    const formatter =
      formatters.get(timeZone) ??
      new Intl.DateTimeFormat('en', {
        timeZone,
        hourCycle: 'h23',
        year: 'numeric',
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        second: '2-digit',
      })
    formatters.set(timeZone, formatter)
    const parts = formatter.formatToParts(instant.getTime() + addMinutes * 60_000)
    const d = Object.fromEntries(parts.map(({ type, value }) => [type, value]))
    return dayjs.utc(`${d.year}-${d.month}-${d.day}T${d.hour}:${d.minute}:${d.second}`)
  } catch {
    return null
  }
}

// 周一至周日为一周。先在首次日期所在周内调整，已过去的时点顺延到下一个可选日期。
export function atWeekday(start: Dayjs, weekday: number, now: Dayjs): Dayjs {
  const mondayIndex = (day: number) => (day + 6) % 7
  const base = start.isBefore(now, 'day') ? now.hour(start.hour()).minute(start.minute()) : start
  const date = base.add(mondayIndex(weekday) - mondayIndex(base.day()), 'day')
  return date.isAfter(now, 'minute') ? date : date.add(7, 'day')
}

export function ruleText(kind: ScheduleInput['kind'], localStart: string): string {
  const date = parseLocalStart(localStart)
  if (!date) return Object.hasOwn(S.kind, kind) ? S.kind[kind]! : msg.common.empty
  const time = date.format('HH:mm')
  switch (kind) {
    case 'weekly':
      return S.weeklyRule(S.weekdays[date.day()], time)
    case 'daily':
      return S.dailyRule(time)
    case 'once':
      return S.onceRule(date.format('YYYY-MM-DD HH:mm'))
    default:
      return msg.common.empty
  }
}

export function zoneName(zone: string): string {
  return Object.hasOwn(S.zoneNames, zone) ? S.zoneNames[zone]! : zone
}

export function zoneOptions(site: string, selected?: string) {
  return [...new Set([site, ...Object.keys(S.zoneNames), selected])]
    .filter((z): z is string => !!z)
    .map((value) => ({ value, label: S.zoneOption(zoneName(value), value) }))
}

export function templateRef(key: string) {
  const separator = key.lastIndexOf(':')
  return { templateId: key.slice(0, separator), revision: Number(key.slice(separator + 1)) }
}

export function scheduleInput(
  v: ScheduleFormValues,
  bindings: ScheduleInput['bindings'] = {},
): ScheduleInput {
  return {
    name: v.name.trim(),
    ...templateRef(v.templateKey),
    kind: v.kind,
    timezone: v.timezone,
    localStart: v.localStart.format(localFormat),
    missedPolicy: v.missedPolicy,
    bindings,
  }
}

/** 区分触发记录当前状态说明与重放成功后保留的历史受阻原因（P6-07）。 */
export function occurrenceReasonText(
  r: Pick<ScheduleOccurrence, 'state' | 'reason' | 'blockedReason'>,
): string {
  const reason = (r.reason ?? '').trim()
  const blocked = (r.blockedReason ?? '').trim()
  if (r.state === 'started') {
    if (reason && blocked && blocked !== reason) return S.replayedWithBlocked(reason, blocked)
    if (reason) return reason
    if (blocked) return S.priorBlocked(blocked)
    return msg.common.empty
  }
  if (r.state === 'blocked') return blocked || reason || msg.common.empty
  if (r.state === 'skipped') return reason || msg.common.empty
  return reason || blocked || msg.common.empty
}
