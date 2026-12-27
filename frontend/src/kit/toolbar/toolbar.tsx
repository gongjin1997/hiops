import { ChevronDown, ListFilter, RefreshCw, Search } from 'lucide-react'
import * as React from 'react'
import { createPortal } from 'react-dom'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { msg } from '@/i18n'
import { useElementWidth } from '@/lib/compat/useElementWidth'
import { usePhone } from '@/lib/compat/useMedia'
import { formatNumber, formatTime, timeHint } from '@/lib/format'
import { useDisplayTimezone } from '@/lib/format/site'
import { cn } from '@/lib/utils'
import { IconButton } from '../display/icon-button'
import { type ActionDef, ActionMenu } from '../overlay/menu'
import { Drawer } from '../overlay/modal'
import { Select } from '../select/select'
import { useBottomBar } from './bottom-bar'

/*
 * 工具栏：左边搜索和筛选，右边更新时间、刷新、表格设置和页面级操作。
 * 没有“查询”按钮，筛选立即生效并写进地址。始终一行：放不下的筛选收进“更多筛选”。
 * 勾选了行时左边换成批量操作，这一行的高度和位置不变。
 */

export interface FilterDef {
  key: string
  /** 字段名：未选时是占位，选中后显示“字段：值” */
  label: string
  options: { value: string; label: React.ReactNode; disabled?: boolean }[]
  value?: string
  onChange: (v: string | undefined) => void
  width?: number
  loading?: boolean
  searchable?: boolean
  /** 必选的范围（产品版本这类决定整页数据的对象）：不能清除，排在最前 */
  required?: boolean
}

/** 收在“更多筛选”里的自定义条件 */
export interface MoreField {
  key: string
  label: string
  /** 条件是否生效，计入按钮上的数字 */
  active: boolean
  node: React.ReactNode
}

export interface BatchAction {
  key: string
  label: React.ReactNode
  onClick: () => void
  danger?: boolean
  disabled?: boolean
}

export interface ToolbarBatch {
  count: number
  unit?: string
  actions: BatchAction[]
  onClear: () => void
}

export interface ToolbarProps {
  search?: { value: string; onChange: (v: string) => void; placeholder: string; width?: number }
  /** 按顺序排，放不下的收进“更多筛选” */
  filters?: FilterDef[]
  moreFilters?: React.ReactNode
  /** 总是收在“更多筛选”里的条件 */
  moreFields?: MoreField[]
  filtered?: boolean
  onReset?: () => void
  /** 数据最后更新时间（毫秒） */
  updatedAt?: number
  onRefresh?: () => void
  refreshing?: boolean
  /** 刷新右边的工具：视图切换等 */
  tools?: React.ReactNode
  /** 页面级操作，主按钮在最右 */
  actions?: React.ReactNode
  /** 筛选后面的其他控件（时间范围等） */
  children?: React.ReactNode
  batch?: ToolbarBatch
  inset?: boolean
}

const SEARCH_WIDTH = 256
const FILTER_WIDTH = 140
const MORE_WIDTH = 124
const GAP = 8
/** “更新于 14:32:08”加上它右边的间距 */
const UPDATED_WIDTH = 104

