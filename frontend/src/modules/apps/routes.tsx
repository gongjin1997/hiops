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
import { NotFound, RequirePerm } from '@/kit'

const READ_TPL = ['deploy.template:read']
const WRITE_TPL = ['deploy.template:write']
const WRITE_COMPONENT = ['deploy.component:write']
const READ_STACK = ['deploy.stack:read']
const EXEC_STACK = ['deploy.stack:execute']

export function Component() {
  return (
    <Routes>
      <Route
        path="templates"
        element={
          <RequirePerm any={READ_TPL}>
            <TemplatesPage />
          </RequirePerm>
        }
      />
      <Route
        path="run-groups"
        element={
          <RequirePerm any={READ_TPL}>
            <RunGroupsPage />
          </RequirePerm>
        }
      />
      <Route
        path="templates/new"
        element={
          <RequirePerm any={WRITE_TPL}>
            <TemplateEditorPage />
          </RequirePerm>
        }
      />
      <Route
        path="templates/:id/edit"
        element={
          <RequirePerm any={READ_TPL}>
            <TemplateEditorPage />
          </RequirePerm>
        }
      />
      <Route
        path="templates/:id/versions/:version"
        element={
          <RequirePerm any={READ_TPL}>
            <TemplateEditorPage />
          </RequirePerm>
        }
      />
      <Route
        path="templates/:id/versions/:version/revisions/:revision"
        element={
          <RequirePerm any={READ_TPL}>
            <TemplateEditorPage />
          </RequirePerm>
        }
      />
      <Route
        path="components"
        element={
          <RequirePerm any={READ_TPL}>
            <ComponentsPage />
          </RequirePerm>
        }
      />
      <Route
        path="components/new"
        element={
          <RequirePerm any={WRITE_COMPONENT}>
            <ComponentEditorPage />
          </RequirePerm>
        }
      />
      <Route
        path="components/:id/edit"
        element={
          <RequirePerm any={WRITE_COMPONENT}>
            <ComponentEditorPage />
          </RequirePerm>
        }
      />
      <Route
        path="stacks"
        element={
          <RequirePerm any={READ_STACK}>
            <StacksPage />
          </RequirePerm>
        }
      />
      <Route
        path="stacks/new"
        element={
          <RequirePerm any={EXEC_STACK}>
            <StackCreatePage />
          </RequirePerm>
        }
      />
      <Route
        path="stacks/:id"
        element={
          <RequirePerm any={READ_STACK}>
            <StackDetailPage />
          </RequirePerm>
        }
      />
      <Route index element={<Navigate to="templates" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
