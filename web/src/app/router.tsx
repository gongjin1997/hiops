// 路由表（DESIGN.md「地址」「目录与依赖方向」）：外壳、认证和 lib 在主包里；每个导航分组是一个懒加载分块。
import { createBrowserRouter, Navigate } from '@/lib/router'
import { AppShell } from './shell/AppShell'
import { AdminIndex, ConsoleIndex, NotFound, RequireSession, RouteError } from './guards'

// 首屏加载路由分块时的占位：外壳已在，这里不画东西（避免 React Router 的“缺少 HydrateFallback”警告）
const hydrate = <span hidden />

const group = (path: string, load: () => Promise<{ Component: React.ComponentType }>) => ({
  path,
  lazy: load,
  errorElement: <RouteError />,
  hydrateFallbackElement: hydrate,
})

export const router = createBrowserRouter([
  {
    path: '/login',
    lazy: () => import('@/modules/auth/routes'),
    errorElement: <RouteError />,
    hydrateFallbackElement: hydrate,
  },
  { path: '/activate', element: <Navigate to="/login" replace /> },
  {
    element: <RequireSession />,
    children: [
      {
        path: '/account/*',
        element: <AppShell scope="platform" />,
        children: [group('*', () => import('@/modules/account/routes'))],
      },
      { path: '/console', element: <ConsoleIndex /> },
      {
        path: '/console/help',
        element: <AppShell scope="platform" />,
        children: [
          {
            index: true,
            lazy: () => import('./help/routes'),
            errorElement: <RouteError />,
            hydrateFallbackElement: hydrate,
          },
        ],
      },
      {
        path: '/console/components',
        element: <AppShell scope="platform" />,
        children: [
          {
            index: true,
            lazy: () => import('./showcase/routes'),
            errorElement: <RouteError />,
            hydrateFallbackElement: hydrate,
          },
        ],
      },
      {
        path: '/console/admin',
        element: <AppShell scope="platform" />,
        children: [
          { index: true, element: <AdminIndex /> },
          group('*', () => import('@/modules/admin/routes')),
        ],
      },
      {
        path: '/console/env/:env',
        element: <AppShell scope="env" />,
        children: [
          { index: true, element: <Navigate to="home" replace /> },
          group('home/*', () => import('@/modules/home/routes')),
          group('delivery/*', () => import('@/modules/delivery/routes')),
          group('release/*', () => import('@/modules/release/routes')),
          group('apps/*', () => import('@/modules/apps/routes')),
          group('assets/*', () => import('@/modules/assets/routes')),
          group('config/*', () => import('@/modules/config/routes')),
          group('ops/*', () => import('@/modules/ops/routes')),
          group('api/*', () => import('@/modules/api/routes')),
          group('monitor/*', () => import('@/modules/monitor/routes')),
          group('audit/*', () => import('@/modules/audit/routes')),
          { path: '*', element: <NotFound /> },
        ],
      },
      {
        path: '/console/*',
        element: <AppShell scope="platform" />,
        children: [{ path: '*', element: <NotFound /> }],
      },
    ],
  },
  { path: '*', element: <Navigate to="/console" replace /> },
])
