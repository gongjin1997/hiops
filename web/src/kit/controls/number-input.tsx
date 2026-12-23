import * as React from 'react'
import { inputBase } from '@/components/ui/input'
import { cn } from '@/lib/utils'
import { useDisabled } from './disabled'

export interface NumberInputProps {
  value?: number | string | null
  /** 每次输入成合法数字就回调；清空时是 null */
  onChange?: (v: number | null) => void
  onBlur?: (e: React.FocusEvent<HTMLInputElement>) => void
  min?: number
  max?: number
  step?: number
  precision?: number
  /** 单位，显示在右侧：秒、GB、% */
  unit?: React.ReactNode
  placeholder?: string
  disabled?: boolean
  readOnly?: boolean
  autoFocus?: boolean
  /** 超出范围时是否在失去焦点时改到范围内（默认改）；表单里要让人看到出错提示的写 false */
  clampOnBlur?: boolean
  size?: 'sm' | 'default'
  /** 失去焦点或回车时才回调（默认边输边回调） */
  commitOnBlur?: boolean
  onEnter?: () => void
  id?: string
  className?: string
  style?: React.CSSProperties
  'aria-invalid'?: boolean
  'aria-label'?: string
  'aria-describedby'?: string
  'aria-required'?: boolean
}

const show = (v: number | string | null | undefined, digits?: number) =>
  v === null || v === undefined || v === ''
    ? ''
    : digits !== undefined && typeof v === 'number'
      ? v.toFixed(digits)
      : String(v)

/**
 * 数字输入：不带加减按钮（误点会改掉配置值），上下方向键按步长加减，失去焦点时按范围和精度修正。
 * 空值是 null，不会变成 0。
 */
export const NumberInput = React.forwardRef<HTMLInputElement, NumberInputProps>(
  (
    {
      value,
      onChange,
      onBlur,
      min = -Infinity,
      max = Infinity,
      step = 1,
      precision,
      unit,
      disabled: own,
      commitOnBlur,
      clampOnBlur = true,
      size = 'default',
      onEnter,
      className,
      style,
      ...rest
    },
    ref,
  ) => {
    const disabled = useDisabled(own)
    const [text, setText] = React.useState(() => show(value, precision))
    const typing = React.useRef(false)
    React.useEffect(() => {
      // 正在输入时不改写输入框，除非外面把值换成了别的（例如重置表单）
      if (typing.current && Number(text) === Number(value) && text !== '' && value !== null) return
      setText(show(value, precision))
      // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [value, precision])

    const parse = (raw: string): number | null | undefined => {
      const t = raw.trim()
      if (t === '') return null
      const n = Number(t)
      return Number.isFinite(n) ? n : undefined
    }
    const fix = (n: number) => {
      const clamped = Math.min(max, Math.max(min, n))
      return precision === undefined ? clamped : Number(clamped.toFixed(precision))
    }
    const commit = () => {
      typing.current = false
      const n = parse(text)
      if (n === undefined) {
        setText(show(value, precision))
        return
      }
      const next =
        n === null
          ? null
          : clampOnBlur
            ? fix(n)
            : precision === undefined
              ? n
              : Number(n.toFixed(precision))
      setText(show(next, precision))
      const current =
        value === undefined || value === '' ? null : value === null ? null : Number(value)
      if (next !== current) onChange?.(next)
    }

    return (
      <div className={cn('relative w-full', className)} style={style}>
        <input
          {...rest}
          ref={ref}
          role="spinbutton"
          inputMode={precision === 0 ? 'numeric' : 'decimal'}
          autoComplete="off"
          aria-valuenow={parse(text) ?? undefined}
          aria-valuemin={Number.isFinite(min) ? min : undefined}
          aria-valuemax={Number.isFinite(max) ? max : undefined}
          disabled={disabled}
          value={text}
          className={cn(
            inputBase,
            size === 'sm' && 'h-8 text-13',
            'tabular-nums',
            unit ? 'pr-12' : undefined,
          )}
          onChange={(e) => {
            const v = e.target.value
            if (!/^\s*-?\d*\.?\d*\s*$/.test(v)) return
            typing.current = true
            setText(v)
            if (commitOnBlur) return
            const n = parse(v)
            if (n === null) onChange?.(null)
            else if (n !== undefined && (!clampOnBlur || (n >= min && n <= max)))
              onChange?.(precision === undefined ? n : Number(n.toFixed(precision)))
          }}
          onBlur={(e) => {
            commit()
            onBlur?.(e)
          }}
          onKeyDown={(e) => {
            if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
              if (rest.readOnly) return
              e.preventDefault()
              const base = parse(text) ?? (Number.isFinite(min) ? min : 0)
              const next = fix(base + (e.key === 'ArrowUp' ? step : -step))
              typing.current = false
              setText(show(next, precision))
              onChange?.(next)
            } else if (e.key === 'Enter' && !e.nativeEvent.isComposing) {
              commit()
              onEnter?.()
            }
          }}
        />
        {unit && (
          <span className="pointer-events-none absolute inset-y-0 right-3 flex items-center text-13 text-muted-foreground">
            {unit}
          </span>
        )}
      </div>
    )
  },
)
NumberInput.displayName = 'NumberInput'
