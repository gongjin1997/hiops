// 侧栏的导航：从导航清单生成；可见性、显示名称和顺序来自 /me/navigation（菜单管理只改顺序、启用、显示名称）。
import {
  Fragment,
  useCallback,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type FocusEvent,
  type KeyboardEvent,
} from 'react'
import { Link, useLocation } from '@/lib/router'
import { Popover, PopoverAnchor, PopoverContent, Tooltip } from '@/kit'
import { cn } from '@/lib/utils'
import { ChevronDown } from 'lucide-react'
import { msg } from '@/i18n'
import type { NavNode } from '@/lib/auth'
import { findNav, navHref, NAV, type NavGroup, type NavLeaf } from '../nav'

const itemBase =
  'flex h-9 w-full shrink-0 items-center gap-2.5 rounded-md px-2.5 text-sm transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/60 [&_svg]:size-4 [&_svg]:shrink-0'
const itemOn = 'bg-shell-accent font-medium text-shell-foreground'
const itemOff = 'text-shell-muted hover:bg-shell-accent/60 hover:text-shell-foreground'

export interface SidebarProps {
  env: string | undefined
  collapsed: boolean
  navItems: NavNode[] | undefined
  permissions: Set<string>
  onNavigate?: () => void
}

interface VisibleGroup {
  group: NavGroup
  label: string
  order: number
  children: { item: NavLeaf; label: string; order: number }[]
}

const MAIN_FOCUSABLE =
  '#hi-main a[href], #hi-main button:not([disabled]), #hi-main input:not([disabled]), #hi-main select:not([disabled]), #hi-main textarea:not([disabled]), #hi-main [tabindex]:not([tabindex="-1"])'

/** 菜单须同时在当前导航和授权范围内。缺席的菜单可能已被停用。 */
export function visibleNav(
  navItems: NavNode[] | undefined,
  permissions: Set<string>,
): VisibleGroup[] {
  const nodes = new Map(navItems?.map((n) => [n.key, n]))
  const allowed = (perms: string[] | undefined) => perms?.some((p) => permissions.has(p))
  const out: VisibleGroup[] = []
  NAV.forEach((g, gi) => {
    const root = nodes.get(g.backendKey)
    if (!root || root.scope !== (g.scope === 'env' ? 'environment' : 'platform')) return
    const children: VisibleGroup['children'] = []
    if (g.children) {
      for (const item of g.children) {
        const n = root.children?.find((c) => c.key === item.backendKey && c.scope === root.scope)
        if (n && allowed(item.perms))
          children.push({ item, label: n.name || item.label, order: n.showOrder })
      }
      if (!children.length) return
      children.sort((a, b) => a.order - b.order)
    } else if (
      g.key === 'home'
        ? ![...permissions].some((p) => !p.startsWith('system.') && p.endsWith(':read'))
        : !allowed(g.perms)
    ) {
      return
    }
    out.push({
      group: g,
      label: root.name || g.label,
      order: root.showOrder ?? (gi + 1) * 10,
      children,
    })
  })
  return out.sort((a, b) => a.order - b.order)
}

interface CollapsedGroupProps {
  group: VisibleGroup
  env: string | undefined
  isCurrentGroup: boolean
  activeItemKey: string | undefined
  open: boolean
  onOpenChange: (open: boolean) => void
  onNavigate?: () => void
  onMoveFocus: (from: HTMLElement, delta: 1 | -1) => boolean
}

