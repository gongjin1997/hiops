import type * as React from 'react'
import { Link } from '@/lib/router'
import { cn } from '@/lib/utils'

/** 正文、提示和分节标题里去别的页面的链接：细下划线，悬停变深。全站只有这一种写法，不用箭头。 */
export function TextLink({ className, ...props }: React.ComponentProps<typeof Link>) {
  return (
    <Link
      {...props}
      className={cn(
        'rounded-sm underline decoration-foreground/30 underline-offset-4 hover:decoration-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring',
        className,
      )}
    />
  )
}
