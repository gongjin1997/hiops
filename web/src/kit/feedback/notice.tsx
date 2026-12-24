import { CircleAlert, CircleCheck, Info, TriangleAlert, X } from 'lucide-react'
import * as React from 'react'
import { msg } from '@/i18n'
import { ButtonSizeContext } from '@/components/ui/button'
import { readPref, writePref } from '@/lib/prefs'
import { cn } from '@/lib/utils'
import { renderErrorText } from './request-error'

export type NoticeType = 'info' | 'success' | 'warning' | 'error'

const look: Record<NoticeType, { box: string; icon: React.ReactNode }> = {
  info: { box: 'bg-muted', icon: <Info className="text-info" aria-hidden /> },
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
  /** 看过就不必再看的提示（只用于 info、success）：关闭后按这个键记住 */
  dismissKey?: string
  className?: string
}

/** 页面里的一条提示。错误和警告不能关，问题解决后自动消失。 */
export function Notice({
  type = 'info',
  title,
  children,
  action,
  dismissKey,
  className,
}: NoticeProps) {
  const [hidden, setHidden] = React.useState(() =>
    dismissKey ? readPref<boolean>(`notice.${dismissKey}`, false) : false,
  )
  if (hidden) return null
  const closable = !!dismissKey && (type === 'info' || type === 'success')
  const body = type === 'error' ? renderErrorText(children) : children
  return (
    <div
      role={type === 'error' ? 'alert' : 'status'}
      data-notice={type}
      className={cn(
        'flex flex-wrap items-start gap-x-3 gap-y-2 rounded-lg px-3 py-2.5 text-sm',
        look[type].box,
        className,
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
      {closable && (
        <button
          type="button"
          aria-label={msg.common.close}
          className="-mr-1 flex size-6 shrink-0 items-center justify-center rounded text-muted-foreground hover:bg-foreground/5 hover:text-foreground"
          onClick={() => {
            writePref(`notice.${dismissKey}`, true)
            setHidden(true)
          }}
        >
          <X className="size-4" aria-hidden />
        </button>
      )}
    </div>
  )
}
