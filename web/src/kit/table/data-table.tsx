import { ArrowDown, ArrowUp, ChevronLeft, ChevronRight, ChevronsUpDown } from 'lucide-react'
import * as React from 'react'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/misc'
import { msg } from '@/i18n'
import { useElementWidth } from '@/lib/compat/useElementWidth'
import { usePhone } from '@/lib/compat/useMedia'
import { formatNumber } from '@/lib/format'
import { isApiError } from '@/lib/request/errors'
import { cn } from '@/lib/utils'
import { Checkbox } from '../controls/toggles'
import { EmptyState, ErrorState, ForbiddenState, NoMatchState } from '../feedback/states'
import { Panel, usePanelHeight, type PanelProps } from '../layout/panel'
import { Select } from '../select/select'
import {
  Toolbar,
  type BatchAction,
  type MoreField,
  type ToolbarBatch,
  type ToolbarProps,
} from '../toolbar/toolbar'
import {
  cellOf,
  columnLabel,
  FALLBACK_WIDTH,
  isActionColumn,
  resolveColumns,
  type Column,
} from './columns'
import { ExpandButton, type Expansion } from './expansion'
import { Pagination } from './pagination'
import { PhoneCards } from './phone-cards'
import { useTablePrefs, type Density } from './prefs'
import { ColumnMenu, DensityMenu } from './settings'

/*
 * 数据表格：工具栏、表格、合计与分页、批量操作和四种状态。页面只给列、数据和工具栏。
 * 列表页的表格独占一张填满的卡片：表头吸顶，合计贴着底边；列放不下时横向滚动，首列和操作列钉在两侧。
 */

export interface QueryLike {
  isLoading: boolean
  isFetching: boolean
  error: unknown
  refetch: () => unknown
}

/** 数据已经由上层读好（详情里的子表）时传这个。 */
export const LOADED: QueryLike = {
  isLoading: false,
  isFetching: false,
  error: null,
  refetch: () => undefined,
}

export type { BatchAction }

export interface DataTableProps<T> {
  /** 写了 id 才有“行高”和“列设置”，偏好按它存在本机 */
  id?: string
  columns: Column<T>[]
  rowKey: (row: T) => string
  data: T[] | undefined
  query: QueryLike
  /** 搜索、筛选、刷新、页面级操作 */
  toolbar?: ToolbarProps
  /** 工具栏和表头之间的一条提示 */
  notice?: React.ReactNode
  /**
   * panel：独占一张卡片（列表页，默认）；
   * bare：没有外框，填满所在的卡片或分栏；
   * inset：嵌在表单、抽屉、详情分节里的小表格，有外框，按内容高度
   */
  variant?: 'panel' | 'bare' | 'inset'
  panel?: Pick<
    PanelProps,
    'title' | 'subtitle' | 'extra' | 'tabs' | 'height' | 'aria-label' | 'ref' | 'tabIndex'
  >
  total?: number
  page?: number
  pageSize?: number
  onPageChange?: (page: number, pageSize: number) => void
  /** 只能前后翻的数据（审计、执行记录），不显示总页数 */
  cursor?: { hasPrev: boolean; hasNext: boolean; onPrev: () => void; onNext: () => void }
  sort?: string
  onSortChange?: (sort: string) => void
  empty: {
    title: React.ReactNode
    description?: React.ReactNode
    action?: React.ReactNode
    /** 表格只有几行高时用：不带图标，间距收紧 */
    compact?: boolean
  }
  noMatch?: { title: React.ReactNode; onClear: () => void } | false
  selection?: {
    selected: React.Key[]
    onChange: (keys: React.Key[]) => void
    actions: BatchAction[]
    unit?: string
    disabled?: (row: T) => boolean
  }
  /** 默认行高；用户选过的优先 */
  density?: Density
  /** 展开明细，或树形数据 */
  expansion?: Expansion<T>
  /** 不显示合计和分页 */
  noFoot?: boolean
  /** 合计后面的补充（图例、说明） */
  footExtra?: React.ReactNode
  rowClassName?: (row: T) => string
  onRow?: (row: T, index: number) => React.HTMLAttributes<HTMLElement> & Record<string, unknown>
  ariaLabel?: string
}

