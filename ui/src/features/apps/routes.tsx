// 应用部署分组路由（DESIGN.md 2.3、7.4、7.5）：/console/env/{env}/apps/…
import { Navigate, Route, Routes } from "react-router";
import { NotFound, RequirePerm } from "@/components/Guard/Guard";
import { TemplatesPage } from "./pages/TemplatesPage";
import { TemplateEditorPage } from "./pages/TemplateEditorPage";
import { ComponentsPage } from "./pages/ComponentsPage";
import { StacksPage } from "./pages/StacksPage";
import { StackCreatePage } from "./pages/StackCreatePage";
import { StackDetailPage } from "./pages/StackDetailPage";

const READ_TPL = ["deploy.template:read"];
const WRITE_TPL = ["deploy.template:write"];
const READ_STACK = ["deploy.stack:read"];
const EXEC_STACK = ["deploy.stack:execute"];

export function Component() {
  return (
    <Routes>
      <Route path="templates" element={<RequirePerm any={READ_TPL}><TemplatesPage tab="basic" /></RequirePerm>} />
      <Route path="templates/basic" element={<RequirePerm any={READ_TPL}><TemplatesPage tab="basic" /></RequirePerm>} />
      <Route path="templates/run-groups" element={<RequirePerm any={READ_TPL}><TemplatesPage tab="run-groups" /></RequirePerm>} />
      <Route path="templates/new" element={<RequirePerm any={WRITE_TPL}><TemplateEditorPage /></RequirePerm>} />
      <Route path="templates/:id/edit" element={<RequirePerm any={READ_TPL}><TemplateEditorPage /></RequirePerm>} />
      <Route path="templates/:id/versions/:version" element={<RequirePerm any={READ_TPL}><TemplateEditorPage /></RequirePerm>} />
      <Route path="templates/:id/versions/:version/revisions/:revision" element={<RequirePerm any={READ_TPL}><TemplateEditorPage /></RequirePerm>} />
      <Route path="components" element={<RequirePerm any={READ_TPL}><ComponentsPage /></RequirePerm>} />
      <Route path="stacks" element={<RequirePerm any={READ_STACK}><StacksPage tab="app" /></RequirePerm>} />
      <Route path="stacks/app" element={<RequirePerm any={READ_STACK}><StacksPage tab="app" /></RequirePerm>} />
      <Route path="stacks/run-groups" element={<RequirePerm any={READ_STACK}><StacksPage tab="run-groups" /></RequirePerm>} />
      <Route path="stacks/new" element={<RequirePerm any={EXEC_STACK}><StackCreatePage /></RequirePerm>} />
      <Route path="stacks/:id" element={<RequirePerm any={READ_STACK}><StackDetailPage /></RequirePerm>} />
      <Route index element={<Navigate to="templates" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  );
}
