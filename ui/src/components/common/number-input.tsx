import { Minus, Plus } from 'lucide-react'
import * as React from 'react'
import { inputBase } from '@/components/ui/input'
import { cn } from '@/lib/utils'

export interface NumberInputProps {
  value: number | null | undefined
  onChange: (v: number | null) => void
  min?: number
  max?: number
  step?: number
  /** 小数位，默认按 step 推算 */
  precision?: number
  /** 单位，显示在右侧：核、GB、% */
  unit?: React.ReactNode
  placeholder?: string
  disabled?: boolean
  id?: string
  className?: string
  /** 是否显示加减按钮 */
  stepper?: boolean
  'aria-invalid'?: boolean
  'aria-label'?: string
  onBlur?: () => void
}

function decimals(n: number) {
  const s = String(n)
  return s.includes('.') ? s.split('.')[1]!.length : 0
}

/**
 * 数字输入：加减按钮、上下方向键、长按连续加减、失焦时按范围和精度修正。
 * 空值返回 null，不会变成 0。
 */
export const NumberInput = React.forwardRef<HTMLInputElement, NumberInputProps>(
  (
    {
      value,
      onChange,
      min = -Infinity,
      max = Infinity,
      step = 1,
      precision,
      unit,
      placeholder,
      disabled,
      id,
      className,
      stepper = true,
      onBlur,
      ...aria
    },
    ref,
  ) => {
    const digits = precision ?? decimals(step)
    const [text, setText] = React.useState(value == null ? '' : value.toFixed(digits))
    const focused = React.useRef(false)
    React.useEffect(() => {
      if (!focused.current) setText(value == null ? '' : value.toFixed(digits))
    }, [value, digits])

    const clamp = (n: number) => Math.min(max, Math.max(min, Number(n.toFixed(digits))))
    const commit = (raw: string) => {
      if (raw.trim() === '' || raw === '-') {
        onChange(null)
        setText('')
        return
      }
      const n = Number(raw)
      if (Number.isNaN(n)) {
        setText(value == null ? '' : value.toFixed(digits))
        return
      }
      const c = clamp(n)
      onChange(c)
      setText(c.toFixed(digits))
    }
    // 长按时闭包里的 value 会过期，用 ref 拿最新值
    const latest = React.useRef(value)
    latest.current = value
    const bump = (dir: 1 | -1, mult = 1) => {
      const base = latest.current ?? (Number.isFinite(min) ? min : 0)
      const c = clamp(base + dir * step * mult)
      latest.current = c
      onChange(c)
      setText(c.toFixed(digits))
    }

    // 长按连续加减
    const timer = React.useRef<number | undefined>(undefined)
    const stop = () => window.clearTimeout(timer.current)
    const hold = (dir: 1 | -1) => {
      bump(dir)
      const loop = (delay: number) => {
        timer.current = window.setTimeout(() => {
          bump(dir)
          loop(Math.max(40, delay * 0.8))
        }, delay)
      }
      loop(400)
    }
    React.useEffect(() => stop, [])

    const atMin = value != null && value <= min
    const atMax = value != null && value >= max
    const btn =
      'flex w-9 shrink-0 items-center justify-center text-muted-foreground transition-colors hover:bg-accent hover:text-foreground active:bg-foreground/[0.08] disabled:pointer-events-none disabled:opacity-40'

    return (
      <div
        className={cn(
          inputBase,
          'items-stretch overflow-hidden p-0 focus-within:border-ring focus-within:ring-[3px] focus-within:ring-ring/15',
          disabled && 'cursor-not-allowed bg-muted opacity-70',
          aria['aria-invalid'] && 'border-destructive',
          className,
        )}
      >
        {stepper && (
          <button
            type="button"
            tabIndex={-1}
            aria-label="减少"
            disabled={disabled || atMin}
            className={cn(btn, 'border-r')}
            onPointerDown={() => hold(-1)}
            onPointerUp={stop}
            onPointerLeave={stop}
          >
            <Minus className="size-3.5" />
          </button>
        )}
        <input
          ref={ref}
          id={id}
          inputMode={digits ? 'decimal' : 'numeric'}
          role="spinbutton"
          aria-valuenow={value ?? undefined}
          aria-valuemin={Number.isFinite(min) ? min : undefined}
          aria-valuemax={Number.isFinite(max) ? max : undefined}
          aria-invalid={aria['aria-invalid']}
          aria-label={aria['aria-label']}
          disabled={disabled}
          placeholder={placeholder}
          value={text}
          className={cn(
            'min-w-0 flex-1 bg-transparent px-3 text-sm tabular-nums outline-none placeholder:text-muted-foreground disabled:cursor-not-allowed',
            stepper && 'text-center',
          )}
          onFocus={() => (focused.current = true)}
          onBlur={() => {
            focused.current = false
            commit(text)
            onBlur?.()
          }}
          onChange={(e) => {
            const v = e.target.value
            if (/^-?\d*\.?\d*$/.test(v)) setText(v)
          }}
          onKeyDown={(e) => {
            if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
              e.preventDefault()
              bump(e.key === 'ArrowUp' ? 1 : -1, e.shiftKey ? 10 : 1)
            } else if (e.key === 'Enter') commit(text)
          }}
        />
        {unit && (
          <span className="flex items-center pr-3 text-sm text-muted-foreground">{unit}</span>
        )}
        {stepper && (
          <button
            type="button"
            tabIndex={-1}
            aria-label="增加"
            disabled={disabled || atMax}
            className={cn(btn, 'border-l')}
            onPointerDown={() => hold(1)}
            onPointerUp={stop}
            onPointerLeave={stop}
          >
            <Plus className="size-3.5" />
          </button>
        )}
      </div>
    )
  },
)
NumberInput.displayName = 'NumberInput'