const SELECT_WIDTH = 44
const EXPAND_WIDTH = 40
const rowHeight: Record<Density, string> = { compact: 'h-9', default: 'h-11', loose: 'h-[52px]' }

function useDelayed(flag: boolean, ms = 300) {
  const [v, setV] = React.useState(false)
  React.useEffect(() => {
    if (!flag) return setV(false)
    const t = window.setTimeout(() => setV(true), ms)
    return () => window.clearTimeout(t)
  }, [flag, ms])
  return v
}

/** 树形数据摊平成一行一行；明细展开的行另外记。 */
function useExpansion<T>(
  rows: T[],
  rowKey: (row: T) => string,
  expansion: Expansion<T> | undefined,
) {
  const [own, setOwn] = React.useState<string[]>([])
  const seeded = React.useRef(false)
  const kids = expansion?.children
  if (expansion?.defaultAll && kids && !seeded.current && rows.length) {
    seeded.current = true
    const all: string[] = []
    const visit = (list: T[]) =>
      list.forEach((r) => {
        const next = kids(r)
        if (next?.length) {
          all.push(rowKey(r))
          visit(next)
        }
      })
    visit(rows)
    setOwn(all)
  }
  const open = expansion?.expanded ?? own
  const toggle = (key: string) => {
    const next = open.includes(key) ? open.filter((k) => k !== key) : [...open, key]
    if (!expansion?.expanded) setOwn(next)
    expansion?.onChange?.(next)
  }
  const flat: { row: T; depth: number; branch: boolean }[] = []
  const visit = (list: T[], depth: number) =>
    list.forEach((row) => {
      const next = kids?.(row)
      flat.push({ row, depth, branch: !!next?.length })
      if (next?.length && open.includes(rowKey(row))) visit(next, depth + 1)
    })
  visit(rows, 0)
  return { flat, open, toggle }
}

