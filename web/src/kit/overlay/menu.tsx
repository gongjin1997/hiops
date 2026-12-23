import * as React from 'react'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Link } from '@/lib/router'
import { cn } from '@/lib/utils'

/** 一项操作。去别的页面写 to（能在新标签页打开），其余写 onClick；禁用时必须写原因。 */
export type ActionDef = {
  key: string
  label: React.ReactNode
  icon?: React.ReactNode
  danger?: boolean
} & ({ onClick: () => void; to?: undefined } | { to: string; onClick?: undefined }) &
  ({ disabled?: false; disabledReason?: undefined } | { disabled: boolean; disabledReason: string })

/**
 * 点按钮弹出的操作菜单。危险操作自动排到最后并用分隔线隔开；不可用的项在名称下面写原因。
 * children 是触发按钮。
 */
export function ActionMenu({
  items,
  children,
  align = 'end',
  onOpenChange,
  className,
  label,
}: {
  items: (ActionDef | false | null | undefined)[]
  children: React.ReactElement
  align?: 'start' | 'end'
  onOpenChange?: (open: boolean) => void
  className?: string
  label?: string
}) {
  const list = items.filter(Boolean) as ActionDef[]
  const ordered = [...list.filter((a) => !a.danger), ...list.filter((a) => a.danger)]
  const firstDanger = ordered.findIndex((a) => a.danger)
  return (
    <DropdownMenu onOpenChange={onOpenChange} modal={false}>
      <DropdownMenuTrigger asChild>{children}</DropdownMenuTrigger>
      <DropdownMenuContent align={align} aria-label={label} className={cn('max-w-72', className)}>
        {ordered.map((a, i) => {
          const body = a.disabled ? (
            <span className="min-w-0">
              <span className="block">{a.label}</span>
              <span className="block whitespace-normal text-xs text-muted-foreground">
                {a.disabledReason}
              </span>
            </span>
          ) : (
            a.label
          )
          return (
            <React.Fragment key={a.key}>
              {i > 0 && i === firstDanger && <DropdownMenuSeparator />}
              {a.to !== undefined && !a.disabled ? (
                <DropdownMenuItem asChild destructive={a.danger}>
                  <Link to={a.to}>
                    {a.icon}
                    {body}
                  </Link>
                </DropdownMenuItem>
              ) : (
                <DropdownMenuItem
                  disabled={a.disabled}
                  destructive={a.danger}
                  onSelect={() => a.onClick?.()}
                >
                  {a.icon}
                  {body}
                </DropdownMenuItem>
              )}
            </React.Fragment>
          )
        })}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
