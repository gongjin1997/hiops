import { expect, it } from 'vitest'
import { axisUnit, hourTicks, tickWidth } from '../axis'

const hours = (from: number, count: number) =>
  Array.from({ length: count }, (_, i) => {
    const at = new Date(Date.UTC(2026, 11, 28, from + i))
    return at.toISOString().slice(0, 10) + ` ${String(at.getUTCHours()).padStart(2, '0')}:00`
  })
const labels = (x: string[]) => {
  const ticks = hourTicks(x)
  return ticks && x.filter((_, i) => ticks.interval(i)).map(ticks.formatter)
}

it('按小时的横轴标在整点上，跨天的 0 点写日期', () => {
  expect(labels(hours(15, 24))).toEqual(['18:00', '12-29', '06:00', '12:00'])
  expect(labels(hours(9, 4))).toEqual(['09:00', '10:00', '11:00', '12:00'])
})

it('不是整点数据，或整点挑不出两个刻度时交给图自己定', () => {
  expect(hourTicks(['12-28', '12-29'])).toBeUndefined()
  expect(hourTicks([])).toBeUndefined()
  expect(hourTicks([hours(1, 1)[0], ...hours(100, 20)].slice(0, 1))).toBeUndefined()
})

it('上下两张图按最大的刻度留同样的宽度', () => {
  expect(tickWidth([1200, 1743])).toBe('2,000'.length * 7)
  expect(tickWidth([null, 0])).toBe(10)
  // 小数刻度比个位整数宽
  expect(tickWidth([0.7])).toBeGreaterThan(tickWidth([7]))
})

it('单位写在轴顶；没有单位就不留名字', () => {
  expect(axisUnit('次', {})).toMatchObject({ name: '次', nameLocation: 'end' })
  expect(axisUnit(undefined, {})).toEqual({})
})
