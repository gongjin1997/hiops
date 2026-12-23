import { ChevronsUpDown } from 'lucide-react'
import * as React from 'react'
import { cn } from '@/lib/utils'

import { diffLines, type Op } from './diff'

/**
 * 配置对比：改动前后逐行对比，新增绿色、删除红色，没改的长段落自动折叠（点开可看）。
 *   <DiffView before={oldYaml} after={newYaml} beforeLabel="第 6 版" afterLabel="第 7 版" />
 */
export function DiffView({
  before,
  after,
  beforeLabel = '修改前',
  afterLabel = '修改后',
  context = 3,
  className,
}: {
  before: string
  after: string
  beforeLabel?: string
  afterLabel?: string
  /** 改动上下保留几行不折叠 */
  context?: number
  className?: string
}) {
  const ops = React.useMemo(() => diffLines(before, after), [before, after])
  const [open, setOpen] = React.useState<Set<number>>(new Set())
  const added = ops.filter((o) => o.type === 'add').length
  const removed = ops.filter((o) => o.type === 'del').length

  // 标出需要显示的行：改动行及其上下 context 行
  const keep = ops.map(() => false)
  ops.forEach((o, i) => {
    if (o.type !== 'same')
      for (let k = Math.max(0, i - context); k <= Math.min(ops.length - 1, i + context); k++)
        keep[k] = true
  })
  const rows: Array<{ kind: 'line'; op: Op } | { kind: 'fold'; start: number; count: number }> = []
  for (let i = 0; i < ops.length;) {
    if (keep[i] || open.has(i)) {
      rows.push({ kind: 'line', op: ops[i]! })
      i++
      continue
    }
    let j = i
    while (j < ops.length && !keep[j] && !open.has(j)) j++
    rows.push({ kind: 'fold', start: i, count: j - i })
    i = j
  }

  return (
    <div className={cn('overflow-hidden rounded-lg border bg-card', className)}>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1 border-b bg-muted/60 px-3 py-2 text-xs">
        <span className="text-muted-foreground">
          {beforeLabel} → <span className="text-foreground">{afterLabel}</span>
        </span>
        <span className="ml-auto tabular-nums">
          <span className="text-success">+{added}</span>{' '}
          <span className="text-destructive">−{removed}</span>
        </span>
      </div>
      <div className="overflow-x-auto font-mono text-code leading-5">
        {added + removed === 0 && (
          <div className="px-4 py-6 text-center font-sans text-sm text-muted-foreground">
            两个版本内容相同
          </div>
        )}
        {added + removed > 0 &&
          rows.map((r, i) =>
            r.kind === 'fold' ? (
              <button
                key={`f${i}`}
                type="button"
                onClick={() =>
                  setOpen((s) => {
                    const next = new Set(s)
                    for (let k = r.start; k < r.start + r.count; k++) next.add(k)
                    return next
                  })
                }
                className="flex w-full items-center gap-2 border-y border-dashed bg-muted/40 px-3 py-1 font-sans text-xs text-muted-foreground transition-colors hover:bg-accent hover:text-foreground"
              >
                <ChevronsUpDown className="size-3.5" />
                展开 {r.count} 行未改动的内容
              </button>
            ) : (
              <div
                key={`l${i}`}
                className={cn(
                  'flex min-w-max',
                  r.op.type === 'add' && 'bg-success-soft',
                  r.op.type === 'del' && 'bg-destructive-soft',
                )}
              >
                <span className="w-10 shrink-0 select-none pr-2 text-right tabular-nums text-muted-foreground">
                  {r.op.a ?? ''}
                </span>
                <span className="w-10 shrink-0 select-none pr-2 text-right tabular-nums text-muted-foreground">
                  {r.op.b ?? ''}
                </span>
                <span
                  className={cn(
                    'w-5 shrink-0 select-none text-center',
                    r.op.type === 'add' && 'text-success',
                    r.op.type === 'del' && 'text-destructive',
                  )}
                  aria-label={
                    r.op.type === 'add' ? '新增' : r.op.type === 'del' ? '删除' : undefined
                  }
                >
                  {r.op.type === 'add' ? '+' : r.op.type === 'del' ? '−' : ''}
                </span>
                <span className="whitespace-pre pr-4">{r.op.text || ' '}</span>
              </div>
            ),
          )}
      </div>
    </div>
  )
}
