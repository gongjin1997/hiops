import { cn } from '@/lib/utils'

/** 标志：等轴测立方体，三面三档陶土色。深浅色背景上都用同一组颜色。改图时同时改 public/favicon.svg 和 index.html */
export function LogoMark({ size = 24, className }: { size?: number; className?: string }) {
  return (
    <svg
      viewBox="0 0 24 24"
      width={size}
      height={size}
      aria-hidden
      className={cn('shrink-0', className)}
    >
      <path
        className="fill-[hsl(var(--brand-top))]"
        d="M11.22 1.3Q12 0.85 12.78 1.3L19.95 5.44Q20.73 5.89 19.95 6.34L12.78 10.48Q12 10.93 11.22 10.48L4.05 6.34Q3.27 5.89 4.05 5.44Z"
      />
      <path
        className="fill-[hsl(var(--brand-left))]"
        d="M2.82 8.67Q2.82 7.77 3.6 8.22L10.77 12.36Q11.55 12.81 11.55 13.71L11.55 21.99Q11.55 22.89 10.77 22.44L3.6 18.3Q2.82 17.85 2.82 16.95Z"
      />
      <path
        className="fill-[hsl(var(--brand-right))]"
        d="M12.45 13.71Q12.45 12.81 13.23 12.36L20.4 8.22Q21.18 7.77 21.18 8.67L21.18 16.95Q21.18 17.85 20.4 18.3L13.23 22.44Q12.45 22.89 12.45 21.99Z"
      />
    </svg>
  )
}
