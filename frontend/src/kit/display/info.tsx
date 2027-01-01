import { ChevronRight } from 'lucide-react'
import * as React from 'react'
import { msg } from '@/i18n'
import { usePhone } from '@/lib/compat/useMedia'
import { EMPTY, formatNumber } from '@/lib/format'
import { Link } from '@/lib/router'
import type { Kind } from '@/lib/kind'
import type { Tone } from '@/lib/status'
import { cn } from '@/lib/utils'
import { KindIcon } from './kind'
import { StatusDot, ToneDot } from './status'
import { Hint } from './text'

/* 对象的信息怎么排：名称和值、概要、统计数字、进度。空值一律写“—”。 */

const val = (v: React.ReactNode) => (v === null || v === undefined || v === '' ? EMPTY : v)

export interface DescItem {
  label: React.ReactNode
  value: React.ReactNode
  /** 跟在值后面的辅助说明，如“仅含本次返回的节点” */
  hint?: React.ReactNode
  /** 占几列：all 占满一行 */
  span?: 1 | 2 | 'all'
  key?: string
}

export interface DescriptionListProps {
  items: (DescItem | false | null | undefined)[]
  /** 固定列数；不写则按宽度 1 到 4 列。手机上一律一列、名称在左 */
  columns?: number
  /** vertical：名称在值上方（默认）；horizontal：名称在左（侧栏的概要）；inline：几个短值排成一行，放不下才折（日志上面） */
  layout?: 'vertical' | 'horizontal' | 'inline'
}

const COLUMNS: Record<number, string> = {
  1: 'grid-cols-1',
  2: 'grid-cols-2',
  3: 'grid-cols-3',
  4: 'grid-cols-4',
}

export function DescriptionList({ items, columns, layout = 'vertical' }: DescriptionListProps) {
  const phone = usePhone()
  const list = items.filter(Boolean) as DescItem[]
  if (layout === 'inline')
    return (
      <dl className="flex flex-wrap items-baseline gap-x-6 gap-y-1.5 text-sm">
        {list.map((it, i) => (
          <div key={it.key ?? i} className="flex min-w-0 items-baseline gap-2">
            <dt className="shrink-0 text-13 text-muted-foreground">{it.label}</dt>
            <dd className="min-w-0 break-words">{val(it.value)}</dd>
          </div>
        ))}
      </dl>
    )
  const beside = phone || layout === 'horizontal'
  const grid = phone
    ? 'grid-cols-1'
    : columns
      ? (COLUMNS[columns] ?? 'grid-cols-4')
      : layout === 'horizontal'
        ? 'grid-cols-1'
        : 'grid-cols-2 lg:grid-cols-3 xl:grid-cols-4'
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <dl className={cn('grid gap-x-6', beside ? 'gap-y-2.5' : 'gap-y-4', grid)}>
        {list.map((it, i) => (
          <div
            key={it.key ?? i}
            className={cn(
              'min-w-0 text-sm',
              beside && 'flex items-baseline gap-3',
              !phone && it.span === 'all' && 'col-span-full',
              !phone && it.span === 2 && columns !== 1 && layout !== 'horizontal' && 'col-span-2',
            )}
          >
            <dt
              className={cn('text-13 text-muted-foreground', beside ? 'w-[92px] shrink-0' : 'mb-1')}
            >
              {it.label}
            </dt>
            <dd className="min-w-0 flex-1 break-words">
              {it.hint ? (
                <span className="flex flex-wrap items-baseline gap-x-2">
                  <span className="min-w-0">{val(it.value)}</span>
                  <Hint>{it.hint}</Hint>
                </span>
              ) : (
                val(it.value)
              )}
            </dd>
          </div>
        ))}
      </dl>
    </div>
  )
}

