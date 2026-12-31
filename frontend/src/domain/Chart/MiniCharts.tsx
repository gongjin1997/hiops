// 卡片里的小图（DESIGN.md「图表」）：不画坐标轴，但要有 aria-label、图例和一句文字汇总。
const HEIGHT = 72

/** 按天的小柱图：失败的一截用危险色叠在底部，其余是安静的浅绿，一眼先看到失败在哪天。 */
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
  const tall = (v: number) => Math.max(v > 0 ? 3 : 0, (v / max) * HEIGHT)
  return (
    <div>
      <div
        className="flex items-end gap-[3px] border-b px-1"
        style={{ height: HEIGHT + 1 }}
        role="img"
        aria-label={label}
      >
        {values.map((v, i) => {
          const h = tall(v.total)
          return (
            <span
              key={i}
              className="flex min-w-0 flex-1 flex-col overflow-hidden rounded-t-[3px] bg-success-quiet"
              style={{ height: h }}
            >
              <span
                className="mt-auto bg-destructive"
                style={{ height: Math.min(h, tall(v.failed ?? 0)) }}
              />
            </span>
          )
        })}
      </div>
      <div className="mt-2 flex items-center justify-between gap-2 px-1 text-13 tabular-nums text-muted-foreground">
        <span>{startLabel}</span>
        <span aria-hidden className="flex items-center gap-3">
          <span className="inline-flex items-center gap-1.5">
            <span className="size-2 rounded-[2px] bg-destructive" />
            {failedText}
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className="size-2 rounded-[2px] bg-success-quiet" />
            {othersText}
          </span>
        </span>
        <span>{endLabel}</span>
      </div>
    </div>
  )
}
