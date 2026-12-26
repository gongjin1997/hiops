import { Check } from 'lucide-react'
import * as React from 'react'
import { cn } from '@/lib/utils'
import { msg } from '@/i18n'

/** 分步表单的进度：做完的打勾，当前这步描边，后面的灰。手机上竖排。 */
export function Steps({
  items,
  current,
}: {
  items: { title: React.ReactNode }[]
  /** 当前步骤，从 0 开始 */
  current: number
}) {
  return (
    <ol className="flex w-full flex-col sm:flex-row sm:items-start">
      {items.map((s, i) => {
        const done = i < current
        const active = i === current
        const last = i === items.length - 1
        return (
          <li
            key={i}
            aria-current={active ? 'step' : undefined}
            className={cn(
              'relative flex flex-1 gap-3 sm:flex-col sm:gap-2',
              !last && 'pb-5 sm:pb-0',
              // 横向时最后一步只占自己的宽度，整条步骤条从左排到右，右边不空一截
              last && 'sm:flex-none',
            )}
          >
            {/* 连接线 */}
            {!last && (
              <span
                aria-hidden
                className="absolute bottom-1 left-3 top-7 w-px bg-border sm:bottom-auto sm:left-8 sm:right-2 sm:top-3 sm:h-px sm:w-auto"
              >
                <span
                  className={cn(
                    'absolute inset-0 origin-left bg-primary transition-transform duration-500 ease-out max-sm:origin-top',
                    done ? 'scale-100' : 'scale-0',
                  )}
                />
              </span>
            )}
            <span
              className={cn(
                'relative z-[1] flex size-6 shrink-0 items-center justify-center rounded-full border text-2xs font-medium tabular-nums transition-[background-color,border-color,color,box-shadow] duration-300',
                done && 'border-primary bg-primary text-primary-foreground',
                active && 'border-primary bg-card text-primary-hover ring-4 ring-primary/10',
                !done && !active && 'border-input bg-card text-muted-foreground',
              )}
            >
              <span className="sr-only">
                {msg.common.steps.at(i + 1)}
                {done ? msg.common.steps.done : active ? msg.common.steps.active : ''}
              </span>
              <span aria-hidden>
                {done ? <Check className="size-3.5" strokeWidth={3} /> : i + 1}
              </span>
            </span>
            <div
              className={cn(
                'min-w-0 pt-0.5 text-sm font-medium transition-colors sm:pr-4 sm:pt-0',
                !done && !active && 'text-muted-foreground',
              )}
            >
              {s.title}
            </div>
          </li>
        )
      })}
    </ol>
  )
}