/** 详情页侧栏顶部的对象摘要：名称、一行状态和类型、几项关键属性。 */
export function ObjectSummary({
  name,
  kind,
  meta,
  facts,
  actions,
}: {
  name: React.ReactNode
  /** 对象种类：标题左边放它的图标 */
  kind?: Kind
  meta?: React.ReactNode
  facts?: { label: React.ReactNode; value: React.ReactNode }[]
  /** 对这个对象的操作，排在最下面 */
  actions?: React.ReactNode
}) {
  return (
    <div className="flex shrink-0 flex-col gap-2 border-b p-4">
      <div className="flex min-w-0 items-start gap-3">
        {kind && <KindIcon kind={kind} tile="lg" />}
        <div className="flex min-w-0 flex-1 flex-col gap-1">
          <h2 className="break-words text-lg font-semibold leading-snug">{name}</h2>
          {meta && <div className="flex flex-wrap items-center gap-2 text-sm">{meta}</div>}
        </div>
      </div>
      {facts && facts.length > 0 && (
        <div className="mt-1">
          <DescriptionList layout="horizontal" items={facts} />
        </div>
      )}
      {actions && <div className="mt-1 flex flex-wrap items-center gap-2">{actions}</div>}
    </div>
  )
}

/** 补充行里变坏和变好的数字；持平是普通的灰字。 */
export function Trend({ delta, children }: { delta: number; children: React.ReactNode }) {
  return (
    <span className={delta > 0 ? 'text-destructive' : delta < 0 ? 'text-success' : undefined}>
      {children}
    </span>
  )
}

export interface Figure {
  label: React.ReactNode
  value: React.ReactNode
  /** 不是零才上色，零是普通的数字 */
  tone?: 'error' | 'warning'
}

/** 一步的汇总：几个数字排成一行，第一个最大，是这一步的结论；其余是它的构成。 */
export function Figures({ items }: { items: (Figure | false | null | undefined)[] }) {
  const list = items.filter(Boolean) as Figure[]
  return (
    <dl className="flex flex-wrap items-end gap-x-9 gap-y-4">
      {list.map((it, i) => (
        <div key={i} className="flex min-w-0 flex-col">
          <dt className="text-13 text-muted-foreground">{it.label}</dt>
          <dd
            className={cn(
              'num-display',
              i === 0 ? 'text-num-sm' : 'text-lg leading-8',
              it.value !== 0 && it.tone === 'error' && 'text-destructive',
              it.value !== 0 && it.tone === 'warning' && 'text-warning',
            )}
          >
            {typeof it.value === 'number' ? formatNumber(it.value) : it.value}
          </dd>
        </div>
      ))}
    </dl>
  )
}

