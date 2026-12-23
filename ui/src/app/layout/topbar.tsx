import { useMatches, useRouterState } from '@tanstack/react-router'
import { useMemo } from 'react'
import { Breadcrumb, type BreadcrumbItem } from '@/components/ui/breadcrumb'
import { Icon } from '@/components/common/icon'
import { flattenMenus } from '@/lib/menu'
import { useAuthStore } from '@/stores/auth'
import type { MenuItem } from '@/types/menu'
import { usePageMeta } from '@/stores/page-meta'
import { CommandMenu } from './command-menu'
import { MobileNav } from './mobile-nav'
import { EnvSelect } from './env-select'
import { UserMenu } from './user-menu'

/**
 * 根据菜单和当前路由算面包屑：分组 / 菜单项 / 子页面（例如详情页显示主机名）。
 * 分组那一级可以点开，列出它下面的页面（菜单已按权限过滤，看不到的页面不会出现）；
 * 子页面上，菜单项那一级可以点回列表。
 */
function useBreadcrumb(): BreadcrumbItem[] {
  const menus = useAuthStore((s) => s.menus)
  const pathname = useRouterState({ select: (s) => s.location.pathname })
  const matches = useMatches()
  const crumb = usePageMeta((s) => s.crumb)
  const pageTitle =
    crumb ?? [...matches].reverse().find((m) => m.staticData?.title)?.staticData?.title
  return useMemo(() => {
    const matchPath = (p: string) =>
      p === '/' ? pathname === '/' : pathname === p || pathname.startsWith(`${p}/`)
    // 找到最深的命中项，记下经过的分组
    let best: { chain: MenuItem[]; len: number } | undefined
    const walk = (items: MenuItem[], chain: MenuItem[]) => {
      for (const m of items) {
        if (m.external) continue
        const next = [...chain, m]
        if (m.path && matchPath(m.path) && (!best || m.path.length > best.len))
          best = { chain: next, len: m.path.length }
        if (m.children) walk(m.children, next)
      }
    }
    walk(menus, [])
    if (!best) return pageTitle ? [{ title: pageTitle }] : []
    const hit = best.chain[best.chain.length - 1]
    const items: BreadcrumbItem[] = best.chain.slice(0, -1).map((g) => ({
      title: g.title,
      // 下一级里的子分组显示成一项（点了进它的第一个页面），菜单不会长成一大串
      menu: (g.children ?? [])
        .filter((m) => !m.external)
        .map((m) => {
          const to =
            m.path ?? flattenMenus(m.children ?? []).find((x) => x.path && !x.external)?.path
          return to
            ? {
                title: m.title,
                to,
                icon: <Icon name={m.icon} />,
                current: m.key === hit.key || (!!m.children && best!.chain.includes(m)),
              }
            : null
        })
        .filter((m): m is NonNullable<typeof m> => !!m),
    }))
    items.push({ title: hit.title, to: hit.path })
    // 正好是菜单项本身的页面，不再重复一层（例如“工单审批 > 工单”）；详情这类下级页面才多一层
    if (pageTitle && pageTitle !== hit.title && pathname !== hit.path)
      items.push({ title: pageTitle })
    return items
  }, [menus, pathname, pageTitle])
}

/** 内容区顶栏：面包屑 + 搜索 + 环境。手机端多一个菜单按钮和头像。 */
export function Topbar() {
  const crumbs = useBreadcrumb()
  return (
    <header className="sticky top-0 z-30 border-b border-shell-border bg-shell">
      <div className="flex h-14 items-center gap-2 px-3 sm:gap-3 md:px-6">
        <MobileNav />
        <Breadcrumb items={crumbs} className="min-w-0 flex-1" />
        <div className="flex shrink-0 items-center gap-0.5 sm:gap-1">
          <CommandMenu />
          <EnvSelect />
          <div className="lg:hidden">
            <UserMenu />
          </div>
        </div>
      </div>
    </header>
  )
}
