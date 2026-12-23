import { format as fmt, formatDistanceToNowStrict, isValid, parseISO } from 'date-fns'
import { zhCN } from 'date-fns/locale'

export type DateInput = Date | string | number | null | undefined

export function toDate(input: DateInput): Date | null {
  if (input === null || input === undefined || input === '') return null
  const d = typeof input === 'string' ? parseISO(input) : new Date(input)
  return isValid(d) ? d : null
}

/** 格式化日期时间，默认 yyyy-MM-dd HH:mm */
export function formatDate(input: DateInput, pattern = 'yyyy-MM-dd HH:mm', fallback = '-') {
  const d = toDate(input)
  return d ? fmt(d, pattern, { locale: zhCN }) : fallback
}

export function formatDay(input: DateInput, fallback = '-') {
  return formatDate(input, 'yyyy-MM-dd', fallback)
}

/** 相对时间：3 分钟前 */
export function formatRelative(input: DateInput, fallback = '-') {
  const d = toDate(input)
  if (!d) return fallback
  if (Math.abs(Date.now() - d.getTime()) < 60_000) return '刚刚'
  return formatDistanceToNowStrict(d, { addSuffix: true, locale: zhCN })
}

const numberFormatter = new Intl.NumberFormat('zh-CN')
export function formatNumber(n: number | null | undefined, fallback = '-') {
  return typeof n === 'number' && Number.isFinite(n) ? numberFormatter.format(n) : fallback
}

/** 紧凑数字：1.2万、3.4亿 */
export function formatCompact(n: number | null | undefined, fallback = '-') {
  if (typeof n !== 'number' || !Number.isFinite(n)) return fallback
  const abs = Math.abs(n)
  if (abs >= 1e8) return `${trim(n / 1e8)}亿`
  if (abs >= 1e4) return `${trim(n / 1e4)}万`
  return numberFormatter.format(n)
}

export function formatPercent(n: number | null | undefined, digits = 1, fallback = '-') {
  return typeof n === 'number' && Number.isFinite(n) ? `${(n * 100).toFixed(digits)}%` : fallback
}

export function formatMoney(n: number | null | undefined, currency = 'CNY', fallback = '-') {
  if (typeof n !== 'number' || !Number.isFinite(n)) return fallback
  return new Intl.NumberFormat('zh-CN', { style: 'currency', currency }).format(n)
}

export function formatBytes(bytes: number | null | undefined, fallback = '-') {
  if (typeof bytes !== 'number' || !Number.isFinite(bytes)) return fallback
  if (bytes < 1024) return `${bytes} B`
  const units = ['KB', 'MB', 'GB', 'TB', 'PB']
  let v = bytes / 1024
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${trim(v)} ${units[i]}`
}

/** 时长：秒 → 2天3小时 / 5分12秒 */
export function formatDuration(seconds: number | null | undefined, fallback = '-') {
  if (typeof seconds !== 'number' || !Number.isFinite(seconds) || seconds < 0) return fallback
  const d = Math.floor(seconds / 86400)
  const h = Math.floor((seconds % 86400) / 3600)
  const m = Math.floor((seconds % 3600) / 60)
  const s = Math.floor(seconds % 60)
  if (d) return `${d}天${h ? `${h}小时` : ''}`
  if (h) return `${h}小时${m ? `${m}分` : ''}`
  if (m) return `${m}分${s ? `${s}秒` : ''}`
  return `${s}秒`
}

function trim(v: number) {
  return v >= 100
    ? v.toFixed(0)
    : v >= 10
      ? v.toFixed(1).replace(/\.0$/, '')
      : v.toFixed(2).replace(/\.?0+$/, '')
}

/** 以 GB 计的容量：满 1000 GB 写成 TB（主机列表、详情、申请页都用它，写法一致） */
export function formatGB(gb: number | null | undefined, fallback = '-') {
  if (typeof gb !== 'number' || !Number.isFinite(gb)) return fallback
  return gb >= 1000 ? `${trim(gb / 1000)} TB` : `${Math.round(gb)} GB`
}
