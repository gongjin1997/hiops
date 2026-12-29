import * as RadioGroupPrimitive from '@radix-ui/react-radio-group'
import * as React from 'react'
import { cn } from '@/lib/utils'

// Radix 延后移动焦点，按键先松开时只会移动焦点。这里一次处理方向键，
// 保留原选项的点击、表单联动和类型转换。
function moveRadio(e: React.KeyboardEvent<HTMLDivElement>) {
  if (e.defaultPrevented || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return
  const { currentTarget: group, target, key } = e
  if (!(target instanceof HTMLButtonElement) || target.closest('[role="radiogroup"]') !== group)
    return
  const horizontal = key === 'ArrowLeft' || key === 'ArrowRight'
  if (!horizontal && key !== 'ArrowUp' && key !== 'ArrowDown') return
  if (!horizontal && group.dataset.orientation === 'horizontal') return
  const buttons = Array.from(
    group.querySelectorAll<HTMLButtonElement>('button[role="radio"]:enabled'),
  )
  const index = buttons.indexOf(target)
  if (index < 0) return
  e.preventDefault()
  e.stopPropagation()
  const forward = horizontal
    ? (key === 'ArrowRight') !== (group.dir === 'rtl')
    : key === 'ArrowDown'
  const next = buttons[(index + (forward ? 1 : -1) + buttons.length) % buttons.length]
  if (next !== target) {
    next.focus()
    next.click()
  }
}

export function RadioGroupRoot(
  props: React.ComponentPropsWithoutRef<typeof RadioGroupPrimitive.Root>,
) {
  return <RadioGroupPrimitive.Root {...props} onKeyDownCapture={moveRadio} />
}

export const RadioGroupItem = React.forwardRef<
  React.ElementRef<typeof RadioGroupPrimitive.Item>,
  React.ComponentPropsWithoutRef<typeof RadioGroupPrimitive.Item>
>(({ className, ...props }, ref) => (
  <RadioGroupPrimitive.Item
    ref={ref}
    className={cn(
      "relative aspect-square size-4 shrink-0 rounded-full border border-control bg-card transition-colors after:absolute after:-inset-2.5 after:content-[''] hover:border-foreground/70 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-card disabled:cursor-not-allowed disabled:opacity-50 disabled:hover:border-control data-[state=checked]:border-check",
      className,
    )}
    {...props}
  >
    <RadioGroupPrimitive.Indicator className="flex items-center justify-center">
      <span className="size-2 rounded-full bg-check" />
    </RadioGroupPrimitive.Indicator>
  </RadioGroupPrimitive.Item>
))
RadioGroupItem.displayName = 'RadioGroupItem'
