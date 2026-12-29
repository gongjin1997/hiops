// 监控告警分组路由（DESIGN.md「导航」、页面设计「监控告警」）：/console/env/{env}/monitor/…
import { Navigate, Route, Routes } from '@/lib/router'
import { AlertsPage } from './pages/AlertsPage'
import { MetricsPage } from './pages/MetricsPage'
import { ChecksPage } from './pages/ChecksPage'
import { NotFound, pageGuard } from '@/kit'

const readMetric = pageGuard('observe.metric:read')

export function Component() {
  return (
    <Routes>
      <Route path="alerts" element={readMetric(<AlertsPage />)} />
      <Route path="metrics" element={readMetric(<MetricsPage />)} />
      <Route path="checks" element={readMetric(<ChecksPage />)} />
      <Route index element={<Navigate to="alerts" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
