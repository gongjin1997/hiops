import { ChevronLeft, ChevronRight } from 'lucide-react'
import * as React from 'react'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/misc'
import { msg } from '@/i18n'
import { useElementWidth } from '@/lib/compat/useElementWidth'
import { usePhone } from '@/lib/compat/useMedia'
import { formatNumber } from '@/lib/format'
import { errorText } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { cn } from '@/lib/utils'
import { Checkbox } from '../controls/toggles'
import { Notice } from '../feedback/notice'
import { EmptyState, ErrorState, ForbiddenState, NoMatchState } from '../feedback/states'
import { Panel, usePanelHeight, type PanelProps } from '../layout/panel'
import {
  CreateButton,
  onlyRefresh,
  RefreshButton,
  Toolbar,
  type BatchAction,
  type ToolbarBatch,
  type ToolbarProps,
} from '../toolbar/toolbar'
import {
  cellOf,
  columnWidths,
  usedColumns,
  FALLBACK_WIDTH,
  isActionColumn,
  resolveColumns,
  type Column,
} from './columns'
import { ExpandButton, type Expansion } from './expansion'
import { Pagination } from './pagination'
import { PhoneCards } from './phone-cards'
import { useTablePrefs, type Density } from './prefs'
import { TableSettings } from './settings'
import { ariaSort, SortHeader, SortMenu, type TableSort } from './sort'

/*
 * 数据表格：工具栏、表格、合计与分页、批量操作和四种状态。页面只给列、数据和工具栏。
 * 列表页的表格独占一张填满的卡片：表头吸顶，合计贴着底边；列放不下时横向滚动，首列和操作列钉在两侧。
 */

