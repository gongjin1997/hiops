import { AlertCircle, AlertTriangle, CheckCircle2, Info, X } from 'lucide-react'
import * as React from 'react'
import type { Tone } from '@/lib/dict'
import { cn } from '@/lib/utils'

const styles: Record<Tone, string> = {
  neutral: 'border-border bg-muted/60 text-foreground',
  primary: 'border-primary/25 bg-primary-soft text-foreground',
  info: 'border-info/25 bg-info-soft text-foreground',
  success: 'border-success/25 bg-success-soft text-foreground',
  warning: 'border-warning/30 bg-warning-soft text-foreground',
  danger: 'border-destructive/25 bg-destructive-soft text-foreground',
}
const iconColor: Record<Tone, string> = {
  neutral: 'text-muted-foreground',
  primary: 'text-primary',
  info: 'text-info',
  success: 'text-success',
  warning: 'text-warning',
  danger: 'text-destructive',
}
const icons: Record<Tone, React.ComponentType<{ className?: string }>> = {
  neutral: Info,
  primary: Info,
  info: Info,
  success: CheckCircle2,
  warning: AlertTriangle,
  danger: AlertCircle,
}

export interface AlertProps extends Omit<React.HTMLAttributes<HTMLDivElement>, 'title'> {
  tone?: Tone
  title?: React.ReactNode
  /** 右侧操作 */
  action?: React.ReactNode
  /** 显示关闭按钮 */
  onClose?: () => void
  icon?: React.ReactNode | false
}

/** 页面内提示条 */
export function Alert({
  tone = 'info',
  title,
  action,
  onClose,
  icon,
  children,
  className,
  ...props
}: AlertProps) {
  const Icon = icons[tone]
  return (
    <div
      role="alert"
      className={cn('flex gap-2.5 rounded-lg border px-3.5 py-3 text-sm', styles[tone], className)}
      {...props}
    >
      {icon !== false && (
        <span className={cn('mt-0.5 shrink-0 [&_svg]:size-4', iconColor[tone])}>
          {icon ?? <Icon />}
        </span>
      )}
      <div className="min-w-0 flex-1 space-y-0.5">
        {title && <div className="font-medium leading-5">{title}</div>}
        {children && (
          <div className={cn('leading-5', title && 'text-foreground/75')}>{children}</div>
        )}
      </div>
      {action && <div className="shrink-0 self-center">{action}</div>}
      {onClose && (
        <button
          type="button"
          onClick={onClose}
          aria-label="关闭"
          className="-mr-1 -mt-0.5 flex size-6 shrink-0 items-center justify-center rounded text-muted-foreground hover:bg-foreground/5 hover:text-foreground"
        >
          <X className="size-3.5" />
        </button>
      )}
    </div>
  )
}
