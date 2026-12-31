import { Ellipsis } from 'lucide-react'
import type * as React from 'react'
import { Button, buttonVariants } from '@/components/ui/button'
import { Tooltip } from '@/components/ui/tooltip'
import { msg } from '@/i18n'
import { Link } from '@/lib/router'
import { cn } from '@/lib/utils'
import { ActionMenu, type ActionDef } from '../overlay/menu'

/** 行内操作的定义，和菜单项是同一种 */
export type RowActionDef = ActionDef

const nameClass =
  'inline-flex min-w-0 max-w-full items-center gap-2 rounded-sm text-left align-middle font-medium underline-offset-4 outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring [&_svg]:size-4 [&_svg]:shrink-0 [&_svg:not([data-kind])]:text-muted-foreground'

/** 名称列：进详情的链接。只在本页打开详情时传 onClick，pressed 表示当前打开的是这一行。 */
export function NameLink({
  to,
  onClick,
  pressed,
  disabled,
  icon,
  children,
}: {
  to?: string
  onClick?: () => void
  pressed?: boolean
  disabled?: boolean
  icon?: React.ReactNode
  children: React.ReactNode
}) {
  const body = (
    <>
      {icon}
      <span className="min-w-0 truncate">{children}</span>
    </>
  )
  if (to !== undefined && !disabled)
    return (
      <Link to={to} className={nameClass}>
        {body}
      </Link>
    )
  return (
    <button
      type="button"
      disabled={disabled}
      className={cn(nameClass, pressed && 'underline', 'disabled:no-underline')}
      aria-pressed={pressed}
      onClick={onClick}
    >
      {body}
    </button>
  )
}

/** 一个行内操作；不可用时悬停说明原因。 */
function RowActionButton({ action: a }: { action: RowActionDef }) {
  const look = cn(
    'px-1.5',
    'text-foreground/80',
    // 平时和别的操作一样，悬停、聚焦、按下才变红：一列红字会盖过真正失败的那一行
    a.danger &&
      'hover:bg-destructive-soft hover:text-destructive focus-visible:text-destructive active:bg-destructive/20 active:text-destructive',
  )
  if (a.to !== undefined && !a.disabled)
    return (
      <Link to={a.to} className={cn(buttonVariants({ variant: 'quiet', size: 'row' }), look)}>
        {a.label}
      </Link>
    )
  const button = (
    <Button variant="quiet" size="row" className={look} disabled={a.disabled} onClick={a.onClick}>
      {a.label}
    </Button>
  )
  if (!a.disabled || !a.disabledReason) return button
  return (
    <Tooltip content={a.disabledReason}>
      <span className="inline-flex cursor-not-allowed" tabIndex={0}>
        {button}
      </span>
    </Tooltip>
  )
}

/** 行内操作：常用的在前，最多 max 个，其余收进“更多”；多项时危险操作放在“更多”的最后。 */
export function RowActions({
  actions,
  max = 3,
}: {
  actions: (RowActionDef | false | null | undefined)[]
  max?: number
}) {
  const list = actions.filter(Boolean) as RowActionDef[]
  const safe = list.filter((a) => !a.danger)
  const danger = list.filter((a) => a.danger)
  const overflow = list.length > max
  // 只有一个操作时直接显示，不藏进只有一项的“更多”
  const visible = list.length === 1 ? list : overflow ? safe.slice(0, max - 1) : safe
  const hidden = list.length === 1 ? [] : overflow ? [...safe.slice(max - 1), ...danger] : danger
  // 没有能做的就空着：“—”只表示没有值
  if (!list.length) return null
  return (
    <div className="flex items-center md:-mx-1.5">
      {visible.map((a) => (
        <RowActionButton key={a.key} action={a} />
      ))}
      {hidden.length > 0 && (
        <ActionMenu items={hidden}>
          <Button
            variant="quiet"
            size="icon-xs"
            aria-label={msg.common.more}
            title={msg.common.more}
          >
            <Ellipsis aria-hidden />
          </Button>
        </ActionMenu>
      )}
    </div>
  )
}
