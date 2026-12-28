import { type Kind, kindOf, type Topic, topicOf } from '@/lib/kind'
import type { Tone } from '@/lib/status'
import { Link } from '@/lib/router'
import { cn } from '@/lib/utils'
import { hueSoft, hueText } from './hue'
import { ToneDot } from './status'

/*
 * 对象种类怎么显示。图标和颜色来自种类字典（lib/kind）。
 * 颜色帮人在一堆对象里认出种类，不表达好坏；旁边一定有名称，不只靠颜色。
 */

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
        hue ? hueSoft[hue] : 'bg-fill text-muted-foreground',
        className,
      )}
    >
      <Icon />
    </span>
  )
}

/** 表单分节、选项卡片的图标色块，颜色和图标取自主题字典。旁边一定有文字。 */
export function TopicIcon({ topic }: { topic: Topic }) {
  const { icon: Icon, hue } = topicOf(topic)
  return (
    <span
      aria-hidden
      data-topic={topic}
      className={cn(
        'inline-flex size-6 shrink-0 items-center justify-center rounded-md [&_svg]:size-3.5',
        hueSoft[hue],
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
        'rounded-sm underline-offset-4 outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring',
      )}
    >
      {body}
    </Link>
  )
}

/** 种类标签：图标加名称，不写文字时用字典里的名称。tone 在后面加一个状态点（在线、离线）。 */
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
        hue ? hueSoft[hue] : 'bg-tag text-foreground/85',
      )}
    >
      <Icon aria-hidden />
      <span className="truncate">{children ?? label}</span>
      {tone && <ToneDot tone={tone} className="ml-0.5 size-1.5" />}
    </span>
  )
}
