// 日历标签只表示年月日。只有筛选边界和时间戳展示涉及现场时区。
export const DEFAULT_SITE_TIMEZONE = 'Asia/Shanghai'
export const siteTimezone = (zone?: string) =>
  (typeof zone === 'string' && zone.trim()) || DEFAULT_SITE_TIMEZONE

const clocks = new Map<string, { display: Intl.DateTimeFormat; id: string }>()
function clock(zone: string) {
  let value = clocks.get(zone)
  if (!value) {
    const display = new Intl.DateTimeFormat('en-GB', {
      timeZone: zone,
      calendar: 'iso8601',
      numberingSystem: 'latn',
      hourCycle: 'h23',
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
    })
    value = { display, id: display.resolvedOptions().timeZone }
    clocks.set(zone, value)
  }
  return value
}

export function zoneId(zone: string) {
  try {
    return clock(zone).id
  } catch {
    return undefined
  }
}

export function wallTime(at: number, zone: string) {
  const parts = clock(zone).display.formatToParts(at)
  const get = (key: Intl.DateTimeFormatPartTypes) => parts.find((p) => p.type === key)!.value
  return (
    get('year').padStart(4, '0') +
    '-' +
    get('month') +
    '-' +
    get('day') +
    ' ' +
    get('hour') +
    ':' +
    get('minute') +
    ':' +
    get('second')
  )
}

export const dateLabel = /^\d{4}-\d{2}-\d{2}$/

// 在公历上增减日，不把服务端的日历标签转换为浏览器或现场的时间戳。
export function calendarDay(day: string, offset = 0): string | undefined {
  if (!dateLabel.test(day)) return
  const [year, month, date] = day.split('-').map(Number)
  const value = new Date(0)
  value.setUTCFullYear(year, month - 1, date)
  if (value.getUTCMonth() !== month - 1 || value.getUTCDate() !== date) return
  value.setUTCDate(date + offset)
  if (value.getUTCFullYear() < 0 || value.getUTCFullYear() > 9999) return
  return value.toISOString().slice(0, 10)
}

// 在目标日期附近寻找现场日期首次达到该标签的整秒，覆盖午夜缺失或重复、
// 非整小时偏移。结束边界独立按下一日计算，不能沿用当天的偏移。
function dayBoundary(label: string, zone: string, next: boolean) {
  const anchor = Date.parse(label + 'T00:00:00Z') / 1000
  let left = anchor - 36 * 3600,
    right = anchor + 36 * 3600
  while (right - left > 1) {
    const middle = Math.floor((left + right) / 2)
    const day = wallTime(middle * 1000, zone).split(' ')[0]
    if (day.length === 10 && (next ? day <= label : day < label)) left = middle
    else right = middle
  }
  return right * 1000
}

export function executionBoundary(
  value: string | undefined,
  zone: string,
  end: boolean,
): string | undefined {
  // 带时间的旧链接由接口解析，保留偏移和纳秒精度。非法日期仍由接口拒绝，不能当成空筛选。
  const day = value?.trim()
  if (!day || !calendarDay(day)) return value
  const boundary = dayBoundary(day, zone, end)
  // GET /executions 使用闭区间，接受 RFC3339Nano。
  if (!end) return new Date(boundary).toISOString()
  return new Date(boundary - 1).toISOString().replace('.999Z', '.999999999Z')
}

const wallDateTime = /^(\d{4}-\d{2}-\d{2})[ T](\d{2}):(\d{2}):(\d{2})$/

function zoneOffsetMs(at: number, zone: string): number {
  const wall = wallTime(at, zone)
  return Date.parse(wall.replace(' ', 'T') + 'Z') - at
}

export function utcOffset(at: number, zone: string) {
  const minutes = Math.round(zoneOffsetMs(at, zone) / 60000)
  const pad = (v: number) => String(Math.abs(v)).padStart(2, '0')
  return `UTC${minutes < 0 ? '-' : '+'}${pad(Math.trunc(minutes / 60))}:${pad(minutes % 60)}`
}

// 将现场时区的日历日期（YYYY-MM-DD）或墙钟时刻（YYYY-MM-DD HH:mm:ss）换算为 UTC RFC 3339 边界。
// 已带偏移的时间戳原样保留；非法字符串原样透传交由服务端拒绝。
export function siteBoundary(
  value: string | undefined,
  zone: string,
  end: boolean,
): string | undefined {
  const raw = value?.trim()
  if (!raw) return undefined
  if (calendarDay(raw)) return executionBoundary(raw, zone, end)
  const m = wallDateTime.exec(raw)
  if (!m || !calendarDay(m[1]) || !zoneId(zone)) return value
  const hh = Number(m[2]),
    mm = Number(m[3]),
    ss = Number(m[4])
  if (hh > 23 || mm > 59 || ss > 59) return value
  const dayStart = dayBoundary(m[1], zone, false)
  const dayEnd = dayBoundary(m[1], zone, true) - 1000
  if (dayEnd < dayStart) return executionBoundary(m[1], zone, end)
  const target = `${m[1]} ${m[2]}:${m[3]}:${m[4]}`
  const asUtc = Date.parse(`${m[1]}T${m[2]}:${m[3]}:${m[4]}Z`)
  const offsets = new Set([zoneOffsetMs(dayStart, zone), zoneOffsetMs(dayEnd, zone)])
  const matches: number[] = []
  for (const off of offsets) {
    const candidate = asUtc - off
    if (wallTime(candidate, zone) === target) matches.push(candidate)
  }
  let ms: number
  if (matches.length > 0) {
    matches.sort((a, b) => a - b)
    ms = end ? matches[matches.length - 1]! : matches[0]!
  } else {
    // 夏令时前跳空洞：取紧随其后的有效现场整秒。
    let left = Math.floor(dayStart / 1000) - 1
    let right = Math.floor(dayEnd / 1000) + 1
    while (right - left > 1) {
      const mid = Math.floor((left + right) / 2)
      if (wallTime(mid * 1000, zone) < target) left = mid
      else right = mid
    }
    ms = right * 1000
  }
  if (!end) return new Date(ms).toISOString()
  return new Date(ms + 999).toISOString().replace('.999Z', '.999999999Z')
}
