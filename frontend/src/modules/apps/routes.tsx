// 应用部署分组路由（DESIGN.md「导航」、页面设计「应用部署」）：/console/env/{env}/apps/…
import { Navigate, Route, Routes } from '@/lib/router'
import { TemplatesPage } from './pages/TemplatesPage'
import { TemplateEditorPage } from './pages/TemplateEditorPage'
import { ComponentsPage } from './pages/ComponentsPage'
import { ComponentEditorPage } from './pages/ComponentEditorPage'
import { RunGroupsPage } from './pages/RunGroupsPage'
import { StacksPage } from './pages/StacksPage'
import { StackCreatePage } from './pages/StackCreatePage'
import { StackDetailPage } from './pages/StackDetailPage'
import { NotFound, pageGuard } from '@/kit'

const readTemplate = pageGuard('deploy.template:read')
const writeTemplate = pageGuard('deploy.template:write')
const writeComponent = pageGuard('deploy.component:write')
const readStack = pageGuard('deploy.stack:read')
const runStack = pageGuard('deploy.stack:execute')

export function Component() {
  return (
    <Routes>
      <Route path="templates" element={readTemplate(<TemplatesPage />)} />
      <Route path="run-groups" element={readTemplate(<RunGroupsPage />)} />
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
      <Route path="components" element={readTemplate(<ComponentsPage />)} />
      <Route path="components/new" element={writeComponent(<ComponentEditorPage />)} />
      <Route path="components/:id/edit" element={writeComponent(<ComponentEditorPage />)} />
      <Route path="stacks" element={readStack(<StacksPage />)} />
      <Route path="stacks/new" element={runStack(<StackCreatePage />)} />
      <Route path="stacks/:id" element={readStack(<StackDetailPage />)} />
      <Route index element={<Navigate to="templates" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
