// 应用部署分组路由（DESIGN.md「导航」、页面设计「应用部署」）：/console/env/{env}/apps/…
import { Navigate, Route, Routes } from '@/lib/router'
import { TemplatesPage } from './pages/TemplatesPage'
import { TemplateEditorPage } from './pages/TemplateEditorPage'
import { ComponentsPage } from './pages/ComponentsPage'
import { ComponentEditorPage } from './pages/ComponentEditorPage'
import { RunGroupsPage } from './pages/RunGroupsPage'
import { DeploymentsPage } from './pages/DeploymentsPage'
import { StackCreatePage } from './pages/StackCreatePage'
import { StackDetailPage } from './pages/StackDetailPage'
import { ReleaseDetailPage } from './publish/pages/ReleaseDetailPage'
import { WorkflowsPage } from './publish/pages/WorkflowsPage'
import { WorkflowRunDetailPage } from './publish/pages/WorkflowRunDetailPage'
import { SchedulesPage } from './publish/pages/SchedulesPage'
import { NotFound, pageGuard } from '@/kit'

import { FoundationsPage } from './foundation/FoundationsPage'
const readTemplate = pageGuard('deploy.template:read')
const writeTemplate = pageGuard('deploy.template:write')
const writeComponent = pageGuard('deploy.component:write')
const readFlow = pageGuard('flow.workflow:read')
const readRecord = pageGuard('deploy.record:read')
const runStack = pageGuard('deploy.stack:execute')

export function Component() {
  return (
    <Routes>
      <Route path="templates" element={readTemplate(<TemplatesPage />)} />
      <Route path="templates/software" element={readTemplate(<FoundationsPage />)} />
      <Route path="templates/groups" element={readTemplate(<RunGroupsPage />)} />
      <Route path="templates/new" element={writeTemplate(<TemplateEditorPage />)} />
      <Route path="templates/:id/edit" element={readTemplate(<TemplateEditorPage />)} />
      <Route
        path="templates/:id/versions/:version"
        element={readTemplate(<TemplateEditorPage />)}
      />
      <Route
        path="templates/:id/versions/:version/revisions/:revision"
        element={readTemplate(<TemplateEditorPage />)}
      />
      <Route path="templates/components" element={readTemplate(<ComponentsPage />)} />
      <Route path="templates/components/new" element={writeComponent(<ComponentEditorPage />)} />
      <Route
        path="templates/components/:id/edit"
        element={writeComponent(<ComponentEditorPage />)}
      />
      <Route path="records" element={readRecord(<DeploymentsPage />)} />
      <Route path="records/new" element={runStack(<StackCreatePage />)} />
      <Route path="records/stacks/:id" element={readRecord(<StackDetailPage />)} />
      <Route path="records/releases/:id" element={readRecord(<ReleaseDetailPage />)} />
      <Route path="workflows" element={readFlow(<WorkflowsPage />)} />
      <Route path="workflows/runs/:id" element={readFlow(<WorkflowRunDetailPage />)} />
      <Route path="workflows/schedules" element={readFlow(<SchedulesPage />)} />
      <Route index element={<Navigate to="templates" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
