import { ChevronDown } from 'lucide-react'
import * as React from 'react'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/misc'
import { msg } from '@/i18n'
import { cn } from '@/lib/utils'
import { Checkbox } from '../controls/toggles'
import { cellOf, columnLabel, isActionColumn, type Column } from './columns'
import type { Expansion } from './expansion'

/*
 * 手机上的表格：一行数据一张卡。首列是标题，下面一行一项“列名 值”，项多时先显示前几项，最下面是行内操作。
 * 用的还是页面写的列定义，不用为手机另写一套。
 */

const FIELDS = 4

export interface PhoneCardsProps<T> {
  columns: Column<T>[]
  rows: { row: T; depth: number }[]
  rowKey: (row: T) => string
  loading: boolean
  empty: React.ReactNode
  selection?: {
    selected: React.Key[]
    onChange: (keys: React.Key[]) => void
    disabled?: (row: T) => boolean
  }
  expansion?: Expansion<T>
  rowClassName?: (row: T) => string
  onRow?: (row: T, index: number) => React.HTMLAttributes<HTMLElement> & Record<string, unknown>
  ariaLabel?: string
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
}: Omit<PhoneCardsProps<T>, 'rows' | 'loading' | 'empty' | 'ariaLabel'> & {
  row: T
  depth: number
  index: number
}) {
  const [open, setOpen] = React.useState(false)
  const [detail, setDetail] = React.useState(false)
  const check = columns.find((c) => c.selection)
  const title = columns.find((c) => c !== check && !isActionColumn(c))
  const action = columns.find(isActionColumn)
  const fields = columns.filter((c) => c !== check && c !== title && c !== action)
  const shown = open ? fields : fields.slice(0, FIELDS)
  const key = rowKey(row)
  const checked = selection?.selected.includes(key) ?? false
  const canExpand = !!expansion?.render && (expansion.can?.(row) ?? true)
  const attrs = onRow?.(row, index) ?? {}
  return (
    <li
      {...attrs}
      data-row-key={key}
      className={cn(
        'border-b px-4 py-3 last:border-b-0',
        checked && 'bg-primary-soft',
        rowClassName?.(row),
      )}
      style={depth ? { paddingLeft: 16 + depth * 16 } : undefined}
    >
      <div className="flex items-start gap-2.5">
        {selection && (
          <Checkbox
            className="mt-0.5"
            checked={checked}
            disabled={selection.disabled?.(row)}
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
      </div>
      {shown.length > 0 && (
        <dl className="mt-2 space-y-1.5 text-13">
          {shown.map((c) => (
            <div key={c.key} className="flex gap-3">
              <dt className="w-20 shrink-0 text-muted-foreground">{columnLabel(c)}</dt>
              <dd className="min-w-0 flex-1 break-words">{cellOf(c, row, index)}</dd>
            </div>
          ))}
        </dl>
      )}
      {(action || fields.length > FIELDS || canExpand) && (
        <div
          className="-mb-1.5 mt-1 flex flex-wrap items-center justify-between gap-2 [&_a]:min-h-9 [&_button]:min-h-9 [&_button]:min-w-9"
          onClick={(e) => e.stopPropagation()}
        >
          {action ? cellOf(action, row, index) : <span />}
          <span className="flex items-center gap-3">
            {fields.length > FIELDS && (
              <Button
                variant="quiet"
                size="row"
                aria-expanded={open}
                onClick={() => setOpen(!open)}
              >
                {open ? msg.common.collapseFields : msg.common.moreFields(fields.length - FIELDS)}
                <ChevronDown
                  aria-hidden
                  className={cn('transition-transform', open && 'rotate-180')}
                />
              </Button>
            )}
            {canExpand && (
              <Button
                variant="quiet"
                size="row"
                aria-expanded={detail}
                onClick={() => setDetail(!detail)}
              >
                {detail ? msg.common.collapseDetail : msg.common.expandDetail}
              </Button>
            )}
          </span>
        </div>
      )}
      {canExpand && detail && (
        <div className="mt-3 rounded-lg bg-muted p-3">{expansion?.render?.(row)}</div>
      )}
    </li>
  )
}

export function PhoneCards<T>(props: PhoneCardsProps<T>) {
  const { rows, loading, empty, selection, rowKey, ariaLabel } = props
  if (loading)
    return (
      <ul aria-busy="true" aria-label={ariaLabel}>
        {[0, 1, 2].map((i) => (
          <li key={i} className="space-y-2.5 border-b px-4 py-4">
            <Skeleton className="h-4 w-1/2" />
            <Skeleton className="h-3.5 w-4/5" />
            <Skeleton className="h-3.5 w-2/5" />
          </li>
        ))}
      </ul>
    )
  if (rows.length === 0) return <div className="flex min-h-40 flex-1">{empty}</div>
  const free = selection
    ? rows.filter((r) => !selection.disabled?.(r.row)).map((r) => rowKey(r.row))
    : []
  const all = free.length > 0 && free.every((k) => selection!.selected.includes(k))
  return (
    <>
      {selection && free.length > 0 && (
        <div className="border-b px-4 py-2.5">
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
