import { Link, useRouterState } from '@tanstack/react-router'
import { ChevronDown, PanelLeftClose, PanelLeftOpen } from 'lucide-react'
import * as React from 'react'
import { Icon } from '@/components/common/icon'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Tooltip } from '@/components/ui/tooltip'
import { appConfig } from '@/config/app'
import { isMenuActive } from '@/lib/menu'
import { cn } from '@/lib/utils'
import { useAuthStore } from '@/stores/auth'
import { usePreferences } from '@/stores/preferences'
import type { MenuItem } from '@/types/menu'
import { LogoMark } from './logo'
import { UserMenu } from './user-menu'

/**
 * 左侧导航（浅灰底，和内容区用细线分开）。桌面端固定在左边，可以收起成只有图标；手机端放在抽屉里复用同一份内容。
 * 菜单定义在 src/config/menus.ts，按权限过滤过。
 */
export function Sidebar() {
  const collapsed = usePreferences((s) => s.sidebarCollapsed)
  return (
    <aside
      aria-label="侧边导航"
      className={cn(
        'fixed inset-y-0 left-0 z-40 hidden flex-col border-r border-shell-border bg-shell text-shell-foreground transition-[width] duration-200 lg:flex',
        collapsed ? 'w-sidebar-collapsed' : 'w-sidebar',
      )}
    >
      <SidebarContent collapsed={collapsed} />
    </aside>
  )
}

export function SidebarContent({
  collapsed = false,
  onNavigate,
}: {
  collapsed?: boolean
  onNavigate?: () => void
}) {
  const menus = useAuthStore((s) => s.menus)
  const toggleSidebar = usePreferences((s) => s.toggleSidebar)
  const pathname = useRouterState({ select: (s) => s.location.pathname })

  return (
    <>
      <div
        className={cn(
          'flex h-14 shrink-0 items-center gap-2.5 px-4',
          collapsed && 'justify-center px-0',
        )}
      >
        <Link
          to="/"
          onClick={onNavigate}
          className="flex min-w-0 items-center gap-2.5 rounded-md focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/60"
        >
          <LogoMark />
          {!collapsed && <span className="truncate text-15 font-semibold">{appConfig.title}</span>}
        </Link>
      </div>

      <nav
        aria-label="主导航"
        className={cn(
          'scrollbar-none flex-1 space-y-0.5 overflow-y-auto pb-4 pt-2',
          collapsed ? 'px-2' : 'px-3',
        )}
      >
        {menus.map((m) =>
          m.children?.length ? (
            <NavGroup
              key={m.key}
              item={m}
              pathname={pathname}
              collapsed={collapsed}
              onNavigate={onNavigate}
            />
          ) : (
            <NavLink
              key={m.key}
              item={m}
              active={isMenuActive(m, pathname)}
              collapsed={collapsed}
              onNavigate={onNavigate}
            />
          ),
        )}
      </nav>

      <div
        className={cn('shrink-0 space-y-1 border-t border-shell-border p-2', !collapsed && 'px-3')}
      >
        <UserMenu variant="sidebar" collapsed={collapsed} />
        {!onNavigate && (
          <Tooltip content={collapsed ? '展开侧栏' : '收起侧栏'} side="right">
            <button
              type="button"
              onClick={toggleSidebar}
              aria-label={collapsed ? '展开侧栏' : '收起侧栏'}
              className={cn(
                'flex h-8 w-full items-center gap-3 rounded-md px-2.5 text-13 text-shell-muted transition-colors hover:bg-shell-accent hover:text-shell-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/60 [&_svg]:size-4',
                collapsed && 'justify-center px-0',
              )}
            >
              {collapsed ? <PanelLeftOpen /> : <PanelLeftClose />}
              {!collapsed && '收起侧栏'}
            </button>
          </Tooltip>
        )}
      </div>
    </>
  )
}

const itemBase =
  'group relative flex h-9 w-full items-center gap-2.5 rounded-md px-2.5 text-sm transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/60 [&_svg]:size-4 [&_svg]:shrink-0'

