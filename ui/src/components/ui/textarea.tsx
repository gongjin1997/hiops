import * as React from 'react'
import { cn } from '@/lib/utils'

export interface TextareaProps extends React.TextareaHTMLAttributes<HTMLTextAreaElement> {
  /** 随内容自动增高 */
  autoResize?: boolean
  /** 显示字数统计（需要同时设置 maxLength） */
  showCount?: boolean
}

export const Textarea = React.forwardRef<HTMLTextAreaElement, TextareaProps>(
  ({ className, autoResize, showCount, onChange, ...props }, ref) => {
    const inner = React.useRef<HTMLTextAreaElement | null>(null)
    const [count, setCount] = React.useState(
      () => String(props.value ?? props.defaultValue ?? '').length,
    )

    const resize = React.useCallback(() => {
      const el = inner.current
      if (!autoResize || !el) return
      el.style.height = 'auto'
      el.style.height = `${el.scrollHeight + 2}px`
    }, [autoResize])

    React.useEffect(() => {
      resize()
      if (props.value !== undefined) setCount(String(props.value).length)
    }, [props.value, resize])

    return (
      <div className="relative w-full">
        <textarea
          ref={(el) => {
            inner.current = el
            if (typeof ref === 'function') ref(el)
            else if (ref) ref.current = el
          }}
          className={cn(
            'flex min-h-[80px] w-full rounded-md border border-input bg-card px-3 py-2 text-sm transition-colors placeholder:text-muted-foreground hover:border-border-strong focus-visible:border-ring focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-ring/15 disabled:cursor-not-allowed disabled:bg-muted disabled:opacity-70 aria-[invalid=true]:border-destructive',
            autoResize && 'resize-none overflow-hidden',
            showCount && 'pb-6',
            className,
          )}
          onChange={(e) => {
            setCount(e.target.value.length)
            resize()
            onChange?.(e)
          }}
          {...props}
        />
        {showCount && (
          <span className="pointer-events-none absolute bottom-1.5 right-2.5 text-xs tabular-nums text-muted-foreground">
            {count}
            {props.maxLength ? ` / ${props.maxLength}` : ''}
          </span>
        )}
      </div>
    )
  },
)
Textarea.displayName = 'Textarea'