export function DataTable<T extends object>(props: DataTableProps<T>) {
  const {
    id,
    columns,
    rowKey,
    data,
    query,
    toolbar,
    notice,
    variant = 'panel',
    panel,
    total,
    page = 1,
    pageSize = 20,
    onPageChange,
    cursor,
    sort,
    onSortChange,
    empty,
    noMatch,
    selection,
    density: defaultDensity = 'default',
    expansion,
    noFoot,
    footExtra,
    rowClassName,
    onRow,
    ariaLabel,
  } = props
  const { prefs, update, resetColumns } = useTablePrefs(id)
  const density = prefs.density ?? defaultDensity
  const wrap = React.useRef<HTMLDivElement>(null)
  const width = useElementWidth(wrap)
  const resolved = React.useMemo(
    () => resolveColumns(columns, prefs, width),
    [columns, prefs, width],
  )
  const phone = usePhone()
  const parentHeight = usePanelHeight()
  const inset = variant === 'inset'
  const byContent =
    inset || (variant === 'panel' ? panel?.height === 'auto' : parentHeight === 'auto')
  const firstLoad = query.isLoading && !data
  const showSkeleton = useDelayed(firstLoad)
  const rows = data ?? []
  const { flat, open, toggle } = useExpansion(rows, rowKey, expansion)
  const selectable = !!selection && !firstLoad
  const detail = !!expansion?.render
  const visible = resolved.visible
  const edges = useScrollEdges(wrap)

  // 空、没搜到、出错、没权限：表头照常显示，状态在下面居中
  let state: React.ReactNode = null
  if (query.error && !data) {
    state =
      isApiError(query.error) && query.error.status === 403 ? (
        <ForbiddenState description={query.error.message} />
      ) : (
        <ErrorState error={query.error} onRetry={() => void query.refetch()} />
      )
  } else if (!firstLoad && rows.length === 0) {
    state = noMatch ? (
      <NoMatchState title={noMatch.title} onClear={noMatch.onClear} />
    ) : (
      <EmptyState {...empty} />
    )
  }

  const selected = selection?.selected ?? []
  const free = selection
    ? flat.filter((r) => !selection.disabled?.(r.row)).map((r) => rowKey(r.row))
    : []
  const allOn = free.length > 0 && free.every((k) => selected.includes(k))
  const pad = inset ? 'px-3' : 'px-3 first:pl-5 last:pr-5'
  const extraWidth = (selectable ? SELECT_WIDTH + (inset ? 0 : 8) : 0) + (detail ? EXPAND_WIDTH : 0)
  const widths = visible.map((c, i) => {
    if (typeof c.width !== 'number') return undefined
    const outer = !inset && ((i === 0 && !extraWidth) || i === visible.length - 1)
    return c.width + (outer ? 8 : 0)
  })
  // 所有列都写了宽度时，给第一列让出伸缩的余地，免得每列被等比拉宽
  const scrollWidth = widths.reduce<number>((sum, w) => sum + (w ?? FALLBACK_WIDTH), extraWidth)
  const flexible = widths.some((w) => w === undefined)
  /** 首列、操作列钉在两侧 */
  const pin = (
    c: Column<T>,
    i: number,
    head: boolean,
  ): { className?: string; style?: React.CSSProperties } => {
    const layer = head ? 'z-20' : 'z-[1]'
    if (i === 0 && !isActionColumn(c))
      return { className: cn('sticky', layer, 'table-pin-left'), style: { left: extraWidth } }
    if (isActionColumn(c)) return { className: cn('sticky right-0', layer, 'table-pin-right') }
    return {}
  }
  const lead = (offset: number, head: boolean) => ({
    className: cn('sticky', head ? 'z-20' : 'z-[1]'),
    style: { left: offset },
  })

  const nextSort = (key: string) => {
    if (sort === `-${key}`) return key
    if (sort === key) return ''
    return `-${key}`
  }
  const header = (
    <thead>
      <tr>
        {selectable && (
          <th
            scope="col"
            className={cn(headCell, inset ? 'px-3' : 'pl-5 pr-2', lead(0, true).className)}
            style={lead(0, true).style}
          >
            <Checkbox
              aria-label={msg.common.selectPage}
              checked={allOn}
              indeterminate={!allOn && free.some((k) => selected.includes(k))}
              disabled={!free.length}
              onChange={(on) =>
                selection.onChange(
                  on
                    ? Array.from(new Set([...selected, ...free]))
                    : selected.filter((k) => !free.includes(String(k))),
                )
              }
            />
          </th>
        )}
        {detail && (
          <th
            scope="col"
            className={cn(headCell, 'px-1.5', lead(extraWidth - EXPAND_WIDTH, true).className)}
            style={lead(extraWidth - EXPAND_WIDTH, true).style}
          >
            <span className="sr-only">{msg.common.expand}</span>
          </th>
        )}
        {visible.map((c, i) => {
          const p = pin(c, i, true)
          const dir =
            c.sortKey && sort === c.sortKey
              ? 'ascending'
              : c.sortKey && sort === `-${c.sortKey}`
                ? 'descending'
                : undefined
          const sortable = !!c.sortKey && !!onSortChange
          return (
            <th
              key={c.key}
              scope="col"
              aria-sort={sortable ? (dir ?? 'none') : undefined}
              className={cn(headCell, pad, align(c), p.className)}
              style={p.style}
            >
              {sortable ? (
                <button
                  type="button"
                  className="group/sort -mx-1 inline-flex max-w-full items-center gap-1 rounded px-1 outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/50"
                  onClick={() => onSortChange(nextSort(c.sortKey as string))}
                >
                  <span className="truncate">{c.title}</span>
                  {dir === 'ascending' ? (
                    <ArrowUp aria-hidden className="size-3.5 shrink-0 text-foreground" />
                  ) : dir === 'descending' ? (
                    <ArrowDown aria-hidden className="size-3.5 shrink-0 text-foreground" />
                  ) : (
                    <ChevronsUpDown
                      aria-hidden
                      className="size-3.5 shrink-0 opacity-40 group-hover/sort:opacity-100"
                    />
                  )}
                </button>
              ) : (
                <span className="block truncate">{c.title}</span>
              )}
            </th>
          )
        })}
      </tr>
    </thead>
  )

  const body = firstLoad ? (
    <tbody aria-hidden>
      {showSkeleton &&
        Array.from({ length: 6 }, (_, i) => (
          <tr key={i} className="border-b">
            {visible.map((c, j) => (
              <td key={c.key} className={cn(rowHeight[density], pad)}>
                <Skeleton
                  className="h-3.5"
                  style={{ width: `${38 + ((c.key.length * 13 + i * 11 + j * 7) % 45)}%` }}
                />
              </td>
            ))}
          </tr>
        ))}
    </tbody>
  ) : (
    <tbody>
      {flat.map(({ row, depth, branch }, index) => {
        const key = rowKey(row)
        const on = selected.includes(key)
        const expanded = open.includes(key)
        const canDetail = detail && (expansion.can?.(row) ?? true)
        const attrs = onRow?.(row, index) ?? {}
        return (
          <React.Fragment key={key}>
            <tr
              {...attrs}
              data-row-key={key}
              aria-selected={selectable ? on : undefined}
              data-selected={on ? '' : undefined}
              className={cn(
                'group/row outline-none',
                attrs.onClick && 'cursor-pointer',
                rowClassName?.(row),
                attrs.className as string | undefined,
              )}
            >
              {selectable && (
                <td
                  className={cn(
                    bodyCell,
                    rowHeight[density],
                    inset ? 'px-3' : 'pl-5 pr-2',
                    lead(0, false).className,
                  )}
                  style={lead(0, false).style}
                >
                  <Checkbox
                    aria-label={msg.common.selectRow}
                    checked={on}
                    disabled={selection.disabled?.(row)}
                    onChange={(v) =>
                      selection.onChange(v ? [...selected, key] : selected.filter((k) => k !== key))
                    }
                  />
                </td>
              )}
              {detail && (
                <td
                  className={cn(
                    bodyCell,
                    'px-1.5',
                    lead(extraWidth - EXPAND_WIDTH, false).className,
                  )}
                  style={lead(extraWidth - EXPAND_WIDTH, false).style}
                >
                  {canDetail && (
                    <ExpandButton
                      expanded={expanded}
                      label={
                        expansion.label?.(row, expanded) ??
                        (expanded ? msg.common.collapse : msg.common.expand)
                      }
                      onClick={() => toggle(key)}
                    />
                  )}
                </td>
              )}
              {visible.map((c, i) => {
                const p = pin(c, i, false)
                const content = cellOf(c, row, index)
                const cut = c.ellipsis ?? !isActionColumn(c)
                const tree = i === 0 && !!expansion?.children
                return (
                  <td
                    key={c.key}
                    title={cut && typeof content === 'string' ? content : undefined}
                    className={cn(
                      bodyCell,
                      rowHeight[density],
                      pad,
                      align(c),
                      cut ? 'truncate' : 'py-2',
                      p.className,
                      c.className,
                    )}
                    style={p.style}
                  >
                    {tree ? (
                      <span
                        className="flex min-w-0 items-center gap-1"
                        style={{ paddingLeft: depth * 20 }}
                      >
                        {branch ? (
                          <ExpandButton
                            expanded={expanded}
                            label={
                              expansion.label?.(row, expanded) ??
                              (expanded ? msg.common.collapse : msg.common.expand)
                            }
                            onClick={() => toggle(key)}
                          />
                        ) : (
                          <span className="size-7 shrink-0" />
                        )}
                        <span className="min-w-0 truncate">{content}</span>
                      </span>
                    ) : (
                      content
                    )}
                  </td>
                )
              })}
            </tr>
            {canDetail && expanded && (
              <tr data-row-detail={key}>
                <td
                  colSpan={visible.length + (selectable ? 1 : 0) + 1}
                  className="border-b bg-muted/50 px-5 py-4"
                >
                  {expansion.render?.(row)}
                </td>
              </tr>
            )}
          </React.Fragment>
        )
      })}
    </tbody>
  )

  const table = phone ? (
    <PhoneCards<T>
      columns={visible}
      rows={flat}
      rowKey={rowKey}
      loading={firstLoad}
      empty={state}
      selection={selectable ? selection : undefined}
      expansion={expansion}
      rowClassName={rowClassName}
      onRow={onRow}
      ariaLabel={ariaLabel}
    />
  ) : (
    <>
      <table
        aria-label={ariaLabel ?? panel?.['aria-label']}
        aria-busy={firstLoad || undefined}
        className="w-full table-fixed border-separate border-spacing-0 text-sm"
        style={{ minWidth: scrollWidth }}
      >
        <colgroup>
          {selectable && <col style={{ width: SELECT_WIDTH + (inset ? 0 : 8) }} />}
          {detail && <col style={{ width: EXPAND_WIDTH }} />}
          {visible.map((c, i) => (
            <col key={c.key} style={flexible || i > 0 ? { width: widths[i] } : undefined} />
          ))}
        </colgroup>
        {header}
        {body}
      </table>
      {state && (
        <div className="sticky left-0 flex min-h-40 w-full flex-1 items-center">{state}</div>
      )}
    </>
  )

  // 手机上看不到表头，能排序的列放进筛选面板
  const sortable = phone && onSortChange ? columns.filter((c) => c.sortKey) : []
  const sortField: MoreField | null = sortable.length
    ? {
        key: '__sort',
        label: msg.common.sortLabel,
        active: false,
        node: (
          <Select
            aria-label={msg.common.sortLabel}
            value={sort ?? ''}
            onChange={(v) => onSortChange?.(v)}
            options={[
              { value: '', label: msg.common.sortDefault },
              ...sortable.flatMap((c) => [
                { value: `-${c.sortKey}`, label: msg.common.sortOption(columnLabel(c), true) },
                { value: c.sortKey as string, label: msg.common.sortOption(columnLabel(c), false) },
              ]),
            ]}
          />
        ),
      }
    : null

  const settings =
    id && !phone ? (
      <>
        <DensityMenu value={density} onChange={(d) => update({ density: d })} />
        <ColumnMenu
          resolved={resolved}
          onToggle={(key, shown) => update({ columns: { ...prefs.columns, [key]: shown } })}
          onMove={(order) => update({ order })}
          onReset={resetColumns}
        />
      </>
    ) : null

  // 勾选了行时，工具栏左边换成批量操作，这一行高度不变，表格不跳
  const batch: ToolbarBatch | undefined =
    selection && selected.length > 0
      ? {
          count: selected.length,
          unit: selection.unit,
          actions: selection.actions,
          onClear: () => {
            // 按钮随批量操作一起消失，先把焦点交给表头的全选框
            wrap.current?.querySelector<HTMLElement>('thead [role="checkbox"]')?.focus()
            selection.onChange([])
          },
        }
      : undefined
  // 只有标题没有工具栏时，行高和列设置放进卡片头，不为两个图标单独占一行
  const settingsInHead =
    variant === 'panel' && !!panel?.title && !toolbar && !batch && !sortField && !!settings
  const head =
    !settingsInHead && (toolbar || settings || batch || sortField) ? (
      <Toolbar
        {...toolbar}
        moreFields={sortField ? [...(toolbar?.moreFields ?? []), sortField] : toolbar?.moreFields}
        inset={inset}
        batch={batch}
        tools={
          (toolbar?.tools || settings) && (
            <>
              {toolbar?.tools}
              {settings}
            </>
          )
        }
      />
    ) : null

  const foot = noFoot ? null : (
    <div
      data-table-foot=""
      className={cn(
        'flex min-h-12 shrink-0 flex-wrap items-center gap-x-4 gap-y-2 border-t py-2 text-13 text-muted-foreground',
        inset ? 'px-3' : 'px-5 max-md:px-4',
      )}
    >
      <span className="tabular-nums">
        {cursor
          ? msg.common.pageRows(formatNumber(rows.length))
          : msg.common.total(formatNumber(total ?? rows.length))}
      </span>
      {footExtra}
      {cursor ? (
        (cursor.hasPrev || cursor.hasNext) && (
          <span className="ml-auto flex gap-2">
            <Button variant="outline" size="sm" disabled={!cursor.hasPrev} onClick={cursor.onPrev}>
              <ChevronLeft aria-hidden />
              {msg.common.prevPage}
            </Button>
            <Button variant="outline" size="sm" disabled={!cursor.hasNext} onClick={cursor.onNext}>
              {msg.common.nextPage}
              <ChevronRight aria-hidden />
            </Button>
          </span>
        )
      ) : onPageChange ? (
        <Pagination
          className="ml-auto"
          page={page}
          pageSize={pageSize}
          total={total ?? rows.length}
          sizes={phone ? null : undefined}
          simple={phone}
          onChange={(p, size) => {
            onPageChange(p, size)
            wrap.current?.scrollTo?.({ top: 0 })
          }}
        />
      ) : null}
    </div>
  )

  const frame = (
    <div
      data-table-frame={variant}
      className={cn(
        'flex min-w-0 flex-col',
        inset && 'overflow-hidden rounded-lg border bg-card',
        !byContent && 'min-h-0 flex-1 flow:min-h-fit',
      )}
    >
      {head}
      {notice && <div className="space-y-2 px-5 pb-3 empty:hidden max-md:px-4">{notice}</div>}
      <div
        ref={wrap}
        data-table-scroll=""
        data-edge-left={edges.left ? '' : undefined}
        data-edge-right={edges.right ? '' : undefined}
        className={cn(
          'relative flex min-w-0 flex-col overflow-auto',
          !byContent && 'min-h-0 flex-1 flow:min-h-fit flow:flex-none',
        )}
      >
        {table}
      </div>
      {foot}
    </div>
  )
  if (variant !== 'panel') return frame
  return (
    <Panel
      {...panel}
      extra={
        settingsInHead ? (
          <>
            {panel?.extra}
            {settings}
          </>
        ) : (
          panel?.extra
        )
      }
      padding="none"
    >
      {frame}
    </Panel>
  )
}

