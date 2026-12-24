import * as PopoverPrimitive from '@radix-ui/react-popover'
import { Check, ChevronDown, Loader2, X } from 'lucide-react'
import * as React from 'react'
import { controlSizes } from '@/components/ui/input'
import { msg } from '@/i18n'
import { cn } from '@/lib/utils'
import { useDisabled } from '../controls/disabled'

export interface Option<V extends string | number = string> {
  value: V
  label?: React.ReactNode
  disabled?: boolean
  /** 名称下面的一行说明 */
  description?: React.ReactNode
  /** 悬停提示 */
  title?: string
}
export interface OptionGroup<V extends string | number = string> {
  label: React.ReactNode
  options: readonly Option<V>[]
}
export type Options<V extends string | number = string> = readonly (Option<V> | OptionGroup<V>)[]

/** 由外面控制的搜索（远程下拉用）：选项已经是搜过的，这里不再过滤。 */
export interface ControlledSearch {
  value: string
  onChange: (text: string) => void
}

interface CommonProps<V extends string | number> {
  options?: Options<V>
  placeholder?: React.ReactNode
  disabled?: boolean
  loading?: boolean
  /** 能否输入文字筛选；不写时选项多于 8 个自动打开 */
  searchable?: boolean
  search?: ControlledSearch
  /** 自定义筛选；默认同时匹配名称、说明和值 */
  filter?: (text: string, option: Option<V>) => boolean
  clearable?: boolean
  /** 没有选项时的说明 */
  emptyText?: React.ReactNode
  renderOption?: (option: Option<V>) => React.ReactNode
  /** 选中后在框里怎么显示 */
  renderValue?: (option: Option<V>) => React.ReactNode
  /** 受控的开关；配合 onOpenChange 用 */
  open?: boolean
  /** false：没有候选可选，只收用户输入的值，不出下拉（配合 creatable） */
  popup?: boolean
  onOpenChange?: (open: boolean) => void
  /** 下拉底部的固定一行（状态、加载更多） */
  footer?: React.ReactNode
  onListScroll?: (e: React.UIEvent<HTMLDivElement>) => void
  onInputKeyDown?: (e: React.KeyboardEvent<HTMLInputElement>) => void
  onBlur?: (e: React.FocusEvent<HTMLInputElement>) => void
  size?: 'sm' | 'default' | 'lg'
  autoFocus?: boolean
  id?: string
  className?: string
  style?: React.CSSProperties
  /** 下拉不跟触发器等宽时的最小宽度 */
  popupClassName?: string
  ref?: React.Ref<HTMLInputElement>
  'aria-label'?: string
  'aria-invalid'?: boolean
  'aria-describedby'?: string
  'aria-required'?: boolean
  'aria-labelledby'?: string
  title?: string
}

export interface SingleSelectProps<V extends string | number = string> extends CommonProps<V> {
  multiple?: false
  creatable?: false
  value?: V | null
  onChange?: (value: V, option?: Option<V>) => void
  /** 用户点了某一项（选同一项也会触发） */
  onSelect?: (value: V, option: Option<V>) => void
  /** 允许没有对应选项的值直接显示 */
}

export interface MultiSelectProps<V extends string | number = string> extends CommonProps<V> {
  multiple: true
  /** 可以输入选项里没有的值，回车或分隔符确认 */
  creatable?: boolean
  separators?: string[]
  value?: V[] | null
  onChange?: (value: V[], options?: Option<V>[]) => void
  onSelect?: (value: V, option: Option<V>) => void
  /** 最多选几个 */
  max?: number
  /** 框里最多列出几个，其余写“+N” */
  maxTags?: number
}

export type SelectProps<V extends string | number = string> =
  SingleSelectProps<V> | MultiSelectProps<V>

const isGroup = <V extends string | number>(o: Option<V> | OptionGroup<V>): o is OptionGroup<V> =>
  'options' in o && Array.isArray((o as OptionGroup<V>).options)

