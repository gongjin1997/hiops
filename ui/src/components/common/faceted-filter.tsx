import { Check, ChevronDown } from 'lucide-react'
import * as React from 'react'
import { Button } from '@/components/ui/button'
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  CommandSeparator,
} from '@/components/ui/command'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { cn } from '@/lib/utils'

export interface FacetOption {
  value: string
  label: string
  icon?: React.ReactNode
  /** 数量提示 */
  count?: number
}

/**
 * 表格工具栏里的多选筛选按钮。选中后按钮上显示已选项。
 *   <FacetedFilter title="状态" options={hostStatus.options} value={search.status} onChange={(v) => setSearch({ status: v })} />
 */
export function FacetedFilter({
  title,
  options,
  value = [],
  onChange,
  single,
  searchable = options.length > 8,
}: {
  title: string
  options: ReadonlyArray<FacetOption>
  value?: string[]
  onChange: (v: string[]) => void
  /** 单选模式 */
  single?: boolean
  searchable?: boolean
}) {
  const selected = new Set(value)
  const selectedOptions = options.filter((o) => selected.has(o.value))
  return (
    <Popover>
      <PopoverTrigger asChild>
        <Button
          variant="outline"
          className={cn(
            'gap-1.5 px-3 font-normal text-foreground/80',
            selected.size > 0 &&
              'border-primary/40 bg-primary-soft/60 text-foreground hover:bg-primary-soft',
          )}
        >
          {title}
          {selected.size > 0 && (
            <span className="max-w-[10rem] truncate font-medium text-primary">
              {selected.size > 2
                ? `${selected.size} 项`
                : selectedOptions.map((o) => o.label).join('、')}
            </span>
          )}
          <ChevronDown className="-mr-0.5 text-muted-foreground" />
        </Button>
      </PopoverTrigger>
      <PopoverContent className="w-56 p-0" align="start">
        <Command>
          {searchable && <CommandInput placeholder={`搜索${title}`} />}
          <CommandList>
            <CommandEmpty>没有匹配的选项</CommandEmpty>
            <CommandGroup>
              {options.map((o) => {
                const on = selected.has(o.value)
                return (
                  <CommandItem
                    key={o.value}
                    value={o.label}
                    onSelect={() => {
                      if (single) onChange(on ? [] : [o.value])
                      else onChange(on ? value.filter((v) => v !== o.value) : [...value, o.value])
                    }}
                  >
                    <span
                      className={cn(
                        'flex size-4 items-center justify-center border border-input',
                        single ? 'rounded-full' : 'rounded-[4px]',
                        on && 'border-primary bg-primary text-primary-foreground',
                      )}
                    >
                      {on && <Check className="!size-3" strokeWidth={3} />}
                    </span>
                    {o.icon}
                    <span className="flex-1 truncate">{o.label}</span>
                    {o.count !== undefined && (
                      <span className="text-xs tabular-nums text-muted-foreground">{o.count}</span>
                    )}
                  </CommandItem>
                )
              })}
            </CommandGroup>
            {selected.size > 0 && (
              <>
                <CommandSeparator />
                <CommandGroup>
                  <CommandItem
                    onSelect={() => onChange([])}
                    className="justify-center text-muted-foreground"
                  >
                    清除筛选
                  </CommandItem>
                </CommandGroup>
              </>
            )}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  )
}
