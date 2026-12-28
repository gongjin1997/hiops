// 发布与编排分组路由（DESIGN.md「导航」、页面设计「发布管理」）：/console/env/{env}/release/…
import { Navigate, Route, Routes } from '@/lib/router'
import { ReleasesPage } from './pages/ReleasesPage'
import { ReleaseDetailPage } from './pages/ReleaseDetailPage'
import { WorkflowsPage } from './pages/WorkflowsPage'
import { WorkflowRunDetailPage } from './pages/WorkflowRunDetailPage'
import { SchedulesPage } from './pages/SchedulesPage'
import { NotFound, RequirePerm } from '@/kit'

const READ_REL = ['release.release:read']
const READ_FLOW = ['flow.workflow:read']

export function Component() {
  return (
    <Routes>
      <Route
        path="releases"
        element={
          <RequirePerm any={READ_REL}>
            <ReleasesPage />
          </RequirePerm>
        }
      />
      <Route
        path="releases/:id"
        element={
          <RequirePerm any={READ_REL}>
            <ReleaseDetailPage />
          </RequirePerm>
        }
      />
      <Route
        path="workflows"
        element={
          <RequirePerm any={READ_FLOW}>
            <WorkflowsPage />
          </RequirePerm>
        }
      />
      <Route
        path="workflows/runs/:id"
        element={
          <RequirePerm any={READ_FLOW}>
            <WorkflowRunDetailPage />
          </RequirePerm>
        }
      />
      <Route
        path="schedules"
        element={
          <RequirePerm any={READ_FLOW}>
            <SchedulesPage />
          </RequirePerm>
        }
      />
      <Route index element={<Navigate to="releases" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
