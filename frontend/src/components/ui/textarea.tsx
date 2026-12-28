import * as React from 'react'
import { useDisabled } from '@/kit/controls/disabled'
import { cn } from '@/lib/utils'

export interface TextareaProps extends React.TextareaHTMLAttributes<HTMLTextAreaElement> {
  /** 随内容自动增高；给出最小和最大行数时，超过最大行数在框里滚动 */
  autoResize?: boolean | { minRows?: number; maxRows?: number }
  /** 显示字数统计（需要同时设置 maxLength） */
  showCount?: boolean
}

const LINE = 22

export const Textarea = React.forwardRef<HTMLTextAreaElement, TextareaProps>((allProps, ref) => {
  const {
    className,
    autoResize,
    showCount,
    onChange,
    rows,
    style,
    disabled: ownDisabled,
    ...props
  } = allProps
  const disabled = useDisabled(ownDisabled)
  const inner = React.useRef<HTMLTextAreaElement | null>(null)
  const controlled = 'value' in allProps
  const value = controlled ? (props.value ?? '') : undefined
  const [count, setCount] = React.useState(() => String(value ?? props.defaultValue ?? '').length)
  const range = typeof autoResize === 'object' ? autoResize : {}
  const { minRows, maxRows } = range
  const on = !!autoResize

  const resize = React.useCallback(() => {
    const el = inner.current
    if (!on || !el) return
    el.style.height = 'auto'
    const full = el.scrollHeight + 2
    const max = maxRows ? maxRows * LINE + 18 : Infinity
    el.style.height = `${Math.min(full, max)}px`
    el.style.overflowY = full > max ? 'auto' : 'hidden'
  }, [on, maxRows])

  React.useEffect(() => {
    resize()
    if (controlled) setCount(String(value).length)
  }, [controlled, value, resize])

  return (
    <div className="relative w-full">
      <textarea
        {...props}
        {...(controlled ? { value } : {})}
        rows={rows ?? minRows}
        disabled={disabled}
        ref={(el) => {
          inner.current = el
          if (typeof ref === 'function') ref(el)
          else if (ref) ref.current = el
        }}
        style={style}
        className={cn(
          'flex w-full rounded-md border border-input bg-card px-3 py-2 text-sm transition-colors placeholder:text-muted-foreground hover:border-input-hover focus-visible:border-ring focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-ring/20 disabled:cursor-not-allowed disabled:border-border disabled:bg-fill disabled:text-muted-foreground aria-[invalid=true]:border-destructive aria-[invalid=true]:hover:border-destructive aria-[invalid=true]:focus-visible:ring-destructive/20',
          !rows && !minRows && 'min-h-[80px]',
          on && 'resize-none',
          showCount && 'pb-6',
          className,
        )}
        onChange={(e) => {
          setCount(e.target.value.length)
          resize()
          onChange?.(e)
        }}
      />
      {showCount && (
        <span className="pointer-events-none absolute bottom-1.5 right-2.5 bg-card pl-1 text-xs tabular-nums text-muted-foreground">
          {count}
          {props.maxLength ? ` / ${props.maxLength}` : ''}
        </span>
      )}
    </div>
  )
})
Textarea.displayName = 'Textarea'
