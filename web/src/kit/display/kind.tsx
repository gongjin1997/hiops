import { type Hue, type Kind, kindOf } from '@/lib/kind'
import type { Tone } from '@/lib/status'
import { Link } from '@/lib/router'
import { cn } from '@/lib/utils'
import { ToneDot } from './status'

/*
 * 对象种类怎么显示。图标和颜色来自种类字典（lib/kind）。
 * 颜色帮人在一堆对象里认出种类，不表达好坏；旁边一定有名称，不只靠颜色。
 */

export const hueSoft: Record<Hue, string> = {
  blue: 'bg-hue-blue-soft text-hue-blue',
  ochre: 'bg-hue-ochre-soft text-hue-ochre',
  plum: 'bg-hue-plum-soft text-hue-plum',
  teal: 'bg-hue-teal-soft text-hue-teal',
  violet: 'bg-hue-violet-soft text-hue-violet',
  olive: 'bg-hue-olive-soft text-hue-olive',
  indigo: 'bg-hue-indigo-soft text-hue-indigo',
  rose: 'bg-hue-rose-soft text-hue-rose',
}
const hueText: Record<Hue, string> = {
  blue: 'text-hue-blue',
  ochre: 'text-hue-ochre',
  plum: 'text-hue-plum',
  teal: 'text-hue-teal',
  violet: 'text-hue-violet',
  olive: 'text-hue-olive',
  indigo: 'text-hue-indigo',
  rose: 'text-hue-rose',
}

/**
 * 种类图标。plain：只有图标，跟在树、列表的名称前面；tile：带浅底的方块，放在对象标题旁、统计和卡片头。
 */
export function KindIcon({
  kind,
  tile,
  className,
}: {
  kind: Kind
  tile?: 'sm' | 'default' | 'lg'
  className?: string
}) {
  const { icon: Icon, hue } = kindOf(kind)
  if (!tile)
    return (
      <Icon
        aria-hidden
        data-kind={kind}
        className={cn('size-4 shrink-0', hue ? hueText[hue] : 'text-muted-foreground', className)}
      />
    )
  return (
    <span
      aria-hidden
      data-kind={kind}
      className={cn(
        'inline-flex shrink-0 items-center justify-center',
        tile === 'sm' && 'size-6 rounded-sm [&_svg]:size-3.5',
        tile === 'default' && 'size-8 rounded-md [&_svg]:size-4',
        tile === 'lg' && 'size-10 rounded-lg [&_svg]:size-5',
        hue ? hueSoft[hue] : 'bg-muted text-muted-foreground',
        className,
      )}
    >
      <Icon />
    </span>
  )
}

/**
 * 图标加对象名称，用在表格的格子、属性列表这些一行一个对象的地方；太长就省略，悬停看全名。
 * 有详情页的对象写 to。种类从上下文看不出来时写 label，读屏会先念它。
 */
export function KindName({
  kind,
  children,
  to,
  strong,
  title,
  label,
}: {
  kind: Kind
  children: React.ReactNode
  to?: string
  strong?: boolean
  title?: string
  label?: string
}) {
  const body = (
    <>
      <KindIcon kind={kind} />
      {label && <span className="sr-only">{label}</span>}
      <span className={cn('min-w-0 truncate', strong && 'font-semibold')}>{children}</span>
    </>
  )
  const tip = title ?? (typeof children === 'string' ? children : undefined)
  const look = 'inline-flex min-w-0 max-w-full items-center gap-1.5 align-middle'
  if (to === undefined)
    return (
      <span className={look} title={tip}>
        {body}
      </span>
    )
  return (
    <Link
      to={to}
      title={tip}
      className={cn(
        look,
        'rounded-sm underline-offset-4 outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring/50',
      )}
    >
      {body}
    </Link>
  )
}

/** 种类标签：图标加名称，不写文字时用字典里的名称。tone 在名称后面加一个状态点（通道在线、离线）。 */
export function KindTag({
  kind,
  children,
  tone,
  title,
}: {
  kind: Kind
  children?: React.ReactNode
  tone?: Tone
  title?: string
}) {
  const { icon: Icon, hue, label } = kindOf(kind)
  return (
    <span
      data-tag=""
      data-kind={kind}
      title={title}
      className={cn(
        'inline-flex h-[22px] max-w-full items-center gap-1 whitespace-nowrap rounded px-1.5 align-middle text-xs [&_svg]:size-3 [&_svg]:shrink-0',
        hue ? hueSoft[hue] : 'bg-secondary text-foreground/80',
      )}
    >
      <Icon aria-hidden />
      <span className="truncate">{children ?? label}</span>
      {tone && <ToneDot tone={tone} className="ml-0.5 size-1.5" />}
    </span>
  )
}
