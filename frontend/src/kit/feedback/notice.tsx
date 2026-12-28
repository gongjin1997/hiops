import { CircleAlert, CircleCheck, Info, TriangleAlert } from 'lucide-react'
import * as React from 'react'
import { Button, ButtonSizeContext } from '@/components/ui/button'
import { msg } from '@/i18n'
import { cn } from '@/lib/utils'
import { renderErrorText } from './request-error'

export type NoticeType = 'info' | 'success' | 'warning' | 'error'

const look: Record<NoticeType, { box: string; icon: React.ReactNode }> = {
  info: { box: 'bg-info-soft', icon: <Info className="text-info" aria-hidden /> },
  success: { box: 'bg-success-soft', icon: <CircleCheck className="text-success" aria-hidden /> },
  warning: { box: 'bg-warning-soft', icon: <TriangleAlert className="text-warning" aria-hidden /> },
  error: {
    box: 'bg-destructive-soft',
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
        'flex flex-wrap items-start gap-x-3 gap-y-2 rounded-lg px-3 py-2.5 text-sm',
        look[type].box,
      )}
    >
      <div className="flex min-w-0 flex-1 basis-40 items-start gap-2.5">
        <span className="mt-[3px] shrink-0 [&_svg]:size-4">{look[type].icon}</span>
        <div className="min-w-0 flex-1 break-words">
          {title && <span className="font-medium">{title}</span>}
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

/** 失败数按全部目标算。只在顶部列前三项，完整说明在选中目标的详情里。 */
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
  const sample = items.slice(0, 3)
  return (
    <Notice type="error" title={msg.common.failureCount(total, sample.length)}>
      {message && !sample.some((item) => item.reason === message) && renderErrorText(message)}
      <div className="mt-1 flex min-w-0 flex-col items-start">
        {sample.map(({ id, name, reason }) => (
          <Button
            key={id}
            type="button"
            variant="link"
            size="sm"
            className="h-auto max-w-full justify-start px-0 py-1 text-left"
            aria-label={`${msg.common.view} ${name} · ${reason?.trim() || msg.common.failureNoReason}`}
            onClick={() => onSelect(id)}
          >
            <span className="truncate">
              {name} · {reason?.trim() || msg.common.failureNoReason}
            </span>
          </Button>
        ))}
      </div>
    </Notice>
  )
}
