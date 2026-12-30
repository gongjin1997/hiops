// 交付管理分组路由（DESIGN.md「导航」、页面设计「交付管理」）：/console/env/{env}/delivery/…
import { Navigate, Route, Routes } from '@/lib/router'
import { ProjectsPage } from './pages/ProjectsPage'
import { LedgerPage } from './ledger/Ledger'
import { ProjectCreatePage } from './pages/ProjectCreatePage'
import { ProjectDetailPage } from './pages/ProjectDetailPage'
import { VersionsPage } from './pages/VersionsPage'
import { VersionDetailPage } from './pages/VersionDetailPage'
import { ParamsPage } from './pages/ParamsPage'
import { ServiceCatalogPage } from './pages/ServiceCatalogPage'
import { NotFound, pageGuard } from '@/kit'

const readProject = pageGuard('delivery.project:read')
const writeProject = pageGuard('delivery.project:write')
const readParam = pageGuard('delivery.param:read')

export function Component() {
  return (
    <Routes>
      <Route path="projects" element={readProject(<ProjectsPage />)} />
      <Route path="projects/new" element={writeProject(<ProjectCreatePage />)} />
      <Route path="projects/:id" element={readProject(<ProjectDetailPage />)} />
      <Route path="projects/:id/:step" element={readProject(<ProjectDetailPage />)} />
      <Route path="ledger" element={readProject(<LedgerPage />)} />
      <Route path="versions" element={readProject(<VersionsPage />)} />
      <Route path="versions/:id" element={readProject(<VersionDetailPage />)} />
      <Route path="versions/:id/:tab" element={readProject(<VersionDetailPage />)} />
      <Route path="params" element={readParam(<ParamsPage />)} />
      {['plan', 'environment', 'service', 'spec', 'history'].map((tab) => (
        <Route key={tab} path={`params/${tab}`} element={readParam(<ParamsPage tab={tab} />)} />
      ))}
      <Route path="service-catalog" element={readProject(<ServiceCatalogPage />)} />
      <Route index element={<Navigate to="projects" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
