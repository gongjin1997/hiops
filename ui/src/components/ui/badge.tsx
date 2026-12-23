import { cva, type VariantProps } from 'class-variance-authority'
import * as React from 'react'
import type { Tone } from '@/lib/dict'
import { cn } from '@/lib/utils'

const toneSoft: Record<Tone, string> = {
  neutral: 'bg-muted text-foreground/75 border-transparent',
  primary: 'bg-primary-soft text-primary-hover border-transparent',
  success: 'bg-success-soft text-success border-transparent',
  warning: 'bg-warning-soft text-warning border-transparent',
  danger: 'bg-destructive-soft text-destructive border-transparent',
  info: 'bg-info-soft text-info border-transparent',
}
const toneSolid: Record<Tone, string> = {
  neutral: 'bg-foreground/80 text-background border-transparent',
  primary: 'bg-primary text-primary-foreground border-transparent',
  success: 'bg-success text-success-foreground border-transparent',
  warning: 'bg-warning text-warning-foreground border-transparent',
  danger: 'bg-destructive text-destructive-foreground border-transparent',
  info: 'bg-info text-info-foreground border-transparent',
}
const toneDot: Record<Tone, string> = {
  neutral: 'bg-muted-foreground/60',
  primary: 'bg-primary',
  success: 'bg-[hsl(var(--success-dot))]',
  warning: 'bg-[hsl(var(--warning-dot))]',
  danger: 'bg-destructive',
  info: 'bg-[hsl(var(--info-dot))]',
}

const badgeVariants = cva(
  'inline-flex max-w-full items-center gap-1 whitespace-nowrap rounded-md border font-medium leading-none [&_svg]:size-3',
  {
    variants: {
      size: {
        default: 'h-[22px] px-2 text-xs',
        sm: 'h-[18px] px-1.5 text-2xs',
        lg: 'h-7 px-2.5 text-13',
      },
    },
    defaultVariants: { size: 'default' },
  },
)

export interface BadgeProps
  extends React.HTMLAttributes<HTMLSpanElement>, VariantProps<typeof badgeVariants> {
  tone?: Tone
  variant?: 'soft' | 'solid' | 'outline'
  /** 前面显示一个圆点 */
  dot?: boolean
}

export function Badge({
  className,
  tone = 'neutral',
  variant = 'soft',
  size,
  dot,
  children,
  ...props
}: BadgeProps) {
  return (
    <span
      className={cn(
        badgeVariants({ size }),
        variant === 'soft' && toneSoft[tone],
        variant === 'solid' && toneSolid[tone],
        variant === 'outline' && 'border-border bg-card text-foreground/80',
        className,
      )}
      {...props}
    >
      {dot && <span className={cn('size-1.5 shrink-0 rounded-full', toneDot[tone])} />}
      <span className="truncate">{children}</span>
    </span>
  )
}

/** 只有圆点 + 文字的状态，比 Badge 更轻，适合表格里密集展示 */
export function StatusDot({
  tone = 'neutral',
  children,
  className,
  pulse,
}: {
  tone?: Tone
  children?: React.ReactNode
  className?: string
  pulse?: boolean
}) {
  return (
    <span className={cn('inline-flex items-center gap-1.5 text-sm', className)}>
      <span className="relative flex size-2">
        {pulse && (
          <span
            className={cn(
              'absolute inline-flex size-full animate-ping rounded-full opacity-60',
              toneDot[tone],
            )}
          />
        )}
        <span className={cn('relative inline-flex size-2 rounded-full', toneDot[tone])} />
      </span>
      {children}
    </span>
  )
}
