// 发布与编排分组路由（DESIGN.md「导航」、页面设计「发布管理」）：/console/env/{env}/release/…
import { Navigate, Route, Routes } from '@/lib/router'
import { ReleasesPage } from './pages/ReleasesPage'
import { ReleaseDetailPage } from './pages/ReleaseDetailPage'
import { WorkflowsPage } from './pages/WorkflowsPage'
import { WorkflowRunDetailPage } from './pages/WorkflowRunDetailPage'
import { SchedulesPage } from './pages/SchedulesPage'
import { NotFound, pageGuard } from '@/kit'

const readRelease = pageGuard('release.release:read')
const readFlow = pageGuard('flow.workflow:read')

export function Component() {
  return (
    <Routes>
      <Route path="releases" element={readRelease(<ReleasesPage />)} />
      <Route path="releases/:id" element={readRelease(<ReleaseDetailPage />)} />
      <Route path="workflows" element={readFlow(<WorkflowsPage />)} />
      <Route path="workflows/runs/:id" element={readFlow(<WorkflowRunDetailPage />)} />
      <Route path="schedules" element={readFlow(<SchedulesPage />)} />
      <Route index element={<Navigate to="releases" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