/** 搜索框：回车或停止输入 300 毫秒后生效；输入法还在组字时不触发。 */
export function SearchInput({
  value,
  onChange,
  placeholder,
  width = SEARCH_WIDTH,
}: {
  value: string
  onChange: (v: string) => void
  placeholder: string
  width?: number | '100%'
}) {
  const [text, setText] = React.useState(value)
  const composing = React.useRef(false)
  const timer = React.useRef<number | undefined>(undefined)
  React.useEffect(() => setText(value), [value])
  React.useEffect(() => () => window.clearTimeout(timer.current), [])
  const commit = (v: string) => {
    window.clearTimeout(timer.current)
    if (v.trim() !== value) onChange(v)
  }
  const later = (v: string) => {
    window.clearTimeout(timer.current)
    timer.current = window.setTimeout(() => commit(v), 300)
  }
  return (
    <Input
      size="sm"
      type="search"
      style={{ width }}
      // 先折叠筛选；没有可折叠的了，搜索框再缩窄，不压到右边的按钮
      wrapperClassName={width === '100%' ? 'shrink-0' : 'min-w-28 shrink'}
      className="[&::-webkit-search-cancel-button]:hidden"
      leading={<Search aria-hidden />}
      clearable
      value={text}
      placeholder={placeholder}
      aria-label={placeholder}
      onChange={(e) => {
        const v = e.target.value
        setText(v)
        if (composing.current) return
        if (v) later(v)
        else commit('')
      }}
      onCompositionStart={() => {
        composing.current = true
      }}
      onCompositionEnd={(e) => {
        composing.current = false
        later(e.currentTarget.value)
      }}
      onEnter={(e) => {
        if (!composing.current) commit(e.currentTarget.value)
      }}
    />
  )
}

/** 下拉筛选：没选时写字段名，选中后写“状态：进行中”，选中即生效。 */
export function FilterSelect({
  label,
  options,
  value,
  onChange,
  width = FILTER_WIDTH,
  loading,
  searchable,
  required,
  block,
}: Omit<FilterDef, 'key'> & { block?: boolean }) {
  return (
    <Select
      size={block ? 'default' : 'sm'}
      style={{ width: block ? '100%' : width }}
      placeholder={label}
      aria-label={label}
      clearable={!required}
      value={value || undefined}
      options={options}
      loading={loading}
      searchable={searchable ?? options.length > 8}
      renderValue={(o) => (
        <>
          <span className="text-muted-foreground">{label + msg.common.colon}</span>
          {o.label ?? o.value}
        </>
      )}
      onChange={(v) => onChange(v || undefined)}
    />
  )
}

function CountDot({ n }: { n: number }) {
  if (!n) return null
  return (
    <span className="min-w-[18px] rounded-full bg-primary px-1 text-center text-2xs font-semibold tabular-nums leading-[18px] text-primary-foreground">
      {n}
    </span>
  )
}

function FilterRow({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="min-w-0">
      <div className="mb-1 text-13 text-muted-foreground">{label}</div>
      {children}
    </div>
  )
}

function FilterFields({ filters, fields }: { filters: FilterDef[]; fields: MoreField[] }) {
  return (
    <>
      {filters.map(({ key, ...f }) => (
        <FilterRow key={key} label={f.label}>
          <FilterSelect {...f} block />
        </FilterRow>
      ))}
      {fields.map((f) => (
        <FilterRow key={f.key} label={f.label}>
          {f.node}
        </FilterRow>
      ))}
    </>
  )
}
const activeCount = (filters: FilterDef[], fields: MoreField[]) =>
  filters.filter((f) => f.value).length + fields.filter((f) => f.active).length

/** “更多筛选”：按钮上的数字是其中已经选了几个。 */
function MoreFilters({ filters, fields }: { filters: FilterDef[]; fields: MoreField[] }) {
  return (
    <Popover>
      <PopoverTrigger asChild>
        <Button variant="outline" size="sm">
          <ListFilter aria-hidden />
          {msg.common.moreFilters}
          <CountDot n={activeCount(filters, fields)} />
        </Button>
      </PopoverTrigger>
      <PopoverContent align="start" className="flex w-72 flex-col gap-3">
        <FilterFields filters={filters} fields={fields} />
      </PopoverContent>
    </Popover>
  )
}

const timeOnly = (at: number, zone: string) => formatTime(at, zone).slice(-8)

/** “更新于 14:32:08”。 */
export function UpdatedAt({ at }: { at?: number }) {
  const zone = useDisplayTimezone()
  if (!at) return null
  return (
    <span
      className="whitespace-nowrap text-xs tabular-nums text-muted-foreground"
      title={timeHint(at, zone)}
    >
      {msg.common.updatedAt(timeOnly(at, zone))}
    </span>
  )
}

