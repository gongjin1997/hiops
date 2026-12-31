import * as RadioPrimitive from '@radix-ui/react-radio-group'
import * as React from 'react'
import { Checkbox as Box } from '@/components/ui/checkbox'
import { RadioGroupItem, RadioGroupRoot } from '@/components/ui/radio-group'
import { Switch as BaseSwitch } from '@/components/ui/switch'
import { Tooltip } from '@/components/ui/tooltip'
import { usePhone } from '@/lib/compat/useMedia'
import { cn } from '@/lib/utils'
import { IconButton } from '../display/icon-button'
import { useEdgeFade } from '../layout/edge-fade'
import { DisabledContext, useDisabled } from './disabled'

/** 组合控件的标记：表单项用 aria-labelledby 把标签和它关联（label for 只能指向单个输入框）。 */
export const GROUP_CONTROL = Symbol('group-control')

export interface CheckboxProps {
  checked?: boolean
  indeterminate?: boolean
  onChange?: (checked: boolean) => void
  disabled?: boolean
  children?: React.ReactNode
  id?: string
  className?: string
  'aria-label'?: string
  'aria-labelledby'?: string
  'aria-describedby'?: string
  'aria-invalid'?: boolean
}

/** 复选框，可带文字；点文字也能勾选。 */
export const Checkbox = React.forwardRef<HTMLButtonElement, CheckboxProps>(
  (
    { checked = false, indeterminate, onChange, disabled: own, children, className, ...rest },
    ref,
  ) => {
    const disabled = useDisabled(own)
    const box = (
      <Box
        {...rest}
        ref={ref}
        checked={indeterminate ? 'indeterminate' : checked}
        disabled={disabled}
        onCheckedChange={(v) => onChange?.(v === true)}
        className={children ? 'mt-[3px]' : className}
      />
    )
    if (children === undefined || children === null) return box
    return (
      <label
        className={cn(
          'inline-flex cursor-pointer items-start gap-2 text-sm',
          disabled && 'cursor-not-allowed text-muted-foreground',
          className,
        )}
      >
        {box}
        <span className="min-w-0">{children}</span>
      </label>
    )
  },
)
Checkbox.displayName = 'Checkbox'

export interface ChoiceOption<V extends string | number = string> {
  value: V
  label: React.ReactNode
  disabled?: boolean
}
type Choices<V extends string | number> = readonly (V | ChoiceOption<V>)[]
const normalize = <V extends string | number>(options: Choices<V>): ChoiceOption<V>[] =>
  options.map((o) => (typeof o === 'object' ? o : { value: o, label: String(o) }))

interface GroupProps {
  disabled?: boolean
  className?: string
  id?: string
  'aria-label'?: string
  'aria-labelledby'?: string
  'aria-describedby'?: string
}

/** 一组复选框。 */
export function CheckboxGroup<V extends string | number = string>({
  value = [],
  onChange,
  options,
  disabled: own,
  className,
  ...rest
}: GroupProps & {
  value?: V[]
  onChange?: (value: V[]) => void
  options: Choices<V>
}) {
  const disabled = useDisabled(own)
  return (
    <div role="group" {...rest} className={cn('flex flex-wrap gap-x-5 gap-y-2', className)}>
      {normalize(options).map((o) => (
        <Checkbox
          key={String(o.value)}
          checked={value.includes(o.value)}
          disabled={disabled || o.disabled}
          onChange={(on) =>
            onChange?.(on ? [...value, o.value] : value.filter((v) => v !== o.value))
          }
        >
          {o.label}
        </Checkbox>
      ))}
    </div>
  )
}

/** 单选组：直接给 options，或者在里面写 <Radio value>。值可以是字符串、数字或布尔。 */
export function RadioGroup<V extends string | number | boolean = string>({
  value,
  onChange,
  options,
  disabled: own,
  className,
  vertical,
  children,
  ...rest
}: GroupProps & {
  value?: V
  onChange?: (value: V) => void
  options?: readonly { value: V; label: React.ReactNode; disabled?: boolean }[]
  vertical?: boolean
  children?: React.ReactNode
}) {
  const disabled = useDisabled(own)
  const known = React.useRef(new Map<string, unknown>())
  options?.forEach((o) => known.current.set(String(o.value), o.value))
  const register = React.useCallback((v: unknown) => known.current.set(String(v), v), [])
  return (
    <RadioRegistry.Provider value={register}>
      <RadioGroupRoot
        {...rest}
        value={value === undefined || value === null ? '' : String(value)}
        onValueChange={(v) => onChange?.((known.current.get(v) ?? v) as V)}
        disabled={disabled}
        className={cn('flex flex-wrap gap-x-5 gap-y-2', vertical && 'flex-col', className)}
      >
        <DisabledContext.Provider value={disabled}>
          {options?.map((o) => (
            <Radio key={String(o.value)} value={o.value} disabled={o.disabled}>
              {o.label}
            </Radio>
          ))}
          {children}
        </DisabledContext.Provider>
      </RadioGroupRoot>
    </RadioRegistry.Provider>
  )
}
const RadioRegistry = React.createContext<(v: unknown) => void>(() => undefined)