/** 折叠态的一级图标分组：悬停、聚焦或键盘打开浮层，支持 Tab/方向键进入子链、Esc/← 回焦且无焦点陷阱。 */
function CollapsedGroup({
  group: g,
  env,
  isCurrentGroup,
  activeItemKey,
  open,
  onOpenChange,
  onNavigate,
  onMoveFocus,
}: CollapsedGroupProps) {
  const Icon = g.group.icon
  const flyoutId = useId()
  const triggerRef = useRef<HTMLButtonElement>(null)
  const flyoutRef = useRef<HTMLDivElement>(null)
  const suppressFocusOpen = useRef(false)
  const pendingFocus = useRef<'first' | 'last' | null>(null)

  const flyoutLinks = useCallback(
    () => [...(flyoutRef.current?.querySelectorAll<HTMLAnchorElement>('a') ?? [])],
    [],
  )

  const focusFlyoutEdge = useCallback(
    (edge: 'first' | 'last'): boolean => {
      const links = flyoutLinks()
      const target = edge === 'first' ? links[0] : links[links.length - 1]
      if (!target) return false
      target.focus()
      return document.activeElement === target
    },
    [flyoutLinks],
  )

  useEffect(() => {
    if (!open || !pendingFocus.current) return
    if (focusFlyoutEdge(pendingFocus.current)) {
      pendingFocus.current = null
      return
    }
    let timer: number | undefined
    const raf = window.requestAnimationFrame(() => {
      if (pendingFocus.current && focusFlyoutEdge(pendingFocus.current)) {
        pendingFocus.current = null
        return
      }
      timer = window.setTimeout(() => {
        if (pendingFocus.current && focusFlyoutEdge(pendingFocus.current)) {
          pendingFocus.current = null
        }
      }, 30)
    })
    return () => {
      window.cancelAnimationFrame(raf)
      if (timer !== undefined) window.clearTimeout(timer)
    }
  }, [open, focusFlyoutEdge])

  // 悬停：移进移出之间留一点时间，斜着移到浮层里不会关掉；焦点在浮层里时不因鼠标移开而关
  const hoverTimer = useRef<number | undefined>(undefined)
  useEffect(() => () => window.clearTimeout(hoverTimer.current), [])
  const hoverOpen = () => {
    window.clearTimeout(hoverTimer.current)
    onOpenChange(true)
  }
  const hoverClose = () => {
    window.clearTimeout(hoverTimer.current)
    hoverTimer.current = window.setTimeout(() => {
      if (flyoutRef.current?.contains(document.activeElement)) return
      pendingFocus.current = null
      onOpenChange(false)
    }, 160)
  }

  const closeToTrigger = () => {
    suppressFocusOpen.current = true
    pendingFocus.current = null
    onOpenChange(false)
    triggerRef.current?.focus()
  }

  const handleBoundaryBlur = (e: FocusEvent) => {
    const next = e.relatedTarget as Node | null
    if (next && (flyoutRef.current?.contains(next) || triggerRef.current?.contains(next))) return
    suppressFocusOpen.current = false
    pendingFocus.current = null
    onOpenChange(false)
  }

  const onTriggerKeyDown = (e: KeyboardEvent<HTMLButtonElement>) => {
    if (e.key === 'Tab' && !e.shiftKey) {
      if (!open) return
      e.preventDefault()
      if (!focusFlyoutEdge('first')) pendingFocus.current = 'first'
      return
    }
    if (e.key === 'Tab' && e.shiftKey) {
      pendingFocus.current = null
      onOpenChange(false)
      return
    }
    if (e.key === 'Enter' || e.key === ' ' || e.key === 'ArrowRight' || e.key === 'ArrowDown') {
      e.preventDefault()
      if (open && focusFlyoutEdge('first')) return
      pendingFocus.current = 'first'
      onOpenChange(true)
      return
    }
    if (e.key === 'Escape' && open) {
      e.preventDefault()
      e.stopPropagation()
      pendingFocus.current = null
      onOpenChange(false)
    }
  }

  const onItemKeyDown = (idx: number, e: KeyboardEvent<HTMLAnchorElement>) => {
    const links = flyoutLinks()
    if (!links.length) return
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      links[(idx + 1) % links.length]?.focus()
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      links[(idx - 1 + links.length) % links.length]?.focus()
    } else if (e.key === 'Home') {
      e.preventDefault()
      links[0]?.focus()
    } else if (e.key === 'End') {
      e.preventDefault()
      links[links.length - 1]?.focus()
    } else if (e.key === 'Escape' || e.key === 'ArrowLeft') {
      e.preventDefault()
      e.stopPropagation()
      closeToTrigger()
    } else if (e.key === 'Tab' && !e.shiftKey) {
      if (idx < links.length - 1) {
        e.preventDefault()
        links[idx + 1]?.focus()
      } else {
        pendingFocus.current = null
        onOpenChange(false)
        if (triggerRef.current && onMoveFocus(triggerRef.current, 1)) {
          e.preventDefault()
        }
      }
    } else if (e.key === 'Tab' && e.shiftKey) {
      if (idx > 0) {
        e.preventDefault()
        links[idx - 1]?.focus()
      } else {
        e.preventDefault()
        closeToTrigger()
      }
    }
  }

  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        if (!next) pendingFocus.current = null
        onOpenChange(next)
      }}
    >
      <PopoverAnchor asChild>
        <button
          ref={triggerRef}
          type="button"
          data-sidebar-item=""
          className={cn(itemBase, 'justify-center px-0', isCurrentGroup ? itemOn : itemOff)}
          aria-label={g.label}
          aria-expanded={open}
          aria-controls={open ? flyoutId : undefined}
          onMouseEnter={hoverOpen}
          onMouseLeave={hoverClose}
          onFocus={() => {
            if (suppressFocusOpen.current) {
              suppressFocusOpen.current = false
              return
            }
            onOpenChange(true)
          }}
          onBlur={handleBoundaryBlur}
          onKeyDown={onTriggerKeyDown}
          onClick={() => {
            suppressFocusOpen.current = false
            if (!open) onOpenChange(true)
          }}
        >
          <Icon aria-hidden />
        </button>
      </PopoverAnchor>
      <PopoverContent
        ref={flyoutRef}
        id={flyoutId}
        side="right"
        align="start"
        role="group"
        aria-label={g.label}
        className="w-48 p-1.5"
        onMouseEnter={hoverOpen}
        onMouseLeave={hoverClose}
        onBlur={handleBoundaryBlur}
        onOpenAutoFocus={(e) => {
          e.preventDefault()
          if (pendingFocus.current && focusFlyoutEdge(pendingFocus.current))
            pendingFocus.current = null
        }}
        onCloseAutoFocus={(e) => e.preventDefault()}
        onInteractOutside={(e) => {
          if (triggerRef.current?.contains(e.target as Node)) e.preventDefault()
        }}
      >
        <div className="px-2.5 pb-1 pt-1.5 text-xs font-medium text-muted-foreground">
          {g.label}
        </div>
        {g.children.map((c, idx) => {
          const isActive = activeItemKey === c.item.key
          return (
            <Link
              key={c.item.key}
              to={navHref(g.group, c.item, env)}
              className={cn(itemBase, 'h-8', isActive ? itemOn : itemOff)}
              aria-current={isActive ? 'page' : undefined}
              onKeyDown={(e) => onItemKeyDown(idx, e)}
              onClick={() => {
                pendingFocus.current = null
                onOpenChange(false)
                onNavigate?.()
              }}
            >
              <span className="truncate">{c.label}</span>
            </Link>
          )
        })}
      </PopoverContent>
    </Popover>
  )
}

