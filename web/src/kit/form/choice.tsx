import * as RadioPrimitive from '@radix-ui/react-radio-group'
import { Search } from 'lucide-react'
import * as React from 'react'
import { Input } from '@/components/ui/input'
import { msg } from '@/i18n'
import { cn } from '@/lib/utils'
import { useDisabled } from '../controls/disabled'
import { Checkbox } from '../controls/toggles'

export interface OptionCard {
  value: string
  title: React.ReactNode
  description?: React.ReactNode
  disabled?: boolean
}

/** 选项卡片：2 到 6 个需要一句解释、决定后面流程的互斥选项。方向键切换。 */
export function OptionCards({
  options,
  value,
  onChange,
  columns = 3,
  label,
}: {
  options: OptionCard[]
  value?: string
  onChange?: (v: string) => void
  columns?: 1 | 2 | 3
  label: string
}) {
  const disabled = useDisabled(undefined)
  const base = React.useId()
  return (
    <RadioPrimitive.Root
      value={value ?? ''}
      onValueChange={onChange}
      aria-label={label}
      disabled={disabled}
      className={cn(
        'grid gap-3',
        columns === 2 && 'sm:grid-cols-2',
        columns === 3 && 'sm:grid-cols-2 lg:grid-cols-3',
      )}
    >
      {options.map((o) => (
        <RadioPrimitive.Item
          key={o.value}
          value={o.value}
          disabled={o.disabled}
          aria-labelledby={`${base}-${o.value}-t`}
          aria-describedby={o.description ? `${base}-${o.value}-d` : undefined}
          className="group/card flex items-start gap-2.5 rounded-lg border bg-card p-3.5 text-left outline-none transition-colors hover:border-border-strong focus-visible:ring-2 focus-visible:ring-ring/50 disabled:cursor-not-allowed disabled:opacity-55 data-[state=checked]:border-primary data-[state=checked]:bg-primary-soft"
        >
          <span
            aria-hidden
            className="mt-[3px] flex size-4 shrink-0 items-center justify-center rounded-full border border-input bg-card group-data-[state=checked]/card:border-primary"
          >
            <RadioPrimitive.Indicator className="size-2 rounded-full bg-primary" />
          </span>
          <span className="min-w-0">
            <span id={`${base}-${o.value}-t`} className="block text-sm font-medium">
              {o.title}
            </span>
            {o.description && (
              <span
                id={`${base}-${o.value}-d`}
                className="mt-0.5 block text-13 text-muted-foreground"
              >
                {o.description}
              </span>
            )}
          </span>
        </RadioPrimitive.Item>
      ))}
    </RadioPrimitive.Root>
  )
}

export interface CheckOption {
  value: string
  label: React.ReactNode
  disabled?: boolean
  group?: string
}

/** 勾选列表：从一批同类对象里多选。顶部全选和计数；分组时组名控制整组。 */
export function CheckList({
  options,
  value,
  onChange,
  groups,
  label,
  searchable,
}: {
  options: CheckOption[]
  value: string[]
  onChange: (v: string[]) => void
  groups?: string[]
  label: string
  searchable?: boolean
}) {
  const [q, setQ] = React.useState('')
  const selected = new Set(value)
  const enabled = options.filter((o) => !o.disabled)
  const shown = React.useMemo(() => {
    const kw = q.trim().toLowerCase()
    return kw
      ? options.filter(
          (o) => o.value.toLowerCase().includes(kw) || String(o.label).toLowerCase().includes(kw),
        )
      : options
  }, [options, q])
  const setMany = (vals: string[], on: boolean) => {
    const next = new Set(value)
    for (const v of vals) {
      if (on) next.add(v)
      else next.delete(v)
    }
    onChange([...next])
  }
  const state = (list: CheckOption[]) => {
    const all = list.length > 0 && list.every((o) => selected.has(o.value))
    return { checked: all, indeterminate: !all && list.some((o) => selected.has(o.value)) }
  }
  const items = (list: CheckOption[]) => (
    <div className="flex flex-wrap gap-x-6 gap-y-2">
      {list.map((o) => (
        <Checkbox
          key={o.value}
          checked={selected.has(o.value)}
          disabled={o.disabled}
          onChange={(on) => onChange(on ? [...value, o.value] : value.filter((x) => x !== o.value))}
        >
          {o.label}
        </Checkbox>
      ))}
    </div>
  )
  return (
    <div role="group" aria-label={label} className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-3">
        <Checkbox
          {...state(enabled)}
          onChange={(on) =>
            setMany(
              enabled.map((o) => o.value),
              on,
            )
          }
        >
          {msg.common.selectAll}
        </Checkbox>
        <span className="text-13 tabular-nums text-muted-foreground">
          {msg.common.selectedOf(value.length, enabled.length)}
        </span>
        {(searchable ?? options.length > 20) && (
          <Input
            size="sm"
            wrapperClassName="w-56"
            leading={<Search aria-hidden />}
            clearable
            value={q}
            onChange={(e) => setQ(e.target.value)}
            placeholder={msg.common.search}
            aria-label={msg.common.search}
          />
        )}
      </div>
      {groups
        ? groups.map((g) => {
            const list = shown.filter((o) => o.group === g)
            if (!list.length) return null
            const free = list.filter((o) => !o.disabled)
            return (
              <div key={g} className="flex flex-col gap-2">
                <Checkbox
                  {...state(free)}
                  disabled={!free.length}
                  onChange={(on) =>
                    setMany(
                      free.map((o) => o.value),
                      on,
                    )
                  }
                >
                  <span className="font-medium">{g}</span>
                </Checkbox>
                <div className="pl-6">{items(list)}</div>
              </div>
            )
          })
        : items(shown)}
    </div>
  )
}
