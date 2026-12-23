import * as React from 'react'
import { cn } from '@/lib/utils'

export const inputBase =
  'flex h-9 w-full rounded-md border border-input bg-card px-3 text-sm transition-colors placeholder:text-muted-foreground focus-visible:border-ring focus-visible:outline-none hover:border-border-strong focus-visible:ring-[3px] focus-visible:ring-ring/15 disabled:cursor-not-allowed disabled:bg-muted disabled:opacity-70 aria-[invalid=true]:border-destructive aria-[invalid=true]:focus-visible:ring-destructive/20'

/** 下拉类触发器（选择、级联、树选择、日期等）统一外观 */
export const fieldTrigger =
  'flex h-9 w-full items-center gap-2 rounded-md border border-input bg-card px-3 text-left text-sm transition-[border-color,box-shadow] hover:border-border-strong focus-visible:border-ring focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-ring/15 data-[state=open]:border-ring data-[state=open]:ring-[3px] data-[state=open]:ring-ring/15 disabled:cursor-not-allowed disabled:bg-muted disabled:opacity-70 aria-[invalid=true]:border-destructive'

export interface InputProps extends React.InputHTMLAttributes<HTMLInputElement> {
  /** 左侧图标或文字 */
  leading?: React.ReactNode
  /** 右侧图标、单位或按钮 */
  trailing?: React.ReactNode
  /** 外层容器 className（有 leading / trailing 时生效） */
  wrapperClassName?: string
}

export const Input = React.forwardRef<HTMLInputElement, InputProps>(
  ({ className, type = 'text', leading, trailing, wrapperClassName, ...props }, ref) => {
    const input = (
      <input
        ref={ref}
        type={type}
        className={cn(
          inputBase,
          'file:mr-3 file:border-0 file:bg-transparent file:text-sm file:font-medium',
          leading && 'pl-9',
          trailing && 'pr-9',
          className,
        )}
        {...props}
      />
    )
    if (!leading && !trailing) return input
    return (
      <div className={cn('relative w-full', wrapperClassName)}>
        {leading && (
          <span className="pointer-events-none absolute inset-y-0 left-0 flex w-9 items-center justify-center text-muted-foreground [&_svg]:size-4">
            {leading}
          </span>
        )}
        {input}
        {trailing && (
          <span className="absolute inset-y-0 right-0 flex min-w-9 items-center justify-center pr-1 text-sm text-muted-foreground [&_svg]:size-4">
            {trailing}
          </span>
        )}
      </div>
    )
  },
)
Input.displayName = 'Input'
