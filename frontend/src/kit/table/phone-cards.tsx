import { ChevronDown } from 'lucide-react'
import * as React from 'react'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/misc'
import { msg } from '@/i18n'
import { cn } from '@/lib/utils'
import { Checkbox } from '../controls/toggles'
import { isBlank } from '../display/blank'
import { cellOf, columnLabel, phoneSlots, type Column } from './columns'
import type { Expansion } from './expansion'

/*
 * 手机上的表格：一行数据一张卡。首列是标题，状态在标题右边，下面一行一项“列名 值”，最下面是行内操作。
 * 没有值的项不占一行；项多时先显示前几项。用的还是页面写的列定义，不用为手机另写一套。
 */

/** 先显示几项。只多出一项时直接显示，“另有 1 项”自己也要占一行 */
const FIELDS = 3

export interface PhoneCardsProps<T> {
  columns: Column<T>[]
  rows: { row: T; depth: number }[]
  rowKey: (row: T) => string
  loading: boolean
  empty: React.ReactNode
  selection?: {
    selected: React.Key[]
    onChange: (keys: React.Key[]) => void
  }
  expansion?: Expansion<T>
  rowClassName?: (row: T) => string
  onRow?: (row: T, index: number) => React.HTMLAttributes<HTMLElement> & Record<string, unknown>
  ariaLabel?: string
  /** 嵌在正文里：外面已经有留白，卡片不再往里缩 */
  inset?: boolean
}

function Card<T>({
  row,
  depth,
  index,
  columns,
  rowKey,
  selection,
  expansion,
  rowClassName,
  onRow,
  inset,
}: Omit<PhoneCardsProps<T>, 'rows' | 'loading' | 'empty' | 'ariaLabel'> & {
  row: T
  depth: number
  index: number
}) {
  const [open, setOpen] = React.useState(false)
  const [detail, setDetail] = React.useState(false)
  const { check, title, corner, action, fields: all } = phoneSlots(columns)
  const fields = all
    .map((c) => ({
      key: c.key,
      label: columnLabel(c),
      value: cellOf(c, row, index),
      // 时间、数字、状态这类窄列；没有定宽的多半是说明和原因，右边再放按钮会把文字挤成几行
      narrow: typeof c.width === 'number' && c.width <= 260,
    }))
    .filter((f) => !isBlank(f.value))
  const ops = action && cellOf(action, row, index)
  // 只有一个操作（“展开详情”也算）时放在最后一项的右边，不为几个字单开一行
  const defs = React.isValidElement(ops) && (ops.props as { actions?: unknown[] }).actions
  const single = Array.isArray(defs) && defs.filter(Boolean).length === 1
  // 没有行内操作的卡片（日志、台账）省下一行，多显示一项
  const limit = isBlank(ops) ? FIELDS + 1 : FIELDS
  const many = fields.length > limit + 1
  const shown = open || !many ? fields : fields.slice(0, limit)
  const status = corner && cellOf(corner, row, index)
  const key = rowKey(row)
  const checked = selection?.selected.includes(key) ?? false
  const canExpand = !!expansion?.render && (expansion.can?.(row) ?? true)
  const more = canExpand && (
    <Button
      variant="quiet"
      size="row"
      className={isBlank(ops) ? '-mr-2' : undefined}
      aria-expanded={detail}
      onClick={() => setDetail(!detail)}
    >
      {detail ? msg.common.collapseDetail : msg.common.expandDetail}
    </Button>
  )
  const room = !many && !!shown[shown.length - 1]?.narrow
  const last = room && (isBlank(ops) ? more : single && !canExpand && ops)
  const attrs = onRow?.(row, index) ?? {}
  return (
    <li
      {...attrs}
      data-row-key={key}
      className={cn(
        'border-b py-3 last:border-b-0',
        !inset && 'px-4',
        checked && 'bg-selected',
        rowClassName?.(row),
      )}
      style={depth ? { paddingLeft: (inset ? 0 : 16) + depth * 16 } : undefined}
    >
      <div className="flex items-start gap-2.5">
        {selection && (
          <Checkbox
            className="mt-0.5"
            checked={checked}
            aria-label={msg.common.selectRow}
            onChange={(on) =>
              selection.onChange(
                on ? [...selection.selected, key] : selection.selected.filter((k) => k !== key),
              )
            }
          />
        )}
        {check && <div className="mt-1 flex">{cellOf(check, row, index)}</div>}
        <div className="min-w-0 flex-1 text-sm font-medium [&_a]:inline-flex [&_a]:min-h-6 [&_a]:items-center [&_button]:min-h-6">
          {title ? cellOf(title, row, index) : key}
        </div>
        {!isBlank(status) && (
          <div className="flex min-h-6 max-w-[55%] shrink-0 items-center text-13">{status}</div>
        )}
      </div>
      {shown.length > 0 && (
        // 列名按这张卡里最长的一个对齐，长的列名不折行；标签和文字的行高给成一样，行距才匀
        <dl className="mt-1.5 grid grid-cols-[fit-content(8.5rem)_minmax(0,1fr)] gap-x-4 gap-y-1 text-13 leading-[22px]">
          {shown.map((f, i) => (
            <React.Fragment key={f.key}>
              <dt className="min-w-[52px] text-muted-foreground">{f.label}</dt>
              {last && i === shown.length - 1 ? (
                <dd className="flex min-w-0 items-end justify-between gap-3">
                  <div className="min-w-0 break-words">{f.value}</div>
                  <div
                    className="-my-[7px] flex shrink-0 [&_a]:min-h-9 [&_button]:min-h-9 [&_button]:min-w-9"
                    onClick={(e) => e.stopPropagation()}
                  >
                    {last}
                  </div>
                </dd>
              ) : (
                <dd className="min-w-0 break-words">{f.value}</dd>
              )}
            </React.Fragment>
          ))}
        </dl>
      )}
      {!last && (!isBlank(ops) || many || canExpand) && (
        <div
          className="-mb-1.5 mt-1 flex flex-wrap items-center justify-between gap-2 [&_a]:min-h-9 [&_button]:min-h-9 [&_button]:min-w-9"
          onClick={(e) => e.stopPropagation()}
        >
          {isBlank(ops) ? <span /> : ops}
          <span className="flex items-center gap-3">
            {many && (
              <Button
                variant="quiet"
                size="row"
                aria-expanded={open}
                onClick={() => setOpen(!open)}
              >
                {open ? msg.common.collapseFields : msg.common.moreFields(fields.length - limit)}
                <ChevronDown
                  aria-hidden
                  className={cn('transition-transform', open && 'rotate-180')}
                />
              </Button>
            )}
            {more}
          </span>
        </div>
      )}
      {canExpand && detail && (
        <div className="mt-3 rounded-lg bg-well p-3">{expansion?.render?.(row)}</div>
      )}
    </li>
  )
}

