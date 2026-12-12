// 接口管理分组路由（DESIGN.md 2.3、7.10）：/console/env/{env}/api/…
import { Navigate, Route, Routes } from "react-router";
import { NotFound, RequirePerm } from "@/components/Guard/Guard";
import { ApiListPage } from "./pages/ApiListPage";
import { ApiDetailPage } from "./pages/ApiDetailPage";
import { RoutesPage } from "./pages/RoutesPage";
import { CallsPage } from "./pages/CallsPage";

const READ_RULE = ["gateway.rule:read"];
const READ_CALL = ["gateway.call:read"];

export function Component() {
  return (
    <Routes>
      <Route path="apis" element={<RequirePerm any={READ_RULE}><ApiListPage /></RequirePerm>} />
      <Route path="apis/:id" element={<RequirePerm any={READ_RULE}><ApiDetailPage /></RequirePerm>} />
      <Route path="apis/:id/:tab" element={<RequirePerm any={READ_RULE}><ApiDetailPage /></RequirePerm>} />
      <Route path="routes" element={<RequirePerm any={READ_RULE}><RoutesPage tab="routers" /></RequirePerm>} />
      <Route path="routes/routers" element={<RequirePerm any={READ_RULE}><RoutesPage tab="routers" /></RequirePerm>} />
      <Route path="routes/upstreams" element={<RequirePerm any={READ_RULE}><RoutesPage tab="upstreams" /></RequirePerm>} />
      <Route path="calls" element={<RequirePerm any={READ_CALL}><CallsPage /></RequirePerm>} />
      <Route path="calls/:id" element={<RequirePerm any={READ_CALL}><CallsPage /></RequirePerm>} />
      <Route index element={<Navigate to="apis" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  );
}
