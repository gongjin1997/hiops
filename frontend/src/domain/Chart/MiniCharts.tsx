// 卡片里的小图（DESIGN.md「图表」）：不画坐标轴，但要有 aria-label、图例和一句文字汇总。
import { cssVar } from '@/lib/palette'

const HEIGHT = 72

/** 按天的小柱图：失败的一截用危险色叠在底部，其余是 chart-1；今天的颜色最重。 */
export function MiniBars({
  values,
  label,
  legend: [failedText, othersText],
  startLabel,
  endLabel,
}: {
  values: { total: number; failed?: number }[]
  label: string
  /** 两种颜色的名称：失败、其余 */
  legend: [string, string]
  startLabel?: string
  endLabel?: string
}) {
  const max = Math.max(1, ...values.map((v) => v.total))
  const n = values.length
  const bw = 100 / n
  const tall = (v: number) => Math.max(v > 0 ? 2 : 0, (v / max) * (HEIGHT - 2))
  return (
    <div>
      <svg
        className="block w-full"
        style={{ height: HEIGHT }}
        viewBox={`0 0 100 ${HEIGHT}`}
        preserveAspectRatio="none"
        role="img"
        aria-label={label}
      >
        {values.map((v, i) => {
          const h = tall(v.total)
          const bad = Math.min(h, tall(v.failed ?? 0))
          const box = { x: i * bw + bw * 0.12, width: bw * 0.76 }
          return (
            <g key={i}>
              <rect
                {...box}
                y={HEIGHT - h}
                height={h - bad}
                fill={i === n - 1 ? cssVar('chart-1') : cssVar('chart-1', 0.4)}
              />
              {bad > 0 && (
                <rect {...box} y={HEIGHT - bad} height={bad} fill={cssVar('destructive')} />
              )}
            </g>
          )
        })}
      </svg>
      <div className="mt-1.5 flex items-center justify-between gap-2 px-2 text-13 tabular-nums text-muted-foreground">
        <span>{startLabel}</span>
        <span aria-hidden className="flex items-center gap-3">
          <span className="inline-flex items-center gap-1.5">
            <span className="size-2 rounded-[2px] bg-destructive" />
            {failedText}
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className="size-2 rounded-[2px] bg-chart-1" />
            {othersText}
          </span>
        </span>
        <span>{endLabel}</span>
      </div>
    </div>
  )
}
