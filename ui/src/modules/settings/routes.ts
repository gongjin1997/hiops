import { createRoute, lazyRouteComponent } from '@tanstack/react-router'
import { appRoute } from '@/app/route-base'

export const settingsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: 'settings',
  staticData: { title: '系统设置', permission: 'manage' },
  component: lazyRouteComponent(() => import('./settings-page'), 'SettingsPage'),
})
