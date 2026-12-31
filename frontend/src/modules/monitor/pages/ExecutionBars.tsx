// 每天一根柱：失败、成功、其余叠在一起，柱高就是当天总次数；整列点进当日全部执行。
import { useEffect, useRef } from 'react'
import * as echarts from 'echarts/core'
import { BarChart } from 'echarts/charts'
import { GridComponent, LegendComponent, TooltipComponent } from 'echarts/components'
import { SVGRenderer } from 'echarts/renderers'
import { formatNumber } from '@/lib/format'
import { FONT, useColors } from '@/lib/palette'
import { axisUnit } from '@/domain/Chart/axis'
import { Link } from '@/lib/router'
import { dayLink, type OverviewDay } from '@/lib/executions/overview'
import { msg } from '@/i18n'
import { jobRate, jobBar } from '../series'
import T from '../incidentMessages.json'
import s from '../monitor.module.css'

echarts.use([BarChart, GridComponent, LegendComponent, TooltipComponent, SVGRenderer])
const grid = { top: 44, left: 40, right: 12, bottom: 24 }
const K = msg.monitor.metrics

/** 当天既没成功也没失败的：还在执行或已取消 */
const others = (d: OverviewDay) => Math.max(0, d.total - (d.done ?? 0) - (d.failed ?? 0))

const tip = (d: OverviewDay, rates: boolean) =>
  [
    d.day,
    rates && `${T.jobsPercent} ${jobRate(d) ?? msg.common.empty}`,
    `${K.chartTotal} ${formatNumber(d.total)}`,
    `${K.chartFailed} ${formatNumber(d.failed)}`,
    `${K.chartDone} ${formatNumber(d.done)}`,
    !!others(d) && `${K.chartOthers} ${formatNumber(others(d))}`,
  ]
    .filter(Boolean)
    .join('\n')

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
        axisPointer: { type: 'shadow', shadowStyle: { color: color('fill', 0.6) } },
        confine: true,
        renderMode: 'richText',
        formatter: (items: { dataIndex: number }[]) => {
          const day = days[items[0]?.dataIndex ?? -1]
          return day ? tip(day, rates) : ''
        },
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
        axisLabel: { ...axisLabel, formatter: (v: number) => formatNumber(v) },
        ...axisUnit(rates ? '%' : K.unitCall, axisLabel),
        splitLine: { lineStyle: { color: color('border') } },
      },
      series: (rates
        ? [{ name: T.jobsPercent, hue: 'chart-1', data: days.map(jobBar), label: axisLabel }]
        : [
            { name: K.chartFailed, hue: 'destructive', data: days.map((d) => d.failed ?? null) },
            { name: K.chartDone, hue: 'success-dot', data: days.map((d) => d.done ?? null) },
            { name: K.chartOthers, hue: 'chart-muted', data: days.map(others) },
          ]
      ).map(({ hue, ...series }) => ({
        ...series,
        type: 'bar',
        stack: 'day',
        barMaxWidth: 24,
        itemStyle: { color: color(hue) },
      })),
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
