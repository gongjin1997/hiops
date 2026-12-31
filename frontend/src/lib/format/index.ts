// 数据格式（DESIGN.md「数据格式」）：时间、相对时间、时长、数量、百分比、字节、ID 与哈希、空值。
import { msg } from '@/i18n'
import { calendarDay, dateLabel, wallTime, zoneId } from './calendar'
import { currentSiteTimezone } from './site'

type DisplayTarget = {
  targetKind: string
  targetKey: string
  port?: number
}

/** 首个斜杠后是完整名称。主机名里的标点和外部标识没有这种含义。 */
export function namedTarget({ targetKind, targetKey }: DisplayTarget) {
  if (targetKind !== 'container' && targetKind !== 'database') return
  const slash = targetKey.indexOf('/')
  if (targetKey.startsWith(targetKind + ':') && slash >= 0 && slash < targetKey.length - 1)
    return { kind: msg.common.targetKinds[targetKind], name: targetKey.slice(slash + 1) }
}

/** 服务名已在旁边时，同名目标只补充类别。定位始终使用原标识。 */
export function formatTarget(target: DisplayTarget, shownService?: string) {
  const resource = namedTarget(target)
  if (resource)
    return resource.name === shownService
      ? resource.kind
      : resource.kind + msg.common.titleSep + resource.name
  const { targetKind, targetKey, port } = target
  if (!port || targetKind !== 'host') return targetKey
  const host = targetKey.includes(':') ? `[${targetKey}]` : targetKey
  return `${host}:${port}`
}

/** 将后端保留的内置账号标识（如 initial-admin）转换为可读中文显示名。 */
export function formatActorName(value?: string | null): string {
  const v = (value ?? '').trim()
  if (!v) return ''
  if (v === 'initial-admin') return msg.audit.initialAdmin
  return v
}

export const EMPTY = msg.common.empty

type TimeInput = string | number | Date | null | undefined

function instantMs(v: TimeInput) {
  if (v == null) return null
  if (typeof v === 'string') return isInstant(v) ? Date.parse(v) : null
  const date = typeof v === 'number' ? new Date(v < 1e12 ? v * 1000 : v) : v
  return date.getUTCFullYear() > 1970 ? date.getTime() : null
}

/** 完整时间按现场时区显示。纯日期仅代表日历标签。 */
export function formatTime(v: TimeInput, zone = currentSiteTimezone()): string {
  if (typeof v === 'string' && dateLabel.test(v)) {
    return v > '1970-12-31' && calendarDay(v) ? v + ' 00:00:00' : EMPTY
  }
  const at = instantMs(v)
  return at !== null && zoneId(zone) ? wallTime(at, zone) : EMPTY
}

export function formatDate(v: TimeInput, zone = currentSiteTimezone()): string {
  return formatTime(v, zone).slice(0, 10)
}

/** 日期归属按现场日历判断，分钟数仍按实际经过的时间计算。 */
export function formatRelative(
  v: TimeInput,
  now: Date = new Date(),
  zone = currentSiteTimezone(),
): string {
  const full = formatTime(v, zone)
  if (full === EMPTY) return EMPTY
  const at = instantMs(v)
  if (at !== null) {
    const diff = now.getTime() - at
    if (diff >= -60_000 && diff < 60_000) return msg.common.justNow
    if (diff >= 60_000 && diff < 3_600_000) return msg.common.minutesAgo(Math.floor(diff / 60_000))
  }
  const today = formatDate(now, zone)
  const day = full.slice(0, 10),
    hm = full.slice(11, 16)
  if (day === today) return msg.common.todayAt(hm)
  if (day === calendarDay(today, -1)) return msg.common.yesterdayAt(hm)
  return full
}

export function timeHint(
  value: TimeInput,
  zone: string,
  relative = false,
  local = Intl.DateTimeFormat().resolvedOptions().timeZone,
) {
  const full = formatTime(value, zone)
  if (full === EMPTY) return
  if (
    local &&
    zoneId(zone) !== zoneId(local) &&
    !(typeof value === 'string' && dateLabel.test(value))
  ) {
    const browser = msg.common.localTime(formatTime(value, local), local)
    return relative ? full + msg.common.titleSep + browser : browser
  }
  return relative ? full : undefined
}

