import { createRoute, lazyRouteComponent } from '@tanstack/react-router'
import { z } from 'zod'
import { appRoute } from '@/app/route-base'
import { listSearchSchema, multiValue } from '@/hooks/use-list-params'

const search = listSearchSchema.extend({
  state: multiValue,
  /** 打开接入机器的窗口 */
  join: z.boolean().optional().catch(undefined),
})
export type HostSearch = z.infer<typeof search>

const hostsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: 'hosts',
  staticData: { title: '主机资产' },
})

const listRoute = createRoute({
  getParentRoute: () => hostsRoute,
  path: '/',
  validateSearch: search,
  component: lazyRouteComponent(() => import('./hosts-page'), 'HostsPage'),
})

const detailRoute = createRoute({
  getParentRoute: () => hostsRoute,
  path: '$id',
  component: lazyRouteComponent(() => import('./host-page'), 'HostPage'),
})

export const hostRouteTree = hostsRoute.addChildren([listRoute, detailRoute])
