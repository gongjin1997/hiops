import * as SelectPrimitive from '@radix-ui/react-select'
import { Check, ChevronDown, ChevronUp, Loader2, X } from 'lucide-react'
import * as React from 'react'
import { cn } from '@/lib/utils'

export const SelectRoot = SelectPrimitive.Root
export const SelectGroup = SelectPrimitive.Group
export const SelectValue = SelectPrimitive.Value

export const SelectTrigger = React.forwardRef<
  React.ElementRef<typeof SelectPrimitive.Trigger>,
  React.ComponentPropsWithoutRef<typeof SelectPrimitive.Trigger>
>(({ className, children, ...props }, ref) => (
  <SelectPrimitive.Trigger
    ref={ref}
    className={cn(
      'group/trigger flex h-9 w-full items-center justify-between gap-2 whitespace-nowrap rounded-md border border-input bg-card px-3 text-sm transition-[border-color,box-shadow] hover:border-border-strong focus:outline-none focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/15 disabled:cursor-not-allowed disabled:bg-muted disabled:opacity-70 aria-[invalid=true]:border-destructive data-[state=open]:border-ring data-[placeholder]:text-muted-foreground data-[state=open]:ring-[3px] data-[state=open]:ring-ring/15 [&>span]:flex [&>span]:min-w-0 [&>span]:items-center [&>span]:gap-2 [&>span]:truncate',
      className,
    )}
    {...props}
  >
    {children}
    <SelectPrimitive.Icon asChild>
      <ChevronDown className="size-4 shrink-0 text-muted-foreground transition-transform duration-200 group-data-[state=open]/trigger:rotate-180" />
    </SelectPrimitive.Icon>
  </SelectPrimitive.Trigger>
))
SelectTrigger.displayName = 'SelectTrigger'

export const SelectContent = React.forwardRef<
  React.ElementRef<typeof SelectPrimitive.Content>,
  React.ComponentPropsWithoutRef<typeof SelectPrimitive.Content>
>(({ className, children, position = 'popper', ...props }, ref) => (
  <SelectPrimitive.Portal>
    <SelectPrimitive.Content
      ref={ref}
      position={position}
      className={cn(
        'relative z-50 max-h-[min(var(--radix-select-content-available-height),360px)] min-w-[8rem] overflow-hidden rounded-lg border bg-popover text-popover-foreground shadow-pop data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0 data-[state=closed]:zoom-out-[0.98] data-[state=open]:zoom-in-[0.98] data-[side=bottom]:slide-in-from-top-1 data-[side=top]:slide-in-from-bottom-1',
        position === 'popper' &&
          'w-full min-w-[var(--radix-select-trigger-width)] data-[side=bottom]:translate-y-1 data-[side=top]:-translate-y-1',
        className,
      )}
      {...props}
    >
      <SelectPrimitive.ScrollUpButton className="flex h-6 cursor-default items-center justify-center">
        <ChevronUp className="size-4" />
      </SelectPrimitive.ScrollUpButton>
      <SelectPrimitive.Viewport className="p-1">{children}</SelectPrimitive.Viewport>
      <SelectPrimitive.ScrollDownButton className="flex h-6 cursor-default items-center justify-center">
        <ChevronDown className="size-4" />
      </SelectPrimitive.ScrollDownButton>
    </SelectPrimitive.Content>
  </SelectPrimitive.Portal>
))
SelectContent.displayName = 'SelectContent'

export const SelectLabel = React.forwardRef<
  React.ElementRef<typeof SelectPrimitive.Label>,
  React.ComponentPropsWithoutRef<typeof SelectPrimitive.Label>
>(({ className, ...props }, ref) => (
  <SelectPrimitive.Label
    ref={ref}
    className={cn('px-2 py-1.5 text-xs font-medium text-muted-foreground', className)}
    {...props}
  />
))
SelectLabel.displayName = 'SelectLabel'

export const SelectItem = React.forwardRef<
  React.ElementRef<typeof SelectPrimitive.Item>,
  React.ComponentPropsWithoutRef<typeof SelectPrimitive.Item> & { raw?: boolean }
>(({ className, children, raw, ...props }, ref) => (
  <SelectPrimitive.Item
    ref={ref}
    className={cn(
      'relative flex min-h-8 w-full cursor-default select-none items-center gap-2 rounded-md py-1.5 pl-2 pr-8 text-sm outline-none transition-colors focus:bg-accent focus:text-accent-foreground data-[disabled]:pointer-events-none data-[state=checked]:font-medium data-[disabled]:opacity-50 [&_svg]:size-4 [&_svg]:shrink-0',
      className,
    )}
    {...props}
  >
    <span className="absolute right-2 flex size-3.5 items-center justify-center">
      <SelectPrimitive.ItemIndicator>
        <Check className="size-4 text-primary" />
      </SelectPrimitive.ItemIndicator>
    </span>
    {raw ? children : <SelectPrimitive.ItemText>{children}</SelectPrimitive.ItemText>}
  </SelectPrimitive.Item>
))
SelectItem.displayName = 'SelectItem'

export const SelectSeparator = React.forwardRef<
  React.ElementRef<typeof SelectPrimitive.Separator>,
  React.ComponentPropsWithoutRef<typeof SelectPrimitive.Separator>