const headCell =
  'sticky top-0 z-10 h-10 border-y bg-table-head text-left text-13 font-medium text-muted-foreground first:border-l-0 [[data-table-frame=inset]_&]:border-t-0'
const bodyCell =
  'border-b bg-card align-middle transition-colors duration-100 group-hover/row:bg-table-hover group-data-[selected]/row:bg-primary-soft'
const align = (c: { align?: string }) =>
  c.align === 'right' ? 'text-right tabular-nums' : c.align === 'center' ? 'text-center' : undefined

/** 左右还有没滚到的内容：钉住的列在那一侧画一条分界。 */
function useScrollEdges(ref: React.RefObject<HTMLElement | null>) {
  const [edges, setEdges] = React.useState({ left: false, right: false })
  React.useEffect(() => {
    const el = ref.current
    if (!el) return
    const read = () => {
      const left = el.scrollLeft > 1
      const right = el.scrollLeft + el.clientWidth < el.scrollWidth - 1
      setEdges((prev) => (prev.left === left && prev.right === right ? prev : { left, right }))
    }
    read()
    el.addEventListener('scroll', read, { passive: true })
    const observer = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(read)
    observer?.observe(el)
    if (el.firstElementChild) observer?.observe(el.firstElementChild)
    return () => {
      el.removeEventListener('scroll', read)
      observer?.disconnect()
    }
  }, [ref])
  return edges
}
