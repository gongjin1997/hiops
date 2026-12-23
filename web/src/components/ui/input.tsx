import { X } from 'lucide-react'
import * as React from 'react'
import { useDisabled } from '@/kit/controls/disabled'
import { cn } from '@/lib/utils'
import { msg } from '@/i18n'

export const inputBase =
  'flex h-9 w-full rounded-md border border-input bg-card px-3 text-sm transition-colors placeholder:text-muted-foreground focus-visible:border-ring focus-visible:outline-none hover:border-border-strong focus-visible:ring-[3px] focus-visible:ring-ring/15 disabled:cursor-not-allowed disabled:bg-muted disabled:opacity-70 aria-[invalid=true]:border-destructive aria-[invalid=true]:focus-visible:ring-destructive/20'

/** 下拉类触发器（选择、级联、树选择、日期等）统一外观 */
export const fieldTrigger =
  'flex h-9 w-full items-center gap-2 rounded-md border border-input bg-card px-3 text-left text-sm transition-[border-color,box-shadow] hover:border-border-strong focus-visible:border-ring focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-ring/15 data-[state=open]:border-ring data-[state=open]:ring-[3px] data-[state=open]:ring-ring/15 disabled:cursor-not-allowed disabled:bg-muted disabled:opacity-70 aria-[invalid=true]:border-destructive'

export const controlSizes = {
  sm: 'h-8 px-2.5 text-13',
  default: '',
  lg: 'h-10',
}

export interface InputProps extends Omit<
  React.InputHTMLAttributes<HTMLInputElement>,
  'size' | 'prefix'
> {
  /** 左侧图标或文字 */
  leading?: React.ReactNode
  /** 右侧图标、单位或按钮 */
  trailing?: React.ReactNode
  /** 外层容器 className（有 leading / trailing 时生效） */
  wrapperClassName?: string
  size?: keyof typeof controlSizes
  /** 有内容时右侧出现清除按钮 */
  clearable?: boolean
  /** 输入法组合结束后按回车 */
  onEnter?: (e: React.KeyboardEvent<HTMLInputElement>) => void
  /** 右侧显示已输入的字数 */
  showCount?: boolean
}

/** 像用户自己删掉一样清空：触发 React 的 onChange，表单和受控组件都能收到。 */
function clearNative(el: HTMLInputElement | null) {
  if (!el) return
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set
  setter?.call(el, '')
  el.dispatchEvent(new Event('input', { bubbles: true }))
  el.focus()
}

export const Input = React.forwardRef<HTMLInputElement, InputProps>((allProps, ref) => {
  const {
    className,
    type = 'text',
    leading,
    trailing,
    wrapperClassName,
    size = 'default',
    clearable,
    onEnter,
    onKeyDown,
    showCount,
    disabled: ownDisabled,
    style,
    ...props
  } = allProps
  const disabled = useDisabled(ownDisabled)
  const inner = React.useRef<HTMLInputElement | null>(null)
  // 表单还没有值时也保持受控，避免“非受控变受控”
  const controlled = 'value' in allProps
  const value = controlled ? (props.value ?? '') : undefined
  const clear = clearable && controlled && value !== '' && !disabled && !props.readOnly
  const count = showCount ? (
    <span className="text-xs tabular-nums">
      {String(value ?? '').length}
      {props.maxLength ? ` / ${props.maxLength}` : ''}
    </span>
  ) : null
  const end = clear || trailing || count
  const input = (
    <input
      {...props}
      {...(controlled ? { value } : {})}
      ref={(el) => {
        inner.current = el
        if (typeof ref === 'function') ref(el)
        else if (ref) ref.current = el
      }}
      type={type}
      disabled={disabled}
      onKeyDown={(e) => {
        onKeyDown?.(e)
        if (e.key === 'Enter' && !e.nativeEvent.isComposing && !e.defaultPrevented) onEnter?.(e)
      }}
      className={cn(
        inputBase,
        controlSizes[size],
        'file:mr-3 file:border-0 file:bg-transparent file:text-sm file:font-medium',
        leading && 'pl-9',
        end && (clear && trailing ? 'pr-16' : showCount ? 'pr-16' : 'pr-9'),
        className,
      )}
      style={leading || end ? undefined : style}
    />
  )
  // 清除按钮随内容出现消失时外层结构不变，否则输入框会重新挂载、丢掉焦点
  if (!leading && !trailing && !clearable && !showCount) return input
  return (
    <div className={cn('relative w-full', wrapperClassName)} style={style}>
      {leading && (
        <span className="pointer-events-none absolute inset-y-0 left-0 flex w-9 items-center justify-center text-muted-foreground [&_svg]:size-4">
          {leading}
        </span>
      )}
      {input}
      {end && (
        <span className="absolute inset-y-0 right-0 flex min-w-9 items-center justify-center gap-0.5 pr-1.5 text-sm text-muted-foreground [&_svg]:size-4">
          {clear && (
            <button
              type="button"
              tabIndex={-1}
              aria-label={msg.common.clear}
              className="flex size-6 items-center justify-center rounded hover:bg-accent hover:text-foreground"
              onMouseDown={(e) => e.preventDefault()}
              onClick={() => clearNative(inner.current)}
            >
              <X className="!size-3.5" />
            </button>
          )}
          {count}
          {trailing}
        </span>
      )}
    </div>
  )
})
Input.displayName = 'Input'
