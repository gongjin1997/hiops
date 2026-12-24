// 资产管理分组路由（DESIGN.md「导航」、页面设计「资产管理」）：/console/env/{env}/assets/…
import { Navigate, Route, Routes } from '@/lib/router'
import { HostsPage } from './pages/HostsPage'
import { HostDetailPage } from './pages/HostDetailPage'
import { NodesPage } from './pages/NodesPage'
import { TopologyPage } from './pages/TopologyPage'
import { ProcessesPage } from './pages/ProcessesPage'
import { GroupsPage } from './pages/GroupsPage'
import { ModelsPage } from './pages/ModelsPage'
import { NotFound, RequirePerm } from '@/kit'

const READ_ASSET = ['cmdb.asset:read']
const READ_NODE = ['node.agent:read']

export function Component() {
  return (
    <Routes>
      <Route
        path="hosts"
        element={
          <RequirePerm any={READ_ASSET}>
            <HostsPage />
          </RequirePerm>
        }
      />
      <Route
        path="hosts/:id"
        element={
          <RequirePerm any={READ_ASSET}>
            <HostDetailPage />
          </RequirePerm>
        }
      />
      <Route
        path="hosts/:id/:section"
        element={
          <RequirePerm any={READ_ASSET}>
            <HostDetailPage />
          </RequirePerm>
        }
      />
      <Route
        path="nodes"
        element={
          <RequirePerm any={READ_NODE}>
            <NodesPage />
          </RequirePerm>
        }
      />
      <Route
        path="nodes/:tab"
        element={
          <RequirePerm any={READ_NODE}>
            <NodesPage />
          </RequirePerm>
        }
      />
      <Route
        path="nodes/:tab/:section"
        element={
          <RequirePerm any={READ_NODE}>
            <NodesPage />
          </RequirePerm>
        }
      />
      <Route
        path="topology"
        element={
          <RequirePerm any={READ_ASSET}>
            <TopologyPage />
          </RequirePerm>
        }
      />
      <Route
        path="topology/:tab"
        element={
          <RequirePerm any={READ_ASSET}>
            <TopologyPage />
          </RequirePerm>
        }
      />
      <Route
        path="processes"
        element={
          <RequirePerm any={READ_ASSET}>
            <ProcessesPage />
          </RequirePerm>
        }
      />
      <Route
        path="groups"
        element={
          <RequirePerm any={READ_ASSET}>
            <GroupsPage />
          </RequirePerm>
        }
      />
      <Route
        path="models"
        element={
          <RequirePerm any={READ_ASSET}>
            <ModelsPage />
          </RequirePerm>
        }
      />
      <Route index element={<Navigate to="hosts" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
