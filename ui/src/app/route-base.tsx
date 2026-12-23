import type { QueryClient } from '@tanstack/react-query'
import { createRootRouteWithContext, createRoute, redirect } from '@tanstack/react-router'
import { appConfig } from '@/config/app'
import { isApiError } from '@/lib/http'
import { loadSession } from '@/modules/auth/session'
import { useAuthStore } from '@/stores/auth'
import { AppLayout } from './layout/app-layout'
import { RootComponent, RootError, RootNotFound } from './root'

export interface RouterContext {
  queryClient: QueryClient
}

declare module '@tanstack/react-router' {
  interface StaticDataRouteOption {
    /** 页面标题，用于面包屑、浏览器标题、最近访问 */
    title?: string
    /** 访问需要的权限，没有权限时显示 403 */
    permission?: string | string[]
  }
}

export const rootRoute = createRootRouteWithContext<RouterContext>()({
  component: RootComponent,
  errorComponent: RootError,
  notFoundComponent: RootNotFound,
})

/** 需要登录的布局路由：没登录、还没改初始密码都去登录页；登录了就确保拿到用户、设置和环境 */
export const appRoute = createRoute({
  getParentRoute: () => rootRoute,
  id: 'app',
  beforeLoad: async ({ location }) => {
    const toLogin = () =>
      redirect({ to: appConfig.loginPath, search: { redirect: location.href }, replace: true })
    try {
      await loadSession()
    } catch (e) {
      if (isApiError(e) && e.isUnauthorized) throw toLogin()
      throw e
    }
    if (useAuthStore.getState().me?.user.mustChange) throw toLogin()
  },
  component: AppLayout,
})
