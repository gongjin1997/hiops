import * as RadioPrimitive from '@radix-ui/react-radio-group'
import * as React from 'react'
import { cn } from '@/lib/utils'
import { useDisabled } from '../controls/disabled'

export interface OptionCard {
  value: string
  title: React.ReactNode
  description?: React.ReactNode
  disabled?: boolean
}

/** 选项卡片：2 到 6 个需要一句解释、决定后面流程的互斥选项。方向键切换。 */
export function OptionCards({
  options,
  value,
  onChange,
  columns = 3,
  label,
}: {
  options: OptionCard[]
  value?: string
  onChange?: (v: string) => void
  columns?: 1 | 2 | 3
  label: string
}) {
  const disabled = useDisabled(undefined)
  const base = React.useId()
  return (
    <RadioPrimitive.Root
      value={value ?? ''}
      onValueChange={onChange}
      aria-label={label}
      disabled={disabled}
      className={cn(
        'grid gap-3',
        columns === 2 && 'sm:grid-cols-2',
        columns === 3 && 'sm:grid-cols-2 lg:grid-cols-3',
      )}
    >
      {options.map((o) => (
        <RadioPrimitive.Item
          key={o.value}
          value={o.value}
          disabled={o.disabled}
          aria-labelledby={`${base}-${o.value}-t`}
          aria-describedby={o.description ? `${base}-${o.value}-d` : undefined}
          className="group/card flex items-start gap-2.5 rounded-lg border bg-card p-3.5 text-left outline-none transition-colors hover:border-border-strong focus-visible:ring-2 focus-visible:ring-ring/50 disabled:cursor-not-allowed disabled:opacity-55 data-[state=checked]:border-primary data-[state=checked]:bg-primary-soft"
        >
          <span
            aria-hidden
            className="mt-[3px] flex size-4 shrink-0 items-center justify-center rounded-full border border-input bg-card group-data-[state=checked]/card:border-primary"
          >
            <RadioPrimitive.Indicator className="size-2 rounded-full bg-primary" />
          </span>
          <span className="min-w-0">
            <span id={`${base}-${o.value}-t`} className="block text-sm font-medium">
              {o.title}
            </span>
            {o.description && (
              <span
                id={`${base}-${o.value}-d`}
                className="mt-0.5 block text-13 text-muted-foreground"
              >
                {o.description}
              </span>
            )}
          </span>
        </RadioPrimitive.Item>
      ))}
    </RadioPrimitive.Root>
  )
}