export function Radio({
  value,
  disabled: own,
  children,
  className,
}: {
  value: string | number | boolean
  disabled?: boolean
  children?: React.ReactNode
  className?: string
}) {
  const disabled = useDisabled(own)
  const register = React.useContext(RadioRegistry)
  register(value)
  return (
    <label
      className={cn(
        'inline-flex cursor-pointer items-start gap-2 text-sm',
        disabled && 'cursor-not-allowed text-muted-foreground',
        className,
      )}
    >
      <RadioGroupItem value={String(value)} disabled={disabled} className="mt-[3px]" />
      <span className="min-w-0">{children}</span>
    </label>
  )
}

export interface SwitchProps {
  checked?: boolean
  onChange?: (checked: boolean) => void
  disabled?: boolean
  size?: 'sm' | 'default'
  id?: string
  /** 开关右侧跟着状态变的文字 */
  labels?: { on: React.ReactNode; off: React.ReactNode }
  className?: string
  'aria-label'?: string
  'aria-labelledby'?: string
  'aria-describedby'?: string
}

export function Switch({
  checked = false,
  onChange,
  disabled: own,
  labels,
  className,
  ...rest
}: SwitchProps) {
  const disabled = useDisabled(own)
  const node = (
    <BaseSwitch
      {...rest}
      checked={checked}
      onCheckedChange={(v) => onChange?.(v)}
      disabled={disabled}
      className={labels ? undefined : className}
    />
  )
  if (!labels) return node
  return (
    <span className={cn('inline-flex items-center gap-2 text-sm', className)}>
      {node}
      <span className="text-muted-foreground">{checked ? labels.on : labels.off}</span>
    </span>
  )
}

/** 分段切换：两三个互斥的视图或取值，点一下立即生效。用单选组的语义，方向键可以切换。 */
export function Segmented<V extends string | number = string>({
  value,
  onChange,
  options,
  size = 'default',
  block,
  disabled: own,
  className,
  ...rest
}: GroupProps & {
  value?: V
  onChange?: (v: V) => void
  /** iconOnly：只画图标，文字留给读屏和悬停提示（“表格视图”“蜂窝视图”这类工具开关）；手机上两个图标收成一个按钮 */
  options: readonly (V | (ChoiceOption<V> & { icon?: React.ReactNode; iconOnly?: boolean }))[]
  size?: 'sm' | 'default'
  block?: boolean
}) {
  const disabled = useDisabled(own)
  const phone = usePhone()
  const list = options.map((o) =>
    typeof o === 'object'
      ? { icon: undefined, iconOnly: false, ...o }
      : { value: o, label: String(o), icon: undefined, iconOnly: false, disabled: false },
  )
  // 选项比一行还宽时左右滑，被切住的那一头渐隐
  const root = React.useRef<HTMLDivElement>(null)
  const fade = useEdgeFade(root, list.length)
  // 手机一行放不下几样东西：两个图标二选一时只放一个按钮，图标是点了以后换成的那一个
  const other =
    phone && list.length === 2 && list.every((o) => o.iconOnly)
      ? list.find((o) => o.value !== value)
      : undefined
  if (other)
    return (
      <IconButton
        label={String(other.label)}
        icon={other.icon}
        disabled={disabled || other.disabled}
        className={className}
        onClick={() => onChange?.(other.value)}
      />
    )
  return (
    <RadioGroupRoot
      {...rest}
      ref={root}
      style={fade}
      value={value === undefined ? '' : String(value)}
      disabled={disabled}
      orientation="horizontal"
      onValueChange={(v) => {
        const hit = list.find((o) => String(o.value) === v)
        if (hit) onChange?.(hit.value)
      }}
      className={cn(
        'scrollbar-none max-w-full items-center gap-0.5 overflow-x-auto rounded-lg bg-fill p-0.5 dark:bg-background',
        block ? 'flex' : 'inline-flex',
        className,
      )}
    >
      {list.map((o) => (
        <RadioPrimitive.Item
          key={String(o.value)}
          value={String(o.value)}
          disabled={o.disabled}
          className={cn(
            'inline-flex shrink-0 items-center justify-center gap-1.5 whitespace-nowrap rounded-md font-medium text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:text-disabled-foreground data-[state=checked]:bg-card data-[state=checked]:text-foreground data-[state=checked]:shadow-xs dark:data-[state=checked]:bg-fill-hover [&_svg]:size-4',
            size === 'sm' ? 'h-7 text-13' : 'h-8 text-sm',
            !o.iconOnly && (size === 'sm' ? 'px-2.5' : 'px-3'),
            block && 'flex-1',
          )}
        >
          {o.iconOnly ? (
            <Tooltip content={o.label}>
              <span className="flex h-full items-center px-2.5">
                {o.icon}
                <span className="sr-only">{o.label}</span>
              </span>
            </Tooltip>
          ) : (
            <>
              {o.icon}
              {o.label}
            </>
          )}
        </RadioPrimitive.Item>
      ))}
    </RadioGroupRoot>
  )
}

for (const c of [CheckboxGroup, RadioGroup, Segmented]) Object.assign(c, { [GROUP_CONTROL]: true })
