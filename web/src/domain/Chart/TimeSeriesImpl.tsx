// ECharts 的实现（懒加载分块，按需引入）。多序列按 chart-1…8 固定顺序取色，不循环。
import { useEffect, useRef } from 'react'
import * as echarts from 'echarts/core'
import { BarChart, LineChart } from 'echarts/charts'
import { GridComponent, LegendComponent, TooltipComponent } from 'echarts/components'
import { SVGRenderer } from 'echarts/renderers'
import { FONT, useColors } from '@/lib/palette'

echarts.use([LineChart, BarChart, GridComponent, LegendComponent, TooltipComponent, SVGRenderer])

/** 多序列按这个顺序取色，不循环；第 2 号是中性灰，留给对照线，不放在最前面 */
const PALETTE = [
  'chart-1',
  'chart-3',
  'chart-4',
  'chart-5',
  'chart-6',
  'chart-7',
  'chart-8',
  'chart-2',
]

export interface Series {
  name: string
  data: (number | null)[]
  /** 表示成功、失败、进行中的序列用状态色，写变量名：success、destructive、warning */
  color?: string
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
    /^\d{4}-(\d{2}-\d{2})(?: (\d{2}:\d{2})(?::\d{2})?)?$/,
    (_, day: string, time?: string) => (time ? `${day} ${time}` : day),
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
    chart.setOption({
      animation: false,
      aria: { enabled: true, label: { description: ariaLabel } },
      color: PALETTE.map((name) => color(name)),
      grid: { left: 8, right: 16, top: series.length > 1 ? 36 : 16, bottom: 8, containLabel: true },
      legend:
        series.length > 1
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
      },
      xAxis: {
        type: 'category',
        data: x,
        axisLine: { lineStyle: { color: color('border-strong') } },
        axisTick: { show: false },
        axisLabel: { ...axisText, formatter: axisTime },
      },
      yAxis: {
        type: 'value',
        splitNumber: 3,
        splitLine: { lineStyle: { color: color('border') } },
        axisLabel: { ...axisText, formatter: unit ? `{value} ${unit}` : '{value}' },
      },
      series: series.slice(0, 8).map((sr) => {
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
          lineStyle: { width: 1.5 },
          barMaxWidth: 16,
          itemStyle: sr.color ? { color: color(sr.color) } : undefined,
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
