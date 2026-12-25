// 资产管理分组路由（DESIGN.md「导航」、页面设计「资产管理」）：/console/env/{env}/assets/…
import type { ReactElement } from 'react'
import { NotFound, RequirePerm } from '@/kit'
import { Navigate, Route, Routes, useLocation } from '@/lib/router'
import { GroupsPage } from './pages/GroupsPage'
import { HostDetailPage } from './pages/HostDetailPage'
import { HostsPage } from './pages/HostsPage'
import { InspectionPage } from './pages/InspectionPage'
import { ModelsPage } from './pages/ModelsPage'
import { NodePage } from './pages/NodePage'
import { NodesPage } from './pages/NodesPage'
import { ProcessesPage } from './pages/ProcessesPage'
import { SaltPage } from './pages/SaltPage'
import { TopologyPage } from './pages/TopologyPage'

const asset = (page: ReactElement) => <RequirePerm any={['cmdb.asset:read']}>{page}</RequirePerm>
const node = (page: ReactElement) => <RequirePerm any={['node.agent:read']}>{page}</RequirePerm>

/** 旧地址：带着筛选和视图转过去 */
function Moved({ to }: { to: string }) {
  return <Navigate to={to + useLocation().search} replace />
}

export function Component() {
  return (
    <Routes>
      <Route index element={<Navigate to="hosts" replace />} />
      <Route path="hosts" element={asset(<HostsPage />)} />
      <Route path="hosts/:id" element={asset(<HostDetailPage />)} />
      <Route path="hosts/:id/:section" element={asset(<HostDetailPage />)} />
      <Route path="nodes" element={node(<NodesPage />)} />
      <Route path="nodes/agents" element={<Moved to="../nodes" />} />
      <Route path="nodes/agents/:id" element={node(<NodePage />)} />
      <Route path="nodes/agents/:id/:section" element={node(<NodePage />)} />
      <Route path="nodes/salt" element={<Moved to="masters" />} />
      <Route path="nodes/salt/:section" element={node(<SaltPage />)} />
      <Route path="nodes/inspection" element={node(<InspectionPage />)} />
      <Route path="topology" element={asset(<TopologyPage />)} />
      <Route path="topology/:tab" element={asset(<TopologyPage />)} />
      <Route path="processes" element={asset(<ProcessesPage />)} />
      <Route path="groups" element={asset(<GroupsPage />)} />
      <Route path="models" element={asset(<ModelsPage />)} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
