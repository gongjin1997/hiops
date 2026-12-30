// 定时任务的 localStart 是计划时区的日历值，不是时间戳。只在显示真实时刻时做时区转换。
import { calendarDay, wallTime, zoneId } from '@/lib/format/calendar'
import { msg } from '@/i18n'
import type { ScheduleInput, ScheduleOccurrence } from './api'

const S = msg.release.schedules

export interface ScheduleFormValues {
  name: string
  templateKey: string
  kind: ScheduleInput['kind']
  timezone: string
  localStart: string
  missedPolicy: ScheduleInput['missedPolicy']
}

// 表单、预览与提交共用计划时区的 YYYY-MM-DDTHH:mm，按分钟比较。
export function parseLocalStart(raw: string) {
  return raw?.length === 16 &&
    /^T(?:[01]\d|2[0-3]):[0-5]\d$/.test(raw.slice(10)) &&
    calendarDay(raw.slice(0, 10))
    ? raw
    : null
}

export function localTimeAt(instant: Date, timeZone: string, addMinutes = 0) {
  const at = new Date(instant.getTime() + addMinutes * 60_000).getTime()
  if (!timeZone || !Number.isFinite(at) || !zoneId(timeZone)) return null
  return wallTime(at, timeZone).slice(0, 16).replace(' ', 'T')
}

export function weekdayOf(start: string) {
  return new Date(start.slice(0, 10) + 'T00:00:00Z').getUTCDay()
}

// 在周一至周日内切换，保留计划的时分。已过的时点顺延一周。
export function atWeekday(start: string, weekday: number, now: string) {
  const mondayIndex = (day: number) => (day + 6) % 7
  const base = start < now ? now : start
  const offset = mondayIndex(weekday) - mondayIndex(weekdayOf(base))
  const day = base.slice(0, 10)
  const time = start.slice(10)
  const first = calendarDay(day, offset)
  if (first && first + time > now) return first + time
  const next = calendarDay(day, offset + 7)
  return next ? next + time : undefined
}

export function ruleText(kind: ScheduleInput['kind'], localStart: string): string {
  const date = parseLocalStart(localStart)
  if (!date) return Object.hasOwn(S.kind, kind) ? S.kind[kind]! : msg.common.empty
  const time = date.slice(11)
  switch (kind) {
    case 'weekly':
      return S.weeklyRule(S.weekdays[weekdayOf(date)], time)
    case 'daily':
      return S.dailyRule(time)
    case 'once':
      return S.onceRule(date.replace('T', ' '))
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
    localStart: v.localStart,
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
