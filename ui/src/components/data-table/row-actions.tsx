import { MoreHorizontal } from 'lucide-react'
import * as React from 'react'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { useAuthStore } from '@/stores/auth'
import type { PermissionRequirement } from '@/lib/permission'
import { cn } from '@/lib/utils'

export interface RowAction {
  label: string
  icon?: React.ReactNode
  onClick: () => unknown
  danger?: boolean
  disabled?: boolean
  hidden?: boolean
  /** 需要的权限，没有权限时自动隐藏 */
  perm?: PermissionRequirement
  /** 在它前面加分隔线（仅在下拉菜单中） */
  separator?: boolean
}

/**
 * 表格行操作：前 inline 个直接显示为文字按钮，其余收进“更多”菜单。
 *   <RowActions inline={2} actions={[{ label: '编辑', onClick }, { label: '删除', danger: true, perm: 'host:delete', onClick }]} />
 */
export function RowActions({
  actions,
  inline = 2,
  className,
}: {
  actions: RowAction[]
  inline?: number
  className?: string
}) {
  const can = useAuthStore((s) => s.can)
  const visible = actions.filter((a) => !a.hidden && can(a.perm))
  if (visible.length === 0) return null
  // 危险操作（删除等）总是收进“更多”菜单，避免和常用操作挨在一起被误点
  const safe = visible.filter((a) => !a.danger)
  const fits = visible.length <= inline + 1 && safe.length === visible.length
  const shown = fits ? visible : safe.slice(0, inline)
  const more = fits ? [] : visible.filter((a) => !shown.includes(a))
  return (
    <div
      className={cn('flex items-center justify-end gap-0.5', className)}
      onClick={(e) => e.stopPropagation()}
    >
      {shown.map((a) => (
        <Button
          key={a.label}
          variant="quiet"
          size="row"
          disabled={a.disabled}
          className="text-foreground/75"
          onClick={a.onClick}
        >
          {a.label}
        </Button>
      ))}
      {more.length > 0 && (
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              variant="quiet"
              size="icon-xs"
              aria-label="更多操作"
              className="data-[state=open]:bg-accent data-[state=open]:text-foreground"
            >
              <MoreHorizontal />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" className="min-w-[160px]">
            {more.map((a, i) => (
              <React.Fragment key={a.label}>
                {(a.separator || (a.danger && i > 0 && !more[i - 1].danger)) && (
                  <DropdownMenuSeparator />
                )}
                <DropdownMenuItem destructive={a.danger} disabled={a.disabled} onSelect={a.onClick}>
                  {a.icon}
                  {a.label}
                </DropdownMenuItem>
              </React.Fragment>
            ))}
          </DropdownMenuContent>
        </DropdownMenu>
      )}
    </div>
  )
}
