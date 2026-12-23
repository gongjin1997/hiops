// 卡片里的小图（DESIGN.md 5.19 第 9、11 条）：不画坐标轴，但要有 aria-label 和一句文字汇总。
import { cssVar } from '@/lib/palette'

/** 统计卡里的迷你折线：高 24，线宽 1.5，chart-1，不画坐标轴、网格和数据点，只表达走势。 */
export function Sparkline({ values, label }: { values: number[]; label: string }) {
  if (values.length < 2) return null
  const max = Math.max(...values)
  const min = Math.min(...values)
  const span = max - min || 1
  const pts = values
    .map((v, i) => `${(i / (values.length - 1)) * 100},${22 - ((v - min) / span) * 20}`)
    .join(' ')
  return (
    <svg
      className="mt-2 block h-6 w-full"
      viewBox="0 0 100 24"
      preserveAspectRatio="none"
      role="img"
      aria-label={label}
    >
      <polyline
        points={pts}
        fill="none"
        stroke={cssVar('chart-1')}
        strokeWidth={1.5}
        vectorEffect="non-scaling-stroke"
        strokeLinejoin="round"
        strokeLinecap="round"
      />
    </svg>
  )
}

/** 单序列小柱图：要突出的那根（今天）用 chart-1，其余用浅色 chart-1-tint。 */
export function MiniBars({
  values,
  label,
  height = 72,
  startLabel,
  midLabel,
  endLabel,
}: {
  values: number[]
  label: string
  height?: number
  startLabel?: string
  midLabel?: string
  endLabel?: string
}) {
  const max = Math.max(1, ...values)
  const n = values.length
  const bw = 100 / n
  return (
    <div>
      <svg
        className="block w-full"
        style={{ height }}
        viewBox={`0 0 100 ${height}`}
        preserveAspectRatio="none"
        role="img"
        aria-label={label}
      >
        {values.map((v, i) => {
          const h = Math.max(v > 0 ? 2 : 0, (v / max) * (height - 2))
          return (
            <rect
              key={i}
              x={i * bw + bw * 0.12}
              y={height - h}
              width={bw * 0.76}
              height={h}
              rx={1}
              fill={i === n - 1 ? cssVar('chart-1') : cssVar('chart-1', 0.3)}
            />
          )
        })}
      </svg>
      {(startLabel || endLabel) && (
        <div className="mt-1 flex justify-between text-13 tabular-nums text-muted-foreground">
          <span>{startLabel}</span>
          {midLabel && <span>{midLabel}</span>}
          <span>{endLabel}</span>
        </div>
      )}
    </div>
  )
}