/** 整块是链接时空格也能打开。 */
function spaceOpens(e: React.KeyboardEvent<HTMLAnchorElement>) {
  if (e.key !== ' ' || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return
  e.preventDefault()
  if (!e.repeat) e.currentTarget.click()
}

/** 被省略时悬停看全文（内容可能带颜色，拿不到现成的字符串）。 */
function fullOnHover(e: { currentTarget: HTMLElement }) {
  const el = e.currentTarget
  el.title = el.scrollWidth > el.clientWidth ? (el.textContent ?? '') : ''
}

/** 一项统计：数字、单位、一行补充。to 跳到带筛选条件的列表；onClick 加 pressed 是本页的筛选开关。 */
export function StatTile({
  label,
  value,
  unit,
  sub,
  to,
  onClick,
  pressed,
  kind,
  tone,
}: {
  label: React.ReactNode
  value: React.ReactNode
  unit?: React.ReactNode
  sub?: React.ReactNode
  to?: string
  onClick?: () => void
  pressed?: boolean
  /** 数的是哪种对象：左边放它的图标 */
  kind?: Kind
  /** 数的是哪种状态：名称前面放状态点。数字是 0 时不要给 */
  tone?: Tone
}) {
  const bare = value === msg.common.empty
  // 数字还没有时补充行空着占位，不上下写两个“—”
  const blank = bare && sub === msg.common.empty
  const content = (
    <>
      <span className="flex items-center gap-1 text-13 text-muted-foreground [[data-area]_&]:text-foreground/75">
        {tone && <ToneDot tone={tone} className="mr-1" />}
        <span className="min-w-0 truncate">{label}</span>
        {to && (
          <ChevronRight
            aria-hidden
            className="size-3.5 shrink-0 transition-transform duration-150 group-hover/stat:translate-x-0.5 group-hover/stat:text-foreground"
          />
        )}
      </span>
      <span className="mt-1 flex items-baseline gap-1">
        <span className="num-display text-num-sm [[data-area]_&]:text-num-lg">
          {typeof value === 'number' ? formatNumber(value) : value}
        </span>
        {unit && !bare && <span className="text-13 text-muted-foreground">{unit}</span>}
      </span>
      {sub && (
        <span
          className="mt-0.5 block truncate text-13 text-muted-foreground"
          onMouseEnter={fullOnHover}
        >
          {blank ? '\u00a0' : sub}
        </span>
      )}
    </>
  )
  const framed = kind ? (
    <span className="flex items-start gap-3">
      <KindIcon kind={kind} tile="default" className="mt-0.5" />
      <span className="min-w-0 flex-1">{content}</span>
    </span>
  ) : (
    content
  )
  const cell = 'group/stat block min-w-0 px-5 py-4 text-left max-md:px-4'
  const live =
    'outline-none transition-colors hover:bg-table-hover active:bg-fill focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring'
  if (to)
    return (
      <Link to={to} className={cn(cell, live)} data-stat="" onKeyDown={spaceOpens}>
        {framed}
      </Link>
    )
  if (onClick)
    return (
      <button
        type="button"
        data-stat=""
        aria-pressed={!!pressed}
        className={cn(cell, live, pressed && 'bg-selected hover:bg-selected')}
        onClick={onClick}
      >
        {framed}
      </button>
    )
  return (
    <div className={cell} data-stat="">
      {framed}
    </div>
  )
}

/**
 * 一行统计：几项排在同一个框里，中间用竖线分开，不做成一排独立的卡片。
 * bare：已经在卡片里时用，不画外框，铺到卡片两边，第一项和上下的标题对齐。area：总览用，铺燕麦色、数字大一号，一页最多一行。
 */
export function StatRow({
  bare = false,
  area = false,
  children,
}: {
  bare?: boolean
  area?: boolean
  children: React.ReactNode
}) {
  const n = React.Children.toArray(children).filter(Boolean).length
  return (
    <div
      data-area={area ? '' : undefined}
      className={cn(
        // 用 1px 的间隙露出底色当分隔线：换行以后横线竖线都还在
        'grid shrink-0 gap-px overflow-hidden',
        area
          ? 'rounded-xl bg-selected [&>*]:bg-area [&>a:active]:bg-fill-active [&>a:hover]:bg-selected [&>button:hover]:bg-selected'
          : cn(
              'bg-border [&>*]:bg-card',
              bare
                ? '-mx-5 border-y first:-mt-5 first:border-t-0 max-md:-mx-4 max-md:first:-mt-4'
                : 'rounded-xl border',
            ),
        // 空出来的格子会露出分隔线的底色，所以列数要除得尽；五项排两列时最后一项占一整行
        n <= 3
          ? ['', '', 'grid-cols-2', 'grid-cols-3 max-sm:[&>*]:px-3'][n]
          : n === 5
            ? 'grid-cols-2 lg:grid-cols-5 max-lg:[&>:last-child]:col-span-2'
            : n === 6
              ? 'grid-cols-2 md:grid-cols-3 xl:grid-cols-6'
              : 'grid-cols-2 lg:grid-cols-4',
      )}
    >
      {children}
    </div>
  )
}

/**
 * 阶段条：段数等于阶段数。做完的是墨色，停在哪段失败就是红色，全部成功时是安静的浅绿。
 * 条后面写当前阶段的名称，没有名称时写“2/4”。总宽固定，同一列各行的文字从同一处开始。
 */
export function StageBar({
  total,
  done,
  failed,
  allOk,
  stage,
}: {
  total: number
  done: number
  failed?: boolean
  allOk?: boolean
  stage?: string
}) {
  const steps = Math.max(1, total)
  const current = Math.min(total, failed ? done + 1 : Math.max(1, done + (allOk ? 0 : 1)))
  return (
    <span
      className="inline-flex items-center gap-2 whitespace-nowrap"
      role="img"
      aria-label={msg.common.stageOf(current, total, stage)}
    >
      <span className="flex w-10 shrink-0 gap-0.5" aria-hidden>
        {Array.from({ length: steps }, (_, i) => (
          <span
            key={i}
            className={cn(
              'h-1 flex-1 rounded-full',
              allOk
                ? 'bg-success-quiet'
                : i < done
                  ? 'bg-foreground/55'
                  : i === done && failed
                    ? 'bg-destructive'
                    : 'bg-foreground/10',
            )}
          />
        ))}
      </span>
      <span className={stage ? undefined : 'tabular-nums text-muted-foreground'}>
        {stage ?? `${current}/${total}`}
      </span>
    </span>
  )
}

export interface SegmentPart {
  tone: Tone
  label: string
  count: number
  /** 图例可以点选时用它认是哪一段；不写用 label */
  key?: string
}

// 正常的一段安静，出问题的才有重色：八成都成功时，先看到的是那一小段失败
const seg: Record<Tone, string> = {
  success: 'bg-success-quiet',
  processing: 'bg-info-dot',
  warning: 'bg-warning-dot',
  error: 'bg-destructive',
  neutral: '',
}

/**
 * 用量条：磁盘、配额这类“用了多少”。到 80% 变成警示，到 90% 变成危险；数字写在 children 里，不只靠颜色。
 */
export function UsageBar({
  used,
  total,
  label,
  children,
}: {
  used: number
  total: number
  /** 在说哪一项，如挂载点 */
  label: string
  children?: React.ReactNode
}) {
  const rate = total > 0 ? Math.min(1, Math.max(0, used / total)) : 0
  const percent = Math.round(rate * 100)
  return (
    <div className="min-w-0">
      <div className="mb-1 flex items-baseline justify-between gap-3 text-13">
        <span className="min-w-0 truncate" title={label}>
          {label}
        </span>
        <span className="shrink-0 tabular-nums text-muted-foreground">{children}</span>
      </div>
      <div
        role="meter"
        aria-label={label}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={percent}
        className="h-1.5 overflow-hidden rounded-full bg-foreground/10"
      >
        <span
          data-tone={percent >= 90 ? 'error' : percent >= 80 ? 'warning' : undefined}
          className={cn(
            'block h-full rounded-full',
            percent >= 90 ? seg.error : percent >= 80 ? seg.warning : seg.success,
          )}
          style={{ width: `${percent}%` }}
        />
      </div>
    </div>
  )
}

/**
 * 一批服务或主机的执行情况：按数量分段，等待的留底色，下面是图例。
 * 写了 onSelect 时图例是筛选：点“失败 1”下面的表只看失败的，再点一次看全部。
 */
export function SegmentBar({
  parts,
  total,
  legend = true,
  selected,
  onSelect,
  extra,
}: {
  parts: SegmentPart[]
  total?: number
  legend?: boolean
  /** 和图例同一行，靠右：切换视图、去看检查项这类只管下面这张表的控件 */
  extra?: React.ReactNode
  selected?: string
  onSelect?: (key: string | undefined) => void
}) {
  const sum = total ?? parts.reduce((a, p) => a + p.count, 0)
  const summary = parts.map((p) => `${p.label} ${p.count}`).join(msg.common.listSep)
  return (
    <div className="min-w-0">
      <div
        role="img"
        aria-label={summary}
        className="flex h-1.5 gap-0.5 overflow-hidden rounded-full bg-foreground/10"
      >
        {parts
          .filter((p) => p.tone !== 'neutral' && p.count > 0)
          .map((p) => (
            <span
              key={p.label}
              className={cn('h-full', seg[p.tone])}
              style={{ width: `${sum ? (p.count / sum) * 100 : 0}%` }}
            />
          ))}
      </div>
      {(legend || extra) && (
        <div className="mt-2 flex min-h-8 flex-wrap items-center gap-x-5 gap-y-1.5 text-13">
          {(legend ? parts : []).map((p) => {
            const key = p.key ?? p.label
            const dot = (
              <StatusDot key={key} tone={p.tone}>
                {p.label}
                <b className="ml-1 font-semibold tabular-nums">{p.count}</b>
              </StatusDot>
            )
            if (!onSelect) return dot
            return (
              <button
                key={key}
                type="button"
                aria-pressed={selected === key}
                onClick={() => onSelect(selected === key ? undefined : key)}
                className="-mx-2 -my-1 rounded-md px-2 py-1 transition-colors hover:bg-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring aria-pressed:bg-selected"
              >
                {dot}
              </button>
            )
          })}
          {extra && <div className="ml-auto flex items-center gap-3">{extra}</div>}
        </div>
      )}
    </div>
  )
}
