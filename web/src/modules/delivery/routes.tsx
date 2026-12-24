// 交付管理分组路由（DESIGN.md「导航」、页面设计「交付管理」）：/console/env/{env}/delivery/…
import { Navigate, Route, Routes } from '@/lib/router'
import { ProjectsPage } from './pages/ProjectsPage'
import { LedgerPage } from './ledger/Ledger'
import { ProjectCreatePage } from './pages/ProjectCreatePage'
import { ProjectDetailPage } from './pages/ProjectDetailPage'
import { VersionsPage } from './pages/VersionsPage'
import { VersionDetailPage } from './pages/VersionDetailPage'
import { ParamsPage } from './pages/ParamsPage'
import { ArtifactRulesPage } from './pages/ArtifactRulesPage'
import { ServiceCatalogPage } from './pages/ServiceCatalogPage'
import { NotFound, RequirePerm } from '@/kit'

const READ_PROJECT = ['delivery.project:read']
const WRITE_PROJECT = ['delivery.project:write']
const READ_VERSION = ['delivery.project:read']
const READ_PARAM = ['delivery.param:read']

export function Component() {
  return (
    <Routes>
      <Route
        path="projects"
        element={
          <RequirePerm any={READ_PROJECT}>
            <ProjectsPage />
          </RequirePerm>
        }
      />
      <Route
        path="projects/new"
        element={
          <RequirePerm any={WRITE_PROJECT}>
            <ProjectCreatePage />
          </RequirePerm>
        }
      />
      <Route
        path="projects/:id"
        element={
          <RequirePerm any={READ_PROJECT}>
            <ProjectDetailPage />
          </RequirePerm>
        }
      />
      <Route
        path="projects/:id/:step"
        element={
          <RequirePerm any={READ_PROJECT}>
            <ProjectDetailPage />
          </RequirePerm>
        }
      />
      <Route
        path="ledger"
        element={
          <RequirePerm any={READ_PROJECT}>
            <LedgerPage />
          </RequirePerm>
        }
      />
      <Route
        path="versions"
        element={
          <RequirePerm any={READ_VERSION}>
            <VersionsPage />
          </RequirePerm>
        }
      />
      <Route
        path="versions/:id"
        element={
          <RequirePerm any={READ_VERSION}>
            <VersionDetailPage />
          </RequirePerm>
        }
      />
      <Route
        path="versions/:id/:tab"
        element={
          <RequirePerm any={READ_VERSION}>
            <VersionDetailPage />
          </RequirePerm>
        }
      />
      <Route
        path="params"
        element={
          <RequirePerm any={READ_PARAM}>
            <ParamsPage />
          </RequirePerm>
        }
      />
      <Route
        path="params/:tab"
        element={
          <RequirePerm any={READ_PARAM}>
            <ParamsPage />
          </RequirePerm>
        }
      />
      <Route
        path="artifact-rules"
        element={
          <RequirePerm any={READ_PROJECT}>
            <ArtifactRulesPage />
          </RequirePerm>
        }
      />
      <Route
        path="service-catalog"
        element={
          <RequirePerm any={READ_PROJECT}>
            <ServiceCatalogPage />
          </RequirePerm>
        }
      />
      <Route index element={<Navigate to="projects" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
