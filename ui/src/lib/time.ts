import { useMemo } from 'react'
import { useAuthStore } from '@/stores/auth'

/** 时间一律按系统设置里的时区显示，和看的人在哪里无关 */
export function formatTime(at: number, zone: string, seconds = false): string {
  const parts = new Intl.DateTimeFormat('en-CA', {
    timeZone: zone,
    hourCycle: 'h23',
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
  }).formatToParts(at)
  const p = Object.fromEntries(parts.map((x) => [x.type, x.value]))
  return `${p.year}-${p.month}-${p.day} ${p.hour}:${p.minute}${seconds ? ':' + p.second : ''}`
}

export function useTime() {
  const zone = useAuthStore((s) => s.me?.settings.timezone) ?? 'Asia/Shanghai'
  return useMemo(() => (at: number, seconds?: boolean) => formatTime(at, zone, seconds), [zone])
}

export function duration(ms: number): string {
  if (ms < 1000) return '不到 1 秒'
  const s = Math.round(ms / 1000)
  if (s < 60) return `${s} 秒`
  if (s < 3600) return `${Math.floor(s / 60)} 分 ${s % 60} 秒`
  return `${Math.floor(s / 3600)} 小时 ${Math.floor((s % 3600) / 60)} 分`
}

/** 多久以前，看机器什么时候离线的够用了 */
export function ago(at: number, now = Date.now()): string {
  const m = Math.floor((now - at) / 60_000)
  if (m < 1) return '刚刚'
  if (m < 60) return `${m} 分钟前`
  if (m < 48 * 60) return `${Math.floor(m / 60)} 小时前`
  return `${Math.floor(m / 1440)} 天前`
}

/** 大小按 1024 进位 */
export function size(bytes: number): string {
  let n = bytes
  let i = 0
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024
    i++
  }
  return `${n < 10 ? Math.round(n * 10) / 10 : Math.round(n)} ${units[i]}`
}
