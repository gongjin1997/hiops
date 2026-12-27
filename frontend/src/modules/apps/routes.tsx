// 应用部署分组路由（DESIGN.md「导航」、页面设计「应用部署」）：/console/env/{env}/apps/…
import { Navigate, Route, Routes } from '@/lib/router'
import { TemplatesPage } from './pages/TemplatesPage'
import { TemplateEditorPage } from './pages/TemplateEditorPage'
import { ComponentsPage } from './pages/ComponentsPage'
import { RunGroupsPage } from './pages/RunGroupsPage'
import { StacksPage } from './pages/StacksPage'
import { StackCreatePage } from './pages/StackCreatePage'
import { StackDetailPage } from './pages/StackDetailPage'
import { NotFound, RequirePerm } from '@/kit'

const READ_TPL = ['deploy.template:read']
const WRITE_TPL = ['deploy.template:write']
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
      {/* 原来的页签地址（D51）：基础模板回到部署模板，运行组去运行分组菜单 */}
      <Route path="templates/basic" element={<Navigate replace to=".." relative="path" />} />
      <Route
        path="templates/run-groups"
        element={<Navigate replace to="../../run-groups" relative="path" />}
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
        path="stacks"
        element={
          <RequirePerm any={READ_STACK}>
            <StacksPage />
          </RequirePerm>
        }
      />
      {/* 原来的页签地址（D51）：堆栈列表按类型筛选 */}
      <Route
        path="stacks/app"
        element={
          <Navigate replace to={{ pathname: '..', search: '?kind=template' }} relative="path" />
        }
      />
      <Route
        path="stacks/run-groups"
        element={
          <Navigate replace to={{ pathname: '..', search: '?kind=run-group' }} relative="path" />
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
