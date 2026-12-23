import * as React from 'react'
import { cn } from '@/lib/utils'

export interface FilterTab<V extends string = string> {
  value: V
  label: React.ReactNode
  /** 数量，undefined 时不显示；加载中传 null 显示占位 */
  count?: number | null
  /** 数量的颜色，用来提醒需要处理的分类（例如“离线”） */
  tone?: 'default' | 'danger' | 'warning'
}

/**
 * 列表上方的分类页签，带数量。常用来按状态快速筛选：
 *   <FilterTabs value={status ?? 'all'} onChange={...} tabs={[{ value: 'all', label: '全部', count: 128 }, ...]} />
 * 点了就筛选，和工具栏里的筛选器作用一样，只是更快。
 */
export function FilterTabs<V extends string>({
  tabs,
  value,
  onChange,
  className,
  label = '分类',
}: {
  tabs: ReadonlyArray<FilterTab<V>>
  value: V
  onChange: (v: V) => void
  className?: string
  /** 给读屏软件的名称 */
  label?: string
}) {
  const refs = React.useRef<Array<HTMLButtonElement | null>>([])
  const onKeyDown = (e: React.KeyboardEvent, i: number) => {
    const step = e.key === 'ArrowRight' ? 1 : e.key === 'ArrowLeft' ? -1 : 0
    if (!step) return
    e.preventDefault()
    const next = (i + step + tabs.length) % tabs.length
    refs.current[next]?.focus()
    onChange(tabs[next].value)
  }

  return (
    <div
      role="tablist"
      aria-label={label}
      className={cn(
        'scrollbar-none -mb-px flex gap-4 overflow-x-auto pr-6 [mask-image:linear-gradient(to_right,black_calc(100%-24px),transparent)] sm:gap-5 sm:pr-0 sm:[mask-image:none]',
        className,
      )}
    >
      {tabs.map((t, i) => {
        const active = t.value === value
        return (
          <button
            key={t.value}
            ref={(el) => {
              refs.current[i] = el
            }}
            type="button"
            role="tab"
            aria-selected={active}
            tabIndex={active ? 0 : -1}
            onKeyDown={(e) => onKeyDown(e, i)}
            onClick={() => onChange(t.value)}
            className={cn(
              'relative inline-flex h-11 shrink-0 items-center gap-1.5 whitespace-nowrap text-sm transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/40 focus-visible:ring-offset-2',
              'after:absolute after:inset-x-0 after:bottom-0 after:h-0.5 after:rounded-full after:transition-colors',
              active
                ? 'font-medium text-foreground after:bg-foreground'
                : 'text-muted-foreground after:bg-transparent hover:text-foreground',
            )}
          >
            {t.label}
            {t.count !== undefined && (
              <span
                className={cn(
                  'min-w-5 rounded-full px-1.5 text-center text-xs tabular-nums leading-5',
                  active
                    ? 'bg-foreground/[0.07] text-foreground'
                    : 'bg-muted text-muted-foreground',
                  t.tone === 'danger' && t.count ? 'bg-destructive-soft text-destructive' : '',
                  t.tone === 'warning' && t.count ? 'bg-warning-soft text-warning' : '',
                )}
              >
                {t.count === null ? '·' : t.count}
              </span>
            )}
          </button>
        )
      })}
    </div>
  )
}
