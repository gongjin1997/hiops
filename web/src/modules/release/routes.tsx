// 发布与编排分组路由（DESIGN.md「导航」、页面设计「发布管理」）：/console/env/{env}/release/…
import { Navigate, Route, Routes } from '@/lib/router'
import { ReleasesPage } from './pages/ReleasesPage'
import { ReleaseDetailPage } from './pages/ReleaseDetailPage'
import { ChangesPage } from './pages/ChangesPage'
import { ChangeDetailPage } from './pages/ChangeDetailPage'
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
        path="changes"
        element={
          <RequirePerm any={READ_REL}>
            <ChangesPage />
          </RequirePerm>
        }
      />
      <Route
        path="changes/:id"
        element={
          <RequirePerm any={READ_REL}>
            <ChangeDetailPage />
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
      {/* 运行记录和模板合成一张表后，旧的两个页签地址回到编排流程。 */}
      <Route path="workflows/runs" element={<Navigate replace to=".." relative="path" />} />
      <Route path="workflows/templates" element={<Navigate replace to=".." relative="path" />} />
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
