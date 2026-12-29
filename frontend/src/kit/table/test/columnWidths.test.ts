import { expect, it } from 'vitest'

import { COMFORT_WIDTH, columnWidths } from '../columns'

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
