import { useQuery } from '@tanstack/react-query'
import { Check, ChevronDown, Loader2, X } from 'lucide-react'
import * as React from 'react'
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from '@/components/ui/command'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { useDebouncedValue } from '@/hooks/use-debounce'
import { cn } from '@/lib/utils'

export interface ComboOption {
  value: string
  label: string
  description?: string
  /** 分组名，同组的选项排在一起 */
  group?: string
  disabled?: boolean
}

interface BaseProps {
  placeholder?: string
  searchPlaceholder?: string
  emptyText?: string
  disabled?: boolean
  className?: string
  id?: string
  'aria-invalid'?: boolean
  /** 静态选项 */
  options?: ReadonlyArray<ComboOption>
  /**
   * 远程搜索：根据关键字从接口取选项（例如选择用户、选择主机）。
   * queryKey 用来缓存，keyword 变化会重新请求。
   */
  remote?: {
    queryKey: readonly unknown[]
    fetch: (keyword: string, signal: AbortSignal) => Promise<ComboOption[]>
  }
  /** 已选值对应的显示文字（远程模式下，选项可能还没加载） */
  selectedLabels?: Record<string, string>
}

type SingleProps = BaseProps & {
  multiple?: false
  value?: string | null
  onChange?: (v: string | undefined) => void
  clearable?: boolean
}
type MultiProps = BaseProps & {
  multiple: true
  value?: string[]
  onChange?: (v: string[]) => void
  maxTags?: number
}

function groupList(list: ReadonlyArray<ComboOption>) {
  const map = new Map<string, ComboOption[]>()
  list.forEach((o) => map.set(o.group ?? '', [...(map.get(o.group ?? '') ?? []), o]))
  return [...map.entries()]
}

/**
 * 可搜索的选择器，支持单选、多选、远程搜索。
 *   <Combobox options={userOptions} value={v} onChange={setV} />
 *   <Combobox multiple remote={{ queryKey: ['users'], fetch: searchUsers }} value={ids} onChange={setIds} />
 */