function NavLink({
  item,
  active,
  collapsed,
  onNavigate,
}: {
  item: MenuItem
  active: boolean
  collapsed: boolean
  onNavigate?: () => void
}) {
  const cls = cn(
    itemBase,
    collapsed && 'justify-center px-0',
    active
      ? 'bg-shell-accent font-medium text-shell-foreground'
      : 'text-shell-muted hover:bg-shell-accent/60 hover:text-shell-foreground',
  )
  const body = (
    <>
      <Icon
        name={item.icon}
        className={cn(
          active ? 'text-shell-foreground' : 'text-shell-muted group-hover:text-shell-foreground',
        )}
      />
      {!collapsed && <span className="flex-1 truncate">{item.title}</span>}
      {!collapsed && item.badge && (
        <span className="rounded-full bg-shell-accent px-1.5 text-2xs font-medium leading-[18px] text-shell-muted">
          {item.badge}
        </span>
      )}
    </>
  )
  const link = item.external ? (
    <a href={item.path} target="_blank" rel="noreferrer" className={cls}>
      {body}
    </a>
  ) : (
    <Link
      to={item.path!}
      onClick={onNavigate}
      aria-current={active ? 'page' : undefined}
      className={cls}
    >
      {body}
    </Link>
  )
  return collapsed ? (
    <Tooltip content={item.title} side="right">
      {link}
    </Tooltip>
  ) : (
    link
  )
}

function NavGroup({
  item,
  pathname,
  collapsed,
  onNavigate,
}: {
  item: MenuItem
  pathname: string
  collapsed: boolean
  onNavigate?: () => void
}) {
  const closedGroups = usePreferences((s) => s.closedGroups)
  const toggleGroup = usePreferences((s) => s.toggleGroup)
  const containsActive = isMenuActive(item, pathname)
  // 当前页面所在的分组总是展开，避免选中项被藏起来。
  // closedGroups 记的是"和默认状态相反"的分组：默认展开的组记了表示收起，默认收起的组记了表示展开
  const flipped = closedGroups.includes(item.key)
  const open = containsActive || (item.collapsed ? flipped : !flipped)
  const id = React.useId()

  if (collapsed && item.collapsed) {
    // 图标模式下，子菜单很多的分组只占一个图标，点开是菜单，侧栏不会被拉得很长
    return (
      <div className="pt-2">
        <div className="mx-2 mb-2 h-px bg-shell-border" aria-hidden />
        <DropdownMenu>
          <Tooltip content={item.title} side="right">
            <DropdownMenuTrigger
              aria-label={item.title}
              className={cn(
                itemBase,
                'justify-center px-0',
                containsActive
                  ? 'bg-shell-accent text-shell-foreground'
                  : 'text-shell-muted hover:bg-shell-accent/60 hover:text-shell-foreground',
              )}
            >
              <Icon name={item.icon} />
            </DropdownMenuTrigger>
          </Tooltip>
          <DropdownMenuContent
            side="right"
            align="start"
            className="max-h-[70vh] w-52 overflow-y-auto"
          >
            <DropdownMenuLabel>{item.title}</DropdownMenuLabel>
            {item.children!.map((c) =>
              c.children?.length ? (
                <DropdownMenuSub key={c.key}>
                  <DropdownMenuSubTrigger
                    className={cn(isMenuActive(c, pathname) && 'font-medium')}
                  >
                    <Icon name={c.icon} />
                    {c.title}
                  </DropdownMenuSubTrigger>
                  <DropdownMenuSubContent className="max-h-[70vh] w-48 overflow-y-auto">
                    {c.children.map((g) => (
                      <MenuLink key={g.key} item={g} pathname={pathname} onNavigate={onNavigate} />
                    ))}
                  </DropdownMenuSubContent>
                </DropdownMenuSub>
              ) : (
                <MenuLink key={c.key} item={c} pathname={pathname} onNavigate={onNavigate} />
              ),
            )}
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
    )
  }

  if (collapsed) {
    return (
      <div className="space-y-0.5 pt-2">
        <div className="mx-2 mb-2 h-px bg-shell-border" aria-hidden />
        {leaves(item).map((c) => (
          <NavLink
            key={c.key}
            item={c}
            active={isMenuActive(c, pathname)}
            collapsed
            onNavigate={onNavigate}
          />
        ))}
      </div>
    )
  }

  return (
    <div className="pt-5">
      <button
        type="button"
        aria-expanded={open}
        aria-controls={id}
        onClick={() => !containsActive && toggleGroup(item.key)}
        className="flex h-7 w-full items-center gap-1 rounded-md px-2.5 text-xs font-medium text-shell-muted transition-colors hover:text-shell-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/60"
      >
        <span className="flex-1 text-left">{item.title}</span>
        <ChevronDown className={cn('size-3.5 transition-transform', !open && '-rotate-90')} />
      </button>
      {open && (
        <div id={id} className="mt-0.5 space-y-0.5">
          {item.children!.map((c) =>
            c.children?.length ? (
              <NavSubGroup key={c.key} item={c} pathname={pathname} onNavigate={onNavigate} />
            ) : (
              <NavLink
                key={c.key}
                item={c}
                active={isMenuActive(c, pathname)}
                collapsed={false}
                onNavigate={onNavigate}
              />
            ),
          )}
        </div>
      )}
    </div>
  )
}

