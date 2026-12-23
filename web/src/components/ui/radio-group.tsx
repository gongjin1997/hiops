import * as RadioGroupPrimitive from '@radix-ui/react-radio-group'
import * as React from 'react'
import { cn } from '@/lib/utils'

export const RadioGroupRoot = React.forwardRef<
  React.ElementRef<typeof RadioGroupPrimitive.Root>,
  React.ComponentPropsWithoutRef<typeof RadioGroupPrimitive.Root>
>(({ className, ...props }, ref) => (
  <RadioGroupPrimitive.Root className={cn('grid gap-2', className)} {...props} ref={ref} />
))
RadioGroupRoot.displayName = 'RadioGroupRoot'

export const RadioGroupItem = React.forwardRef<
  React.ElementRef<typeof RadioGroupPrimitive.Item>,
  React.ComponentPropsWithoutRef<typeof RadioGroupPrimitive.Item>
>(({ className, ...props }, ref) => (
  <RadioGroupPrimitive.Item
    ref={ref}
    className={cn(
      "relative aspect-square size-4 shrink-0 rounded-full border border-input bg-card transition-colors after:absolute after:-inset-2.5 after:content-[''] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/30 disabled:cursor-not-allowed disabled:opacity-50 data-[state=checked]:border-primary",
      className,
    )}
    {...props}
  >
    <RadioGroupPrimitive.Indicator className="flex items-center justify-center">
      <span className="size-2 rounded-full bg-primary" />
    </RadioGroupPrimitive.Indicator>
  </RadioGroupPrimitive.Item>
))
RadioGroupItem.displayName = 'RadioGroupItem'

export interface RadioGroupProps<V extends string = string> {
  value?: V
  onChange?: (v: V) => void
  options: ReadonlyArray<{
    value: V
    label: React.ReactNode
    description?: React.ReactNode
    disabled?: boolean
  }>
  orientation?: 'horizontal' | 'vertical'
  /** card：每个选项是一张可点击的卡片 */
  variant?: 'default' | 'card'
  className?: string
  disabled?: boolean
}

/** 单选组 */
export function RadioGroup<V extends string = string>({
  value,
  onChange,
  options,
  orientation = 'horizontal',
  variant = 'default',
  className,
  disabled,
}: RadioGroupProps<V>) {
  const base = React.useId()
  return (
    <RadioGroupRoot
      value={value}
      onValueChange={(v) => onChange?.(v as V)}
      disabled={disabled}
      className={cn(
        variant === 'card'
          ? 'grid gap-2 sm:grid-cols-[repeat(auto-fit,minmax(180px,1fr))]'
          : cn('flex gap-x-5 gap-y-2', orientation === 'vertical' ? 'flex-col' : 'flex-wrap'),
        className,
      )}
    >
      {options.map((o) => {
        const id = `${base}-${o.value}`
        return variant === 'card' ? (
          <label
            key={o.value}
            htmlFor={id}
            className={cn(
              'flex cursor-pointer items-start gap-2.5 rounded-lg border bg-card p-3 transition-colors hover:bg-accent/50',
              value === o.value && 'border-primary bg-primary-soft/60 hover:bg-primary-soft/60',
              (disabled || o.disabled) && 'cursor-not-allowed opacity-60',
            )}
          >
            <RadioGroupItem id={id} value={o.value} disabled={o.disabled} className="mt-0.5" />
            <span className="grid gap-0.5">
              <span className="text-sm font-medium">{o.label}</span>
              {o.description && (
                <span className="text-xs text-muted-foreground">{o.description}</span>
              )}
            </span>
          </label>
        ) : (
          <div key={o.value} className="flex items-center gap-2">
            <RadioGroupItem id={id} value={o.value} disabled={o.disabled} />
            <label htmlFor={id} className="cursor-pointer text-sm">
              {o.label}
            </label>
          </div>
        )
      })}
    </RadioGroupRoot>
  )
}
