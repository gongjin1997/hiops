import * as React from 'react'
import type { Tone } from '@/lib/status'
import { cn } from '@/lib/utils'

const dot: Record<Tone, string> = {
  neutral: 'bg-muted-foreground/50',
  success: 'bg-success',
  warning: 'bg-warning',
  error: 'bg-destructive',
  processing: 'bg-info',
}

export interface TimelineItem {
  key?: string
  title: React.ReactNode
  time?: React.ReactNode
  description?: React.ReactNode
  tone?: Tone
  icon?: React.ReactNode
}

/** 时间线：操作记录、审批流转、变更历史 */
export function Timeline({ items, className }: { items: TimelineItem[]; className?: string }) {
  return (
    <ol className={cn('relative', className)}>
      {items.map((item, i) => (
        <li key={item.key ?? i} className="relative flex gap-3 pb-5 last:pb-0">
          {i < items.length - 1 && (
            <span className="absolute left-[7px] top-5 h-[calc(100%-12px)] w-px bg-border" />
          )}
          <span className="relative mt-1 flex size-[15px] shrink-0 items-center justify-center">
            {item.icon ?? (
              <span
                className={cn(
                  'size-[9px] rounded-full ring-4 ring-card',
                  dot[item.tone ?? 'neutral'],
                )}
              />
            )}
          </span>
          <div className="min-w-0 flex-1 space-y-0.5">
            <div className="flex flex-wrap items-baseline justify-between gap-x-3">
              <span className="text-sm">{item.title}</span>
              {item.time && (
                <span className="text-xs tabular-nums text-muted-foreground">{item.time}</span>
              )}
            </div>
            {item.description && (
              <div className="text-13 text-muted-foreground">{item.description}</div>
            )}
          </div>
        </li>
      ))}
    </ol>
  )
}
