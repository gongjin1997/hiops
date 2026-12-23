import * as CheckboxPrimitive from '@radix-ui/react-checkbox'
import { Check, Minus } from 'lucide-react'
import * as React from 'react'
import { cn } from '@/lib/utils'

export const Checkbox = React.forwardRef<
  React.ElementRef<typeof CheckboxPrimitive.Root>,
  React.ComponentPropsWithoutRef<typeof CheckboxPrimitive.Root>
>(({ className, ...props }, ref) => (
  <CheckboxPrimitive.Root
    ref={ref}
    className={cn(
      "peer relative size-4 shrink-0 rounded-[4px] border border-input bg-card transition-colors after:absolute after:-inset-2.5 after:content-[''] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/30 disabled:cursor-not-allowed disabled:opacity-50 data-[state=checked]:border-primary data-[state=indeterminate]:border-primary data-[state=checked]:bg-primary data-[state=indeterminate]:bg-primary data-[state=checked]:text-primary-foreground data-[state=indeterminate]:text-primary-foreground disabled:data-[state=checked]:border-foreground/30 disabled:data-[state=checked]:bg-foreground/30 disabled:data-[state=checked]:opacity-100",
      className,
    )}
    {...props}
  >
    <CheckboxPrimitive.Indicator className="flex items-center justify-center text-current">
      {props.checked === 'indeterminate' ? (
        <Minus className="size-3" strokeWidth={3} />
      ) : (
        <Check className="size-3" strokeWidth={3} />
      )}
    </CheckboxPrimitive.Indicator>
  </CheckboxPrimitive.Root>
))
Checkbox.displayName = 'Checkbox'

/** 带文字的复选框 */
export function CheckboxField({
  label,
  description,
  className,
  id,
  ...props
}: React.ComponentPropsWithoutRef<typeof CheckboxPrimitive.Root> & {
  label: React.ReactNode
  description?: React.ReactNode
}) {
  const autoId = React.useId()
  const cid = id ?? autoId
  return (
    <div className={cn('flex items-start gap-2', className)}>
      <Checkbox id={cid} className="mt-0.5" {...props} />
      <div className="grid gap-0.5">
        <label
          htmlFor={cid}
          className="cursor-pointer text-sm leading-5 peer-disabled:cursor-not-allowed peer-disabled:opacity-70"
        >
          {label}
        </label>
        {description && <p className="text-xs text-muted-foreground">{description}</p>}
      </div>
    </div>
  )
}

export interface CheckboxGroupProps<V extends string = string> {
  value?: V[]
  onChange?: (value: V[]) => void
  options: ReadonlyArray<{ value: V; label: React.ReactNode; disabled?: boolean }>
  className?: string
  disabled?: boolean
  /** 排列方向 */
  orientation?: 'horizontal' | 'vertical'
}

/** 多选框组 */
export function CheckboxGroup<V extends string = string>({
  value = [],
  onChange,
  options,
  className,
  disabled,
  orientation = 'horizontal',
}: CheckboxGroupProps<V>) {
  return (
    <div
      className={cn(
        'flex gap-x-5 gap-y-2',
        orientation === 'vertical' ? 'flex-col' : 'flex-wrap',
        className,
      )}
    >
      {options.map((o) => (
        <CheckboxField
          key={o.value}
          label={o.label}
          disabled={disabled || o.disabled}
          checked={value.includes(o.value)}
          onCheckedChange={(c) =>
            onChange?.(c ? [...value, o.value] : value.filter((x) => x !== o.value))
          }
        />
      ))}
    </div>
  )
}
