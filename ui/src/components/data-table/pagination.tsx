import { ChevronLeft, ChevronRight, MoreHorizontal } from 'lucide-react'
import * as React from 'react'
import { Button } from '@/components/ui/button'
import {
  SelectContent,
  SelectItem,
  SelectRoot,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { appConfig } from '@/config/app'
import { cn } from '@/lib/utils'

function pageList(current: number, total: number): Array<number | 'gap'> {
  if (total <= 7) return Array.from({ length: total }, (_, i) => i + 1)
  const pages: Array<number | 'gap'> = [1]
  const start = Math.max(2, current - 1)
  const end = Math.min(total - 1, current + 1)
  if (start > 2) pages.push('gap')
  for (let i = start; i <= end; i++) pages.push(i)
  if (end < total - 1) pages.push('gap')
  pages.push(total)
  return pages
}

/**
 * 分页器：显示范围和总数、每页条数、上一页 / 下一页、页码、跳到指定页。
 * 手机上只留上一页、当前页 / 总页数、下一页。simple 用在卡片、弹窗里的小列表。
 */
export function Pagination({
  page,
  pageSize,
  total,
  onChange,
  pageSizeOptions = appConfig.pagination.pageSizeOptions as unknown as number[],
  simple,
  className,
}: {
  page: number
  pageSize: number
  total: number
  onChange: (page: number, pageSize: number) => void
  pageSizeOptions?: number[]
  simple?: boolean
  className?: string
}) {
  const pages = Math.max(1, Math.ceil(total / pageSize))
  const current = Math.min(page, pages)
  const from = total === 0 ? 0 : (current - 1) * pageSize + 1
  const to = Math.min(total, current * pageSize)
  const [jump, setJump] = React.useState('')
  const go = (p: number) => onChange(Math.min(pages, Math.max(1, p)), pageSize)

  const prev = (
    <Button
      variant="outline"
      size="sm"
      aria-label="上一页"
      disabled={current <= 1}
      onClick={() => go(current - 1)}
      className="px-2 sm:px-2.5"
    >
      <ChevronLeft />
      {!simple && <span className="hidden sm:inline">上一页</span>}
    </Button>
  )
  const next = (
    <Button
      variant="outline"
      size="sm"
      aria-label="下一页"
      disabled={current >= pages}
      onClick={() => go(current + 1)}
      className="px-2 sm:px-2.5"
    >
      {!simple && <span className="hidden sm:inline">下一页</span>}
      <ChevronRight />
    </Button>
  )

  if (simple) {
    return (
      <nav
        aria-label="分页"
        className={cn('flex items-center justify-between gap-3 text-sm', className)}
      >
        <span className="tabular-nums text-muted-foreground">
          {from}–{to} / {total}
        </span>
        <div className="flex items-center gap-1.5">
          {prev}
          <span className="px-1 tabular-nums text-muted-foreground">
            {current} / {pages}
          </span>
          {next}
        </div>
      </nav>
    )
  }

  return (
    <nav
      aria-label="分页"
      className={cn(
        'flex flex-wrap items-center justify-between gap-x-4 gap-y-2 text-sm',
        className,
      )}
    >
      <div className="flex items-center gap-3 text-muted-foreground">
        <span className="tabular-nums">
          <span className="hidden sm:inline">
            第 {from}–{to} 条，
          </span>
          共 {total.toLocaleString('zh-CN')} 条
        </span>
        <SelectRoot value={String(pageSize)} onValueChange={(v) => onChange(1, Number(v))}>
          <SelectTrigger className="hidden h-8 w-[104px] sm:flex" aria-label="每页条数">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {pageSizeOptions.map((n) => (
              <SelectItem key={n} value={String(n)}>
                {n} 条/页
              </SelectItem>
            ))}
          </SelectContent>
        </SelectRoot>
      </div>
      {/* 容器窄（比如表格放在侧栏旁边）时跳页框换到下一行，不撑出横向滚动条 */}
      <div className="flex flex-wrap items-center justify-end gap-1.5">
        {prev}
        <div className="hidden items-center gap-1 md:flex">
          {pageList(current, pages).map((p, i) =>
            p === 'gap' ? (
              <span
                key={`g${i}`}
                className="flex size-8 items-center justify-center text-muted-foreground"
                aria-hidden
              >
                <MoreHorizontal className="size-4" />
              </span>
            ) : (
              <Button
                key={p}
                variant="ghost"
                size="icon-sm"
                className={cn(
                  'w-auto min-w-8 px-1.5 tabular-nums',
                  p === current && 'bg-accent font-semibold text-foreground hover:bg-accent',
                )}
                onClick={() => go(p)}
                aria-label={`第 ${p} 页`}
                aria-current={p === current ? 'page' : undefined}
              >
                {p}
              </Button>
            ),
          )}
        </div>
        <span className="px-1.5 tabular-nums text-muted-foreground md:hidden">
          {current} / {pages}
        </span>
        {next}
        {/* 一直显示，各页面一致；只有一页时不能输入 */}
        <form
          className="ml-2 hidden items-center gap-1.5 text-muted-foreground lg:flex"
          onSubmit={(e) => {
            e.preventDefault()
            const n = Number(jump)
            if (n) go(n)
            setJump('')
          }}
        >
          前往
          <input
            value={jump}
            onChange={(e) => setJump(e.target.value.replace(/\D/g, ''))}
            inputMode="numeric"
            disabled={pages <= 1}
            aria-label="跳到第几页"
            className="h-8 w-12 rounded-md border border-input bg-card text-center text-sm tabular-nums text-foreground outline-none transition-[border-color,box-shadow] hover:border-border-strong focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/15 disabled:cursor-not-allowed disabled:opacity-50"
          />
          页
        </form>
      </div>
    </nav>
  )
}
