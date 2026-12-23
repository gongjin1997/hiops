// 同一日期的总数、成功和失败柱均进入当日全部执行。图例仍可切换序列。
import { useEffect, useRef } from 'react'
import * as echarts from 'echarts/core'
import { BarChart } from 'echarts/charts'
import { GridComponent, LegendComponent, TooltipComponent } from 'echarts/components'
import { SVGRenderer } from 'echarts/renderers'
import { FONT, useColors } from '@/lib/palette'
import { Link } from '@/lib/router'
import { dayLink, type OverviewDay } from '@/lib/executions/overview'
import { msg } from '@/i18n'
import { jobRates } from '../series'
import T from '../incidentMessages.json'
import s from '../monitor.module.css'

echarts.use([BarChart, GridComponent, LegendComponent, TooltipComponent, SVGRenderer])
const grid = { top: 28, left: 48, right: 12, bottom: 24 }
const K = msg.monitor.metrics

export default function ExecutionBars({
  env,
  days,
  canRead,
  rates = false,
}: {
  rates?: boolean
  env: string
  days: OverviewDay[]
  canRead: boolean
}) {
  const node = useRef<HTMLDivElement>(null)
  const color = useColors()
  const instance = useRef<echarts.EChartsType | null>(null)
  useEffect(() => {
    const chart = echarts.init(node.current!, undefined, { renderer: 'svg' })
    instance.current = chart
    const axisLabel = { color: color('muted-foreground'), fontSize: 12, fontFamily: FONT }
    chart.setOption({
      animation: false,
      grid,
      color: [color('chart-1'), color('success-dot'), color('destructive')],
      legend: {
        top: 0,
        left: 0,
        icon: 'roundRect',
        itemWidth: 10,
        itemHeight: 10,
        itemGap: 20,
        textStyle: { ...axisLabel, color: color('muted-foreground') },
      },
      tooltip: {
        trigger: 'axis',
        confine: true,
        renderMode: 'richText',
        backgroundColor: color('popover'),
        borderColor: color('border'),
        textStyle: { color: color('foreground'), fontSize: 12 },
      },
      xAxis: {
        type: 'category',
        data: days.map((d) => d.day),
        axisLine: { lineStyle: { color: color('border-strong') } },
        axisTick: { show: false },
        axisLabel: { ...axisLabel, formatter: (day: string) => day.slice(5) },
      },
      yAxis: {
        type: 'value',
        splitNumber: 3,
        minInterval: 1,
        max: rates ? 100 : undefined,
        axisLabel: { ...axisLabel, formatter: rates ? '{value}%' : `{value} ${K.unitCall}` },
        splitLine: { lineStyle: { color: color('border') } },
      },
      series: (rates
        ? [{ name: T.jobsPercent, data: jobRates(days) }]
        : [
            { name: K.chartTotal, data: days.map((d) => d.total) },
            { name: K.chartDone, data: days.map((d) => d.done ?? null) },
            { name: K.chartFailed, data: days.map((d) => d.failed ?? null) },
          ]
      ).map((series) => ({ ...series, type: 'bar', barMaxWidth: 16 })),
    })
    const observer = new ResizeObserver(() => chart.resize())
    observer.observe(node.current!)
    return () => {
      observer.disconnect()
      instance.current = null
      chart.dispose()
    }
  }, [days, rates, color])

  function highlight(index?: number) {
    const chart = instance.current
    if (!chart) return
    if (index === undefined) chart.dispatchAction({ type: 'hideTip' })
    else
      chart.dispatchAction({
        type: 'showTip',
        x: chart.convertToPixel({ xAxisIndex: 0 }, index),
        y: grid.top + 1,
      })
  }

  return (
    <div className={s.bars}>
      <div
        ref={node}
        className="h-full w-full"
        role="img"
        aria-label={rates ? T.jobs : K.chartReleaseTitle}
      />
      {canRead && (
        <div className={s.dayLinks} style={grid}>
          {days.map((day, i) => {
            if (!day.total) return <span key={day.day} />
            const link = dayLink(env, day)
            return (
              <Link
                key={day.day}
                {...link}
                to={link.to + (rates ? '&type=ops_job' : '')}
                onMouseEnter={() => highlight(i)}
                onMouseLeave={() => highlight()}
                onFocus={() => highlight(i)}
                onBlur={() => highlight()}
              />
            )
          })}
        </div>
      )}
    </div>
  )
}
