// 标志（DESIGN.md 3.2）：等轴测立方体，三面三档陶土色；外轮廓是尖顶六边形，与蜂窝图同一个几何。
import { cssVar } from '@/lib/palette'

export function Logo({ size = 24, title }: { size?: number; title?: string }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      role={title ? 'img' : undefined}
      aria-hidden={title ? undefined : true}
      aria-label={title}
    >
      <path
        fill={cssVar('brand-light')}
        d="M11.22 1.3Q12 0.85 12.78 1.3L19.95 5.44Q20.73 5.89 19.95 6.34L12.78 10.48Q12 10.93 11.22 10.48L4.05 6.34Q3.27 5.89 4.05 5.44Z"
      />
      <path
        fill={cssVar('brand')}
        d="M2.82 8.67Q2.82 7.77 3.6 8.22L10.77 12.36Q11.55 12.81 11.55 13.71L11.55 21.99Q11.55 22.89 10.77 22.44L3.6 18.3Q2.82 17.85 2.82 16.95Z"
      />
      <path
        fill={cssVar('brand-dark')}
        d="M12.45 13.71Q12.45 12.81 13.23 12.36L20.4 8.22Q21.18 7.77 21.18 8.67L21.18 16.95Q21.18 17.85 20.4 18.3L13.23 22.44Q12.45 22.89 12.45 21.99Z"
      />
    </svg>
  )
}
