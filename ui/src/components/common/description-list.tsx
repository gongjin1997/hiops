import * as React from 'react'
import { cn } from '@/lib/utils'

export interface DescriptionItem {
  label: React.ReactNode
  value: React.ReactNode
  /** 占几列 */
  span?: 1 | 2 | 3 | 'full'
  hidden?: boolean
}

/**
 * 详情描述列表（键值对），详情页常用。
 *   <DescriptionList cols={3} items={[{ label: '主机名', value: host.name }]} />
 */
export function DescriptionList({
  items,
  cols = 3,
  layout = 'vertical',
  className,
}: {
  items: DescriptionItem[]
  cols?: 1 | 2 | 3 | 4
  /** vertical：标签在上；horizontal：标签在左 */
  layout?: 'vertical' | 'horizontal'
  className?: string
}) {
  const grid = {
    1: '',
    2: 'sm:grid-cols-2',
    3: 'sm:grid-cols-2 lg:grid-cols-3',
    4: 'sm:grid-cols-2 lg:grid-cols-4',
  }[cols]
  const spanCls = (s?: DescriptionItem['span']) =>
    s === 'full'
      ? 'sm:col-span-full'
      : s === 2
        ? 'sm:col-span-2'
        : s === 3
          ? 'sm:col-span-2 lg:col-span-3'
          : ''
  return (
    <dl className={cn('grid gap-x-6 gap-y-4', grid, className)}>
      {items
        .filter((i) => !i.hidden)
        .map((item, i) => (
          <div
            key={i}
            className={cn(
              'min-w-0',
              // 横排时值放不下（窄屏、放大字号）就换到标签下面，不会被挤成一个字一行
              layout === 'horizontal' ? 'flex flex-wrap gap-x-3 gap-y-1' : 'space-y-1',
              spanCls(item.span),
            )}
          >
            <dt
              className={cn(
                'text-13 text-muted-foreground',
                layout === 'horizontal' && 'w-24 shrink-0',
              )}
            >
              {item.label}
            </dt>
            <dd
              className={cn(
                'min-w-0 break-words text-sm',
                layout === 'horizontal' && 'min-w-[8rem] flex-1',
              )}
            >
              {isBlank(item.value) ? <span className="text-muted-foreground">-</span> : item.value}
            </dd>
          </div>
        ))}
    </dl>
  )
}

function isBlank(v: React.ReactNode) {
  return v === null || v === undefined || v === ''
}
