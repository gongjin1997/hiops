import { createRoute, lazyRouteComponent } from '@tanstack/react-router'
import { z } from 'zod'
import { appRoute } from '@/app/route-base'

export const eventsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: 'events',
  validateSearch: z.object({ keyword: z.string().optional().catch(undefined) }),
  staticData: { title: '操作记录' },
  component: lazyRouteComponent(() => import('./events-page'), 'EventsPage'),
})
