import { ChevronLeft, ChevronRight, Ellipsis } from 'lucide-react'
import * as React from 'react'
import { Button } from '@/components/ui/button'
import { msg } from '@/i18n'
import { cn } from '@/lib/utils'
import { NumberInput } from '../controls/number-input'
import { Select } from '../select/select'

/** 显示哪些页码：头尾各一页，当前页前后各一页，中间省略。 */
export function pageItems(page: number, count: number): (number | 'gap')[] {
  if (count <= 7) return Array.from({ length: count }, (_, i) => i + 1)
  const from = Math.max(2, Math.min(page - 1, count - 4))
  const to = Math.min(count - 1, Math.max(page + 1, 5))
  const out: (number | 'gap')[] = [1]
  if (from > 2) out.push('gap')
  for (let i = from; i <= to; i++) out.push(i)
  if (to < count - 1) out.push('gap')
  out.push(count)
  return out
}

export function Pagination({
  page,
  pageSize,
  total,
  onChange,
  sizes = [10, 20, 50, 100],
  simple,
  disabled,
  className,
}: {
  page: number
  pageSize: number
  total: number
  onChange: (page: number, pageSize: number) => void
  /** 每页条数的选项；传 null 不显示 */
  sizes?: number[] | null
  /** 只要上一页、下一页和“3 / 12” */
  simple?: boolean
  disabled?: boolean
  className?: string
}) {
  const T = msg.common
  const count = Math.max(1, Math.ceil(total / pageSize))
  const [jump, setJump] = React.useState<number | null>(null)
  const go = (n: number) => {
    const next = Math.min(count, Math.max(1, n))
    if (next !== page) onChange(next, pageSize)
  }
  // 只有一页时翻页用不上；最小的一档就放得下时，每页条数也不用选
  const paged = count > 1 || page > 1
  const sized = !!sizes && total > Math.min(...sizes)
  if (!paged && !sized) return null
  /** 上一页、下一页带文字；手机上只留箭头 */
  const step = (label: string, to: number, before?: React.ReactNode, after?: React.ReactNode) => (
    <Button
      variant="outline"
      size={simple ? 'icon-sm' : 'sm'}
      aria-label={label}
      disabled={disabled || to < 1 || to > count}
      onClick={() => go(to)}
    >
      {before}
      {!simple && label}
      {after}
    </Button>
  )
  return (
    <nav
      aria-label={T.pages}
      className={cn('flex flex-wrap items-center gap-x-3 gap-y-2 text-13', className)}
    >
      {sized && (
        <Select<number>
          size="sm"
          className="w-28"
          aria-label={T.pageSizeLabel}
          disabled={disabled}
          searchable={false}
          value={pageSize}
          options={(sizes.includes(pageSize)
            ? sizes
            : [...sizes, pageSize].sort((a, b) => a - b)
          ).map((n) => ({ value: n, label: T.pageSize(n) }))}
          onChange={(n) => onChange(1, n)}
        />
      )}
      {paged && (
        <div className="flex items-center gap-1">
          {step(T.prevPage, page - 1, <ChevronLeft aria-hidden />)}
          {simple ? (
            <span className="px-1.5 tabular-nums">
              {page} / {count}
            </span>
          ) : (
            pageItems(page, count).map((n, i) =>
              n === 'gap' ? (
                <span
                  key={`gap${i}`}
                  aria-hidden
                  className="flex size-8 items-center justify-center text-muted-foreground"
                >
                  <Ellipsis className="size-3.5" />
                </span>
              ) : (
                <button
                  key={n}
                  type="button"
                  disabled={disabled}
                  aria-label={T.pageOf(n)}
                  aria-current={n === page ? 'page' : undefined}
                  onClick={() => go(n)}
                  className={cn(
                    'h-8 min-w-8 rounded-md px-1.5 tabular-nums outline-none transition-colors focus-visible:ring-2 focus-visible:ring-ring',
                    n === page
                      ? 'bg-selected font-semibold text-foreground'
                      : 'text-muted-foreground hover:bg-fill hover:text-foreground active:bg-fill-hover',
                  )}
                >
                  {n}
                </button>
              ),
            )
          )}
          {step(T.nextPage, page + 1, undefined, <ChevronRight aria-hidden />)}
        </div>
      )}
      {/* 页码露不全时才需要跳页 */}
      {!simple && count > 7 && (
        <label className="flex items-center gap-2 text-muted-foreground">
          {T.jumpTo}
          <span className="w-16">
            <NumberInput
              size="sm"
              min={1}
              max={count}
              value={jump}
              onChange={setJump}
              aria-label={T.jumpTo}
              onEnter={() => {
                if (jump) go(jump)
                setJump(null)
              }}
            />
          </span>
          {T.jumpUnit}
        </label>
      )}
    </nav>
  )
}
