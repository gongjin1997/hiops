import { expect, it } from 'vitest'

import { COMFORT_WIDTH, columnWidths, resolveColumns } from '../columns'

const columns = [{}, { width: 120, maxWidth: 220 }, { width: 100, maxWidth: 150 }, { width: 80 }]

it('没写宽度的列先留够，多出来的按差额分给写了 maxWidth 的列', () => {
  const tight = COMFORT_WIDTH + 300
  expect(columnWidths(columns, tight)).toEqual([undefined, 120, 100, 80])
  expect(columnWidths(columns, tight + 75)).toEqual([undefined, 170, 125, 80])
})

it('放宽到 maxWidth 为止，再多就归没写宽度的列', () => {
  expect(columnWidths(columns, 2000)).toEqual([undefined, 220, 150, 80])
})

it('量不到宽度时用原来的宽度', () => {
  expect(columnWidths(columns, 0)).toEqual([undefined, 120, 100, 80])
})

it('到了 showFrom 还放不下时，要求最宽的列先收起，自己打开的不动', () => {
  const list = [
    { key: 'name', title: '名称' },
    { key: 'code', title: '编码', width: 144 },
    { key: 'version', title: '版本', width: 96, showFrom: 500 },
    { key: 'by', title: '更新人', width: 128, showFrom: 560 },
    { key: 'ops', title: '操作', width: 96 },
  ]
  const shown = (width: number, columns?: Record<string, boolean>) =>
    resolveColumns(list, { columns }, width, { extra: 16, flex: 160 }).visible.map((c) => c.key)
  expect(shown(640)).toEqual(['name', 'code', 'version', 'by', 'ops'])
  expect(shown(600)).toEqual(['name', 'code', 'version', 'ops'])
  expect(shown(505)).toEqual(['name', 'code', 'ops'])
  expect(shown(600, { by: true })).toEqual(['name', 'code', 'by', 'ops'])
})
