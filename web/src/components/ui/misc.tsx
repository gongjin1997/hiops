import * as AvatarPrimitive from '@radix-ui/react-avatar'
import * as ProgressPrimitive from '@radix-ui/react-progress'
import * as SeparatorPrimitive from '@radix-ui/react-separator'
import { Loader2 } from 'lucide-react'
import * as React from 'react'
import type { Tone } from '@/lib/dict'
import { cn, initials } from '@/lib/utils'

/* ---------- Skeleton 骨架屏 ---------- */
export function Skeleton({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) {
  return <div className={cn('animate-pulse rounded-md bg-muted', className)} {...props} />
}

/* ---------- Separator 分隔线 ---------- */
export const Separator = React.forwardRef<
  React.ElementRef<typeof SeparatorPrimitive.Root>,
  React.ComponentPropsWithoutRef<typeof SeparatorPrimitive.Root>
>(({ className, orientation = 'horizontal', decorative = true, ...props }, ref) => (
  <SeparatorPrimitive.Root
    ref={ref}
    decorative={decorative}
    orientation={orientation}
    className={cn(
      'shrink-0 bg-border',
      orientation === 'horizontal' ? 'h-px w-full' : 'h-full w-px',
      className,
    )}
    {...props}
  />
))
Separator.displayName = 'Separator'

/* ---------- Avatar 头像 ---------- */
const avatarSizes = {
  xs: 'size-6 text-3xs',
  sm: 'size-7 text-2xs',
  default: 'size-8 text-xs',
  lg: 'size-10 text-sm',
  xl: 'size-14 text-lg',
}
const avatarColors = [
  'bg-[hsl(var(--avatar-1))] text-[hsl(var(--avatar-1-fg))]',
  'bg-[hsl(var(--avatar-2))] text-[hsl(var(--avatar-2-fg))]',
  'bg-[hsl(var(--avatar-3))] text-[hsl(var(--avatar-3-fg))]',
  'bg-[hsl(var(--avatar-4))] text-[hsl(var(--avatar-4-fg))]',
  'bg-[hsl(var(--avatar-5))] text-[hsl(var(--avatar-5-fg))]',
]

export function Avatar({
  src,
  name,
  size = 'default',
  className,
}: {
  src?: string | null
  name?: string | null
  size?: keyof typeof avatarSizes
  className?: string
}) {
  const color =
    avatarColors[
      Array.from(name ?? '').reduce((a, c) => a + c.charCodeAt(0), 0) % avatarColors.length
    ]
  return (
    <AvatarPrimitive.Root
      className={cn(
        'relative flex shrink-0 overflow-hidden rounded-full',
        avatarSizes[size],
        className,
      )}
    >
      {src && (
        <AvatarPrimitive.Image
          src={src}
          alt={name ?? ''}
          className="aspect-square size-full object-cover"
        />
      )}
      <AvatarPrimitive.Fallback
        className={cn('flex size-full items-center justify-center font-medium', color)}
      >
        {/* 中文名一律只显示第一个字（姓），各处大小的头像同一个人看起来一样；英文名取首字母 */}
        {/^[\u4e00-\u9fa5]/.test(name?.trim() ?? '') ? name!.trim()[0] : initials(name)}
      </AvatarPrimitive.Fallback>
    </AvatarPrimitive.Root>
  )
}

/* ---------- Progress 进度条 ---------- */
const progressTone: Record<Tone, string> = {
  neutral: 'bg-foreground/35',
  primary: 'bg-primary',
  success: 'bg-success',
  warning: 'bg-warning',
  danger: 'bg-destructive',
  info: 'bg-info',
}
export function Progress({
  value,
  max = 100,
  tone = 'neutral',
  className,
  size = 'default',
}: {
  value: number
  max?: number
  tone?: Tone
  className?: string
  size?: 'sm' | 'default'
}) {
  const pct = Math.max(0, Math.min(100, (value / max) * 100))
  return (
    <ProgressPrimitive.Root
      value={value}
      max={max}
      className={cn(
        'relative w-full overflow-hidden rounded-full bg-muted',
        size === 'sm' ? 'h-1' : 'h-1.5',
        className,
      )}
    >
      <ProgressPrimitive.Indicator
        className={cn('h-full rounded-full transition-all', progressTone[tone])}
        style={{ width: `${pct}%` }}
      />
    </ProgressPrimitive.Root>
  )
}

/* ---------- Spinner 加载 ---------- */
export function Spinner({ className, label }: { className?: string; label?: React.ReactNode }) {
  return (
    <span className="inline-flex items-center gap-2 text-sm text-muted-foreground">
      <Loader2 className={cn('size-4 animate-spin', className)} />
      {label}
    </span>
  )
}

/* ---------- Kbd 快捷键 ---------- */
export function Kbd({ className, ...props }: React.HTMLAttributes<HTMLElement>) {
  return (
    <kbd
      className={cn(
        'inline-flex h-5 min-w-5 items-center justify-center rounded border bg-muted px-1 font-sans text-2xs font-medium text-muted-foreground',
        className,
      )}
      {...props}
    />
  )
}
