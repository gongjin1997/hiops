import { createRoute, createRouter, redirect } from '@tanstack/react-router'
import { PageLoading } from '@/components/common/states'
import { appConfig } from '@/config/app'
import { queryClient } from '@/lib/query'
import { loginRoute } from '@/modules/auth/routes'
import { eventsRoute } from '@/modules/events/routes'
import { hostRouteTree } from '@/modules/hosts/routes'
import { installRouteTree } from '@/modules/installs/routes'
import { packagesRoute } from '@/modules/packages/routes'
import { settingsRoute } from '@/modules/settings/routes'
import { PageError } from './root'
import { appRoute, rootRoute } from './route-base'

const homeRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/',
  beforeLoad: () => {
    throw redirect({ to: appConfig.homePath, replace: true })
  },
})

/** 路由树。新增模块：在模块里写 routes.ts，然后加到 appRoute 的 children */
const routeTree = rootRoute.addChildren([
  homeRoute,
  loginRoute,
  appRoute.addChildren([
    installRouteTree,
    hostRouteTree,
    packagesRoute,
    eventsRoute,
    settingsRoute,
  ]),
])

export const router = createRouter({
  routeTree,
  context: { queryClient },
  defaultPreload: 'intent',
  defaultPreloadStaleTime: 0,
  // 哪个页面出错只换掉那一块，菜单还在，能去别的页面
  defaultErrorComponent: PageError,
  defaultPendingComponent: () => <PageLoading />,
  // 加载超过 300ms 才显示等待动画，显示后至少 500ms，快的页面不会闪一下
  defaultPendingMs: 300,
  defaultPendingMinMs: 500,
  scrollRestoration: true,
})

declare module '@tanstack/react-router' {
  interface Register {
    router: typeof router
  }
}
