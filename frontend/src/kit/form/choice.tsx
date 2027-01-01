import * as RadioPrimitive from '@radix-ui/react-radio-group'
import * as React from 'react'
import { RadioGroupRoot } from '@/components/ui/radio-group'
import { cn } from '@/lib/utils'
import type { Topic } from '@/lib/kind'
import { useDisabled } from '../controls/disabled'
import { TopicIcon } from '../display/kind'

export interface OptionCard {
  value: string
  title: React.ReactNode
  description?: React.ReactNode
  disabled?: boolean
  /** 选项的图标和颜色，取自主题字典；几个选项要么都写，要么都不写 */
  topic?: Topic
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
    <RadioGroupRoot
      value={value ?? ''}
      onValueChange={onChange}
      aria-label={label}
      disabled={disabled}
      className={cn(
        'grid gap-3',
        columns === 2 && 'sm:grid-cols-2',
        columns === 3 && 'sm:grid-cols-2 lg:grid-cols-6',
      )}
    >
      {options.map((o, i) => (
        <RadioPrimitive.Item
          key={o.value}
          value={o.value}
          disabled={o.disabled}
          aria-labelledby={`${base}-${o.value}-t`}
          aria-describedby={o.description ? `${base}-${o.value}-d` : undefined}
          className={cn(
            'group/card flex items-start gap-2.5 rounded-lg border bg-card p-3.5 text-left outline-none transition-colors hover:border-input-hover hover:bg-table-hover focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:text-disabled-foreground disabled:hover:border-border disabled:hover:bg-card data-[state=checked]:border-check data-[state=checked]:bg-selected/60 data-[state=checked]:shadow-[inset_0_0_0_1px_hsl(var(--check))]',
            // 排不满一行时最后几张放宽，右边不留缺口
            columns > 1 && options.length % 2 === 1 && 'sm:last:col-span-2',
            columns === 3 &&
              (i < options.length - ({ 1: 4, 2: 2 }[options.length % 3] ?? 0)
                ? 'lg:!col-span-2'
                : 'lg:!col-span-3'),
          )}
        >
          <span
            aria-hidden
            className="mt-[3px] flex size-4 shrink-0 items-center justify-center rounded-full border border-control bg-card group-data-[state=checked]/card:border-check"
          >
            <RadioPrimitive.Indicator className="size-2 rounded-full bg-check" />
          </span>
          <span className="min-w-0 flex-1">
            <span id={`${base}-${o.value}-t`} className="block text-sm font-medium">
              {o.title}
            </span>
            {o.description && (
              <span
                id={`${base}-${o.value}-d`}
                className="mt-0.5 block text-13 text-muted-foreground group-disabled/card:text-disabled-foreground"
              >
                {o.description}
              </span>
            )}
          </span>
          {o.topic && <TopicIcon topic={o.topic} />}
        </RadioPrimitive.Item>
      ))}
    </RadioGroupRoot>
  )
}
