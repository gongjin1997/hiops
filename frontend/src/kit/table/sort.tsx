import { ArrowDown, ArrowUp, ArrowUpDown } from 'lucide-react'
import { msg } from '@/i18n'
import { cn } from '@/lib/utils'
import { IconButton } from '../display/icon-button'
import { ActionMenu } from '../overlay/menu'
import { columnLabel, type Column } from './columns'

/*
 * 表头排序。排序写成“字段”（从小到大）或“-字段”（从大到小），地址和接口用同一种写法。
 * 列上写的是第一次点时的顺序：时间、耗时、数量先看大的，名称先看小的；再点反过来，第三次回到默认顺序。
 */

export interface TableSort {
  /** 当前的顺序，空的就是默认顺序 */
  value: string | undefined
  onChange: (value: string | undefined) => void
  /** 默认按哪一列：表头上照样标出来 */
  initial?: string
}

const flip = (order: string) => (order.startsWith('-') ? order.slice(1) : '-' + order)

/** 点一下这一列以后的顺序。 */
export function nextSort(first: string, { value, initial }: Omit<TableSort, 'onChange'>) {
  const now = value || initial
  if (now === first) return flip(first) === initial ? undefined : flip(first)
  if (now === flip(first) && initial !== flip(first)) return undefined
  return first === initial ? undefined : first
}

const direction = (first: string, { value, initial }: Omit<TableSort, 'onChange'>) => {
  const now = value || initial
  if (now !== first && now !== flip(first)) return undefined
  return now.startsWith('-') ? 'descending' : 'ascending'
}

export const ariaSort = (first: string | undefined, sort: TableSort | undefined) =>
  first && sort ? direction(first, sort) : undefined

/** 表头里的排序按钮。没有按它排时只有一个浅色的图标，告诉人这一列能点。 */
export function SortHeader<T>({
  column,
  first,
  sort,
}: {
  column: Column<T>
  first: string
  sort: TableSort
}) {
  const dir = direction(first, sort)
  const Icon = dir === 'ascending' ? ArrowUp : dir === 'descending' ? ArrowDown : ArrowUpDown
  return (
    <button
      type="button"
      title={msg.common.sortBy(columnLabel(column))}
      onClick={() => sort.onChange(nextSort(first, sort))}
      className={cn(
        'group/sort -mx-1 inline-flex max-w-[calc(100%+8px)] items-center gap-1 rounded px-1 align-middle outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring',
        dir && 'text-foreground',
        // 右对齐的列图标放左边，标题和下面的数字对齐
        column.align === 'right' && 'flex-row-reverse',
      )}
    >
      <span className="truncate">{column.title}</span>
      <Icon
        aria-hidden
        className={cn('size-3.5 shrink-0', !dir && 'opacity-50 group-hover/sort:opacity-100')}
      />
    </button>
  )
}

/** 手机上没有表头，排序收在一个按钮里。 */
export function SortMenu<T>({ columns, sort }: { columns: Column<T>[]; sort: TableSort }) {
  const now = sort.value || sort.initial
  const pick = (order: string) => () => sort.onChange(order === sort.initial ? undefined : order)
  const orders = columns.flatMap((c) =>
    c.sort ? [c.sort, flip(c.sort)].map((order) => ({ order, title: columnLabel(c) })) : [],
  )
  return (
    <ActionMenu
      label={msg.common.sort}
      items={orders.map(({ order, title }) => ({
        key: order,
        label: (
          <span className={cn(order === now && 'font-medium')}>
            {order.startsWith('-') ? msg.common.sortDesc(title) : msg.common.sortAsc(title)}
            {order === now && msg.common.sortCurrent}
          </span>
        ),
        onClick: pick(order),
      }))}
    >
      <IconButton label={msg.common.sort} icon={<ArrowUpDown aria-hidden />} />
    </ActionMenu>
  )
}
