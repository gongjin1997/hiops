// 系统管理分组的路由（DESIGN.md 2.3、2.8、7.7、7.10、7.17）：/console/admin/…，平台级页面。
import { Navigate, Route, Routes, useMatch } from "react-router";
import { NotFound, RequirePerm } from "@/components/Guard/Guard";
import { EnvironmentClusterPage, EnvironmentFilesPage, EnvironmentDatabasePage, EnvironmentDetailPage, EnvironmentStoragePage } from "./pages/EnvironmentDetailPage";
import { MembersEntry } from "./sections/EnvMembersSection";
import { EnvironmentsPage } from "./pages/EnvironmentsPage";
import { IntegrationsPage } from "./pages/IntegrationsPage";
import { NavigationPage } from "./pages/NavigationPage";
import { OperationLogPage } from "./pages/OperationLogPage";
import { TokensPage } from "./pages/TokensPage";
import { UpgradePage } from "./pages/UpgradePage";
import { UserDetailPage } from "./pages/UserDetailPage";
import { UsersPage } from "./pages/UsersPage";

export function Component() {
  const members = useMatch("/console/admin/environments/:id/members");
  return (
    <Routes>
      <Route index element={<Navigate to="environments" replace />} />
      <Route
        path="environments"
        element={<RequirePerm any={["system.environment:read"]}><EnvironmentsPage /></RequirePerm>}
      />
      <Route
        path="environments/:id"
        element={<RequirePerm any={["system.environment:read"]}><EnvironmentDetailPage /></RequirePerm>}
      />
      <Route path="environments/:id/storage" element={<EnvironmentStoragePage />} />
      <Route path="environments/:id/files" element={<EnvironmentFilesPage />} />
      <Route path="environments/:id/k8s" element={<EnvironmentClusterPage />} />
      <Route path="environments/:id/database-connections" element={<EnvironmentDatabasePage />} />
      <Route
        path="environments/:id/:section"
        element={members
          ? <MembersEntry platform={<EnvironmentDetailPage />} />
          : <RequirePerm any={["system.environment:read"]}><EnvironmentDetailPage /></RequirePerm>}
      />
      <Route
        path="users"
        element={<RequirePerm any={["system.user:read"]}><UsersPage /></RequirePerm>}
      />
      <Route
        path="users/:id"
        element={<RequirePerm any={["system.user:read"]}><UserDetailPage /></RequirePerm>}
      />
      <Route
        path="users/:id/:section"
        element={<RequirePerm any={["system.user:read"]}><UserDetailPage /></RequirePerm>}
      />
      <Route
        path="tokens"
        element={<RequirePerm any={["system.user:read"]}><TokensPage /></RequirePerm>}
      />
      <Route
        path="navigation"
        element={<RequirePerm any={["system.menu:write"]}><NavigationPage /></RequirePerm>}
      />
      <Route
        path="integrations"
        element={<RequirePerm any={["system.integration:read"]}><IntegrationsPage /></RequirePerm>}
      />
      <Route
        path="integrations/:section"
        element={<RequirePerm any={["system.integration:read"]}><IntegrationsPage /></RequirePerm>}
      />
      <Route
        path="operation-log"
        element={<RequirePerm any={["system.oplog:read"]}><OperationLogPage /></RequirePerm>}
      />
      <Route
        path="upgrade"
        element={<RequirePerm any={["system.upgrade:execute"]}><UpgradePage /></RequirePerm>}
      />
      <Route path="*" element={<NotFound />} />
    </Routes>
  );
}
