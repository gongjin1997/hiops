import { cn } from '@/lib/utils'
import { msg } from '@/i18n'

/*
 * 像素只用在两处：左上角的标志和页面加载时的等待动画（其余图标都是线条）。
 * 两者用同一张 8×8 的图：暖橙方块（四角各削一格）里两行“文字”，第二行末尾一个光标块，
 * 意思是“列表 + 正在输入”。8 格网格放大 2、3、4 倍正好是 16、24、32 像素，
 * 浏览器标签图标、侧栏、加载动画都落在整像素上，1 倍屏和 2 倍屏都清楚。
 * 改图时保持 8×8，同时改 public/favicon.svg 和 index.html 里的启动动画。
 */

/** 方块本体：去掉四个角 */
const BODY = 'M1 0h6v1H1zM0 1h8v6H0zM1 7h6v1H1z'
/** 白色的格子，按“打字”的顺序排：第一行四格，第二行两格，最后是光标 */
const CELLS: Array<[number, number]> = [
  [2, 2],
  [3, 2],
  [4, 2],
  [5, 2],
  [2, 5],
  [3, 5],
]
const CURSOR: [number, number] = [5, 5]

/** 标志。scale 是每格几个像素：2 → 16px，3 → 24px（侧栏、登录页），4 → 32px */
export function LogoMark({ scale = 3, className }: { scale?: 2 | 3 | 4 | 6; className?: string }) {
  const size = 8 * scale
  return (
    <svg
      viewBox="0 0 8 8"
      width={size}
      height={size}
      style={{ width: size, height: size }}
      shapeRendering="crispEdges"
      aria-hidden
      className={cn('shrink-0', className)}
    >
      <path d={BODY} className="fill-primary" />
      {[...CELLS, CURSOR].map(([x, y]) => (
        <rect
          key={`${x}-${y}`}
          x={x}
          y={y}
          width={1}
          height={1}
          className="fill-primary-foreground"
        />
      ))}
    </svg>
  )
}

/**
 * 加载动画：标志里的格子一格一格“打”出来，再按同样顺序擦掉，光标一直闪。
 * 按步跳、不缓动，一圈 2.4 秒，看着安静。系统设置了“减少动态效果”时不动，显示完整标志。
 * 和 index.html 里首次打开时的启动动画是同一个，切页面和首次加载看起来一样。
 */
export function PixelLoader({
  label = msg.common.loading,
  scale = 4,
  className,
}: {
  label?: string
  scale?: 3 | 4
  className?: string
}) {
  const size = 8 * scale
  return (
    <svg
      viewBox="0 0 8 8"
      width={size}
      height={size}
      style={{ width: size, height: size }}
      shapeRendering="crispEdges"
      role="img"
      aria-label={label}
      className={cn('shrink-0', className)}
    >
      <path d={BODY} className="fill-primary" />
      {CELLS.map(([x, y], i) => (
        <rect
          key={`${x}-${y}`}
          x={x}
          y={y}
          width={1}
          height={1}
          className="fill-primary-foreground motion-safe:animate-pixel-type"
          style={{ animationDelay: `${i * 120}ms` }}
        />
      ))}
      <rect
        x={CURSOR[0]}
        y={CURSOR[1]}
        width={1}
        height={1}
        className="fill-primary-foreground motion-safe:animate-pixel-blink"
      />
    </svg>
  )
}
