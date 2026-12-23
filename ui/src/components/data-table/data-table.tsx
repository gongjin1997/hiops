import {
  flexRender,
  getCoreRowModel,
  getExpandedRowModel,
  useReactTable,
  type ColumnDef,
  type ColumnSizingState,
  type ExpandedState,
  type Header,
  type Row,
  type RowSelectionState,
  type SortingState as TSortingState,
  type Updater,
  type VisibilityState,
} from '@tanstack/react-table'
import {
  ArrowDown,
  ArrowUp,
  ChevronRight,
  ChevronsUpDown,
  Columns3,
  GripVertical,
  RefreshCw,
  Rows3,
  Rows4,
  X,
} from 'lucide-react'
import * as React from 'react'
import { EmptyState, ErrorState } from '@/components/common/states'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Checkbox } from '@/components/ui/checkbox'
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Skeleton } from '@/components/ui/misc'
import {
  Table,
  TableBody,
  TableCell,
  TableFooter,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { Tooltip } from '@/components/ui/tooltip'
import { cn } from '@/lib/utils'
import { usePreferences } from '@/stores/preferences'
import { Pagination } from './pagination'
import type { PaginationState, SelectionState, SortingState } from './types'
import './types'

export interface DataTableProps<T> {
  /** 表格 id，用来记住用户隐藏了哪些列 */
  tableId?: string
  /** 列定义。放在模块顶层或用 useMemo 包起来，每次渲染都新建会让单元格反复重新挂载 */
  columns: ColumnDef<T, any>[] // eslint-disable-line @typescript-eslint/no-explicit-any
  data?: T[]
  getRowId?: (row: T) => string
  /** 首次加载 */
  loading?: boolean
  /** 后台刷新中（保留旧数据，顶部显示细进度条） */
  fetching?: boolean
  error?: unknown
  onRetry?: () => void
  /** 服务端分页 */
  pagination?: PaginationState
  /** 服务端排序 */
  sorting?: SortingState
  /** 行选择，传入后自动加勾选列 */
  selection?: SelectionState
  /** 批量操作，有选中行时显示 */
  batchActions?: (ids: string[], clear: () => void) => React.ReactNode
  /** 工具栏上方的一行，常放状态页签（全部 / 运行中 / 已停止…） */
  tabs?: React.ReactNode
  /** 工具栏左侧：搜索、筛选 */
  toolbar?: React.ReactNode
  /** 工具栏右侧：新建、导入导出。页面级按钮都放这里，跟着它操作的列表走，不单独占一行 */
  actions?: React.ReactNode
  /** 提供后显示刷新按钮 */
  onRefresh?: () => void
  onRowClick?: (row: T) => void
  /** 空数据时显示的内容 */
  empty?: React.ReactNode
  /** 表格最下面的一行，例如“再看更早的” */
  footer?: React.ReactNode
  className?: string
  /** 不包裹卡片 */
  bare?: boolean
  /** 隐藏列设置/密度按钮 */
  hideViewOptions?: boolean
  /** 撑满父容器的高度（配合 Page fill="screen"），表头固定，表格在内部滚动 */
  fill?: boolean
  /** 可展开的行：返回展开后显示在这一行下面的内容（子任务、明细、日志…）。传了就在最前面加一列展开按钮 */
  renderExpanded?: (row: T) => React.ReactNode
  /** 哪些行可以展开，默认都可以 */
  canExpand?: (row: T) => boolean
  /**
   * 手机上（宽度小于 640）改成一行一张卡片：返回卡片的主体内容，固定在右侧的操作列会放到卡片右上角。
   * 列很多的表格在手机上横向滚动时，中间的列总会被固定列挡住一半，卡片更好读。不传就一直用表格。
   */
  mobileCard?: (row: T) => React.ReactNode
  /**
   * 树形表格：返回这一行的子行（菜单管理、部门树）。第一列前面会出现展开按钮和缩进。
   * 和 renderExpanded 二选一。
   */
  getSubRows?: (row: T) => T[] | undefined
  /** 树形表格默认全部展开 */
  defaultExpanded?: boolean
  /** 合计行：返回每列（按列 id）要显示的内容，第一列没给时显示“合计” */
  summary?: (rows: T[]) => Record<string, React.ReactNode>
  /** 拖动表头右边缘调整列宽；有 tableId 时记在本机，双击边缘恢复默认 */
  resizable?: boolean
  /** 拖动排序：传了就在最前面加一列把手。鼠标拖动，或焦点在把手上按上下方向键 */
  onReorder?: (from: number, to: number) => void
  /**
   * 虚拟滚动：只渲染看得到的行，上万行也不卡。行高必须固定；不在 fill 模式下时用 height 限定表格高度。
   * 开启后不支持展开行、合并单元格和手机卡片。
   */
  virtual?: { rowHeight: number; height?: number }
  /** 单元格之间加竖线：表头分组、合并单元格的报表更好读 */
  bordered?: boolean
}

// eslint-disable-next-line @typescript-eslint/no-explicit-any
type AnyCol<T> = ColumnDef<T, any> & { columns?: AnyCol<T>[]; accessorKey?: string }

function colId<T>(c: AnyCol<T>) {
  return (c.id ?? c.accessorKey) as string | undefined
}

/** 嵌套的表头分组拍平成叶子列 */
function leafColumns<T>(cols: AnyCol<T>[]): AnyCol<T>[] {
  return cols.flatMap((c) => (c.columns ? leafColumns(c.columns) : [c]))
}

/** 树形表格：在第一列的内容前面加缩进和展开按钮 */
function withTreeToggle<T>(col: AnyCol<T>): AnyCol<T> {
  if (col.columns)
    return {
      ...col,
      columns: [withTreeToggle(col.columns[0]), ...col.columns.slice(1)],
    } as AnyCol<T>
  const inner = col.cell
  return {
    ...col,
    cell: (ctx: Parameters<Exclude<AnyCol<T>['cell'], string | undefined>>[0]) => {
      const row = ctx.row
      const content = inner ? flexRender(inner, ctx) : (ctx.getValue() as React.ReactNode)
      return (
        <div className="flex items-center gap-1" style={{ paddingLeft: row.depth * 20 }}>
          {row.getCanExpand() ? (
            <button
              type="button"
              aria-label={row.getIsExpanded() ? '收起' : '展开'}
              aria-expanded={row.getIsExpanded()}
              onClick={(e) => {
                e.stopPropagation()
                row.toggleExpanded()
              }}
              className="-ml-1 flex size-6 shrink-0 items-center justify-center rounded text-muted-foreground transition-colors hover:bg-accent hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/40"
            >
              <ChevronRight
                className={cn(
                  'size-4 transition-transform duration-200',
                  row.getIsExpanded() && 'rotate-90',
                )}
              />
            </button>
          ) : (
            <span className="-ml-1 w-6 shrink-0" aria-hidden />
          )}
          <div className="min-w-0 flex-1">{content}</div>
        </div>
      )
    },
  } as AnyCol<T>
}

function headerTitle<T>(c: ColumnDef<T, unknown>) {
  return c.meta?.title ?? (typeof c.header === 'string' ? c.header : undefined)
}

/**
 * 数据表格：服务端分页、排序、行选择、批量操作、列显示设置、密度切换、加载/空/错误状态。
 * 典型用法见 src/modules/hosts/hosts-page.tsx。
 */
export function DataTable<T>({
  tableId,
  columns: rawColumns,
  data,
  getRowId,
  loading,
  fetching,
  error,
  onRetry,
  pagination,
  sorting,
  selection,
  batchActions,
  tabs,
  toolbar,
  actions,
  onRefresh,
  onRowClick,
  empty,
  footer,
  className,
  bare,
  hideViewOptions,
  fill,
  renderExpanded,
  canExpand,
  mobileCard,
  getSubRows,
  defaultExpanded,
  summary,
  resizable,
  onReorder,
  virtual,
  bordered,
}: DataTableProps<T>) {
  const [expanded, setExpanded] = React.useState<Set<string>>(() => new Set())
  // 列定义只在结构变化时重建：展开状态和回调走 ref，否则每次渲染单元格都会被重新挂载（焦点丢失、勾选框闪动）
  const expandedRef = React.useRef(expanded)
  expandedRef.current = expanded
  const canExpandRef = React.useRef(canExpand)
  canExpandRef.current = canExpand
  const expandable = !!renderExpanded
  const selectable = !!selection
  const toggleExpanded = React.useCallback((id: string) => {
    setExpanded((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }, [])
  const density = usePreferences((s) => s.density)
  const setDensity = usePreferences((s) => s.setDensity)
  const hiddenMap = usePreferences((s) => s.hiddenColumns)
  const setHidden = usePreferences((s) => s.setHiddenColumns)

  const tree = !!getSubRows
  const reorderable = !!onReorder
  const reorderRef = React.useRef(onReorder)
  reorderRef.current = onReorder

  const columns = React.useMemo<ColumnDef<T, unknown>[]>(() => {
    const prep = (c: AnyCol<T>): AnyCol<T> =>
      ({
        enableSorting: false,
        ...c,
        header: c.header ?? headerTitle(c),
        ...(c.columns ? { columns: c.columns.map(prep) } : {}),
      }) as AnyCol<T>
    let cols = (rawColumns as AnyCol<T>[]).map(prep) as ColumnDef<T, unknown>[]
    if (tree && cols.length) cols = [withTreeToggle(cols[0] as AnyCol<T>), ...cols.slice(1)]
    const expander: ColumnDef<T, unknown> | null = expandable
      ? {
          id: '__expand',
          enableSorting: false,
          meta: { alwaysVisible: true, className: 'w-9 pr-0', headerClassName: 'w-9 pr-0' },
          header: () => <span className="sr-only">展开</span>,
          cell: ({ row }) => {
            if (canExpandRef.current && !canExpandRef.current(row.original)) return null
            const open = expandedRef.current.has(row.id)
            return (
              <button
                type="button"
                aria-label={open ? '收起' : '展开'}
                aria-expanded={open}
                onClick={(e) => {
                  e.stopPropagation()
                  toggleExpanded(row.id)
                }}
                className="-ml-1 flex size-7 items-center justify-center rounded-md text-muted-foreground transition-colors hover:bg-accent hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/40"
              >
                <ChevronRight
                  className={cn('size-4 transition-transform duration-200', open && 'rotate-90')}
                />
              </button>
            )
          },
        }
      : null
    if (expander) cols.unshift(expander)
    if (reorderable) {
      cols.unshift({
        id: '__drag',
        enableSorting: false,
        enableResizing: false,
        size: 36,
        meta: { alwaysVisible: true, className: 'w-9 pr-0', headerClassName: 'w-9 pr-0' },
        header: () => <span className="sr-only">拖动排序</span>,
        cell: ({ row }) => (
          <button
            type="button"
            data-drag-handle={row.id}
            aria-label={`拖动排序，第 ${row.index + 1} 行。按上下方向键移动`}
            onClick={(e) => e.stopPropagation()}
            onKeyDown={(e) => {
              const to =
                e.key === 'ArrowUp' ? row.index - 1 : e.key === 'ArrowDown' ? row.index + 1 : -1
              if (to < 0) return
              e.preventDefault()
              reorderRef.current?.(row.index, to)
              // 列表重新渲染后把焦点放回这一行的把手
              requestAnimationFrame(() =>
                document
                  .querySelector<HTMLButtonElement>(`[data-drag-handle="${row.id}"]`)
                  ?.focus(),
              )
            }}
            className="-ml-1 flex size-7 cursor-grab items-center justify-center rounded-md text-muted-foreground transition-colors hover:bg-accent hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/40 active:cursor-grabbing"
          >
            <GripVertical className="size-4" />
          </button>
        ),
      })
    }
    if (!selectable) return cols
    const select: ColumnDef<T, unknown> = {
      id: '__select',
      enableSorting: false,
      meta: { alwaysVisible: true, className: 'w-10 pr-0', headerClassName: 'w-10 pr-0' },
      header: ({ table }) => (
        <Checkbox
          aria-label="全选本页"
          checked={
            table.getIsAllPageRowsSelected()
              ? true
              : table.getIsSomePageRowsSelected()
                ? 'indeterminate'
                : false
          }
          onCheckedChange={(v) => table.toggleAllPageRowsSelected(!!v)}
        />
      ),
      cell: ({ row }) => (
        <Checkbox
          aria-label="选择此行"
          checked={row.getIsSelected()}
          onClick={(e) => e.stopPropagation()}
          onCheckedChange={(v) => row.toggleSelected(!!v)}
        />
      ),
    }
    return [select, ...cols]
  }, [rawColumns, selectable, expandable, toggleExpanded, tree, reorderable])

  const leafDefs = React.useMemo(() => leafColumns(columns as AnyCol<T>[]), [columns])

  const columnVisibility = React.useMemo<VisibilityState>(() => {
    const vis: VisibilityState = {}
    const hidden = tableId ? hiddenMap[tableId] : undefined
    for (const c of leafDefs) {
      const id = colId(c)
      if (!id) continue
      vis[id] = hidden ? !hidden.includes(id) : !c.meta?.defaultHidden
    }
    return vis
  }, [leafDefs, hiddenMap, tableId])

  // 列宽：有 tableId 时记在偏好里，否则只在本页有效
  const savedSizes = usePreferences((s) => (tableId ? s.columnSizes[tableId] : undefined))
  const setColumnSizes = usePreferences((s) => s.setColumnSizes)
  const [localSizes, setLocalSizes] = React.useState<ColumnSizingState>({})
  const columnSizing = (tableId ? savedSizes : localSizes) ?? {}
  const [treeExpanded, setTreeExpanded] = React.useState<ExpandedState>(defaultExpanded ? true : {})

  const rowSelection = React.useMemo<RowSelectionState>(() => {
    const s: RowSelectionState = {}
    selection?.selected.forEach((id) => (s[id] = true))
    return s
  }, [selection?.selected])

  const sortingState: TSortingState = sorting?.sort
    ? [{ id: sorting.sort, desc: sorting.order === 'desc' }]
    : []

  // eslint-disable-next-line react-hooks/incompatible-library -- TanStack Table 返回可变对象，React Compiler 会跳过这个组件，属正常情况
  const table = useReactTable<T>({
    data: data ?? [],
    columns,
    getRowId: getRowId ? (r) => getRowId(r) : undefined,
    getCoreRowModel: getCoreRowModel(),
    getSubRows: getSubRows ? (r) => getSubRows(r) : undefined,
    getExpandedRowModel: tree ? getExpandedRowModel() : undefined,
    onExpandedChange: setTreeExpanded,
    manualPagination: true,
    manualSorting: true,
    enableRowSelection: !!selection,
    enableColumnResizing: !!resizable,
    columnResizeMode: 'onChange',
    defaultColumn: { minSize: 60 },
    onColumnSizingChange: (u: Updater<ColumnSizingState>) => {
      const next = typeof u === 'function' ? u(columnSizing) : u
      if (tableId) setColumnSizes(tableId, Object.keys(next).length ? next : undefined)
      else setLocalSizes(next)
    },
    state: {
      columnVisibility,
      rowSelection,
      sorting: sortingState,
      expanded: treeExpanded,
      columnSizing,
    },
    onColumnVisibilityChange: (u: Updater<VisibilityState>) => {
      if (!tableId) return
      const next = typeof u === 'function' ? u(columnVisibility) : u
      setHidden(
        tableId,
        Object.keys(next).filter((k) => next[k] === false),
      )
    },
    onRowSelectionChange: (u: Updater<RowSelectionState>) => {
      if (!selection) return
      const next = typeof u === 'function' ? u(rowSelection) : u
      selection.onChange(Object.keys(next).filter((k) => next[k]))
    },
    onSortingChange: (u: Updater<TSortingState>) => {
      if (!sorting) return
      const next = typeof u === 'function' ? u(sortingState) : u
      sorting.onChange(next[0]?.id, next[0] ? (next[0].desc ? 'desc' : 'asc') : undefined)
    },
  })

  // 横向能滚动时才给固定列加阴影，提示后面还有内容
  const scrollRef = React.useRef<HTMLDivElement>(null)
  const [edge, setEdge] = React.useState({ left: false, right: false })
  const measure = React.useCallback(() => {
    const el = scrollRef.current
    if (!el) return
    const left = el.scrollLeft > 1
    const right = el.scrollLeft + el.clientWidth < el.scrollWidth - 1
    setEdge((e) => (e.left === left && e.right === right ? e : { left, right }))
  }, [])
  React.useEffect(() => {
    const el = scrollRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    if (el.firstElementChild) ro.observe(el.firstElementChild)
    return () => ro.disconnect()
  }, [measure])
  // fill 模式下表格比可用高度长时，把滚动区截在整行的边上，底部不露半行；多出来的不到一行的空间留在分页上方
  const slotRef = React.useRef<HTMLDivElement>(null)
  const [snapH, setSnapH] = React.useState<number>()
  React.useLayoutEffect(() => {
    const slot = slotRef.current
    const el = scrollRef.current
    if (!fill || virtual || !slot || !el || typeof ResizeObserver === 'undefined') return
    const snap = () => {
      if (!window.matchMedia('(min-width: 1024px)').matches) return setSnapH(undefined)
      const avail = slot.clientHeight
      const table = el.querySelector('table')
      const body = el.querySelector('tbody')
      if (!table || !body || table.offsetHeight <= avail + 1) return setSnapH(undefined)
      const top = table.getBoundingClientRect().top
      let cut = 0
      for (const tr of Array.from(body.children) as HTMLElement[]) {
        const bottom = tr.getBoundingClientRect().bottom - top
        if (bottom > avail + 0.5) break
        cut = bottom
      }
      // 至少留表头加两行，空间太小时不截
      const h = cut > 0 ? Math.ceil(cut) : undefined
      setSnapH((x) => (x === h ? x : h))
    }
    snap()
    const ro = new ResizeObserver(snap)
    ro.observe(slot)
    const t = el.querySelector('table')
    if (t) ro.observe(t)
    return () => ro.disconnect()
  })
  const stickyRightShadow = edge.right
    ? 'shadow-[inset_1px_0_0_hsl(var(--border)),-10px_0_14px_-10px_rgb(0_0_0/0.22)]'
    : ''
  const stickyLeftShadow = edge.left
    ? 'shadow-[inset_-1px_0_0_hsl(var(--border)),10px_0_14px_-10px_rgb(0_0_0/0.22)]'
    : ''

  const rows = table.getRowModel().rows
  const visibleCount = table.getVisibleLeafColumns().length

  // 虚拟滚动：根据滚动位置算出要渲染的行
  const [scrollTop, setScrollTop] = React.useState(0)
  const [viewport, setViewport] = React.useState(600)
  React.useEffect(() => {
    if (!virtual) return
    const el = scrollRef.current
    if (!el) return
    const update = () => setViewport(el.clientHeight || 600)
    update()
    if (typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(update)
    ro.observe(el)
    return () => ro.disconnect()
  }, [virtual])
  const overscan = 8
  const vStart = virtual ? Math.max(0, Math.floor(scrollTop / virtual.rowHeight) - overscan) : 0
  const vEnd = virtual
    ? Math.min(rows.length, Math.ceil((scrollTop + viewport) / virtual.rowHeight) + overscan)
    : rows.length
  const shownRows = virtual ? rows.slice(vStart, vEnd) : rows

  // 拖动排序
  const [dragFrom, setDragFrom] = React.useState<number | null>(null)
  const [dragOver, setDragOver] = React.useState<number | null>(null)
  const armedRef = React.useRef(false)
  const selectedCount = selection?.selected.length ?? 0
  const cellPad = density === 'compact' ? 'py-1.5' : 'py-2.5'
  const hideable = table
    .getAllLeafColumns()
    .filter((c) => !c.columnDef.meta?.alwaysVisible && c.id !== '__select')

  const toolbarRow =
    toolbar || actions || onRefresh || (!hideViewOptions && tableId) ? (
      <div className="flex flex-wrap items-center gap-2 px-3 py-3">
        {/* 手机上：搜索筛选占一整行；刷新、列设置靠左，业务按钮靠右，同一行 */}
        <div
          className={cn(
            'flex min-w-0 flex-1 flex-wrap items-center gap-2',
            actions && 'max-sm:basis-full',
          )}
        >
          {toolbar}
        </div>
        <div
          className={cn(
            'ml-auto flex flex-wrap items-center justify-end gap-2',
            actions && 'max-sm:w-full',
          )}
        >
          <div className="flex items-center gap-0.5 max-sm:mr-auto">
            {onRefresh && (
              <Tooltip content="刷新">
                <Button variant="quiet" size="icon" aria-label="刷新" onClick={onRefresh}>
                  <RefreshCw className={cn(fetching && 'animate-spin')} />
                </Button>
              </Tooltip>
            )}
            {!hideViewOptions && (
              <DropdownMenu>
                <Tooltip content="列表设置">
                  <DropdownMenuTrigger asChild>
                    <Button
                      variant="quiet"
                      size="icon"
                      aria-label="列表设置"
                      className="data-[state=open]:bg-accent"
                    >
                      <Columns3 />
                    </Button>
                  </DropdownMenuTrigger>
                </Tooltip>
                <DropdownMenuContent align="end" className="w-44">
                  <DropdownMenuLabel>行高</DropdownMenuLabel>
                  <DropdownMenuRadioGroup
                    value={density}
                    onValueChange={(v) => setDensity(v as 'comfortable' | 'compact')}
                  >
                    <DropdownMenuRadioItem value="comfortable">
                      <Rows3 />
                      宽松
                    </DropdownMenuRadioItem>
                    <DropdownMenuRadioItem value="compact">
                      <Rows4 />
                      紧凑
                    </DropdownMenuRadioItem>
                  </DropdownMenuRadioGroup>
                  {tableId && hideable.length > 0 && (
                    <>
                      <DropdownMenuSeparator />
                      <DropdownMenuLabel>显示的列</DropdownMenuLabel>
                      {hideable.map((c) => (
                        <DropdownMenuCheckboxItem
                          key={c.id}
                          checked={c.getIsVisible()}
                          onCheckedChange={(v) => c.toggleVisibility(!!v)}
                          onSelect={(e) => e.preventDefault()}
                        >
                          {c.columnDef.meta?.title ?? c.id}
                        </DropdownMenuCheckboxItem>
                      ))}
                    </>
                  )}
                </DropdownMenuContent>
              </DropdownMenu>
            )}
          </div>
          {actions && (onRefresh || !hideViewOptions) && (
            <span className="mx-1 h-5 w-px bg-border max-sm:hidden" aria-hidden />
          )}
          {actions}
        </div>
      </div>
    ) : null

  const body = (
    <>
      {tabs && <div className="border-b px-3">{tabs}</div>}
      {toolbarRow}
      {selection && selectedCount > 0 && (
        <div
          role="status"
          className="flex min-h-12 flex-wrap items-center gap-3 border-y bg-primary-soft px-3 py-2 text-sm"
        >
          <span className="font-medium tabular-nums">已选 {selectedCount} 项</span>
          <Button variant="ghost" size="xs" onClick={() => selection.onChange([])}>
            <X />
            取消选择
          </Button>
          <div className="ml-auto flex flex-wrap items-center gap-2">
            {batchActions?.(selection.selected, () => selection.onChange([]))}
          </div>
        </div>
      )}
      <div
        ref={slotRef}
        className={cn(fill && !virtual && 'lg:flex lg:min-h-0 lg:flex-1 lg:flex-col')}
      >
        <div
          ref={scrollRef}
          onScroll={(e) => {
            measure()
            if (virtual) setScrollTop((e.target as HTMLDivElement).scrollTop)
          }}
          style={
            virtual && !fill
              ? { maxHeight: virtual.height ?? 480, overflowY: 'auto' }
              : snapH
                ? { maxHeight: snapH }
                : undefined
          }
          className={cn(
            'relative overflow-x-auto',
            mobileCard && !virtual && 'max-sm:hidden',
            fill && 'lg:min-h-0 lg:flex-1 lg:overflow-y-auto',
            (toolbarRow || selectedCount > 0) && !(selection && selectedCount > 0) && 'border-t',
          )}
        >
          {fetching && !loading && (
            <div className="absolute inset-x-0 top-0 z-10 h-0.5 animate-pulse bg-primary/60" />
          )}
          <Table
            className={cn(
              'tabular-nums',
              resizable ? 'table-fixed' : 'min-w-max',
              bordered &&
                '[&_td:not(:last-child)]:border-r [&_th:not(:last-child)]:border-r [&_th]:border-b',
            )}
            style={resizable ? { width: table.getTotalSize(), minWidth: '100%' } : undefined}
          >
            <TableHeader
              className={cn(
                // 表头固定：Chrome 88 不支持 thead 吸顶，所以吸在每个单元格上
                fill &&
                  'lg:[&_th]:sticky lg:[&_th]:top-0 lg:[&_th]:z-[2] lg:[&_th]:bg-[hsl(var(--table-head))] lg:[&_th]:shadow-[inset_0_-1px_0_hsl(var(--border))]',
              )}
            >
              {(() => {
                const groups = table.getHeaderGroups()
                // 表头分组时：没有上级分组的列跨多行显示，不出现空白的占位格
                const spanned = new Set<string>()
                return groups.map((hg, gi) => (
                  <TableRow key={hg.id} className="hover:bg-transparent">
                    {hg.headers.map((h) => {
                      if (spanned.has(h.column.id)) return null
                      let rowSpan = 1
                      if (h.isPlaceholder) {
                        spanned.add(h.column.id)
                        rowSpan = groups.length - gi
                      }
                      return (
                        <HeaderCell
                          key={h.id}
                          header={h}
                          rowSpan={rowSpan > 1 ? rowSpan : undefined}
                          resizable={!!resizable}
                          stickyLeftShadow={stickyLeftShadow}
                          stickyRightShadow={stickyRightShadow}
                        />
                      )
                    })}
                  </TableRow>
                ))
              })()}
            </TableHeader>
            <TableBody>
              {loading ? (
                Array.from({ length: Math.min(pagination?.pageSize ?? 8, 8) }).map((_, i) => (
                  <TableRow key={i} className="hover:bg-transparent">
                    {Array.from({ length: visibleCount }).map((__, j) => (
                      <TableCell key={j} className={cellPad}>
                        <Skeleton
                          className="h-4"
                          style={{
                            width: j === 0 && selection ? 16 : `${50 + ((i * 7 + j * 13) % 40)}%`,
                          }}
                        />
                      </TableCell>
                    ))}
                  </TableRow>
                ))
              ) : error && !data?.length ? (
                <TableRow className="hover:bg-transparent">
                  <TableCell colSpan={visibleCount}>
                    <ErrorState error={error} onRetry={onRetry} />
                  </TableCell>
                </TableRow>
              ) : rows.length === 0 ? (
                <TableRow className="hover:bg-transparent">
                  <TableCell colSpan={visibleCount}>{empty ?? <EmptyState />}</TableCell>
                </TableRow>
              ) : (
                <>
                  {virtual && vStart > 0 && (
                    <tr aria-hidden style={{ height: vStart * virtual.rowHeight }} />
                  )}
                  {shownRows.map((row, i) => (
                    <BodyRow
                      key={row.id}
                      row={row}
                      index={vStart + i}
                      data={data ?? []}
                      cellPad={cellPad}
                      rowHeight={virtual?.rowHeight}
                      tree={tree}
                      onRowClick={onRowClick}
                      expanded={renderExpanded ? expanded.has(row.id) : undefined}
                      renderExpanded={renderExpanded}
                      visibleCount={visibleCount}
                      stickyLeftShadow={stickyLeftShadow}
                      stickyRightShadow={stickyRightShadow}
                      drag={
                        reorderable
                          ? {
                              over:
                                dragOver === row.index &&
                                dragFrom !== null &&
                                dragFrom !== row.index,
                              below: dragFrom !== null && dragFrom < row.index,
                              onPointerDownCapture: (e) => {
                                armedRef.current = !!(e.target as HTMLElement).closest(
                                  '[data-drag-handle]',
                                )
                              },
                              onDragStart: (e) => {
                                if (!armedRef.current) return e.preventDefault()
                                e.dataTransfer.effectAllowed = 'move'
                                e.dataTransfer.setData('text/plain', String(row.index))
                                setDragFrom(row.index)
                              },
                              onDragOver: (e) => {
                                if (dragFrom === null) return
                                e.preventDefault()
                                if (dragOver !== row.index) setDragOver(row.index)
                              },
                              onDrop: (e) => {
                                e.preventDefault()
                                if (dragFrom !== null && dragFrom !== row.index)
                                  onReorder!(dragFrom, row.index)
                                setDragFrom(null)
                                setDragOver(null)
                              },
                              onDragEnd: () => {
                                armedRef.current = false
                                setDragFrom(null)
                                setDragOver(null)
                              },
                            }
                          : undefined
                      }
                    />
                  ))}
                  {virtual && vEnd < rows.length && (
                    <tr aria-hidden style={{ height: (rows.length - vEnd) * virtual.rowHeight }} />
                  )}
                </>
              )}
            </TableBody>
            {summary && !loading && rows.length > 0 && (
              <TableFooter
                className={cn(
                  'bg-[hsl(var(--table-head))]',
                  fill &&
                    'lg:[&_td]:sticky lg:[&_td]:bottom-0 lg:[&_td]:z-[2] lg:[&_td]:bg-[hsl(var(--table-head))] lg:[&_td]:shadow-[inset_0_1px_0_hsl(var(--border))]',
                )}
              >
                <TableRow className="hover:bg-transparent">
                  {(() => {
                    const values = summary(data ?? [])
                    const leaves = table.getVisibleLeafColumns()
                    const firstData = leaves.findIndex((c) => !c.id.startsWith('__'))
                    return leaves.map((c, i) => {
                      const meta = c.columnDef.meta
                      const v = values[c.id] ?? (i === firstData ? '合计' : null)
                      return (
                        <TableCell
                          key={c.id}
                          className={cn(
                            cellPad,
                            'font-medium',
                            meta?.align === 'right' && 'text-right',
                            meta?.align === 'center' && 'text-center',
                            meta?.sticky === 'right' &&
                              'sticky right-0 bg-[hsl(var(--table-head))]',
                            meta?.sticky === 'left' && 'sticky left-0 bg-[hsl(var(--table-head))]',
                          )}
                        >
                          {v}
                        </TableCell>
                      )
                    })
                  })()}
                </TableRow>
              </TableFooter>
            )}
          </Table>
          {reorderable && (
            <div aria-live="polite" className="sr-only">
              {dragFrom !== null ? `正在拖动第 ${dragFrom + 1} 行` : ''}
            </div>
          )}
        </div>
      </div>
      {mobileCard && !virtual && (
        <ul
          className={cn('divide-y sm:hidden', (toolbarRow || selectedCount > 0) && 'border-t')}
          aria-label="列表"
        >
          {loading ? (
            Array.from({ length: 5 }).map((_, i) => (
              <li key={i} className="space-y-2 px-4 py-3.5">
                <Skeleton className="h-4 w-1/2" />
                <Skeleton className="h-3 w-3/4" />
              </li>
            ))
          ) : error && !data?.length ? (
            <li className="p-4">
              <ErrorState error={error} onRetry={onRetry} />
            </li>
          ) : rows.length === 0 ? (
            <li className="p-4">{empty ?? <EmptyState />}</li>
          ) : (
            rows.map((row) => {
              const actionCell = row
                .getVisibleCells()
                .find((c) => c.column.columnDef.meta?.sticky === 'right')
              return (
                <li
                  key={row.id}
                  className={cn(
                    'flex items-start gap-3 px-4 py-3.5',
                    onRowClick && 'cursor-pointer active:bg-[hsl(var(--table-hover))]',
                  )}
                  onClick={onRowClick ? () => onRowClick(row.original) : undefined}
                >
                  <div className="min-w-0 flex-1">{mobileCard(row.original)}</div>
                  {actionCell && (
                    <div className="-mr-1 shrink-0" onClick={(e) => e.stopPropagation()}>
                      {flexRender(actionCell.column.columnDef.cell, actionCell.getContext())}
                    </div>
                  )}
                </li>
              )
            })
          )}
        </ul>
      )}
      {pagination && pagination.total > 0 && (
        <div className="border-t px-3 py-2.5">
          <Pagination {...pagination} />
        </div>
      )}
      {footer && <div className="border-t p-1.5">{footer}</div>}
    </>
  )

  return bare ? (
    <div className={cn(fill && 'flex min-h-0 flex-col lg:flex-1', className)}>{body}</div>
  ) : (
    <Card className={cn('overflow-hidden', fill && 'flex min-h-0 flex-col lg:flex-1', className)}>
      {body}
    </Card>
  )
}

/* ---------- 表头单元格：排序、固定列、拖动调整列宽 ---------- */

function HeaderCell<T>({
  header: h,
  rowSpan,
  resizable,
  stickyLeftShadow,
  stickyRightShadow,
}: {
  header: Header<T, unknown>
  rowSpan?: number
  resizable: boolean
  stickyLeftShadow: string
  stickyRightShadow: string
}) {
  const meta = h.column.columnDef.meta
  const isGroup = h.subHeaders.length > 0
  const canSort = !isGroup && h.column.getCanSort()
  const sorted = isGroup ? false : h.column.getIsSorted()
  const canResize = resizable && !isGroup && h.column.getCanResize()
  const title = headerTitle(h.column.columnDef)
  return (
    <TableHead
      colSpan={h.colSpan > 1 ? h.colSpan : undefined}
      rowSpan={rowSpan}
      aria-sort={
        sorted === 'asc'
          ? 'ascending'
          : sorted === 'desc'
            ? 'descending'
            : canSort
              ? 'none'
              : undefined
      }
      style={{
        width: resizable
          ? h.getSize()
          : h.column.columnDef.size !== 150
            ? h.column.columnDef.size
            : undefined,
      }}
      className={cn(
        'relative',
        isGroup && 'text-center',
        meta?.align === 'right' && 'text-right',
        meta?.align === 'center' && 'text-center',
        meta?.sticky === 'right' &&
          cn(
            'sticky right-0 z-[1] bg-[hsl(var(--table-head))] transition-shadow lg:z-[3]',
            stickyRightShadow,
          ),
        meta?.sticky === 'left' &&
          cn('sticky left-0 z-[1] bg-[hsl(var(--table-head))] transition-shadow', stickyLeftShadow),
        meta?.headerClassName,
      )}
    >
      {canSort ? (
        <button
          type="button"
          aria-label={`按${title ?? ''}排序`}
          className={cn(
            '-ml-1 inline-flex items-center gap-1 rounded px-1 py-0.5 transition-colors hover:bg-accent hover:text-foreground [@media(pointer:coarse)]:min-h-9',
            sorted && 'text-foreground',
          )}
          onClick={() => {
            // 升序 → 降序 → 取消
            if (!sorted) h.column.toggleSorting(false)
            else if (sorted === 'asc') h.column.toggleSorting(true)
            else h.column.clearSorting()
          }}
        >
          {flexRender(h.column.columnDef.header, h.getContext())}
          {sorted === 'asc' ? (
            <ArrowUp className="size-3.5" />
          ) : sorted === 'desc' ? (
            <ArrowDown className="size-3.5" />
          ) : (
            <ChevronsUpDown className="size-3.5 opacity-40" />
          )}
        </button>
      ) : h.column.id === 'actions' && h.column.columnDef.header === undefined ? (
        // 操作列没写表头时统一显示“操作”，各列表一致
        '操作'
      ) : (
        flexRender(h.column.columnDef.header, h.getContext())
      )}
      {canResize && (
        <div
          role="separator"
          aria-orientation="vertical"
          aria-label={`调整“${title ?? h.column.id}”列宽，左右方向键调整，双击恢复默认`}
          aria-valuenow={Math.round(h.getSize())}
          tabIndex={0}
          onMouseDown={h.getResizeHandler()}
          onTouchStart={h.getResizeHandler()}
          onDoubleClick={() => h.column.resetSize()}
          onClick={(e) => e.stopPropagation()}
          onKeyDown={(e) => {
            const step = e.shiftKey ? 48 : 16
            const d = e.key === 'ArrowLeft' ? -step : e.key === 'ArrowRight' ? step : 0
            if (!d) return
            e.preventDefault()
            const min = h.column.columnDef.minSize ?? 60
            h.getContext().table.setColumnSizing((prev) => ({
              ...prev,
              [h.column.id]: Math.max(min, h.getSize() + d),
            }))
          }}
          className={cn(
            'group/resize absolute inset-y-0 -right-1.5 z-[4] flex w-3 cursor-col-resize touch-none select-none justify-center focus-visible:outline-none',
          )}
        >
          <span
            className={cn(
              'h-full w-px bg-transparent transition-colors group-hover/resize:bg-primary/60 group-focus-visible/resize:bg-primary',
              h.column.getIsResizing() && 'bg-primary',
            )}
          />
        </div>
      )}
    </TableHead>
  )
}

/* ---------- 一行：合并单元格、拖动排序、展开内容 ---------- */

interface DragHandlers {
  over: boolean
  below: boolean
  onPointerDownCapture: (e: React.PointerEvent) => void
  onDragStart: (e: React.DragEvent) => void
  onDragOver: (e: React.DragEvent) => void
  onDrop: (e: React.DragEvent) => void
  onDragEnd: () => void
}

function BodyRow<T>({
  row,
  index,
  data,
  cellPad,
  rowHeight,
  tree,
  onRowClick,
  expanded,
  renderExpanded,
  visibleCount,
  stickyLeftShadow,
  stickyRightShadow,
  drag,
}: {
  row: Row<T>
  index: number
  data: T[]
  cellPad: string
  rowHeight?: number
  tree: boolean
  onRowClick?: (row: T) => void
  expanded?: boolean
  renderExpanded?: (row: T) => React.ReactNode
  visibleCount: number
  stickyLeftShadow: string
  stickyRightShadow: string
  drag?: DragHandlers
}) {
  return (
    <>
      <TableRow
        aria-expanded={tree && row.getCanExpand() ? row.getIsExpanded() : expanded}
        aria-level={tree ? row.depth + 1 : undefined}
        data-state={row.getIsSelected() ? 'selected' : undefined}
        draggable={drag ? true : undefined}
        onPointerDownCapture={drag?.onPointerDownCapture}
        onDragStart={drag?.onDragStart}
        onDragOver={drag?.onDragOver}
        onDrop={drag?.onDrop}
        onDragEnd={drag?.onDragEnd}
        style={rowHeight ? { height: rowHeight } : undefined}
        className={cn(
          'group',
          onRowClick && 'cursor-pointer',
          drag?.over &&
            (drag.below
              ? 'shadow-[inset_0_-2px_0_hsl(var(--primary))]'
              : 'shadow-[inset_0_2px_0_hsl(var(--primary))]'),
        )}
        onClick={onRowClick ? () => onRowClick(row.original) : undefined}
      >
        {row.getVisibleCells().map((cell) => {
          const meta = cell.column.columnDef.meta
          const span = meta?.rowSpan ? meta.rowSpan(row.original, index, data) : 1
          if (span === 0) return null
          return (
            <TableCell
              key={cell.id}
              rowSpan={span > 1 ? span : undefined}
              className={cn(
                'whitespace-nowrap', // 一格一行，太长的由各列自己截断
                cellPad,
                span > 1 && 'bg-[hsl(var(--card))] align-top',
                meta?.align === 'right' && 'text-right',
                meta?.align === 'center' && 'text-center',
                meta?.sticky === 'right' &&
                  cn(
                    'sticky right-0 bg-[hsl(var(--card))] transition-shadow group-hover:bg-[hsl(var(--table-hover))] group-data-[state=selected]:bg-[hsl(var(--primary-soft))]',
                    stickyRightShadow,
                  ),
                meta?.sticky === 'left' &&
                  cn(
                    'sticky left-0 bg-[hsl(var(--card))] transition-shadow group-hover:bg-[hsl(var(--table-hover))] group-data-[state=selected]:bg-[hsl(var(--primary-soft))]',
                    stickyLeftShadow,
                  ),
                meta?.className,
              )}
            >
              {flexRender(cell.column.columnDef.cell, cell.getContext())}
            </TableCell>
          )
        })}
      </TableRow>
      {renderExpanded && expanded && (
        <TableRow className="bg-muted/50 hover:bg-muted/50">
          <TableCell colSpan={visibleCount} className="px-0 py-0">
            <div className="py-3 pl-12 pr-4 duration-150 animate-in fade-in-0 slide-in-from-top-1">
              {renderExpanded(row.original)}
            </div>
          </TableCell>
        </TableRow>
      )}
    </>
  )
}