export function PhoneCards<T>(props: PhoneCardsProps<T>) {
  const { rows, loading, empty, selection, rowKey, ariaLabel, inset } = props
  const edge = inset ? undefined : 'px-4'
  if (loading)
    return (
      <ul aria-busy="true" aria-label={ariaLabel}>
        {[0, 1, 2].map((i) => (
          <li
            key={i}
            className={cn('space-y-2.5 border-b py-4', edge)}
            style={{ opacity: 1 - i * 0.3 }}
          >
            <Skeleton className="h-4 w-1/2" />
            <Skeleton className="h-3.5 w-4/5" />
            <Skeleton className="h-3.5 w-2/5" />
          </li>
        ))}
      </ul>
    )
  if (rows.length === 0) return <div className="flex min-h-40 flex-1">{empty}</div>
  const free = selection ? rows.map((r) => rowKey(r.row)) : []
  const all = free.length > 0 && free.every((k) => selection!.selected.includes(k))
  return (
    <>
      {selection && free.length > 0 && (
        <div className={cn('border-b py-2.5', edge)}>
          <Checkbox
            checked={all}
            indeterminate={!all && free.some((k) => selection.selected.includes(k))}
            onChange={(on) =>
              selection.onChange(
                on
                  ? Array.from(new Set([...selection.selected, ...free]))
                  : selection.selected.filter((k) => !free.includes(String(k))),
              )
            }
          >
            {msg.common.selectPage}
          </Checkbox>
        </div>
      )}
      <ul aria-label={ariaLabel}>
        {rows.map((r, i) => (
          <Card key={rowKey(r.row)} {...props} row={r.row} depth={r.depth} index={i} />
        ))}
      </ul>
    </>
  )
}
