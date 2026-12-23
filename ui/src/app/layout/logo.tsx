import { Link } from '@tanstack/react-router'
import { appConfig } from '@/config/app'
import { LogoMark } from '@/components/common/brand'
import { cn } from '@/lib/utils'

export { LogoMark }

export function Logo({ className, tone }: { className?: string; tone?: 'shell' }) {
  return (
    <Link
      to="/"
      className={cn(
        'flex shrink-0 items-center gap-2 rounded-md focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50',
        className,
      )}
    >
      <LogoMark />
      <span className={cn('text-15 font-semibold', tone === 'shell' && 'text-shell-foreground')}>
        {appConfig.title}
      </span>
    </Link>
  )
}