export interface QueryLike {
  isLoading: boolean
  isFetching: boolean
  error: unknown
  refetch: () => unknown
  /** 从没读到过时是 undefined，按加载中或读取失败显示 */
  data?: unknown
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
  /** 写了 id 才有“表格设置”（行高和列），偏好按它存在本机 */
  id?: string
  columns: Column<T>[]
  /** 弹性列平分可用宽度，每列至少预留的像素。 */
  flexMinWidth?: number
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
   * inset：嵌在表单、抽屉、详情分节里的小表格，不画外框（外面已经是卡片），表头铺底色，按内容高度
   * drawer：独占抽屉，手机上也只滚动表体
   */
  variant?: 'panel' | 'bare' | 'inset' | 'drawer'
  panel?: Pick<
    PanelProps,
    'title' | 'subtitle' | 'extra' | 'tabs' | 'height' | 'aria-label' | 'ref' | 'tabIndex'
  >
  total?: number
  page?: number
  pageSize?: number
  onPageChange?: (page: number, pageSize: number) => void
  /** 表头排序；列上写了 sort 的才能点 */
  sort?: TableSort
  /** 只能前后翻的数据（审计、执行记录），不显示总页数 */
  cursor?: { hasPrev: boolean; hasNext: boolean; onPrev: () => void; onNext: () => void }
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
  /** 正在看的那一行：右边显示的就是它，底色和勾选的行一样 */
  current?: (row: T) => boolean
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
    flexMinWidth = FALLBACK_WIDTH,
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
    sort,
    cursor,
    empty,
    noMatch,
    selection,
    density: defaultDensity = 'default',
    expansion,
    noFoot,
    footExtra,
    rowClassName,
    onRow,
    current,
    ariaLabel,
  } = props
  const { prefs, update, resetColumns } = useTablePrefs(id)
  const density = prefs.density ?? defaultDensity
  const wrap = React.useRef<HTMLDivElement>(null)
  const width = useElementWidth(wrap)
  const phone = usePhone()
  const parentHeight = usePanelHeight()
  const inset = variant === 'inset'
  const inDrawer = variant === 'drawer'
  const byContent =
    inset ||
    (!inDrawer && (variant === 'panel' ? panel?.height === 'auto' : parentHeight === 'auto'))
  // 从没读到过：上层传进来的空数组不算数据；翻页时上层留着的旧行算
  const unread = !data || (!data.length && 'data' in query && query.data === undefined)
  const firstLoad = query.isLoading && unread
  const showSkeleton = useDelayed(firstLoad)
  // 刷新失败：没有权限了就不再显示旧数据，其他原因留着旧数据并写明
  const denied = isApiError(query.error) && query.error.status === 403
  const failed = !!query.error && (unread || denied)
  const rows = failed ? [] : (data ?? [])
  const { flat, open, toggle } = useExpansion(rows, rowKey, expansion)
  // 一行都没有时不留一个没东西可选的全选框
  const selectable = !!selection && rows.length > 0
  const detail = !!expansion?.render
  const extraWidth = (selectable ? SELECT_WIDTH + (inset ? 0 : 8) : 0) + (detail ? EXPAND_WIDTH : 0)
  const resolved = resolveColumns(usedColumns(columns, flat), prefs, width, {
    extra: extraWidth + (inset ? 0 : extraWidth ? 8 : 16),
    flex: flexMinWidth,
  })
  const visible = resolved.visible
  const edges = useScrollEdges(wrap)

  // 空、没搜到、出错、没权限：表头照常显示，状态在下面居中
  // 正文里的小表、总览里高度有限的卡片，不放图标少留白
  const small = inset || !!panel?.title
  let state: React.ReactNode = null
  // 真的一条都没有时，新建在正文里给，工具栏里的收起来：一屏只有一个（DESIGN.md「表格」）
  const createInBody =
    !failed && !firstLoad && rows.length === 0 && !noMatch && !toolbar?.filtered && toolbar?.create
  if (failed) {
    state = denied ? (
      <ForbiddenState description={errorText(query.error)} />
    ) : (
      <ErrorState compact={small} error={query.error} onRetry={() => void query.refetch()} />
    )
  } else if (!firstLoad && rows.length === 0) {
    state = noMatch ? (
      <NoMatchState title={noMatch.title} onClear={noMatch.onClear} />
    ) : (
      <EmptyState
        compact={small || undefined}
        {...empty}
        action={
          createInBody ? (
            <>
              {empty.action}
              <CreateButton {...createInBody} />
            </>
          ) : (
            empty.action
          )
        }
      />
    )
  }

  const selected = selection?.selected ?? []
  const free = selection
    ? flat.filter((r) => !selection.disabled?.(r.row)).map((r) => rowKey(r.row))
    : []
  const allOn = free.length > 0 && free.every((k) => selected.includes(k))
  const pad = inset
    ? 'px-3'
    : inDrawer
      ? 'px-3 first:pl-6 last:pr-6'
      : 'px-3 first:pl-5 last:pr-5 [[data-split-pane=side]_&]:first:pl-4 [[data-split-pane=side]_&]:last:pr-4'
  // 首末列外侧多留 8，先算进列宽再分余量，加起来才不会超过表格
  const widths = columnWidths(
    visible.map((c, i) => {
      const outer = !inset && ((i === 0 && !extraWidth) || i === visible.length - 1) ? 8 : 0
      return {
        width: c.width === undefined ? undefined : c.width + outer,
        maxWidth: c.maxWidth && c.maxWidth + outer,
        fixed: isActionColumn(c),
      }
    }),
    width - extraWidth,
  )
  // 所有列都写了宽度时，给第一列让出伸缩的余地，免得每列被等比拉宽
  const scrollWidth = widths.reduce<number>((sum, w) => sum + (w ?? flexMinWidth), extraWidth)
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
          return (
            <th
              key={c.key}
              scope="col"
              aria-sort={ariaSort(c.sort, sort)}
              className={cn(headCell, pad, align(c), p.className)}
              style={p.style}
            >
              {c.sort && sort ? (
                <SortHeader column={c} first={c.sort} sort={sort} />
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
        // 越往下越淡：不知道有几行，不在一半的地方齐齐断掉
        Array.from({ length: 6 }, (_, i) => (
          <tr key={i} style={{ opacity: 1 - i * 0.15 }}>
            {visible.map((c, j) => (
              <td
                key={c.key}
                className={cn('border-b border-table-border', rowHeight[density], pad)}
              >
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
        const viewing = !!current?.(row)
        return (
          <React.Fragment key={key}>
            <tr
              aria-current={viewing || undefined}
              {...attrs}
              data-row-key={key}
              aria-selected={selectable ? on : undefined}
              data-selected={on || viewing ? '' : undefined}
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
                      // 上下各 6 加行内按钮 28，正好是标准行高，有没有操作的行一样高
                      cut ? 'truncate' : 'py-1.5',
                      // 时间是陪着看的，退到灰字；排在第一列时就是这一行的主角
                      i > 0 && '[&_time]:text-muted-foreground',
                      p.className,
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
                  className="border-b bg-well px-5 py-4"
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
      inset={inset}
    />
  ) : (
    <>
      <table
        aria-label={ariaLabel ?? panel?.['aria-label']}
        aria-busy={query.isFetching || firstLoad || undefined}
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

  const settings =
    id && !phone ? (
      <TableSettings
        density={density}
        onDensity={(d) => update({ density: d })}
        resolved={resolved}
        onToggle={(key, shown) => update({ columns: { ...prefs.columns, [key]: shown } })}
        onMove={(order) => update({ order })}
        onReset={resetColumns}
      />
    ) : null

  // 勾选了行时，工具栏左边换成批量操作，这一行高度不变，表格不跳
  const batch: ToolbarBatch | undefined =
    selection && selected.length > 0 && !failed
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
  // 只有标题没有工具栏时，表格设置放进卡片头，不为一个图标单独占一行
  const settingsInHead = variant === 'panel' && !!panel?.title && !toolbar && !batch && !!settings
  // 手机上工具栏只剩一个刷新时，刷新跟着合计走，不为一个图标空出一行
  const sortMenu = phone && sort && !batch && rows.length > 1 && columns.some((c) => c.sort)
  const refreshInFoot = phone && !noFoot && !failed && !batch && !sortMenu && onlyRefresh(toolbar)
  const head =
    !settingsInHead && (toolbar || settings || batch || sortMenu) ? (
      <Toolbar
        {...toolbar}
        create={!createInBody && toolbar?.create}
        onRefresh={refreshInFoot ? undefined : toolbar?.onRefresh}
        inset={inset}
        batch={batch}
        tools={
          (toolbar?.tools || settings || sortMenu) && (
            <>
              {sortMenu && <SortMenu columns={columns} sort={sort} />}
              {toolbar?.tools}
              {settings}
            </>
          )
        }
      />
    ) : null

  // 页码和游标共用同一行为。手机卡片随页面滚动，表体本身可能没有滚动条。
  // 只响应用户翻页，保留轮询和刷新时的阅读位置。
  function changePage(change: () => void) {
    change()
    const body = wrap.current
    body?.scrollTo?.({ top: 0 })
    if (phone && !inDrawer) body?.scrollIntoView?.({ block: 'start', inline: 'nearest' })
  }

  // 一条也没有，或正文里一眼数得完的小表，不再写“共 N 条”
  const few = rows.length === 0 ? page === 1 : inset && !onPageChange && rows.length <= 10
  const quiet = few && !refreshInFoot && !footExtra && !(cursor?.hasPrev || cursor?.hasNext)
  const foot =
    noFoot || failed || quiet ? null : (
      <div
        data-table-foot=""
        className={cn(
          'flex min-h-12 shrink-0 flex-wrap items-center gap-x-4 gap-y-2 border-t py-2 text-13 text-muted-foreground',
          inset ? 'px-3 max-md:px-0' : cn(inDrawer ? 'px-6' : 'px-5', 'max-md:px-4'),
        )}
      >
        <span className="tabular-nums">
          {!cursor && !!onPageChange && rows.length > 0 && !phone && (total ?? 0) > pageSize && (
            <span>
              {msg.common.rowsShown(
                formatNumber((page - 1) * pageSize + 1),
                formatNumber((page - 1) * pageSize + rows.length),
              )}
            </span>
          )}
          <span hidden={firstLoad}>
            {cursor && (cursor.hasPrev || cursor.hasNext)
              ? msg.common.pageRows(formatNumber(rows.length))
              : msg.common.total(formatNumber(total ?? rows.length))}
          </span>
        </span>
        {refreshInFoot && toolbar?.onRefresh && (
          <RefreshButton onRefresh={toolbar.onRefresh} refreshing={toolbar.refreshing} />
        )}
        {edges.below > 0 && !phone && (
          <span aria-hidden className="tabular-nums">
            {msg.common.rowsBelow(formatNumber(edges.below))}
          </span>
        )}
        {footExtra}
        {cursor ? (
          (cursor.hasPrev || cursor.hasNext) && (
            <span className="ml-auto flex gap-2">
              <Button
                variant="outline"
                size="sm"
                disabled={!cursor.hasPrev}
                onClick={() => changePage(cursor.onPrev)}
              >
                <ChevronLeft aria-hidden />
                {msg.common.prevPage}
              </Button>
              <Button
                variant="outline"
                size="sm"
                disabled={!cursor.hasNext}
                onClick={() => changePage(cursor.onNext)}
              >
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
            onChange={(p, size) => changePage(() => onPageChange(p, size))}
          />
        ) : null}
      </div>
    )

  const frame = (
    <div
      data-table-frame={variant}
      className={cn(
        'flex min-w-0 flex-col',
        inset && 'shrink-0',
        !byContent && 'min-h-0 flex-1',
        !inDrawer && !byContent && 'flow:min-h-fit',
      )}
    >
      {head}
      {!!query.error && !failed && (
        <div className="px-5 pb-3 max-md:px-4">
          <Notice
            type="warning"
            title={msg.common.staleRows}
            action={
              <Button
                variant="outline"
                size="sm"
                loading={query.isFetching}
                onClick={() => void query.refetch()}
              >
                {msg.common.retry}
              </Button>
            }
          >
            {errorText(query.error)}
          </Notice>
        </div>
      )}
      {notice && (
        <div
          className={cn('space-y-2 pb-3 empty:hidden', !inset && 'px-5 max-md:px-4 max-md:pt-2')}
        >
          {notice}
        </div>
      )}
      {query.isFetching && !firstLoad && (
        <div
          className="relative z-30 h-0 shrink-0"
          role="progressbar"
          aria-label={msg.common.loading}
        >
          <div className="h-0.5 bg-primary motion-safe:animate-pulse" />
        </div>
      )}
      <div
        ref={wrap}
        aria-busy={query.isFetching || undefined}
        data-table-scroll=""
        data-edge-left={edges.left ? '' : undefined}
        data-edge-right={edges.right ? '' : undefined}
        className={cn(
          'relative flex min-w-0 flex-col overflow-auto',
          !byContent && 'min-h-0 flex-1',
          !inDrawer && !byContent && 'flow:min-h-fit flow:flex-none',
        )}
      >
        {table}
      </div>
      {edges.below > 0 && !edges.left && !edges.right && !phone && (
        // 最后露出来的一行渐隐，说明下面还有；不挡点击。有横向滚动条时不画，免得盖住它
        <div aria-hidden className="relative z-20 h-0 shrink-0">
          <div className="table-more pointer-events-none absolute inset-x-0 bottom-0 h-6" />
        </div>
      )}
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
  'sticky top-0 z-10 h-10 border-b border-border bg-well text-left text-13 font-medium text-muted-foreground [[data-table-frame=inset]_&]:border-transparent [[data-table-frame=inset]_&]:first:rounded-l-md [[data-table-frame=inset]_&]:last:rounded-r-md'
/** 左栏自己有底色，里面的小表不再铺白 */
const bodyCell =
  'border-b border-table-border bg-card align-middle transition-colors duration-100 group-hover/row:bg-table-hover group-data-[selected]/row:bg-selected [[data-split-pane=side]_&]:bg-transparent'
const align = (c: { align?: string }) =>
  c.align === 'right' ? 'text-right tabular-nums' : c.align === 'center' ? 'text-center' : undefined

/** 滚动区下边沿以下还有几行。行的位置从上到下递增，二分查找第一行看不见的。 */
function rowsBelow(el: HTMLElement) {
  const bottom = el.scrollTop + el.clientHeight
  if (el.scrollHeight - bottom < 2) return 0
  const rows = el.querySelectorAll<HTMLElement>('tbody > tr[data-row-key]')
  let lo = 0
  let hi = rows.length
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    // 露出大半行就算看得见
    if (rows[mid].offsetTop + rows[mid].offsetHeight * 0.6 <= bottom) lo = mid + 1
    else hi = mid
  }
  return rows.length - lo
}

/** 左右还有没滚到的内容：钉住的列在那一侧画一条分界；下面还有几行：写在合计旁边。 */
function useScrollEdges(ref: React.RefObject<HTMLElement | null>) {
  const [edges, setEdges] = React.useState({ left: false, right: false, below: 0 })
  React.useEffect(() => {
    const el = ref.current
    if (!el) return
    const read = () => {
      const left = el.scrollLeft > 1
      const right = el.scrollLeft + el.clientWidth < el.scrollWidth - 1
      const below = rowsBelow(el)
      setEdges((prev) =>
        prev.left === left && prev.right === right && prev.below === below
          ? prev
          : { left, right, below },
      )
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