/** 节点里的纯文字，用来筛选和给读屏。 */
export function textOf(node: React.ReactNode): string {
  if (node === null || node === undefined || typeof node === 'boolean') return ''
  if (typeof node === 'string' || typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map(textOf).join('')
  if (React.isValidElement<{ children?: React.ReactNode }>(node)) return textOf(node.props.children)
  return ''
}

const labelOf = <V extends string | number>(o: Option<V>) => o.label ?? String(o.value)

const defaultFilter = <V extends string | number>(text: string, o: Option<V>) => {
  const q = text.trim().toLowerCase()
  return `${textOf(labelOf(o))}\n${textOf(o.description)}\n${o.value}`.toLowerCase().includes(q)
}

/** 一次最多渲染这么多项，滚到底再加，几千项也不卡 */
const PAGE = 120

/**
 * 下拉选择：单选、多选、可输入新值、可搜索。全站只有这一种下拉，远程搜索的 RemoteSelect 也用它显示。
 * 框里就是输入框（ARIA combobox），键盘：上下移动、回车选中、Esc 收起、退格删掉最后一个。
 */
export function Select<V extends string | number = string>(props: SelectProps<V>) {
  const {
    options = [],
    placeholder = msg.common.choose,
    disabled: ownDisabled,
    loading,
    search: controlledSearch,
    filter = defaultFilter,
    clearable,
    emptyText,
    renderOption,
    renderValue,
    open: openProp,
    popup = true,
    onOpenChange,
    footer,
    onListScroll,
    onInputKeyDown,
    onBlur,
    size = 'default',
    autoFocus,
    id,
    className,
    style,
    popupClassName,
    ref,
    title,
  } = props
  // 只把 aria-* 和 data-* 交给输入框，下拉自己的属性不落到 DOM 上
  const aria = Object.fromEntries(
    Object.entries(props).filter(([k]) => /^(aria|data)-/.test(k)),
  ) as React.AriaAttributes
  const disabled = useDisabled(ownDisabled)
  const multiple = props.multiple === true
  const creatable = multiple && props.creatable === true

  const flat = React.useMemo(
    () => options.flatMap((o) => (isGroup(o) ? o.options : [o])) as Option<V>[],
    [options],
  )
  const searchable = props.searchable ?? (!!controlledSearch || creatable || flat.length > 8)

  const [openState, setOpenState] = React.useState(false)
  const open = popup && (openProp ?? openState) && !disabled
  const [ownText, setOwnText] = React.useState('')
  const text = controlledSearch ? controlledSearch.value : ownText
  const [active, setActive] = React.useState(-1)
  const [limit, setLimit] = React.useState(PAGE)
  const input = React.useRef<HTMLInputElement | null>(null)
  const box = React.useRef<HTMLDivElement>(null)
  const list = React.useRef<HTMLDivElement>(null)
  const composing = React.useRef(false)
  const auto = React.useId()
  const listId = `${id ?? auto}-list`

  const setText = (v: string) => (controlledSearch ? controlledSearch.onChange(v) : setOwnText(v))
  const setOpen = (next: boolean) => {
    if (next === open) return
    if (next && (disabled || !popup)) return
    setOpenState(next)
    onOpenChange?.(next)
    if (!next && text) setText('')
  }

  const values: V[] = multiple
    ? ((props.value as V[] | null | undefined) ?? [])
    : props.value === undefined ||
        props.value === null ||
        // 空字符串通常表示没选；选项里有它（“全部”这类）时就是选中了那一项
        (props.value === '' && !flat.some((o) => o.value === ''))
      ? []
      : [props.value as V]
  // 选中过的选项：远程搜索换了词以后，已选项可能不在当前选项里
  const seen = React.useRef(new Map<V, Option<V>>())
  for (const o of flat) seen.current.set(o.value, o)
  const optionOf = (v: V): Option<V> => seen.current.get(v) ?? { value: v, label: String(v) }

  const q = controlledSearch ? '' : text.trim()
  const groups = React.useMemo(() => {
    const keep = (o: Option<V>) => !q || filter(q, o)
    const out: { label?: React.ReactNode; items: Option<V>[] }[] = []
    let loose: Option<V>[] | undefined
    for (const o of options) {
      if (isGroup(o)) {
        loose = undefined
        const items = o.options.filter(keep)
        if (items.length) out.push({ label: o.label, items })
      } else if (keep(o)) {
        if (!loose) out.push({ items: (loose = []) })
        loose.push(o)
      }
    }
    return out
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [options, q])
  const matches = groups.flatMap((g) => g.items)
  const fresh =
    creatable && text.trim() && !matches.some((o) => String(o.value) === text.trim())
      ? ({ value: text.trim() as V, label: text.trim() } as Option<V>)
      : undefined
  const shown = fresh ? [...matches, fresh] : matches
  const max = props.multiple ? props.max : undefined
  const full = max !== undefined && values.length >= max

  // 打开时停在已选的那一项；远程搜索不预选，回车只选用户挑中的
  React.useEffect(() => {
    if (!open) {
      setActive(-1)
      setLimit(PAGE)
      return
    }
    setLimit(PAGE)
    const at = multiple ? -1 : matches.findIndex((o) => o.value === values[0])
    setActive(q && !controlledSearch ? matches.findIndex((o) => !o.disabled) : at)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, q])
  React.useEffect(() => {
    if (!open || active < 0) return
    list.current?.querySelector(`[data-index="${active}"]`)?.scrollIntoView?.({ block: 'nearest' })
  }, [active, open])

  const choose = (o: Option<V>) => {
    if (o.disabled) return
    if (props.multiple) {
      const on = values.includes(o.value)
      if (!on && full) return
      const next = on ? values.filter((v) => v !== o.value) : [...values, o.value]
      seen.current.set(o.value, o)
      props.onChange?.(next, next.map(optionOf))
      props.onSelect?.(o.value, o)
      if (text) setText('')
      input.current?.focus({ preventScroll: true })
      return
    }
    props.onSelect?.(o.value, o)
    if (o.value !== values[0]) props.onChange?.(o.value, o)
    setOpen(false)
    input.current?.focus({ preventScroll: true })
  }
  const addMany = (raw: string[]) => {
    if (!props.multiple) return
    const next = [...values]
    for (const r of raw) {
      const v = r.trim() as V
      if (v && !next.includes(v) && (max === undefined || next.length < max)) next.push(v)
    }
    if (next.length !== values.length) props.onChange?.(next, next.map(optionOf))
    setText('')
  }
  const remove = (v: V) => {
    if (!props.multiple || disabled) return
    const next = values.filter((x) => x !== v)
    props.onChange?.(next, next.map(optionOf))
  }
  const clear = () => {
    if (props.multiple) props.onChange?.([], [])
    else (props.onChange as ((v: undefined) => void) | undefined)?.(undefined)
    setText('')
    input.current?.focus({ preventScroll: true })
  }

  const move = (dir: 1 | -1) => {
    if (!shown.length) return
    let i = active
    for (let n = 0; n < shown.length; n++) {
      i = i < 0 ? (dir === 1 ? 0 : shown.length - 1) : (i + dir + shown.length) % shown.length
      if (!shown[i].disabled) {
        if (i >= limit) setLimit(i + PAGE)
        setActive(i)
        return
      }
    }
  }
  const onKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    onInputKeyDown?.(e)
    if (e.defaultPrevented || e.nativeEvent.isComposing || composing.current) return
    switch (e.key) {
      case 'ArrowDown':
      case 'ArrowUp':
        e.preventDefault()
        if (!open) setOpen(true)
        else move(e.key === 'ArrowDown' ? 1 : -1)
        break
      case 'Enter':
        if (!open) {
          if (creatable && text.trim()) {
            e.preventDefault()
            addMany([text])
          } else if (!creatable) {
            e.preventDefault()
            setOpen(true)
          }
          break
        }
        e.preventDefault()
        if (active >= 0 && shown[active]) choose(shown[active])
        else if (creatable && text.trim()) addMany([text])
        break
      case ' ':
        if (!open && !text) {
          e.preventDefault()
          setOpen(true)
        } else if (open && !searchable && active >= 0 && shown[active]) {
          e.preventDefault()
          choose(shown[active])
        }
        break
      case 'Escape':
        if (open) {
          e.preventDefault()
          e.stopPropagation()
          e.nativeEvent.stopPropagation()
          setOpen(false)
        }
        break
      case 'Tab':
        if (open) setOpen(false)
        break
      case 'Backspace':
        if (multiple && !text && values.length) remove(values[values.length - 1])
        break
    }
  }

  const maxTags = props.multiple ? (props.maxTags ?? 20) : 0
  const single = !multiple && values.length ? optionOf(values[0]) : undefined
  const singleNode = single && (renderValue ? renderValue(single) : labelOf(single))
  const canClear =
    clearable && !disabled && (values.some((v) => v !== '') || (creatable && text !== ''))
  const invalid = aria['aria-invalid']

  let index = -1
  return (
    <PopoverPrimitive.Root open={open} onOpenChange={setOpen}>
      <PopoverPrimitive.Anchor asChild>
        <div
          ref={box}
          data-state={open ? 'open' : 'closed'}
          data-disabled={disabled || undefined}
          data-select=""
          className={cn(
            'group/select relative flex h-9 w-full min-w-0 items-center gap-1 rounded-md border border-input bg-card pl-3 pr-2 text-sm transition-[border-color,box-shadow] focus-within:border-ring focus-within:ring-[3px] focus-within:ring-ring/15 hover:border-border-strong',
            controlSizes[size],
            size !== 'default' && 'pr-1.5',
            multiple && 'h-auto min-h-9 py-1',
            multiple && values.length > 0 && 'pl-1.5',
            multiple && size === 'sm' && 'min-h-8',
            disabled
              ? 'cursor-not-allowed bg-muted opacity-70 hover:border-input'
              : 'cursor-pointer',
            invalid && 'border-destructive hover:border-destructive',
            className,
          )}
          style={style}
          title={title ?? (single ? textOf(singleNode) || undefined : undefined)}
          onMouseDown={(e) => {
            if (disabled || e.button !== 0) return
            // 点在框的空白处：焦点交给输入框，展开下拉；点在输入框里允许移动光标
            if (e.target !== input.current) e.preventDefault()
            input.current?.focus({ preventScroll: true })
            if (!popup) return
            if (!open) setOpen(true)
            else if (!searchable || e.target !== input.current) setOpen(false)
          }}
        >
          <div className="relative flex min-w-0 flex-1 flex-wrap items-center gap-1">
            {multiple &&
              values.slice(0, maxTags).map((v) => {
                const o = optionOf(v)
                return (
                  <span
                    key={String(v)}
                    data-tag=""
                    className="inline-flex h-6 max-w-full items-center gap-0.5 rounded bg-secondary pl-2 pr-0.5 text-13"
                  >
                    <span className="truncate">{renderValue ? renderValue(o) : labelOf(o)}</span>
                    {!disabled && (
                      <button
                        type="button"
                        tabIndex={-1}
                        aria-label={`${msg.common.remove} ${textOf(labelOf(o))}`}
                        className="flex size-5 shrink-0 items-center justify-center rounded text-muted-foreground hover:bg-foreground/10 hover:text-foreground"
                        onMouseDown={(e) => {
                          e.preventDefault()
                          e.stopPropagation()
                        }}
                        onClick={() => remove(v)}
                      >
                        <X className="size-3" />
                      </button>
                    )}
                  </span>
                )
              })}
            {multiple && values.length > maxTags && (
              <span className="text-13 tabular-nums text-muted-foreground">
                +{values.length - maxTags}
              </span>
            )}
            {/* 已选的文字盖在输入框位置上：正在搜索时让位给输入的文字 */}
            {!text && !multiple && single && (
              <span
                className={cn(
                  'pointer-events-none absolute inset-0 flex items-center',
                  open && searchable && 'text-muted-foreground',
                )}
              >
                <span className="truncate">{singleNode}</span>
              </span>
            )}
            {!text && values.length === 0 && (
              <span className="pointer-events-none absolute inset-0 flex items-center text-muted-foreground">
                <span className="truncate">{placeholder}</span>
              </span>
            )}
            <input
              {...aria}
              ref={(el) => {
                input.current = el
                if (typeof ref === 'function') ref(el)
                else if (ref) ref.current = el
              }}
              id={id}
              type="text"
              role="combobox"
              aria-expanded={open}
              aria-haspopup="listbox"
              aria-autocomplete={searchable ? 'list' : 'none'}
              aria-controls={open ? listId : undefined}
              aria-activedescendant={open && active >= 0 ? `${listId}-${active}` : undefined}
              // 读屏念得出当前选了什么：输入框本身是空的
              aria-description={single ? textOf(singleNode) || undefined : undefined}
              autoComplete="off"
              spellCheck={false}
              autoFocus={autoFocus}
              disabled={disabled}
              readOnly={!searchable}
              value={text}
              className={cn(
                'h-6 min-w-[2rem] flex-1 cursor-[inherit] bg-transparent outline-none',
                !searchable && 'caret-transparent',
                multiple && values.length > 0 && 'pl-1',
              )}
              onChange={(e) => {
                const v = e.target.value
                const seps = props.multiple ? props.separators : undefined
                if (creatable && seps?.some((sep) => v.includes(sep)) && !composing.current) {
                  let parts = [v]
                  for (const sep of seps) parts = parts.flatMap((p) => p.split(sep))
                  addMany(parts)
                  return
                }
                setText(v)
                if (!open && popup) setOpen(true)
              }}
              onCompositionStart={() => (composing.current = true)}
              onCompositionEnd={() => (composing.current = false)}
              onKeyDown={onKeyDown}
              onBlur={(e) => {
                // 离开时把没确认的新值收下，不丢用户打的字
                if (creatable && text.trim() && !open) addMany([text])
                onBlur?.(e)
              }}
            />
          </div>
          {canClear && (
            <button
              type="button"
              tabIndex={-1}
              aria-label={msg.common.clear}
              className="flex size-5 shrink-0 items-center justify-center rounded text-muted-foreground opacity-0 transition-opacity hover:bg-accent hover:text-foreground focus-visible:opacity-100 group-focus-within/select:opacity-100 group-hover/select:opacity-100"
              onMouseDown={(e) => {
                e.preventDefault()
                e.stopPropagation()
              }}
              onClick={(e) => {
                e.stopPropagation()
                clear()
              }}
            >
              <X className="size-3.5" />
            </button>
          )}
          {loading ? (
            <Loader2 className="size-4 shrink-0 animate-spin text-muted-foreground" aria-hidden />
          ) : !popup ? null : (
            <ChevronDown
              aria-hidden
              className="size-4 shrink-0 text-muted-foreground transition-transform duration-200 group-data-[state=open]/select:rotate-180"
            />
          )}
        </div>
      </PopoverPrimitive.Anchor>
      <PopoverPrimitive.Portal>
        <PopoverPrimitive.Content
          role="presentation"
          align="start"
          sideOffset={4}
          collisionPadding={8}
          onOpenAutoFocus={(e) => e.preventDefault()}
          onCloseAutoFocus={(e) => e.preventDefault()}
          onInteractOutside={(e) => {
            if (box.current?.contains(e.target as Node)) e.preventDefault()
          }}
          onEscapeKeyDown={() => input.current?.focus({ preventScroll: true })}
          // 下拉常在对话框里打开：滚轮事件不往外传，否则会被对话框的滚动锁定拦掉
          onWheel={(e) => e.stopPropagation()}
          onTouchMove={(e) => e.stopPropagation()}
          className={cn(
            'z-50 flex max-h-[min(var(--radix-popover-content-available-height),340px)] w-max min-w-[var(--radix-popover-trigger-width)] max-w-[min(520px,calc(100vw-24px))] flex-col overflow-hidden rounded-lg border bg-popover text-popover-foreground shadow-pop data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0 data-[side=bottom]:slide-in-from-top-1 data-[side=top]:slide-in-from-bottom-1',
            popupClassName,
          )}
        >
          <div
            ref={list}
            id={listId}
            role="listbox"
            aria-multiselectable={multiple || undefined}
            aria-label={aria['aria-label']}
            className="min-h-0 flex-1 overflow-y-auto overscroll-contain p-1"
            onMouseDown={(e) => e.preventDefault()}
            onScroll={(e) => {
              const el = e.currentTarget
              if (limit < shown.length && el.scrollTop + el.clientHeight >= el.scrollHeight - 80)
                setLimit((n) => n + PAGE)
              onListScroll?.(e)
            }}
          >
            {[...groups, ...(fresh ? [{ items: [fresh], label: undefined }] : [])].map((g, gi) => {
              if (index + 1 >= limit) return null
              return (
                <div
                  key={gi}
                  role={g.label ? 'group' : undefined}
                  aria-label={g.label ? textOf(g.label) : undefined}
                >
                  {g.label && (
                    <div className="px-2 pb-1 pt-2 text-xs font-medium text-muted-foreground">
                      {g.label}
                    </div>
                  )}
                  {g.items.map((o) => {
                    index += 1
                    if (index >= limit) return null
                    const i = index
                    const on = values.includes(o.value)
                    const off = o.disabled || (full && !on)
                    return (
                      <div
                        key={String(o.value)}
                        id={`${listId}-${i}`}
                        role="option"
                        aria-selected={on}
                        aria-disabled={off || undefined}
                        data-index={i}
                        data-value={String(o.value)}
                        title={o.title ?? (textOf(labelOf(o)) || undefined)}
                        className={cn(
                          'relative flex min-h-8 select-none items-center gap-2 rounded-md py-1.5 pl-2 pr-8 text-sm',
                          off ? 'cursor-not-allowed text-muted-foreground/70' : 'cursor-pointer',
                          i === active && !off && 'bg-accent',
                          on && 'font-medium',
                        )}
                        onMouseMove={() => !off && active !== i && setActive(i)}
                        onClick={() => !off && choose(o)}
                      >
                        <span className="min-w-0 flex-1">
                          {renderOption ? (
                            renderOption(o)
                          ) : (
                            <>
                              <span className="block break-words">{labelOf(o)}</span>
                              {o.description && (
                                <span className="block break-words text-xs font-normal text-muted-foreground">
                                  {o.description}
                                </span>
                              )}
                            </>
                          )}
                        </span>
                        {on && (
                          <Check aria-hidden className="absolute right-2 size-4 text-primary" />
                        )}
                      </div>
                    )
                  })}
                </div>
              )
            })}
            {shown.length === 0 && (
              <div role="status" className="px-3 py-5 text-center text-13 text-muted-foreground">
                {loading && !emptyText
                  ? msg.common.loading
                  : (emptyText ?? (q ? msg.common.noMatch : msg.common.noOptions))}
              </div>
            )}
          </div>
          {footer && (
            <div
              role="status"
              className="flex shrink-0 flex-wrap items-center gap-2 border-t px-3 py-1.5 text-xs text-muted-foreground"
              onMouseDown={(e) => e.preventDefault()}
            >
              {footer}
            </div>
          )}
        </PopoverPrimitive.Content>
      </PopoverPrimitive.Portal>
    </PopoverPrimitive.Root>
  )
}

/** 可以自由输入、也能从候选里挑的单行输入（用户、组、挂载路径这类有常用值的字段）。 */
export function ComboInput({
  value = '',
  onChange,
  options,
  placeholder,
  disabled: own,
  clearable,
  id,
  className,
  onBlur,
  ...aria
}: {
  value?: string
  onChange?: (v: string) => void
  options: readonly Option[]
  placeholder?: string
  disabled?: boolean
  clearable?: boolean
  id?: string
  className?: string
  onBlur?: (e: React.FocusEvent<HTMLInputElement>) => void
  'aria-label'?: string
  'aria-invalid'?: boolean
  'aria-describedby'?: string
  'aria-required'?: boolean
}) {
  const disabled = useDisabled(own)
  const [open, setOpen] = React.useState(false)
  const [active, setActive] = React.useState(-1)
  const box = React.useRef<HTMLDivElement>(null)
  const auto = React.useId()
  const listId = `${id ?? auto}-list`
  const q = value.trim().toLowerCase()
  const exact = options.some((o) => String(o.value).toLowerCase() === q)
  const shown = exact || !q ? options : options.filter((o) => defaultFilter(q, o))
  const visible = open && !disabled && shown.length > 0
  const pick = (o: Option) => {
    onChange?.(String(o.value))
    setOpen(false)
  }
  return (
    <PopoverPrimitive.Root open={visible} onOpenChange={setOpen}>
      <PopoverPrimitive.Anchor asChild>
        <div ref={box} className={cn('relative w-full', className)}>
          <input
            {...aria}
            id={id}
            role="combobox"
            aria-expanded={visible}
            aria-autocomplete="list"
            aria-controls={visible ? listId : undefined}
            aria-activedescendant={visible && active >= 0 ? `${listId}-${active}` : undefined}
            autoComplete="off"
            spellCheck={false}
            value={value}
            placeholder={placeholder}
            disabled={disabled}
            className="flex h-9 w-full rounded-md border border-input bg-card px-3 pr-9 text-sm transition-colors placeholder:text-muted-foreground hover:border-border-strong focus-visible:border-ring focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-ring/15 disabled:cursor-not-allowed disabled:bg-muted disabled:opacity-70 aria-[invalid=true]:border-destructive"
            onChange={(e) => {
              onChange?.(e.target.value)
              setActive(-1)
              setOpen(true)
            }}
            onMouseDown={() => setOpen(true)}
            onBlur={(e) => {
              setOpen(false)
              onBlur?.(e)
            }}
            onKeyDown={(e) => {
              if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
                e.preventDefault()
                if (!visible) return setOpen(true)
                const step = e.key === 'ArrowDown' ? 1 : -1
                setActive((i) =>
                  i < 0
                    ? step === 1
                      ? 0
                      : shown.length - 1
                    : (i + step + shown.length) % shown.length,
                )
              } else if (e.key === 'Enter' && visible && active >= 0) {
                e.preventDefault()
                pick(shown[active])
              } else if (e.key === 'Escape' && visible) {
                e.preventDefault()
                e.stopPropagation()
                e.nativeEvent.stopPropagation()
                setOpen(false)
              }
            }}
          />
          {clearable && value && !disabled ? (
            <button
              type="button"
              tabIndex={-1}
              aria-label={msg.common.clear}
              className="absolute right-2 top-1/2 flex size-5 -translate-y-1/2 items-center justify-center rounded text-muted-foreground hover:bg-accent hover:text-foreground"
              onMouseDown={(e) => e.preventDefault()}
              onClick={() => onChange?.('')}
            >
              <X className="size-3.5" />
            </button>
          ) : (
            <ChevronDown
              aria-hidden
              className="pointer-events-none absolute right-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground"
            />
          )}
        </div>
      </PopoverPrimitive.Anchor>
      <PopoverPrimitive.Portal>
        <PopoverPrimitive.Content
          role="presentation"
          align="start"
          sideOffset={4}
          onOpenAutoFocus={(e) => e.preventDefault()}
          onCloseAutoFocus={(e) => e.preventDefault()}
          onInteractOutside={(e) => {
            if (box.current?.contains(e.target as Node)) e.preventDefault()
          }}
          onWheel={(e) => e.stopPropagation()}
          className="z-50 max-h-[min(var(--radix-popover-content-available-height),280px)] w-[var(--radix-popover-trigger-width)] overflow-y-auto rounded-lg border bg-popover p-1 shadow-pop"
        >
          <div id={listId} role="listbox" onMouseDown={(e) => e.preventDefault()}>
            {shown.map((o, i) => (
              <div
                key={String(o.value)}
                id={`${listId}-${i}`}
                role="option"
                aria-selected={String(o.value) === value}
                title={o.title ?? (textOf(labelOf(o)) || undefined)}
                className={cn(
                  'flex min-h-8 cursor-pointer items-center rounded-md px-2 text-sm',
                  i === active && 'bg-accent',
                )}
                onMouseMove={() => setActive(i)}
                onClick={() => pick(o)}
              >
                {labelOf(o)}
              </div>
            ))}
          </div>
        </PopoverPrimitive.Content>
      </PopoverPrimitive.Portal>
    </PopoverPrimitive.Root>
  )
}