export function RefreshButton({
  onRefresh,
  refreshing,
  disabled,
  updatedAt,
}: {
  onRefresh: () => void
  refreshing?: boolean
  disabled?: boolean
  /** 工具栏放不下“更新于”时，把时间写进提示里 */
  updatedAt?: number
}) {
  const zone = useDisplayTimezone()
  return (
    <IconButton
      label={msg.common.refresh}
      tip={
        updatedAt
          ? msg.common.refresh +
            msg.common.titleSep +
            msg.common.updatedAt(timeOnly(updatedAt, zone))
          : undefined
      }
      icon={
        <RefreshCw aria-hidden className={refreshing ? 'motion-safe:animate-spin' : undefined} />
      }
      onClick={onRefresh}
      disabled={disabled}
    />
  )
}

/** 左边除了下拉筛选以外的控件（搜索、时间范围、重置…）一共多宽，按真实尺寸量；搜索框按没缩窄时算。 */
function useFixedWidth(ref: React.RefObject<HTMLElement | null>) {
  const [fixed, setFixed] = React.useState(0)
  // 控件的宽度随内容变，每次渲染都要重新量；量出来一样时 React 不会再渲染，不会循环
  // eslint-disable-next-line react-hooks/exhaustive-deps
  React.useLayoutEffect(() => {
    let sum = 0
    for (const el of Array.from(ref.current?.children ?? []))
      if (!el.hasAttribute('data-fold'))
        sum += (Number(el.getAttribute('data-natural')) || el.getBoundingClientRect().width) + GAP
    setFixed(Math.ceil(sum))
  })
  return fixed
}

const filterWidths = (filters: FilterDef[]) => filters.map((f) => (f.width ?? FILTER_WIDTH) + GAP)
const total = (widths: number[]) => widths.reduce((a, b) => a + b, 0)

/** 剩下的宽度放得下几个下拉筛选；放不下的连同“更多筛选”按钮一起算。 */
function inlineFilters(room: number, filters: FilterDef[], moreShown: boolean): number {
  const widths = filterWidths(filters)
  if (total(widths) + (moreShown ? MORE_WIDTH + GAP : 0) <= room) return filters.length
  let used = MORE_WIDTH + GAP
  let n = 0
  while (n < widths.length && used + widths[n] <= room) used += widths[n++]
  return n
}

const actionWidth = (a: BatchAction) =>
  32 + (typeof a.label === 'string' ? a.label.length : 6) * 14 + GAP

/** 批量操作：放不下的按钮收进“更多”，一个都放不下时全部收进“批量操作”；危险的排在最后。 */
function BatchGroup({
  count,
  unit,
  actions,
  onClear,
  available,
}: ToolbarBatch & { available: number }) {
  const ordered = [...actions.filter((a) => !a.danger), ...actions.filter((a) => a.danger)]
  let inline = ordered.length
  if (available > 0) {
    const room = available - 176
    const widths = ordered.map(actionWidth)
    if (widths.reduce((x, y) => x + y, 0) > room) {
      let used = 104
      inline = 0
      while (inline < widths.length && used + widths[inline] <= room) used += widths[inline++]
    }
  }
  const shown = ordered.slice(0, inline)
  const folded = ordered.slice(inline)
  return (
    <div
      role="region"
      aria-live="polite"
      aria-label={msg.common.selectedAnnounce(formatNumber(count), unit)}
      className="flex items-center gap-2 text-sm"
    >
      <span className="whitespace-nowrap">
        {msg.common.selectedPrefix}{' '}
        <span className="font-semibold tabular-nums">{formatNumber(count)}</span>{' '}
        {unit ?? msg.common.defaultUnit}
      </span>
      <Button variant="quiet" size="row" onClick={onClear}>
        {msg.common.clearSelection}
      </Button>
      {ordered.length > 0 && <span aria-hidden className="mx-1 h-4 w-px bg-border" />}
      {shown.map((a) => (
        <Button
          key={a.key}
          variant={a.danger ? 'destructive-outline' : 'outline'}
          size="sm"
          disabled={a.disabled}
          onClick={a.onClick}
        >
          {a.label}
        </Button>
      ))}
      {folded.length > 0 && (
        <ActionMenu
          align="start"
          items={folded.map((a): ActionDef => {
            const item = { key: a.key, label: a.label, danger: a.danger, onClick: a.onClick }
            return a.disabled ? { ...item, disabled: true, disabledReason: '' } : item
          })}
        >
          <Button variant="outline" size="sm">
            {shown.length ? msg.common.more : msg.common.batchActions}
            <ChevronDown aria-hidden />
          </Button>
        </ActionMenu>
      )}
    </div>
  )
}

