import { ChevronDown, MoreHorizontal, Plus } from 'lucide-react'
import * as React from 'react'
import { Button } from '@/components/ui/button'
import { msg } from '@/i18n'
import { usePhone } from '@/lib/compat/useMedia'
import { cn } from '@/lib/utils'
import { ActionMenu, type ActionDef } from '../overlay/menu'
import { Drawer } from '../overlay/modal'
import { SearchInput } from '../toolbar/toolbar'

/*
 * 主从页左栏的一列可选项。顶部是层级切换和搜索，中间单独滚动，底部固定“新建”。
 * 项自己的增删改放在它的“更多”菜单里，不放右栏。
 */

export interface SideItem {
  key: string
  label: React.ReactNode
  /** 第二行说明，单行省略 */
  hint?: React.ReactNode
  /** 右端的计数或版本号 */
  count?: React.ReactNode
  title?: string
  menu?: (ActionDef | false | null | undefined)[]
}

export interface SideGroup {
  label?: React.ReactNode
  items: SideItem[]
}

export interface SideListProps {
  label: string
  /** 顶部的层级切换：分段或下拉 */
  head?: React.ReactNode
  search?: {
    value: string
    onChange: (v: string) => void
    placeholder: string
    /** 本地筛选只影响可选项。手机收起时仍从完整列表取当前项。 */
    filter?: (item: SideItem) => boolean
  }
  groups: SideGroup[]
  selected: string | undefined
  onSelect: (key: string) => void
  empty?: React.ReactNode
  create?: { label: string; onClick: () => void }
}

export const sideRow =
  'relative flex w-full items-center gap-2 rounded-md text-left text-sm transition-colors hover:bg-fill'
export const sideRowOn = 'bg-selected font-medium hover:bg-selected'

/**
 * 项右端的“更多”：平时隐藏，悬停、聚焦或打开菜单时出现。
 * 电脑上和计数用同一个位置，计数始终贴着右边；手机上没有悬停，菜单一直在，计数排在它左边。
 */
export function ItemMenu({
  items,
  label,
  tabIndex,
}: {
  items: ActionDef[]
  label: string
  tabIndex?: number
}) {
  const [open, setOpen] = React.useState(false)
  return (
    <ActionMenu items={items} label={label} onOpenChange={setOpen}>
      <button
        type="button"
        aria-label={label}
        tabIndex={tabIndex}
        onClick={(e) => e.stopPropagation()}
        className={cn(
          'flex size-7 shrink-0 items-center justify-center rounded text-muted-foreground outline-none hover:bg-foreground/10 hover:text-foreground focus-visible:opacity-100 focus-visible:ring-2 focus-visible:ring-ring md:absolute md:right-1 md:top-1/2 md:-translate-y-1/2',
          open
            ? 'bg-fill opacity-100'
            : 'opacity-0 focus-visible:bg-fill group-hover/item:opacity-100 max-md:opacity-100',
        )}
      >
        <MoreHorizontal className="size-4" aria-hidden />
      </button>
    </ActionMenu>
  )
}

/** 右端的计数：有菜单的行悬停时让给“更多”。 */
export const sideCount = (menu: boolean) =>
  cn(
    'shrink-0 text-xs font-normal tabular-nums text-muted-foreground',
    menu && 'md:group-hover/item:opacity-0',
  )

/** 手机上不占半屏：收成一行“列表名 当前项”，点开从底部升起完整列表，选一项就收回。 */
export function SideList(props: SideListProps) {
  const phone = usePhone()
  const [open, setOpen] = React.useState(false)
  if (!phone) return <Body {...props} />
  const { label, groups, selected, onSelect, create } = props
  const current = groups.flatMap((g) => g.items).find((it) => it.key === selected)
  return (
    <>
      <button
        type="button"
        aria-haspopup="dialog"
        onClick={() => setOpen(true)}
        className="flex h-12 w-full items-center gap-2 px-4 text-left text-sm"
      >
        <span className="shrink-0 text-muted-foreground">{label}</span>
        <span className="min-w-0 flex-1 truncate font-medium">
          {current?.label ?? (groups.some((g) => g.items.length) && msg.common.choose)}
        </span>
        {current?.count !== undefined && (
          <span className="text-13 tabular-nums text-muted-foreground">{current.count}</span>
        )}
        <ChevronDown aria-hidden className="size-4 text-muted-foreground" />
      </button>
      <Drawer open={open} side="bottom" title={label} onClose={() => setOpen(false)} flush>
        <Body
          {...props}
          onSelect={(key) => {
            onSelect(key)
            setOpen(false)
          }}
          create={
            create && {
              ...create,
              onClick: () => {
                setOpen(false)
                create.onClick()
              },
            }
          }
        />
      </Drawer>
    </>
  )
}

