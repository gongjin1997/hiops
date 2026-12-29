// 折线图（DESIGN.md「图表」）：前后都没有值的点单独画圆点，不然只有一天有数据时图是空的。
import { expect, it } from 'vitest'
import { axisTime, lonePoints } from '../TimeSeriesImpl'

it('只标出连不成线的点', () => {
  expect(lonePoints([null, 7])).toEqual([false, true])
  expect(lonePoints([3, null, 0, null, 5, 6])).toEqual([true, false, true, false, false, false])
  expect(lonePoints([1, 2, 3])).toEqual([false, false, false])
  expect(lonePoints([null, null])).toEqual([false, false])
})

it('横轴的时间省略年份和秒，其他文字原样显示', () => {
  expect(axisTime('2026-12-22 08:00:00')).toBe('12-22 08:00')
  expect(axisTime('2026-12-22')).toBe('12-22')
  expect(axisTime('2026-11-01 01:00:00 UTC-04:00')).toBe('11-01 01:00 UTC-04:00')
  expect(axisTime('第一批')).toBe('第一批')
})
