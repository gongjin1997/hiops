import * as TabsPrimitive from '@radix-ui/react-tabs'
import * as React from 'react'
import { cn } from '@/lib/utils'

/**
 * 标签页，两种样式：
 * - line（默认）：下划线样式，用于页面内大分区
 * - pill：胶囊样式，用于卡片内的小切换
 */
type Variant = 'line' | 'pill'
const VariantContext = React.createContext<Variant>('line')

export const Tabs = React.forwardRef<
  React.ElementRef<typeof TabsPrimitive.Root>,
  React.ComponentPropsWithoutRef<typeof TabsPrimitive.Root> & { variant?: Variant }
>(({ variant = 'line', ...props }, ref) => (
  <VariantContext.Provider value={variant}>
    <TabsPrimitive.Root ref={ref} {...props} />
  </VariantContext.Provider>
))
Tabs.displayName = 'Tabs'

export const TabsList = React.forwardRef<
  React.ElementRef<typeof TabsPrimitive.List>,
  React.ComponentPropsWithoutRef<typeof TabsPrimitive.List>
>(({ className, ...props }, ref) => {
  const variant = React.useContext(VariantContext)
  return (
    <TabsPrimitive.List
      ref={ref}
      className={cn(
        'scrollbar-none flex items-center overflow-x-auto',
        variant === 'line' ? 'gap-5 border-b' : 'inline-flex h-9 gap-1 rounded-lg bg-muted p-1',
        className,
      )}
      {...props}
    />
  )
})
TabsList.displayName = 'TabsList'

export const TabsTrigger = React.forwardRef<
  React.ElementRef<typeof TabsPrimitive.Trigger>,
  React.ComponentPropsWithoutRef<typeof TabsPrimitive.Trigger>
>(({ className, ...props }, ref) => {
  const variant = React.useContext(VariantContext)
  return (
    <TabsPrimitive.Trigger
      ref={ref}
      className={cn(
        'inline-flex shrink-0 items-center justify-center gap-1.5 whitespace-nowrap text-sm font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring/30 disabled:pointer-events-none disabled:opacity-50 [&_svg]:size-4',
        variant === 'line'
          ? '-mb-px border-b-2 border-transparent pb-2.5 pt-1 text-muted-foreground hover:text-foreground data-[state=active]:border-foreground data-[state=active]:text-foreground'
          : 'h-7 rounded-md px-3 text-muted-foreground hover:text-foreground data-[state=active]:bg-card data-[state=active]:text-foreground data-[state=active]:shadow-xs',
        className,
      )}
      {...props}
    />
  )
})
TabsTrigger.displayName = 'TabsTrigger'

export const TabsContent = React.forwardRef<
  React.ElementRef<typeof TabsPrimitive.Content>,
  React.ComponentPropsWithoutRef<typeof TabsPrimitive.Content>
>(({ className, ...props }, ref) => (
  <TabsPrimitive.Content
    ref={ref}
    className={cn('mt-4 focus-visible:outline-none data-[state=inactive]:hidden', className)}
    {...props}
  />
))
TabsContent.displayName = 'TabsContent'
