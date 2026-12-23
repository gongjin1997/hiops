import { expect, it } from 'vitest'
import { ago, duration, formatTime, size } from '../time'

it('时间按设定的时区显示，午夜是 00 点', () => {
  const at = Date.UTC(2026, 11, 22, 16, 5, 9)
  expect(formatTime(at, 'Asia/Shanghai')).toBe('2026-12-23 00:05')
  expect(formatTime(at, 'UTC', true)).toBe('2026-12-22 16:05:09')
})

it('大小、时长、多久以前', () => {
  expect([0, 1023, 1536, 8 * 1024 ** 3, 16 * 1024 ** 3].map(size)).toEqual([
    '0 B',
    '1023 B',
    '1.5 KB',
    '8 GB',
    '16 GB',
  ])
  expect([300, 12_000, 75_000, 3_900_000].map(duration)).toEqual([
    '不到 1 秒',
    '12 秒',
    '1 分 15 秒',
    '1 小时 5 分',
  ])
  expect([10, 5 * 60, 3 * 3600, 3 * 86400].map((s) => ago(0, s * 1000))).toEqual([
    '刚刚',
    '5 分钟前',
    '3 小时前',
    '3 天前',
  ])
})
