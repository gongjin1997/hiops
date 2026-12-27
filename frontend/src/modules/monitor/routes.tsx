// 监控告警分组路由（DESIGN.md「导航」、页面设计「监控告警」）：/console/env/{env}/monitor/…
import { Navigate, Route, Routes } from '@/lib/router'
import { AlertsPage } from './pages/AlertsPage'
import { MetricsPage } from './pages/MetricsPage'
import { ChecksPage } from './pages/ChecksPage'
import { NotFound, RequirePerm } from '@/kit'

const READ = ['observe.metric:read']

export function Component() {
  return (
    <Routes>
      <Route
        path="alerts"
        element={
          <RequirePerm any={READ}>
            <AlertsPage />
          </RequirePerm>
        }
      />
      <Route
        path="metrics"
        element={
          <RequirePerm any={READ}>
            <MetricsPage />
          </RequirePerm>
        }
      />
      <Route
        path="checks"
        element={
          <RequirePerm any={READ}>
            <ChecksPage />
          </RequirePerm>
        }
      />
      <Route index element={<Navigate to="alerts" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
