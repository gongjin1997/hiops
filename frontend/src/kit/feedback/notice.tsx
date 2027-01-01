import { CircleAlert, CircleCheck, Info, TriangleAlert } from 'lucide-react'
import * as React from 'react'
import { Button, ButtonSizeContext } from '@/components/ui/button'
import { msg } from '@/i18n'
import { cn } from '@/lib/utils'
import { renderErrorText } from './request-error'

export type NoticeType = 'info' | 'success' | 'warning' | 'error'

const look: Record<NoticeType, { box: string; icon: React.ReactNode }> = {
  info: { box: 'bg-info-soft/70', icon: <Info className="text-info" aria-hidden /> },
  success: {
    box: 'bg-success-soft/70',
    icon: <CircleCheck className="text-success" aria-hidden />,
  },
  warning: {
    box: 'bg-warning-soft/70',
    icon: <TriangleAlert className="text-warning" aria-hidden />,
  },
  error: {
    box: 'bg-destructive-soft/70',
    icon: <CircleAlert className="text-destructive" aria-hidden />,
  },
}

export interface NoticeProps {
  type?: NoticeType
  /** 加粗的引导语，和正文在同一行 */
  title?: React.ReactNode
  children?: React.ReactNode
  /** 右侧的操作 */
  action?: React.ReactNode
}

/** 页面里的一条提示：不能手动关，问题解决后自动消失。 */
export function Notice({ type = 'info', title, children, action }: NoticeProps) {
  const body = type === 'error' ? renderErrorText(children) : children
  return (
    <div
      role={type === 'error' ? 'alert' : 'status'}
      data-notice={type}
      className={cn(
        'flex flex-wrap items-start gap-x-3 gap-y-2 rounded-lg px-3.5 py-2.5 text-sm',
        look[type].box,
      )}
    >
      {/* 右边有按钮时，只有一行的文字和按钮上下对齐 */}
      <div
        className={cn('flex min-w-0 flex-1 basis-40 items-start gap-2.5', action && 'py-[5.5px]')}
      >
        <span className="mt-[3px] shrink-0 [&_svg]:size-4">{look[type].icon}</span>
        <div className="min-w-0 flex-1 break-words">
          {title && (
            <span className={cn('font-medium', type === 'error' && 'text-destructive')}>
              {title}
            </span>
          )}
          {title && body !== undefined && body !== null && body !== '' && ' '}
          {body}
        </div>
      </div>
      {action && (
        <div className="flex shrink-0 items-center gap-2 [&>a:not([class])]:font-medium [&>a:not([class])]:underline [&>a:not([class])]:decoration-foreground/30 [&>a:not([class])]:underline-offset-4 hover:[&>a:not([class])]:decoration-foreground">
          <ButtonSizeContext.Provider value="sm">{action}</ButtonSizeContext.Provider>
        </div>
      )}
    </div>
  )
}

export type FailureItem = { id: string; name: string; reason?: string }

/** 原因一样的排在一起：先列名称，原因只写一遍 */
function byReason(items: readonly FailureItem[]) {
  const groups = new Map<string, FailureItem[]>()
  for (const item of items) {
    const reason = item.reason?.trim() || msg.common.failureNoReason
    const group = groups.get(reason)
    if (group) group.push(item)
    else groups.set(reason, [item])
  }
  return [...groups]
}

/** 一条原因后面最多列几个名称；顶部最多列几条原因 */
const NAMES = 6
const REASONS = 3

/** 顶部的提示已经写出原因的那几项，下面的表格不再写一遍。 */
export const toldFailures = (items: readonly FailureItem[]): ReadonlySet<string> =>
  new Set(
    byReason(items)
      .slice(0, REASONS)
      .flatMap(([, list]) => list.slice(0, NAMES).map((item) => item.id)),
  )

/** 失败数按全部目标算。顶部最多列三种原因，点名称看那个目标；完整说明在它的详情里。 */
export function FailureNotice({
  message,
  items,
  total = items.length,
  onSelect,
}: {
  message?: string
  items: readonly FailureItem[]
  total?: number
  onSelect: (id: string) => void
}) {
  if (!items.length) return message ? <Notice type="error">{message}</Notice> : null
  const groups = byReason(items)
  const shown = groups.slice(0, REASONS)
  const listed = shown.reduce((n, [, list]) => n + Math.min(list.length, NAMES), 0)
  return (
    <Notice type="error" title={msg.common.failureCount(total, listed)}>
      {message && !shown.some(([reason]) => reason === message) && renderErrorText(message)}
      <ul className="mt-1.5 space-y-1.5">
        {shown.map(([reason, list]) => (
          <li key={reason} className="min-w-0 text-13">
            {/* 只有一项时名称和原因写成一句；多项时原因在上，名称排在下面 */}
            {list.length > 1 && <span className="break-words">{reason}</span>}
            <span className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
              {list.slice(0, NAMES).map(({ id, name }) => (
                <Button
                  key={id}
                  variant="link"
                  className="max-w-full whitespace-normal text-left text-13"
                  aria-label={`${msg.common.view} ${name} · ${reason}`}
                  onClick={() => onSelect(id)}
                >
                  {name}
                </Button>
              ))}
              {list.length === 1 && <span className="min-w-0 break-words">{reason}</span>}
              {list.length > NAMES && (
                <span className="text-muted-foreground">
                  {msg.common.failureMore(list.length - NAMES)}
                </span>
              )}
            </span>
          </li>
        ))}
      </ul>
    </Notice>
  )
}
