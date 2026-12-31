// ECharts 的实现（懒加载分块，按需引入）。多序列按 chart-1…8 固定顺序取色，不循环。
import { useEffect, useRef } from 'react'
import * as echarts from 'echarts/core'
import { BarChart, LineChart } from 'echarts/charts'
import { GridComponent, LegendComponent, TooltipComponent } from 'echarts/components'
import { SVGRenderer } from 'echarts/renderers'
import { EMPTY, formatNumber } from '@/lib/format'
import { FONT, useColors } from '@/lib/palette'
import { axisUnit, hourTicks, tickWidth } from './axis'

echarts.use([LineChart, BarChart, GridComponent, LegendComponent, TooltipComponent, SVGRenderer])

/** 多序列按这个顺序取色，不循环 */
const PALETTE = [1, 2, 3, 4, 5, 6, 7, 8].map((n) => `chart-${n}`)

export interface Series {
  name: string
  data: (number | null)[]
  /** 表示成功、失败、进行中的序列用状态色，写变量名：success、destructive、warning */
  color?: string
  /** 量级差很多的序列（调用和错误）画在下半张，有自己的刻度，和上半张共用横轴 */
  lower?: boolean
  /** 是前一个序列的一部分（失败是调用的一部分）：柱图里画在同一根柱的底部 */
  inside?: boolean
}

/** 前后都没有值的点连不成线，只画线就看不见：标出这些点的位置，给它们单独画圆点。 */
export function lonePoints(data: (number | null)[]): boolean[] {
  return data.map(
    (v, i) => v !== null && (data[i - 1] ?? null) === null && (data[i + 1] ?? null) === null,
  )
}

/** 横轴只写“月-日 时:分”或“月-日”，放得下更多刻度；完整时间在提示框里。 */
export function axisTime(x: string): string {
  return x.replace(
    /^\d{4}-(\d{2}-\d{2})(?: (\d{2}:\d{2})(?::\d{2})?)?( UTC[+-]\d{2}:\d{2})?$/,
    (_, day: string, time?: string, offset = '') => (time ? `${day} ${time}${offset}` : day),
  )
}

export default function TimeSeriesImpl({
  x,
  series,
  kind,
  unit,
  ariaLabel,
}: {
  x: string[]
  series: Series[]
  kind: 'line' | 'bar'
  unit?: string
  ariaLabel: string
}) {
  const ref = useRef<HTMLDivElement>(null)
  const color = useColors()
  useEffect(() => {
    if (!ref.current) return
    const chart = echarts.init(ref.current, undefined, { renderer: 'svg' })
    const axisText = { color: color('muted-foreground'), fontSize: 12, fontFamily: FONT }
    const shown = series.slice(0, 8)
    const split = shown.some((sr) => sr.lower)
    const top = (shown.length > 1 ? 36 : 16) + (unit ? 12 : 0)
    const side = {
      left: tickWidth(shown.flatMap((sr) => sr.data)) + 12,
      right: 16,
    }
    const xAxis = {
      type: 'category' as const,
      data: x,
      axisLine: { lineStyle: { color: color('border-strong') } },
      axisTick: { show: false },
      axisLabel: { ...axisText, formatter: axisTime, ...hourTicks(x) },
    }
    const yAxis = {
      type: 'value' as const,
      splitNumber: split ? 2 : 3,
      minInterval: shown.every((sr) => sr.data.every((v) => v === null || Number.isInteger(v)))
        ? 1
        : undefined,
      splitLine: { lineStyle: { color: color('border') } },
      // 图矮的时候刻度会挤在一起，放不下的不画
      axisLabel: {
        ...axisText,
        formatter: (v: number) => formatNumber(v),
        hideOverlap: true,
      },
    }
    const unitTop = axisUnit(unit, axisText)
    chart.setOption({
      animation: false,
      aria: { enabled: true, label: { description: ariaLabel } },
      color: PALETTE.map((name) => color(name)),
      grid: split
        ? [
            { ...side, top, bottom: '49%' },
            { ...side, top: '64%', bottom: 28 },
          ]
        : { ...side, top, bottom: 28 },
      axisPointer: { link: [{ xAxisIndex: 'all' }] },
      legend:
        shown.length > 1
          ? {
              top: 0,
              left: 0,
              icon: 'roundRect',
              itemWidth: 10,
              itemHeight: 10,
              itemGap: 20,
              textStyle: { ...axisText, color: color('muted-foreground') },
            }
          : undefined,
      tooltip: {
        trigger: 'axis',
        backgroundColor: color('popover'),
        borderColor: color('border'),
        textStyle: { ...axisText, color: color('foreground') },
        valueFormatter: (v: unknown) =>
          typeof v === 'number' ? [formatNumber(v), unit].filter(Boolean).join(' ') : EMPTY,
      },
      xAxis: split
        ? [
            { ...xAxis, axisLabel: { show: false } },
            { ...xAxis, gridIndex: 1 },
          ]
        : xAxis,
      yAxis: split
        ? [
            { ...yAxis, ...unitTop },
            { ...yAxis, gridIndex: 1, minInterval: 1, splitNumber: 1 },
          ]
        : { ...yAxis, ...unitTop },
      series: shown.map((sr) => {
        const alone = shown.filter((other) => !!other.lower === !!sr.lower).length === 1
        const lone = kind === 'line' ? lonePoints(sr.data) : []
        const dots = lone.includes(true)
        return {
          name: sr.name,
          type: kind,
          data: dots
            ? sr.data.map((value, i) => ({ value, symbolSize: lone[i] ? 6 : 0 }))
            : sr.data,
          showSymbol: dots,
          symbol: dots ? 'circle' : undefined,
          lineStyle: { width: 2 },
          // 一根线独占一张图时垫一层浅底，量的起落更好认
          areaStyle: kind === 'line' && alone ? { opacity: 0.1 } : undefined,
          ...(sr.lower ? { xAxisIndex: 1, yAxisIndex: 1 } : {}),
          barMaxWidth: 24,
          barGap: shown.some((other) => other.inside) ? '-100%' : undefined,
          itemStyle: {
            ...(sr.color && { color: color(sr.color) }),
            ...(kind === 'bar' && !sr.inside && { borderRadius: [3, 3, 0, 0] }),
          },
        }
      }),
    })
    const ro = new ResizeObserver(() => chart.resize())
    ro.observe(ref.current)
    return () => {
      ro.disconnect()
      chart.dispose()
    }
  }, [x, series, kind, unit, ariaLabel, color])
  return <div ref={ref} style={{ width: '100%', height: '100%' }} />
}