export function Combobox(props: SingleProps | MultiProps) {
  const {
    placeholder = '请选择',
    searchPlaceholder = '搜索',
    emptyText = '没有匹配的选项',
    disabled,
    className,
    options = [],
    remote,
    selectedLabels,
  } = props
  const [open, setOpen] = React.useState(false)
  const [keyword, setKeyword] = React.useState('')
  const debounced = useDebouncedValue(keyword, 300)

  const remoteQuery = useQuery({
    queryKey: [...(remote?.queryKey ?? ['combobox']), debounced],
    queryFn: ({ signal }) => remote!.fetch(debounced, signal),
    enabled: !!remote && open,
    staleTime: 60_000,
  })

  const list = remote ? (remoteQuery.data ?? []) : options
  // 记住选中项的文字：远程搜索换了关键字后，已选项可能不在当前结果里
  const [picked, setPicked] = React.useState<Record<string, string>>({})
  const labelOf = (v: string) =>
    selectedLabels?.[v] ??
    picked[v] ??
    list.find((o) => o.value === v)?.label ??
    options.find((o) => o.value === v)?.label ??
    v

  const values = props.multiple ? (props.value ?? []) : props.value ? [props.value] : []
  const toggle = (v: string) => {
    const label = list.find((o) => o.value === v)?.label
    if (label) setPicked((p) => (p[v] === label ? p : { ...p, [v]: label }))
    if (props.multiple) {
      const next = values.includes(v) ? values.filter((x) => x !== v) : [...values, v]
      props.onChange?.(next)
    } else {
      props.onChange?.(v === props.value ? undefined : v)
      setOpen(false)
    }
  }

  return (
    <Popover open={open} onOpenChange={(o) => !disabled && setOpen(o)}>
      <PopoverTrigger asChild>
        <button
          type="button"
          id={props.id}
          role="combobox"
          aria-expanded={open}
          aria-invalid={props['aria-invalid']}
          disabled={disabled}
          className={cn(
            'group/trigger flex min-h-9 w-full items-center gap-2 rounded-md border border-input bg-card px-3 py-1 text-left text-sm transition-[border-color,box-shadow] hover:border-border-strong focus-visible:border-ring focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-ring/15 disabled:cursor-not-allowed disabled:bg-muted disabled:opacity-70 aria-[invalid=true]:border-destructive data-[state=open]:border-ring data-[state=open]:ring-[3px] data-[state=open]:ring-ring/15',
            className,
          )}
        >
          <span className="flex min-w-0 flex-1 flex-wrap items-center gap-1">
            {values.length === 0 && <span className="text-muted-foreground">{placeholder}</span>}
            {!props.multiple && values[0] && <span className="truncate">{labelOf(values[0])}</span>}
            {props.multiple &&
              values.slice(0, props.maxTags ?? 3).map((v) => (
                <span
                  key={v}
                  className="inline-flex h-6 max-w-40 items-center gap-1 whitespace-nowrap rounded bg-secondary pl-1.5 pr-0.5 text-xs"
                >
                  <span className="truncate">{labelOf(v)}</span>
                  <span
                    role="button"
                    tabIndex={-1}
                    aria-label="移除"
                    className="flex size-4 items-center justify-center rounded text-muted-foreground hover:bg-foreground/10 hover:text-foreground"
                    onPointerDown={(e) => {
                      e.preventDefault()
                      e.stopPropagation()
                      toggle(v)
                    }}
                  >
                    <X className="!size-3" />
                  </span>
                </span>
              ))}
            {props.multiple && values.length > (props.maxTags ?? 3) && (
              <span className="inline-flex h-6 items-center rounded bg-secondary px-1.5 text-xs tabular-nums text-muted-foreground">
                +{values.length - (props.maxTags ?? 3)}
              </span>
            )}
          </span>
          {!props.multiple && props.clearable && values[0] && !disabled ? (
            <span
              role="button"
              tabIndex={-1}
              aria-label="清除"
              className="flex size-5 items-center justify-center rounded text-muted-foreground hover:bg-accent"
              onPointerDown={(e) => {
                e.preventDefault()
                e.stopPropagation()
                props.onChange?.(undefined)
              }}
            >
              <X className="size-3.5" />
            </span>
          ) : (
            <ChevronDown className="size-4 shrink-0 text-muted-foreground transition-transform duration-200 group-data-[state=open]/trigger:rotate-180" />
          )}
        </button>
      </PopoverTrigger>
      <PopoverContent
        className="w-[var(--radix-popover-trigger-width)] min-w-[220px] p-0"
        align="start"
      >
        <Command shouldFilter={!remote}>
          <CommandInput
            placeholder={searchPlaceholder}
            value={keyword}
            onValueChange={setKeyword}
          />
          <CommandList>
            {remote && remoteQuery.isFetching ? (
              <div className="flex items-center justify-center gap-2 py-6 text-sm text-muted-foreground">
                <Loader2 className="size-4 animate-spin" />
                正在搜索
              </div>
            ) : (
              <CommandEmpty>{emptyText}</CommandEmpty>
            )}
            {groupList(list).map(([group, items]) => (
              <CommandGroup key={group} heading={group || undefined}>
                {items.map((o) => {
                  const on = values.includes(o.value)
                  return (
                    <CommandItem
                      key={o.value}
                      value={`${o.label} ${o.description ?? ''} ${o.value}`}
                      disabled={o.disabled}
                      onSelect={() => toggle(o.value)}
                    >
                      {props.multiple ? (
                        <span
                          aria-hidden
                          className={cn(
                            'flex size-4 shrink-0 items-center justify-center rounded-[4px] border transition-colors',
                            on
                              ? 'border-primary bg-primary text-primary-foreground'
                              : 'border-input bg-card',
                          )}
                        >
                          {on && <Check className="!size-3" strokeWidth={3} />}
                        </span>
                      ) : (
                        <Check className={cn('text-primary', on ? 'opacity-100' : 'opacity-0')} />
                      )}
                      <div className="min-w-0 flex-1">
                        <div className={cn('truncate', on && !props.multiple && 'font-medium')}>
                          {o.label}
                        </div>
                        {o.description && (
                          <div className="truncate text-xs text-muted-foreground">
                            {o.description}
                          </div>
                        )}
                      </div>
                    </CommandItem>
                  )
                })}
              </CommandGroup>
            ))}
          </CommandList>
          {props.multiple && list.length > 0 && (
            <div className="flex items-center justify-between border-t px-3 py-2 text-xs text-muted-foreground">
              <span className="tabular-nums">已选 {values.length} 项</span>
              <span className="flex gap-3">
                <button
                  type="button"
                  className="hover:text-foreground"
                  onClick={() =>
                    props.onChange?.(
                      Array.from(
                        new Set([
                          ...values,
                          ...list.filter((o) => !o.disabled).map((o) => o.value),
                        ]),
                      ),
                    )
                  }
                >
                  全选
                </button>
                <button
                  type="button"
                  className="hover:text-foreground disabled:opacity-50"
                  disabled={!values.length}
                  onClick={() => props.onChange?.([])}
                >
                  清空
                </button>
              </span>
            </div>
          )}
        </Command>
      </PopoverContent>
    </Popover>
  )
}