export function Sidebar({ env, collapsed, navItems, permissions, onNavigate }: SidebarProps) {
  const { pathname } = useLocation()
  const current = findNav(pathname)
  const groups = useMemo(() => visibleNav(navItems, permissions), [navItems, permissions])
  const [open, setOpen] = useState<string | null>(current?.group.key ?? null)
  const [openFlyout, setOpenFlyout] = useState<string | null>(null)
  const navRef = useRef<HTMLElement>(null)

  // 进入页面时自动展开它所在的分组（手风琴：同一时间只展开一个）；路由或折叠态变化时收起旧浮层
  useEffect(() => {
    if (current?.group.children) setOpen(current.group.key)
    setOpenFlyout(null)
  }, [current?.group.key, current?.group.children, pathname, collapsed])

  const moveSidebarFocus = useCallback((from: HTMLElement, delta: 1 | -1): boolean => {
    const items = [...(navRef.current?.querySelectorAll<HTMLElement>('[data-sidebar-item]') ?? [])]
    const idx = items.indexOf(from)
    if (idx < 0) return false
    const next = items[idx + delta]
    if (next) {
      next.focus()
      return true
    }
    if (delta === 1) {
      for (const mainTarget of document.querySelectorAll<HTMLElement>(MAIN_FOCUSABLE)) {
        if (mainTarget.closest('[hidden], [aria-hidden="true"]')) continue
        const style = window.getComputedStyle(mainTarget)
        if (style.display === 'none' || style.visibility === 'hidden') continue
        mainTarget.focus()
        if (document.activeElement === mainTarget) return true
      }
    }
    return false
  }, [])

  const envGroups = groups.filter((g) => g.group.scope === 'env')
  const platformGroups = groups.filter((g) => g.group.scope === 'platform')

  const leafLink = (g: VisibleGroup, c: VisibleGroup['children'][number]) => {
    const isActive = current?.item?.key === c.item.key
    return (
      <Link
        key={c.item.key}
        to={navHref(g.group, c.item, env)}
        className={cn(itemBase, 'h-8', isActive ? itemOn : itemOff)}
        aria-current={isActive ? 'page' : undefined}
        onClick={onNavigate}
      >
        <span className="truncate">{c.label}</span>
      </Link>
    )
  }

  const renderGroup = (g: VisibleGroup) => {
    const Icon = g.group.icon
    const isCurrentGroup = current?.group.key === g.group.key
    if (!g.group.children) {
      const link = (
        <Link
          to={navHref(g.group, null, env)}
          data-sidebar-item=""
          className={cn(
            itemBase,
            collapsed && 'justify-center px-0',
            isCurrentGroup ? itemOn : itemOff,
          )}
          aria-label={collapsed ? g.label : undefined}
          aria-current={isCurrentGroup ? 'page' : undefined}
          onFocus={() => setOpenFlyout(null)}
          onClick={onNavigate}
        >
          <Icon aria-hidden />
          {!collapsed && <span className="truncate">{g.label}</span>}
        </Link>
      )
      return (
        <Fragment key={g.group.key}>
          {collapsed ? (
            <Tooltip content={g.label} side="right">
              {link}
            </Tooltip>
          ) : (
            link
          )}
        </Fragment>
      )
    }
    if (collapsed) {
      return (
        <CollapsedGroup
          key={g.group.key}
          group={g}
          env={env}
          isCurrentGroup={isCurrentGroup}
          activeItemKey={current?.item?.key}
          open={openFlyout === g.group.key}
          onOpenChange={(next) =>
            setOpenFlyout((prev) => (next ? g.group.key : prev === g.group.key ? null : prev))
          }
          onNavigate={onNavigate}
          onMoveFocus={moveSidebarFocus}
        />
      )
    }
    const isOpen = open === g.group.key
    return (
      <div key={g.group.key}>
        <button
          type="button"
          data-sidebar-item=""
          className={cn(
            itemBase,
            isCurrentGroup ? 'font-medium text-shell-foreground hover:bg-shell-accent/60' : itemOff,
          )}
          aria-expanded={isOpen}
          onClick={() => setOpen(isOpen ? null : g.group.key)}
        >
          <Icon aria-hidden />
          <span className="flex-1 truncate text-left">{g.label}</span>
          <ChevronDown
            aria-hidden
            className={cn('!size-3.5 transition-transform', !isOpen && '-rotate-90')}
          />
        </button>
        {isOpen && (
          <div className="relative mb-1 mt-0.5 space-y-0.5 pl-7 before:absolute before:inset-y-1 before:left-[17px] before:w-px before:bg-shell-border">
            {g.children.map((c) => leafLink(g, c))}
          </div>
        )}
      </div>
    )
  }

  return (
    <nav
      ref={navRef}
      aria-label={msg.shell.header.mainNav}
      className={cn(
        'scrollbar-none flex min-h-0 flex-1 flex-col gap-0.5 overflow-y-auto py-2',
        collapsed ? 'px-2' : 'px-3',
      )}
    >
      {envGroups.map(renderGroup)}
      {platformGroups.length > 0 && envGroups.length > 0 && (
        <div className="mx-2 my-2 h-px shrink-0 bg-shell-border" role="separator" />
      )}
      {platformGroups.map(renderGroup)}
    </nav>
  )
}
