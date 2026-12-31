import { formatNumber } from '@/lib/format'

/** 数值轴的单位只在轴顶写一次，刻度上只有数字。 */
export function axisUnit(unit: string | undefined, text: object) {
  if (!unit) return {}
  return {
    name: unit,
    nameLocation: 'end' as const,
    nameGap: 10,
    nameTextStyle: { ...text, align: 'right' as const, padding: [0, 8, 0, 0] },
  }
}

/** 最大的刻度有多宽：上下两张图按同一个宽度留位置，左边缘才对得齐。 */
export function tickWidth(values: (number | null)[]): number {
  const top = Math.max(0, ...values.map((v) => v ?? 0))
  if (!top) return 10
  const step = 10 ** Math.floor(Math.log10(top))
  const whole = values.every((v) => v === null || Number.isInteger(v))
  const text = formatNumber(Math.ceil(top / step) * step)
  return Math.max(text.length, whole ? 1 : 4) * 7
}

const HOUR = /^\d{4}-\d{2}-\d{2} (\d{2}):00(?::00)?( UTC[+-]\d{2}:\d{2})?$/

/**
 * 按小时的横轴每隔几个整点标一次：0 点写日期，其余写“06:00”。不是整点数据时返回空，刻度由图自己定。
 */
export function hourTicks(x: string[]) {
  const hours = x.map((v) => HOUR.exec(v)?.[1])
  if (!x.length || hours.some((h) => h === undefined)) return undefined
  const n = x.length
  const step = n <= 8 ? 1 : n <= 16 ? 3 : n <= 30 ? 6 : n <= 80 ? 12 : 24
  const shown = hours.map((h) => Number(h) % step === 0)
  // 缺了很多小时，按整点挑不出两个刻度：交给图自己定
  if (shown.filter(Boolean).length < 2) return undefined
  return {
    interval: (i: number) => shown[i],
    formatter: (v: string) => {
      const [, hour, offset = ''] = HOUR.exec(v) ?? []
      return (hour === '00' ? v.slice(5, 10) : `${hour}:00`) + offset
    },
  }
}