const leaves = (m: MenuItem): MenuItem[] => (m.children?.length ? m.children.flatMap(leaves) : [m])

function MenuLink({
  item,
  pathname,
  onNavigate,
}: {
  item: MenuItem
  pathname: string
  onNavigate?: () => void
}) {
  return (
    <DropdownMenuItem asChild>
      <Link
        to={item.path!}
        onClick={onNavigate}
        aria-current={isMenuActive(item, pathname) ? 'page' : undefined}
        className="aria-[current=page]:font-medium"
      >
        <Icon name={item.icon} />
        {item.title}
      </Link>
    </DropdownMenuItem>
  )
}

/**
 * 分组里的子分组（第三级）：一行可以折叠的小标题，下面的页面往右缩进一格。
 * 当前页面所在的子分组总是展开；其它的折叠状态和分组一样记在偏好里。
 */
function NavSubGroup({
  item,
  pathname,
  onNavigate,
}: {
  item: MenuItem
  pathname: string
  onNavigate?: () => void
}) {
  const closedGroups = usePreferences((s) => s.closedGroups)
  const toggleGroup = usePreferences((s) => s.toggleGroup)
  const containsActive = isMenuActive(item, pathname)
  const flipped = closedGroups.includes(item.key)
  // 子分组默认收起，只展开当前页面所在的那个，菜单不会一下子拉得很长
  const open = containsActive || flipped
  const id = React.useId()
  return (
    <div>
      <button
        type="button"
        aria-expanded={open}
        aria-controls={id}
        onClick={() => !containsActive && toggleGroup(item.key)}
        className={cn(
          itemBase,
          containsActive
            ? 'text-shell-foreground'
            : 'text-shell-muted hover:bg-shell-accent/60 hover:text-shell-foreground',
        )}
      >
        <Icon
          name={item.icon}
          className={cn(containsActive ? 'text-shell-foreground' : 'text-shell-muted')}
        />
        <span className="flex-1 truncate text-left">{item.title}</span>
        <span className="text-2xs tabular-nums text-shell-muted">
          {open ? '' : item.children!.length}
        </span>
        <ChevronDown className={cn('!size-3.5 transition-transform', !open && '-rotate-90')} />
      </button>
      {open && (
        <div
          id={id}
          className="relative mt-0.5 space-y-0.5 pl-4 before:absolute before:inset-y-1 before:left-[17px] before:w-px before:bg-shell-border"
        >
          {item.children!.map((c) => (
            <NavLink
              key={c.key}
              item={c}
              active={isMenuActive(c, pathname)}
              collapsed={false}
              onNavigate={onNavigate}
            />
          ))}
        </div>
      )}
    </div>
  )
}
