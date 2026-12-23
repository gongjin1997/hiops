import { createRoute, lazyRouteComponent } from '@tanstack/react-router'
import type { z } from 'zod'
import { appRoute } from '@/app/route-base'
import { listSearchSchema, multiValue } from '@/hooks/use-list-params'

const search = listSearchSchema.extend({ kind: multiValue })
export type PackageSearch = z.infer<typeof search>

export const packagesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: 'packages',
  validateSearch: search,
  staticData: { title: '安装包库' },
  component: lazyRouteComponent(() => import('./packages-page'), 'PackagesPage'),
})
