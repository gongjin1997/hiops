import { ChevronDown, ListFilter, Plus, RefreshCw, RotateCcw, Search } from 'lucide-react'
import * as React from 'react'
import { createPortal } from 'react-dom'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Link } from '@/lib/router'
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
import { type Conditions, useConditions } from './conditions'
import { TimeRangeFilter } from './time-range'

/*
 * 工具栏：左边是条件、“查询”和“重置”，右边是更新时间、刷新、表格设置和页面级操作。
 * 改条件不会马上查，点“查询”或回车才一起生效并写进地址；“重置”清空条件并立即生效。
 * 始终一行：放不下的筛选收进“更多筛选”。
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

/** 总是收在“更多筛选”里的文字条件 */
export interface MoreField {
  key: string
  label: string
  value: string
  onChange: (v: string) => void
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

export type CreateAction = {
  label: string
  /** 不写就是加号 */
  icon?: React.ReactNode
  disabled?: boolean
} & ({ onClick: () => void; to?: never } | { to: string; onClick?: never })

/** 新建按钮。一屏只有一个：有内容时在工具栏里，一条都没有时在空状态里。 */
export function CreateButton({
  label,
  onClick,
  to,
  icon = <Plus aria-hidden />,
  disabled,
}: CreateAction) {
  const content = (
    <>
      {icon}
      {label}
    </>
  )
  return to !== undefined && !disabled ? (
    <Button asChild>
      <Link to={to}>{content}</Link>
    </Button>
  ) : (
    <Button disabled={disabled} onClick={onClick}>
      {content}
    </Button>
  )
}

/** 页面级操作连同“新建”。 */
const pageActions = ({ actions, create }: Pick<ToolbarProps, 'actions' | 'create'>) =>
  create ? (
    <>
      {actions}
      <CreateButton {...create} />
    </>
  ) : (
    actions
  )

export interface ToolbarProps {
  /** 决定整页是哪份数据的控件（选版本、切换两种列表），排在搜索前面；几个控件用片段并排，不要再包一层 */
  lead?: React.ReactNode
  search?: { value: string; onChange: (v: string) => void; placeholder: string; width?: number }
  /** 按顺序排，放不下的收进“更多筛选” */
  filters?: FilterDef[]
  moreFields?: MoreField[]
  /** 时间范围，排在筛选后面 */
  range?: React.ComponentProps<typeof TimeRangeFilter>
  /** 有条件在生效；不写就看各个条件有没有值 */
  filtered?: boolean
  /** 不写就逐个清空条件 */
  onReset?: () => void
  /** 数据最后更新时间（毫秒） */
  updatedAt?: number
  onRefresh?: () => void
  refreshing?: boolean
  /** 刷新右边的工具：视图切换等 */
  tools?: React.ReactNode
  /** 页面级操作，主按钮在最右 */
  actions?: React.ReactNode
  /** 新建：排在 actions 右边的主按钮；还没有数据时移到正文 */
  create?: CreateAction | false
  /** 条件后面的其他内容（所在目录等） */
  children?: React.ReactNode
  batch?: ToolbarBatch
  inset?: boolean
}

const SEARCH_WIDTH = 240
const FILTER_WIDTH = 140
const FILTER_MAX = 240
/** 左右留白、清除和箭头 */
const FILTER_CHROME = 60

/** 选中以后写“状态：需人工处理”，比没选时长，按字数放宽，免得选了什么看不全。 */
function filterWidth({
  label,
  options,
  value,
  width = FILTER_WIDTH,
}: Pick<FilterDef, 'label' | 'options' | 'value' | 'width'>) {
  const picked = value ? options.find((o) => o.value === value) : undefined
  if (!picked) return width
  const text =
    label + msg.common.colon + (typeof picked.label === 'string' ? picked.label : picked.value)
  // 汉字和全角标点占一个字宽，其他按一半多一点算
  const units = Array.from(text).reduce((sum, c) => sum + (c > '\u2e80' ? 14 : 8), 0)
  return Math.max(width, Math.min(units + FILTER_CHROME, FILTER_MAX))
}
const MORE_WIDTH = 124
const GAP = 8
/** “更新于 14:32:08”加上它右边的间距 */
const UPDATED_WIDTH = 104
/** 搜索框最窄能到多少 */
const SEARCH_MIN = 112
/** “查询”和“重置”带文字时的宽度；收成图标以后省下的就是和 QUERY_TIGHT 的差 */
const QUERY_WIDTH = 154
const QUERY_TIGHT = 72

/** 边输边找的搜索框：选对象的弹窗、左栏列表用。列表页的条件用工具栏，点“查询”才生效。 */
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
      wrapperClassName={
        width === '100%' ? 'shrink-0' : 'min-w-28 shrink max-md:grow max-md:basis-60'
      }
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

/** 工具栏里的关键字：只改草稿，回车等于点“查询”；按 ↓ 直接到第一行，不用一路按 Tab。 */
function KeywordInput({
  value,
  onChange,
  placeholder,
  width = SEARCH_WIDTH,
  onSubmit,
}: {
  value: string
  onChange: (v: string) => void
  placeholder: string
  width?: number | '100%'
  onSubmit: () => void
}) {
  return (
    <Input
      size="sm"
      type="search"
      enterKeyHint="search"
      style={{ width }}
      // 先折叠筛选；没有可折叠的了，搜索框再缩窄，不压到右边的按钮
      wrapperClassName={width === '100%' ? 'shrink-0' : 'min-w-28 shrink'}
      className="[&::-webkit-search-cancel-button]:hidden"
      leading={<Search aria-hidden />}
      clearable
      value={value}
      placeholder={placeholder}
      aria-label={placeholder}
      onChange={(e) => onChange(e.target.value)}
      onKeyDown={(e) => {
        if (e.key !== 'ArrowDown') return
        const row = e.currentTarget
          .closest('[data-table-frame]')
          ?.querySelector<HTMLElement>('tbody a[href], tbody td button:not([role="checkbox"])')
        if (!row) return
        e.preventDefault()
        row.focus()
      }}
      onEnter={onSubmit}
    />
  )
}

/** 下拉筛选：没选时写字段名，选中后写“状态：进行中”。 */
export function FilterSelect({
  label,
  options,
  value,
  onChange,
  width,
  loading,
  searchable,
  required,
  block,
  named,
  size = block ? 'default' : 'sm',
}: Omit<FilterDef, 'key'> & {
  block?: boolean
  /** 上面已经写了名称（收进面板里） */
  named?: boolean
  size?: 'sm' | 'default'
}) {
  return (
    <Select
      size={size}
      style={{ width: block ? '100%' : filterWidth({ label, options, value, width }) }}
      placeholder={named ? msg.common.anyValue : label}
      aria-label={label}
      clearable={!required}
      value={value || undefined}
      options={options}
      loading={loading}
      searchable={searchable ?? options.length > 8}
      renderValue={
        named
          ? undefined
          : (o) => (
              <>
                <span className="text-muted-foreground">{label + msg.common.colon}</span>
                {o.label ?? o.value}
              </>
            )
      }
      onChange={(v) => onChange(v || undefined)}
    />
  )
}

function CountDot({ n }: { n: number }) {
  if (!n) return null
  return (
    <span className="min-w-[18px] rounded-full bg-selected px-1 text-center text-2xs font-semibold tabular-nums leading-[18px]">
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

/** 改了还没查：按钮角上的小圆点 */
const DirtyDot = () => (
  <span aria-hidden className="absolute right-1 top-1 size-1.5 rounded-full bg-primary" />
)

/**
 * “查询”和“重置”；“重置”有条件可清时才出现。
 * tight：电脑上工具栏实在放不下时，两个都只留图标，名称写在提示里。
 */
function QueryButtons({
  conditions,
  tight,
  onReset,
}: {
  conditions: Conditions
  tight?: boolean
  onReset?: () => void
}) {
  const { dirty, resettable, submit, reset } = conditions
  const hint = React.useId()
  const clear = () => {
    reset()
    onReset?.()
  }
  if (tight) {
    return (
      <>
        <span className="relative shrink-0">
          <IconButton
            aria-describedby={dirty ? hint : undefined}
            label={msg.common.query}
            icon={<Search aria-hidden />}
            onClick={submit}
          />
          {dirty && <DirtyDot />}
        </span>
        {dirty && (
          <span hidden id={hint}>
            {msg.common.queryDirty}
          </span>
        )}
        {resettable && (
          <IconButton label={msg.common.reset} icon={<RotateCcw aria-hidden />} onClick={clear} />
        )}
      </>
    )
  }
  return (
    <>
      <Button
        variant="outline"
        size="sm"
        className="relative shrink-0"
        aria-describedby={dirty ? hint : undefined}
        onClick={submit}
      >
        <Search aria-hidden />
        {msg.common.query}
        {dirty && <DirtyDot />}
      </Button>
      {dirty && (
        <span hidden id={hint}>
          {msg.common.queryDirty}
        </span>
      )}
      {/* 没有条件时没什么可重置，不摆一个灰的 */}
      {resettable && (
        <Button variant="quiet" size="sm" className="shrink-0" onClick={clear}>
          <RotateCcw aria-hidden />
          {msg.common.reset}
        </Button>
      )}
    </>
  )
}

function FilterFields({
  filters,
  fields,
  onSubmit,
}: {
  filters: FilterDef[]
  fields: MoreField[]
  onSubmit: () => void
}) {
  return (
    <>
      {filters.map(({ key, ...f }) => (
        <FilterRow key={key} label={f.label}>
          <FilterSelect {...f} block named />
        </FilterRow>
      ))}
      {fields.map((f) => (
        <FilterRow key={f.key} label={f.label}>
          <Input
            clearable
            value={f.value}
            aria-label={f.label}
            onChange={(e) => f.onChange(e.target.value)}
            onEnter={onSubmit}
          />
        </FilterRow>
      ))}
    </>
  )
}
/** 按钮上的数字：收起来的条件里有几个在生效（不算还没查的草稿） */
const activeCount = (props: ToolbarProps, filters: FilterDef[]) =>
  (props.filters ?? []).filter((f) => f.value && filters.some((x) => x.key === f.key)).length +
  (props.moreFields ?? []).filter((f) => f.value).length

const conditionKeys = (filters: FilterDef[], fields: MoreField[]) => [
  ...filters.map((f) => `filter.${f.key}`),
  ...fields.map((f) => `more.${f.key}`),
]

/** “更多筛选”：里面的条件和外面的一样，点“查询”才生效。 */
function MoreFilters({
  filters,
  count,
  conditions,
}: {
  filters: FilterDef[]
  count: number
  conditions: Conditions
}) {
  const [open, setOpen] = React.useState(false)
  const fields = conditions.moreFields
  const submit = () => {
    conditions.submit()
    setOpen(false)
  }
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button variant="outline" size="sm" className="relative">
          <ListFilter aria-hidden />
          {msg.common.moreFilters}
          <CountDot n={count} />
          {conditions.dirtyIn(conditionKeys(filters, fields)) && <DirtyDot />}
        </Button>
      </PopoverTrigger>
      <PopoverContent align="start" className="flex w-72 flex-col gap-3">
        <FilterFields filters={filters} fields={fields} onSubmit={submit} />
        <Button className="mt-1" onClick={submit}>
          <Search aria-hidden />
          {msg.common.query}
        </Button>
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

const filterWidths = (filters: FilterDef[]) => filters.map((f) => filterWidth(f) + GAP)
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

/** 工具栏里除了刷新和页面级操作什么都没有：手机上不单独占一行，刷新跟着表格的合计走。 */
export const onlyRefresh = (props: ToolbarProps | undefined) =>
  !!props?.onRefresh &&
  !props.search &&
  !props.filters?.length &&
  !props.moreFields?.length &&
  !props.range &&
  !props.tools &&
  React.Children.count(props.children) === 0

/**
 * 手机上：一行搜索和“筛选”按钮，条件全部放进从底部升起的面板；页面级操作放到屏幕底部，拇指够得着。
 * 键盘上的“搜索”就是查询；改了还没查时，刷新的位置换成“查询”，这一行不变宽、不折行。
 */
function PhoneToolbar(props: ToolbarProps) {
  const { lead, onRefresh, refreshing, tools, children, inset } = props
  const actions = pageActions(props)
  const conditions = useConditions(props)
  const { search, moreFields, range } = conditions
  // 必选的范围决定整页是哪份数据，一直看得见；其余条件收进面板
  const scopes = conditions.filters.filter((f) => f.required)
  const filters = conditions.filters.filter((f) => !f.required)
  const [open, setOpen] = React.useState(false)
  const bottom = useBottomBar(!!actions && !inset)
  const hasPanel = filters.length > 0 || moreFields.length > 0 || !!range
  const extra = React.Children.count(children) > 0
  const submit = () => {
    conditions.submit()
    setOpen(false)
  }
  const ask = !!search && conditions.dirty
  const bar =
    actions &&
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
    )
  const alone = !scopes.length && !search && !hasPanel
  if (alone && !lead && !extra && !onRefresh && !tools && (!actions || bottom)) return bar || null
  return (
    <div
      role="toolbar"
      className={cn('flex shrink-0 flex-wrap items-center gap-2 pb-1 pt-3', !inset && 'px-4')}
    >
      {/* 第一个控件和刷新同一行，其余各占一行，搜索和筛选再往下 */}
      {lead && (
        <div className="contents [&>*+*]:order-2 [&>*+*]:basis-full [&>*]:max-w-full">{lead}</div>
      )}
      {scopes.map(({ key, ...f }) => (
        <div key={key} className={cn('min-w-28 flex-1', search && 'basis-full')}>
          <FilterSelect {...f} size="sm" block />
        </div>
      ))}
      {search && (
        <div className={cn('flex-1', lead ? 'order-3 min-w-[60%]' : 'min-w-28')}>
          <KeywordInput {...search} width="100%" onSubmit={conditions.submit} />
        </div>
      )}
      {hasPanel && (
        <Button
          variant="outline"
          size="sm"
          className={cn('relative', lead && 'order-3')}
          aria-haspopup="dialog"
          onClick={() => setOpen(true)}
        >
          <ListFilter aria-hidden />
          {msg.common.filter}
          <CountDot n={activeCount(props, filters)} />
          {conditions.dirtyIn([...conditionKeys(filters, moreFields), 'range']) && <DirtyDot />}
        </Button>
      )}
      {extra && alone && <div className="min-w-0 flex-1 text-13">{children}</div>}
      {(ask || onRefresh || tools) && (
        <span className={cn('ml-auto flex items-center gap-0.5', lead && 'order-1')}>
          {ask ? (
            <Button
              variant="outline"
              size="icon-sm"
              className="relative"
              aria-label={msg.common.query}
              onClick={conditions.submit}
            >
              <Search aria-hidden />
              <DirtyDot />
            </Button>
          ) : (
            onRefresh && <RefreshButton onRefresh={onRefresh} refreshing={refreshing} />
          )}
          {tools}
        </span>
      )}
      {/* 所在目录、说明、开关这些不是条件，直接看得见 */}
      {extra && !alone && <div className="basis-full text-13">{children}</div>}
      {actions && !bottom && <span className="flex w-full flex-wrap gap-2">{actions}</span>}
      {bar}
      {hasPanel && (
        <Drawer
          open={open}
          side="bottom"
          title={msg.common.filter}
          onClose={() => setOpen(false)}
          bodyClassName="flex flex-col gap-4"
          footer={
            <>
              <Button
                variant="outline"
                className="flex-1"
                disabled={!conditions.resettable}
                onClick={conditions.reset}
              >
                {msg.common.reset}
              </Button>
              <Button className="flex-1" onClick={submit}>
                <Search aria-hidden />
                {msg.common.query}
              </Button>
            </>
          }
        >
          <FilterFields filters={filters} fields={moreFields} onSubmit={submit} />
          {range && <TimeRangeFilter {...range} />}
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

function WideToolbar({ phone, ...props }: ToolbarProps & { phone: boolean }) {
  const { lead, updatedAt, onRefresh, refreshing, tools, children, batch, inset } = props
  const actions = pageActions(props)
  const conditions = useConditions(props)
  const { search, filters, moreFields, range } = conditions
  // 没有搜索和筛选的列表，更新时间放到左边，这一行不会只剩右边几个按钮
  const bare = !batch && !lead && !search && !conditions.any && !children
  const bar = React.useRef<HTMLDivElement>(null)
  const left = React.useRef<HTMLDivElement>(null)
  const right = React.useRef<HTMLDivElement>(null)
  const shownTime = React.useRef(false)
  const width = useElementWidth(bar)
  const rightWidth = useElementWidth(right)
  const fixed = useFixedWidth(left)
  // 右边不算“更新于”的宽度；它是第一个让位的，让位以后时间写在刷新按钮的提示里
  const rest = rightWidth - (shownTime.current && !bare ? UPDATED_WIDTH : 0)
  const room = width - (inset ? 0 : 40) - 16 - rest - fixed
  const showTime =
    !!updatedAt &&
    !phone &&
    (!width ||
      room >=
        UPDATED_WIDTH + total(filterWidths(filters)) + (moreFields.length ? MORE_WIDTH + GAP : 0))
  React.useLayoutEffect(() => {
    shownTime.current = showTime
  })
  // 只有一个下拉时不收，收起来只会多出一个按钮
  const inline = phone
    ? filters.length <= 1
      ? filters.length
      : 0
    : width
      ? inlineFilters(room, filters, moreFields.length > 0)
      : filters.length
  const folded = filters.slice(inline)
  // 条件都收起来、搜索框也缩到最窄还放不下，“查询”“重置”再收成图标，不压到右边的按钮
  const more = folded.length > 0 || moreFields.length > 0 ? MORE_WIDTH + GAP : 0
  const slack = search ? Math.max(0, (search.width ?? SEARCH_WIDTH) - SEARCH_MIN) : 0
  const tight = !phone && !!width && room - more + slack < 0
  return (
    <div
      ref={bar}
      role="toolbar"
      data-batch={batch ? '' : undefined}
      className={cn(
        'flex min-h-14 shrink-0 items-center justify-between gap-4 py-2.5',
        // 正文里的表格没有左右边，搜索框和表头的底色对齐；勾选后的批量条有底色，留出内边距
        inset ? batch && 'px-3' : 'px-5 max-md:px-4',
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
            {lead && <span className="flex shrink-0 items-center gap-2">{lead}</span>}
            {search && (
              <span
                data-natural={search.width ?? SEARCH_WIDTH}
                className="flex min-w-28 flex-[0_1_auto]"
              >
                <KeywordInput {...search} onSubmit={conditions.submit} />
              </span>
            )}
            {filters.slice(0, inline).map(({ key, ...f }) => (
              <span key={key} data-fold="" className="shrink-0">
                <FilterSelect {...f} />
              </span>
            ))}
            {(folded.length > 0 || moreFields.length > 0) && (
              <span data-fold="" className="shrink-0">
                <MoreFilters
                  filters={folded}
                  count={activeCount(props, folded)}
                  conditions={conditions}
                />
              </span>
            )}
            {range && <TimeRangeFilter {...range} />}
            {conditions.any && (
              // data-natural 固定按带文字的宽度算，收不收图标不影响量出来的宽度，不会来回跳
              <span
                data-natural={QUERY_WIDTH}
                className="flex shrink-0 items-center gap-2"
                style={tight ? { width: QUERY_TIGHT } : undefined}
              >
                <QueryButtons
                  conditions={conditions}
                  tight={tight}
                  // “重置”点完就不可用了，焦点交给搜索框，接着输下一个
                  onReset={() =>
                    left.current?.querySelector<HTMLElement>('input[type="search"]')?.focus()
                  }
                />
              </span>
            )}
            {children}
            {bare && showTime && <UpdatedAt at={updatedAt} />}
          </>
        )}
      </div>
      <div ref={right} className="flex shrink-0 items-center gap-3">
        {showTime && !bare && <UpdatedAt at={updatedAt} />}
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
          <span className="flex items-center gap-2 [&_button]:h-8 [&_button]:text-13">
            {actions}
          </span>
        )}
      </div>
    </div>
  )
}
