import * as SwitchPrimitive from '@radix-ui/react-switch'
import * as React from 'react'
import { cn } from '@/lib/utils'

export const Switch = React.forwardRef<
  React.ElementRef<typeof SwitchPrimitive.Root>,
  React.ComponentPropsWithoutRef<typeof SwitchPrimitive.Root> & { size?: 'default' | 'sm' }
>(({ className, size = 'default', ...props }, ref) => (
  <SwitchPrimitive.Root
    ref={ref}
    className={cn(
      "peer relative inline-flex shrink-0 cursor-pointer items-center rounded-full border-2 border-transparent transition-colors after:absolute after:-inset-x-1 after:-inset-y-2.5 after:content-[''] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-card disabled:cursor-not-allowed disabled:opacity-50 data-[state=checked]:bg-check data-[state=unchecked]:bg-control hover:data-[state=unchecked]:bg-foreground/60 disabled:hover:data-[state=unchecked]:bg-control",
      size === 'sm' ? 'h-4 w-7' : 'h-5 w-9',
      className,
    )}
    {...props}
  >
    <SwitchPrimitive.Thumb
      className={cn(
        // 打开时底是墨色（深色下是象牙色），滑块取反色才看得出
        'pointer-events-none block rounded-full bg-white shadow-sm ring-0 transition-transform duration-200 [transition-timing-function:cubic-bezier(0.22,1,0.36,1)] data-[state=checked]:bg-check-foreground data-[state=unchecked]:translate-x-0',
        size === 'sm'
          ? 'size-3 data-[state=checked]:translate-x-3'
          : 'size-4 data-[state=checked]:translate-x-4',
      )}
    />
  </SwitchPrimitive.Root>
))
Switch.displayName = 'Switch'
