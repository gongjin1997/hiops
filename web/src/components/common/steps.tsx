import { Check, X } from 'lucide-react'
import * as React from 'react'
import { cn } from '@/lib/utils'
import { msg } from '@/i18n'

export interface StepItem {
  title: React.ReactNode
  description?: React.ReactNode
}

/**
 * 步骤条：分步表单、审批流程、发布进度。
 * direction 横向（默认，手机自动变竖向）或竖向；status 标记当前步骤是进行中、出错还是全部完成。
 */
export function Steps({
  items,
  current,
  status = 'process',
  direction = 'horizontal',
  size = 'default',
  className,
  onChange,
}: {
  items: StepItem[]
  /** 当前步骤，从 0 开始 */
  current: number
  status?: 'process' | 'error' | 'finish'
  direction?: 'horizontal' | 'vertical'
  size?: 'sm' | 'default'
  className?: string
  /** 传入后已完成的步骤可以点击返回 */
  onChange?: (i: number) => void
}) {
  const vertical = direction === 'vertical'
  return (
    <ol
      className={cn('flex w-full flex-col', !vertical && 'sm:flex-row sm:items-start', className)}
    >
      {items.map((s, i) => {
        const done = i < current || (status === 'finish' && i === current)
        const active = i === current && status !== 'finish'
        const error = active && status === 'error'
        const clickable = !!onChange && i < current
        const last = i === items.length - 1
        const dot = size === 'sm' ? 'size-6 text-2xs' : 'size-7 text-xs'
        return (
          <li
            key={i}
            aria-current={active ? 'step' : undefined}
            className={cn(
              'group/step relative flex flex-1 gap-3',
              !vertical && 'sm:flex-col sm:gap-2',
              !last && (vertical ? 'pb-6' : 'pb-5 sm:pb-0'),
              // 横向时最后一步只占自己的宽度，整条步骤条从左排到右，右边不空一截
              last && !vertical && 'sm:flex-none',
            )}
          >
            {/* 连接线 */}
            {!last && (
              <span
                aria-hidden
                className={cn(
                  'absolute w-px bg-border',
                  size === 'sm' ? 'bottom-1 left-3 top-7' : 'bottom-1 left-3.5 top-8',
                  !vertical &&
                    (size === 'sm'
                      ? 'sm:bottom-auto sm:left-8 sm:right-2 sm:top-3 sm:h-px sm:w-auto'
                      : 'sm:bottom-auto sm:left-9 sm:right-2 sm:top-3.5 sm:h-px sm:w-auto'),
                )}
              >
                <span
                  className={cn(
                    'absolute inset-0 origin-left bg-primary transition-transform duration-500 ease-out',
                    !vertical && 'max-sm:origin-top',
                    vertical && 'origin-top',
                    done ? 'scale-100' : vertical ? 'scale-y-0' : 'scale-0',
                  )}
                />
              </span>
            )}
            <button
              type="button"
              disabled={!clickable}
              onClick={() => clickable && onChange?.(i)}
              aria-label={
                clickable
                  ? msg.common.steps.back(i + 1)
                  : msg.common.steps.at(i + 1) +
                    (done
                      ? msg.common.steps.done
                      : error
                        ? msg.common.steps.failed
                        : active
                          ? msg.common.steps.active
                          : '')
              }
              className={cn(
                'relative z-[1] flex shrink-0 items-center justify-center rounded-full border font-medium tabular-nums transition-[background-color,border-color,color,box-shadow] duration-300',
                dot,
                done && 'border-primary bg-primary text-primary-foreground',
                active &&
                  !error &&
                  'border-primary bg-card text-primary-hover ring-4 ring-primary/10',
                error && 'border-destructive bg-card text-destructive ring-4 ring-destructive/10',
                !done && !active && 'border-input bg-card text-muted-foreground',
                clickable && 'cursor-pointer hover:ring-4 hover:ring-primary/15',
              )}
            >
              {done ? (
                <Check className="size-3.5" strokeWidth={3} />
              ) : error ? (
                <X className="size-3.5" strokeWidth={3} />
              ) : (
                i + 1
              )}
            </button>
            <div className={cn('min-w-0 pt-0.5', !vertical && 'sm:pr-4 sm:pt-0')}>
              <div
                className={cn(
                  'text-sm font-medium transition-colors',
                  !done && !active && 'text-muted-foreground',
                  error && 'text-destructive',
                )}
              >
                {s.title}
              </div>
              {s.description && (
                <div className="mt-0.5 text-xs leading-5 text-muted-foreground">
                  {s.description}
                </div>
              )}
            </div>
          </li>
        )
      })}
    </ol>
  )
}
