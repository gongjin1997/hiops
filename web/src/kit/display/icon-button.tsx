import * as React from 'react'
import { Button, type ButtonProps } from '@/components/ui/button'
import { Tooltip } from '@/components/ui/tooltip'
import { cn } from '@/lib/utils'

export interface IconButtonProps extends Omit<
  ButtonProps,
  'children' | 'size' | 'title' | 'variant'
> {
  /** 提示文字，同时是读屏念的名称 */
  label: string
  /** 悬停提示要写得比名称多时用 */
  tip?: string
  icon: React.ReactNode
  /** sm 用在表格行和紧凑的列表里 */
  size?: 'sm' | 'default'
  /** 开关类按钮的选中态 */
  active?: boolean
  danger?: boolean
  /** 不能点的原因，悬停显示 */
  disabledReason?: string
}

/** 图标按钮：一定有名称和悬停提示。 */
export const IconButton = React.forwardRef<HTMLButtonElement, IconButtonProps>(
  (
    { label, tip, icon, size, active, danger, disabledReason, disabled, className, ...rest },
    ref,
  ) => {
    const button = (
      <Button
        {...rest}
        ref={ref}
        variant="quiet"
        size={size === 'sm' ? 'icon-xs' : 'icon-sm'}
        aria-label={label}
        aria-pressed={active}
        disabled={disabled}
        className={cn(
          active && 'bg-accent text-foreground',
          danger && 'hover:bg-destructive-soft hover:text-destructive',
          className,
        )}
      >
        {icon}
      </Button>
    )
    return (
      <Tooltip content={disabled && disabledReason ? disabledReason : (tip ?? label)}>
        {disabled ? <span className="inline-flex cursor-not-allowed">{button}</span> : button}
      </Tooltip>
    )
  },
)
IconButton.displayName = 'IconButton'