function Body({ label, head, search, groups, selected, onSelect, empty, create }: SideListProps) {
  const filter = search?.filter
  if (filter) groups = groups.map((group) => ({ ...group, items: group.items.filter(filter) }))
  const items = groups.flatMap((group) => group.items)
  const position = items.findIndex((item) => item.key === selected)
  const scroller = React.useRef<HTMLDivElement>(null)
  const active = React.useRef<HTMLLIElement>(null)
  React.useLayoutEffect(() => {
    const pane = scroller.current
    const row = active.current
    if (!pane || !row) return
    // 只滚动左栏。滚动整个页面会把右侧内容或当前搜索框带出视口。
    const bounds = pane.getBoundingClientRect()
    const target = row.getBoundingClientRect()
    if (target.top < bounds.top) pane.scrollTop += target.top - bounds.top
    else if (target.bottom > bounds.bottom) pane.scrollTop += target.bottom - bounds.bottom
  }, [position, selected])
  // 手机上菜单一直显示：不带菜单的行也留出它的宽度，计数才对得齐
  const menus = items.some((it) => it.menu?.some(Boolean))
  const note = 'px-2.5 py-2 text-13 text-muted-foreground'
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {(head || search) && (
        <div className="flex shrink-0 flex-col gap-2 p-3 pb-2">
          {head}
          {search && <SearchInput {...search} width="100%" />}
        </div>
      )}
      <div
        ref={scroller}
        className={cn('min-h-0 flex-1 overflow-auto px-2 pb-2', head || search ? 'pt-1' : 'pt-3')}
      >
        {items.length === 0 && empty ? <p className={note}>{empty}</p> : null}
        {groups.map((g, gi) =>
          g.items.length === 0 ? null : (
            <div key={gi} className="mt-3 first:mt-0">
              {g.label && (
                <div className="px-2.5 pb-1 text-xs font-medium text-muted-foreground">
                  {g.label}
                </div>
              )}
              <ul aria-label={typeof g.label === 'string' ? g.label : label} className="space-y-px">
                {g.items.map((it) => {
                  const on = it.key === selected
                  const menu = (it.menu ?? []).filter(Boolean) as ActionDef[]
                  return (
                    <li
                      key={it.key}
                      ref={on ? active : undefined}
                      className={cn('group/item', sideRow, on && sideRowOn, menus && 'max-md:pr-1')}
                    >
                      <button
                        type="button"
                        aria-current={on ? 'true' : undefined}
                        title={it.title}
                        onClick={() => onSelect(it.key)}
                        className="flex min-h-9 min-w-0 flex-1 items-center gap-2 rounded-md px-2.5 py-1.5 text-left outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
                      >
                        <span
                          className={cn(
                            'min-w-0 flex-1',
                            menu.length > 0 && it.count === undefined && 'md:group-hover/item:pr-6',
                          )}
                        >
                          <span data-side-label="" className="block truncate">
                            {it.label}
                          </span>
                          {it.hint && (
                            <span
                              data-side-hint=""
                              className="block truncate text-xs font-normal text-muted-foreground"
                            >
                              {it.hint}
                            </span>
                          )}
                        </span>
                        {it.count !== undefined && (
                          <span className={sideCount(menu.length > 0)}>{it.count}</span>
                        )}
                      </button>
                      {menu.length > 0 ? (
                        <ItemMenu
                          items={menu}
                          label={msg.common.moreOf(
                            typeof it.label === 'string' ? it.label : it.key,
                          )}
                        />
                      ) : (
                        menus && <span aria-hidden className="w-7 shrink-0 md:hidden" />
                      )}
                    </li>
                  )
                })}
              </ul>
            </div>
          ),
        )}
      </div>
      {create && (
        <div className="shrink-0 border-t p-3">
          <Button variant="outline" size="sm" className="w-full" onClick={create.onClick}>
            <Plus aria-hidden />
            {create.label}
          </Button>
        </div>
      )}
    </div>
  )
}