/** 手机上：一行搜索和“筛选”按钮，条件全部放进从底部升起的面板；页面级操作放到屏幕底部，拇指够得着。 */
function PhoneToolbar({
  search,
  filters = [],
  moreFilters,
  moreFields = [],
  filtered,
  onReset,
  onRefresh,
  refreshing,
  tools,
  actions,
  children,
  inset,
}: ToolbarProps) {
  const [open, setOpen] = React.useState(false)
  const bottom = useBottomBar(!!actions && !inset)
  const hasPanel = filters.length > 0 || moreFields.length > 0 || React.Children.count(children) > 0
  return (
    <div role="toolbar" className="flex shrink-0 flex-wrap items-center gap-2 px-4 py-3">
      {search && (
        <div className="min-w-32 flex-1">
          <SearchInput {...search} width="100%" />
        </div>
      )}
      {hasPanel && (
        <Button variant="outline" size="sm" aria-haspopup="dialog" onClick={() => setOpen(true)}>
          <ListFilter aria-hidden />
          {msg.common.filter}
          <CountDot n={activeCount(filters, moreFields)} />
        </Button>
      )}
      {moreFilters}
      {(onRefresh || tools) && (
        <span className="ml-auto flex items-center gap-0.5">
          {onRefresh && <RefreshButton onRefresh={onRefresh} refreshing={refreshing} />}
          {tools}
        </span>
      )}
      {filtered && onReset && !hasPanel && (
        <Button variant="quiet" size="sm" onClick={onReset}>
          {msg.common.reset}
        </Button>
      )}
      {actions && !bottom && <span className="flex w-full flex-wrap gap-2">{actions}</span>}
      {actions &&
        bottom &&
        createPortal(
          <div
            role="group"
            aria-label={msg.common.pageActions}
            className="fixed inset-x-0 bottom-[var(--shell-bottom)] z-30 flex gap-2 border-t bg-card px-4 py-2 [&>*]:h-11 [&>*]:flex-1 [&>div>*]:h-11 [&>div>*]:flex-1 [&>div>[aria-label]]:w-11 [&>div>[aria-label]]:flex-none [&>div>span>button]:h-11 [&>div>span>button]:flex-1"
          >
            {actions}
          </div>,
          document.body,
        )}
      {hasPanel && (
        <Drawer
          open={open}
          side="bottom"
          title={msg.common.filter}
          onClose={() => setOpen(false)}
          bodyClassName="flex flex-col gap-4"
          footer={
            <>
              {onReset && (
                <Button variant="outline" className="flex-1" disabled={!filtered} onClick={onReset}>
                  {msg.common.reset}
                </Button>
              )}
              <Button className="flex-1" onClick={() => setOpen(false)}>
                {msg.common.filterDone}
              </Button>
            </>
          }
        >
          <FilterFields filters={filters} fields={moreFields} />
          {children}
        </Drawer>
      )}
    </div>
  )
}

