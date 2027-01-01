// 系统管理分组的路由（DESIGN.md「导航」「地址」、页面设计「系统管理」）：/console/admin/…，平台级页面。
import { Navigate, Route, Routes, useMatch } from '@/lib/router'
import {
  EnvironmentSettingsPage,
  EnvironmentDatabasePage,
  EnvironmentDetailPage,
  EnvironmentStoragePage,
} from './pages/EnvironmentDetailPage'
import { AppsEntry } from './sections/AppsEntry'
import { MembersEntry } from './sections/EnvMembersSection'
import { EnvironmentsPage } from './pages/EnvironmentsPage'
import { IntegrationsPage } from './pages/IntegrationsPage'
import { NavigationPage } from './pages/NavigationPage'
import { OperationLogPage } from './pages/OperationLogPage'
import { TokensPage } from './pages/TokensPage'
import { UpgradePage } from './pages/UpgradePage'
import { UserDetailPage } from './pages/UserDetailPage'
import { UsersPage } from './pages/UsersPage'
import { NotFound, pageGuard } from '@/kit'

const readEnv = pageGuard('system.environment:read')
const readUser = pageGuard('system.user:read')
const writeMenu = pageGuard('system.menu:write')
const readIntegration = pageGuard('system.integration:read')
const readLog = pageGuard('system.oplog:read')
const upgrade = pageGuard('system.upgrade:execute')

export function Component() {
  const section = useMatch('/console/admin/environments/:id/:section')?.params.section
  const platform = readEnv(<EnvironmentDetailPage />)
  return (
    <Routes>
      <Route index element={<Navigate to="environments" replace />} />
      <Route path="environments" element={readEnv(<EnvironmentsPage />)} />
      <Route path="environments/:id" element={platform} />
      <Route path="environments/:id/storage" element={<EnvironmentStoragePage />} />
      <Route path="environments/:id/files" element={<EnvironmentSettingsPage area="files" />} />
      <Route path="environments/:id/k8s" element={<EnvironmentSettingsPage area="k8s" />} />
      <Route path="environments/:id/database-connections" element={<EnvironmentDatabasePage />} />
      <Route
        path="environments/:id/:section"
        element={
          section === 'members' ? (
            <MembersEntry platform={<EnvironmentDetailPage />} />
          ) : section === 'apps' ? (
            <AppsEntry platform={platform} />
          ) : (
            platform
          )
        }
      />
      <Route path="users" element={readUser(<UsersPage />)} />
      <Route path="users/:id" element={readUser(<UserDetailPage />)} />
      <Route path="users/:id/:section" element={readUser(<UserDetailPage />)} />
      <Route path="tokens" element={readUser(<TokensPage />)} />
      <Route path="navigation" element={writeMenu(<NavigationPage />)} />
      <Route path="integrations" element={readIntegration(<IntegrationsPage />)} />
      <Route path="integrations/:section" element={readIntegration(<IntegrationsPage />)} />
      <Route path="operation-log" element={readLog(<OperationLogPage />)} />
      <Route path="upgrade" element={upgrade(<UpgradePage />)} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
