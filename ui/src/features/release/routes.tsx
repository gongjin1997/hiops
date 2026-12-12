// 发布与编排分组路由（DESIGN.md 2.3、7.12、7.14）：/console/env/{env}/release/…
import { Navigate, Route, Routes } from "react-router";
import { NotFound, RequirePerm } from "@/components/Guard/Guard";
import { ReleasesPage } from "./pages/ReleasesPage";
import { ReleaseDetailPage } from "./pages/ReleaseDetailPage";
import { ChangesPage } from "./pages/ChangesPage";
import { ChangeDetailPage } from "./pages/ChangeDetailPage";
import { WorkflowsPage } from "./pages/WorkflowsPage";
import { WorkflowRunDetailPage } from "./pages/WorkflowRunDetailPage";
import { SchedulesPage } from "./pages/SchedulesPage";

const READ_REL = ["release.release:read"];
const READ_FLOW = ["flow.workflow:read"];

export function Component() {
  return (
    <Routes>
      <Route path="releases" element={<RequirePerm any={READ_REL}><ReleasesPage /></RequirePerm>} />
      <Route path="releases/:id" element={<RequirePerm any={READ_REL}><ReleaseDetailPage /></RequirePerm>} />
      <Route path="changes" element={<RequirePerm any={READ_REL}><ChangesPage /></RequirePerm>} />
      <Route path="changes/:id" element={<RequirePerm any={READ_REL}><ChangeDetailPage /></RequirePerm>} />
      <Route path="workflows" element={<RequirePerm any={READ_FLOW}><WorkflowsPage tab="runs" /></RequirePerm>} />
      <Route path="workflows/runs" element={<RequirePerm any={READ_FLOW}><WorkflowsPage tab="runs" /></RequirePerm>} />
      <Route path="workflows/templates" element={<RequirePerm any={READ_FLOW}><WorkflowsPage tab="templates" /></RequirePerm>} />
      <Route path="workflows/runs/:id" element={<RequirePerm any={READ_FLOW}><WorkflowRunDetailPage /></RequirePerm>} />
      <Route path="schedules" element={<RequirePerm any={READ_FLOW}><SchedulesPage /></RequirePerm>} />
      <Route index element={<Navigate to="releases" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  );
}