/** 时长：中文单位，最多两级。“41 秒”“2 分 37 秒”“1 小时 5 分”。输入单位是秒。 */
export function formatDuration(seconds: number | null | undefined): string {
  if (seconds === null || seconds === undefined || !Number.isFinite(seconds) || seconds < 0)
    return EMPTY
  const s = Math.round(seconds)
  const D = msg.common.duration
  if (s < 60) return D.s(s)
  const m = Math.floor(s / 60)
  if (m < 60) return s % 60 ? D.ms(m, s % 60) : D.m(m)
  const h = Math.floor(m / 60)
  if (h < 24) return m % 60 ? D.hm(h, m % 60) : D.h(h)
  const d = Math.floor(h / 24)
  return h % 24 ? D.dh(d, h % 24) : D.d(d)
}

/** 毫秒级的耗时：一秒以内写毫秒，再长写到一位小数的秒，满一分钟按时长写。“38 ms”“3 秒”“1.2 秒”“2 分 5 秒”。 */
export function formatMs(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms) || ms < 0) return EMPTY
  if (Math.round(ms) < 1000) return `${Math.round(ms)} ms`
  if (ms < 59_950) return msg.common.duration.s(Number((ms / 1000).toFixed(1)))
  return formatDuration(ms / 1000)
}

/** 回执中的时间点必须有时区。日期标签、无效日和 Go 的零值都不能用来计时。 */
export function isInstant(value: unknown): value is string {
  return (
    typeof value === 'string' &&
    /^\d{4}-\d\d-\d\dT(?:[01]\d|2[0-3]):\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)$/.test(value) &&
    value.slice(0, 4) > '1970' &&
    !!calendarDay(value.slice(0, 10)) &&
    Number.isFinite(Date.parse(value))
  )
}

/** 两个时间点之间的时长（秒）；结束时间为空时算到现在。 */
export function secondsBetween(start: TimeInput, end?: TimeInput): number | null {
  const a = instantMs(start)
  const b = end == null || end === '' ? Date.now() : instantMs(end)
  return a === null || b === null ? null : Math.max(0, Math.floor((b - a) / 1000))
}

const intFmt = new Intl.NumberFormat('en-US', { maximumFractionDigits: 0 })
const decFmt = new Intl.NumberFormat('en-US', { maximumFractionDigits: 2 })

/** 数量：千分位。 */
export function formatNumber(v: number | null | undefined, digits?: number): string {
  if (v === null || v === undefined || !Number.isFinite(v)) return EMPTY
  if (digits !== undefined)
    return new Intl.NumberFormat('en-US', { maximumFractionDigits: digits }).format(v)
  return Number.isInteger(v) ? intFmt.format(v) : decFmt.format(v)
}

const UNITS = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB']
/** 字节：二进制单位，一位小数。 */
export function formatBytes(v: number | null | undefined): string {
  if (v === null || v === undefined || !Number.isFinite(v) || v < 0) return EMPTY
  if (v < 1024) return `${v} B`
  let n = v
  let i = 0
  while (n >= 1024 && i < UNITS.length - 1) {
    n /= 1024
    i += 1
  }
  // 整数不带“.0”：237 MiB，不写 237.0 MiB
  return `${Number(n.toFixed(1))} ${UNITS[i]}`
}

/** ID、哈希过长时中间省略：sha256:9f2c…e41b。 */
export function middleEllipsis(v: string, head = 12, tail = 4): string {
  if (!v) return EMPTY
  if (v.length <= head + tail + 1) return v
  return `${v.slice(0, head)}…${v.slice(-tail)}`
}

/** 空值统一显示一字线。 */
export function orEmpty(v: unknown): string {
  if (v === null || v === undefined) return EMPTY
  const s = String(v).trim()
  return s ? s : EMPTY
}
