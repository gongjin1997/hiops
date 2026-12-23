import { Outlet, useMatches, useRouterState } from '@tanstack/react-router'
import { useEffect } from 'react'
import { Result } from '@/components/common/result'
import { hasPermission } from '@/lib/permission'
import { useAuthStore } from '@/stores/auth'
import { usePreferences } from '@/stores/preferences'
import { cn } from '@/lib/utils'
import { Sidebar } from './sidebar'
import { Topbar } from './topbar'
import { Shortcuts } from './shortcuts'
import { BackToTop } from '@/components/common/back-to-top'

/** 登录后的主布局：左侧导航 + 顶栏（面包屑、搜索、环境）+ 内容区。页面级权限在这里统一拦截。 */
export function AppLayout() {
  const permissions = useAuthStore((s) => s.permissions)
  const matches = useMatches()
  const location = useRouterState({ select: (s) => s.location })
  const pushRecent = usePreferences((s) => s.pushRecent)
  const collapsed = usePreferences((s) => s.sidebarCollapsed)

  const required = matches.map((m) => m.staticData?.permission).filter(Boolean) as Array<
    string | string[]
  >
  const allowed = required.every((p) => hasPermission(permissions, p))
  const title = [...matches].reverse().find((m) => m.staticData?.title)?.staticData?.title

  useEffect(() => {
    if (allowed && title) pushRecent(location.pathname, title)
  }, [allowed, title, location.pathname, pushRecent])

  return (
    <div className="min-h-screen">
      <a
        href="#main"
        className="fixed left-3 top-3 z-50 -translate-y-[200%] rounded-md bg-card px-3 py-2 text-sm shadow-pop focus:translate-y-0"
      >
        跳到主要内容
      </a>
      <Sidebar />
      <Shortcuts />
      <div
        className={cn(
          'flex min-h-screen min-w-0 flex-col transition-[padding] duration-200',
          collapsed ? 'lg:pl-sidebar-collapsed' : 'lg:pl-sidebar',
        )}
      >
        <Topbar />
        <main id="main" tabIndex={-1} className="flex-1 focus:outline-none">
          {allowed ? <Outlet /> : <Result status={403} />}
        </main>
        <BackToTop />
      </div>
    </div>
  )
}