>(({ className, ...props }, ref) => (
  <SelectPrimitive.Separator
    ref={ref}
    className={cn('-mx-1 my-1 h-px bg-border', className)}
    {...props}
  />
))
SelectSeparator.displayName = 'SelectSeparator'

export interface SelectOption<V extends string = string> {
  value: V
  label: React.ReactNode
  /** 选项下方的一行说明（只在下拉里显示） */
  description?: React.ReactNode
  /** 选项前的图标 */
  icon?: React.ReactNode
  /** 分组名，同组的选项排在一起，组名显示在上方 */
  group?: string
  disabled?: boolean
}

export interface SelectProps<V extends string = string> {
  value?: V | null
  onChange?: (value: V | undefined) => void
  options: ReadonlyArray<SelectOption<V>>
  placeholder?: string
  disabled?: boolean
  /** 显示清除按钮 */
  clearable?: boolean
  /** 选项正在加载 */
  loading?: boolean
  /** 没有选项时的提示 */
  emptyText?: React.ReactNode
  size?: 'sm' | 'default'
  className?: string
  id?: string
  name?: string
  'aria-invalid'?: boolean
  /** 没有可见标签时（比如表格里、可增删的行里）给读屏用的名字 */
  'aria-label'?: string
  /** 一出现就展开（例如表格里点击单元格进入编辑） */
  defaultOpen?: boolean
  onOpenChange?: (open: boolean) => void
}

/**
 * 简化用法的下拉选择：<Select options={dict.options} value={v} onChange={setV} />
 * 选项可以带 description（说明）、icon（图标）、group（分组）。
 * 选项多于 10 个、需要搜索时用 Combobox。
 */
export function Select<V extends string = string>({
  value,
  onChange,
  options,
  placeholder = '请选择',
  disabled,
  clearable,
  loading,
  emptyText = '没有可选的项',
  size = 'default',
  className,
  id,
  name,
  defaultOpen,
  onOpenChange,
  ...rest
}: SelectProps<V>) {
  const groups = React.useMemo(() => {
    const map = new Map<string, SelectOption<V>[]>()
    options.forEach((o) => {
      const key = o.group ?? ''
      map.set(key, [...(map.get(key) ?? []), o])
    })
    return [...map.entries()]
  }, [options])
  const selected = options.find((o) => o.value === value)

  return (
    <SelectRoot
      value={value ?? ''}
      onValueChange={(v) => onChange?.((v || undefined) as V | undefined)}
      disabled={disabled}
      name={name}
      defaultOpen={defaultOpen}
      onOpenChange={onOpenChange}
    >
      <div className={cn('group/select relative', className)}>
        <SelectTrigger
          id={id}
          aria-invalid={rest['aria-invalid']}
          aria-label={rest['aria-label']}
          className={cn(size === 'sm' && 'h-8 text-13', clearable && value && 'pr-9')}
        >
          {/* 触发器里只显示图标和名字，不显示说明 */}
          <SelectValue placeholder={placeholder}>
            {selected ? (
              <>
                {selected.icon}
                <span className="truncate">{selected.label}</span>
              </>
            ) : undefined}
          </SelectValue>
        </SelectTrigger>
        {clearable && value && !disabled && (
          <button
            type="button"
            aria-label="清除"
            className="absolute right-8 top-1/2 flex size-5 -translate-y-1/2 items-center justify-center rounded text-muted-foreground opacity-0 transition-opacity hover:bg-accent hover:text-foreground focus-visible:opacity-100 group-hover/select:opacity-100"
            onPointerDown={(e) => {
              e.preventDefault()
              e.stopPropagation()
              onChange?.(undefined)
            }}
          >
            <X className="size-3.5" />
          </button>
        )}
      </div>
      <SelectContent>
        {loading ? (
          <div className="flex items-center justify-center gap-2 py-5 text-sm text-muted-foreground">
            <Loader2 className="size-4 animate-spin" />
            正在加载
          </div>
        ) : options.length === 0 ? (
          <div className="py-5 text-center text-sm text-muted-foreground">{emptyText}</div>
        ) : (
          groups.map(([group, items], gi) => (
            <SelectGroup key={group || gi}>
              {gi > 0 && <SelectSeparator />}
              {group && <SelectLabel>{group}</SelectLabel>}
              {items.map((o) => (
                <SelectItem
                  key={o.value}
                  raw
                  value={o.value}
                  disabled={o.disabled}
                  className={cn(o.description && 'items-start py-2')}
                >
                  {o.icon && (
                    <span
                      className={cn(
                        'flex shrink-0 text-muted-foreground',
                        o.description && 'mt-0.5',
                      )}
                    >
                      {o.icon}
                    </span>
                  )}
                  <span className="min-w-0">
                    <SelectPrimitive.ItemText>{o.label}</SelectPrimitive.ItemText>
                    {o.description && (
                      <span className="block text-xs font-normal text-muted-foreground">
                        {o.description}
                      </span>
                    )}
                  </span>
                </SelectItem>
              ))}
            </SelectGroup>
          ))
        )}
      </SelectContent>
    </SelectRoot>
  )
}
