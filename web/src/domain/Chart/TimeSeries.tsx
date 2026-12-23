// 时间序列图（DESIGN.md 5.19）：每张图有等价的数据表视图；没有数据时显示空态，不画空坐标轴。
import { lazy, Suspense } from 'react'
import { msg } from '@/i18n'
import type { Series } from './TimeSeriesImpl'
import s from './chart.module.css'
import { EmptyState } from '@/kit'

const Impl = lazy(() => import('./TimeSeriesImpl'))
export type { Series }

export function TimeSeries({
  x,
  series,
  kind = 'line',
  unit,
  ariaLabel,
  asTable,
  height = 240,
}: {
  x: string[]
  series: Series[]
  kind?: 'line' | 'bar'
  unit?: string
  ariaLabel: string
  asTable?: boolean
  height?: number
}) {
  const empty = !x.length || series.every((sr) => sr.data.every((v) => v === null || v === 0))
  if (empty) return <EmptyState title={msg.common.chartEmpty} />
  if (asTable) {
    return (
      <table className={s.table} aria-label={ariaLabel}>
        <thead>
          <tr>
            <th>{msg.common.time}</th>
            {series.map((sr) => (
              <th key={sr.name}>{sr.name}</th>
            ))}
          </tr>
        </thead>
        <tbody>
          {x.map((xv, i) => (
            <tr key={xv}>
              <td>{xv}</td>
              {series.map((sr) => (
                <td key={sr.name}>{sr.data[i] ?? msg.common.empty}</td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    )
  }
  return (
    <div className="h-full min-h-[200px] w-full" style={{ height }}>
      <Suspense fallback={null}>
        <Impl x={x} series={series} kind={kind} unit={unit} ariaLabel={ariaLabel} />
      </Suspense>
    </div>
  )
}
