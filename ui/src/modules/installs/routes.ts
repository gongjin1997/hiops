import { createRoute, lazyRouteComponent } from '@tanstack/react-router'
import { z } from 'zod'
import { appRoute } from '@/app/route-base'
import { listSearchSchema, multiValue } from '@/hooks/use-list-params'

const search = listSearchSchema.extend({
  kind: multiValue,
  state: multiValue,
  removed: z.boolean().optional().catch(undefined),
})
export type InstallSearch = z.infer<typeof search>

const text = z.coerce.string().optional().catch(undefined)

const installsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: 'installs',
  staticData: { title: '安装部署' },
})

const listRoute = createRoute({
  getParentRoute: () => installsRoute,
  path: '/',
  validateSearch: search,
  component: lazyRouteComponent(() => import('./installs-page'), 'InstallsPage'),
})

const newRoute = createRoute({
  getParentRoute: () => installsRoute,
  path: 'new',
  /** like：照着以前卸载掉的那套再装一次 */
  validateSearch: z.object({ package: text, version: text, like: text }),
  staticData: { title: '安装软件', permission: 'operate' },
  component: lazyRouteComponent(() => import('./install-form-page'), 'NewInstallPage'),
})

const detailRoute = createRoute({
  getParentRoute: () => installsRoute,
  path: '$id',
  /** run：打开就看哪一次执行 */
  validateSearch: z.object({ run: text }),
  component: lazyRouteComponent(() => import('./install-page'), 'InstallPage'),
})

const changeRoute = createRoute({
  getParentRoute: () => installsRoute,
  path: '$id/change',
  validateSearch: z.object({ version: text }),
  staticData: { title: '改设置', permission: 'operate' },
  component: lazyRouteComponent(() => import('./install-form-page'), 'ChangeInstallPage'),
})

export const installRouteTree = installsRoute.addChildren([
  listRoute,
  newRoute,
  detailRoute,
  changeRoute,
])
