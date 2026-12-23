import { createRoute, lazyRouteComponent, redirect } from '@tanstack/react-router'
import { z } from 'zod'
import { rootRoute } from '@/app/route-base'
import { appConfig } from '@/config/app'
import { useAuthStore } from '@/stores/auth'

export const loginRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: appConfig.loginPath,
  validateSearch: z.object({ redirect: z.string().optional().catch(undefined) }),
  beforeLoad: () => {
    const me = useAuthStore.getState().me
    if (me && !me.user.mustChange) throw redirect({ to: appConfig.homePath })
  },
  staticData: { title: '登录' },
  component: lazyRouteComponent(() => import('./login-page'), 'LoginPage'),
})
