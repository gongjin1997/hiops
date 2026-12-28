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
      "peer relative size-4 shrink-0 rounded-[4px] border border-control bg-card transition-colors after:absolute after:-inset-2.5 after:content-[''] hover:border-foreground/70 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-card disabled:cursor-not-allowed disabled:opacity-50 disabled:hover:border-control aria-[invalid=true]:border-destructive data-[state=checked]:border-check data-[state=indeterminate]:border-check data-[state=checked]:bg-check data-[state=indeterminate]:bg-check data-[state=checked]:text-check-foreground data-[state=indeterminate]:text-check-foreground disabled:data-[state=checked]:border-foreground/30 disabled:data-[state=checked]:bg-foreground/30 disabled:data-[state=checked]:opacity-100",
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
