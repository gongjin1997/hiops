import { expect, it } from 'vitest'
import { formatBytes, formatMs } from '..'
import { countParts } from '@/i18n/zh-CN/counts'

it.each([
  [0, '0 ms'],
  [38.4, '38 ms'],
  [999.6, '1 秒'],
  [1240, '1.2 秒'],
  [3000, '3 秒'],
  [59_960, '1 分'],
  [125_000, '2 分 5 秒'],
  [undefined, '—'],
  [-1, '—'],
])('毫秒耗时 %s 写成 %s', (ms, text) => expect(formatMs(ms)).toBe(text))

it('大小写到一位小数，整数不带 .0', () => {
  expect(formatBytes(1024)).toBe('1 KiB')
  expect(formatBytes(1536)).toBe('1.5 KiB')
  expect(formatBytes(237 * 1024 ** 2)).toBe('237 MiB')
})

it('分项数字只写不是零的', () => {
  expect(countParts(['核对', 1], ['人工', 0], ['预检', 2])).toBe('核对 1 · 预检 2')
  expect(countParts(['核对', 0])).toBe('')
})