export function Toolbar(props: ToolbarProps) {
  const phone = usePhone()
  return phone && !props.batch ? (
    <PhoneToolbar {...props} />
  ) : (
    <WideToolbar {...props} phone={phone} />
  )
}

function WideToolbar({
  search,
  filters = [],
  moreFilters,
  moreFields = [],
  filtered,
  onReset,
  updatedAt,
  onRefresh,
  refreshing,
  tools,
  actions,
  children,
  batch,
  inset,
  phone,
}: ToolbarProps & { phone: boolean }) {
  const bar = React.useRef<HTMLDivElement>(null)
  const left = React.useRef<HTMLDivElement>(null)
  const right = React.useRef<HTMLDivElement>(null)
  const shownTime = React.useRef(false)
  const width = useElementWidth(bar)
  const rightWidth = useElementWidth(right)
  const fixed = useFixedWidth(left)
  // 右边不算“更新于”的宽度；它是第一个让位的，让位以后时间写在刷新按钮的提示里
  const rest = rightWidth - (shownTime.current ? UPDATED_WIDTH : 0)
  const room = width - (inset ? 24 : 40) - 16 - rest - fixed
  const showTime =
    !!updatedAt &&
    !phone &&
    (!width ||
      room >=
        UPDATED_WIDTH + total(filterWidths(filters)) + (moreFields.length ? MORE_WIDTH + GAP : 0))
  React.useLayoutEffect(() => {
    shownTime.current = showTime
  })
  // 只有一个下拉，或页面自带“更多筛选”时不收，收起来只会多出一个按钮
  const inline = phone
    ? filters.length <= 1 || moreFilters
      ? filters.length
      : 0
    : width
      ? inlineFilters(room, filters, moreFields.length > 0)
      : filters.length
  const folded = filters.slice(inline)
  return (
    <div
      ref={bar}
      role="toolbar"
      data-batch={batch ? '' : undefined}
      className={cn(
        'flex min-h-14 shrink-0 items-center justify-between gap-4 py-2.5',
        inset ? 'px-3' : 'px-5 max-md:px-4',
        phone && 'flex-wrap',
      )}
    >
      <div ref={left} className="flex min-w-0 items-center gap-2">
        {batch ? (
          <BatchGroup
            {...batch}
            available={phone ? width - 32 : width ? width - rightWidth - 48 - 16 : 0}
          />
        ) : (
          <>
            {search && (
              <span
                data-natural={search.width ?? SEARCH_WIDTH}
                className="flex min-w-28 flex-[0_1_auto]"
              >
                <SearchInput {...search} />
              </span>
            )}
            {filters.slice(0, inline).map(({ key, ...f }) => (
              <span key={key} data-fold="" className="shrink-0">
                <FilterSelect {...f} />
              </span>
            ))}
            {(folded.length > 0 || moreFields.length > 0) && (
              <span data-fold="" className="shrink-0">
                <MoreFilters filters={folded} fields={moreFields} />
              </span>
            )}
            {moreFilters}
            {children}
            {filtered && onReset && (
              <Button variant="quiet" size="sm" onClick={onReset}>
                {msg.common.reset}
              </Button>
            )}
          </>
        )}
      </div>
      <div ref={right} className="flex shrink-0 items-center gap-3">
        {showTime && <UpdatedAt at={updatedAt} />}
        {(onRefresh || tools) && (
          <span className="flex items-center gap-0.5">
            {onRefresh && (
              <RefreshButton
                onRefresh={onRefresh}
                refreshing={refreshing}
                updatedAt={showTime ? undefined : updatedAt}
              />
            )}
            {tools}
          </span>
        )}
        {actions && !batch && (
          <span className="flex items-center gap-2 [&>button]:h-8 [&>button]:text-13">
            {actions}
          </span>
        )}
      </div>
    </div>
  )
}
