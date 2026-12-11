// 系统管理分组的路由（DESIGN.md 2.3、2.8）：/console/admin/…，平台级页面。
import { Route, Routes } from "react-router";
import { NotFound, RequirePerm } from "@/components/Guard/Guard";
import { Placeholder } from "@/components/Placeholder/Placeholder";
import { OperationLogPage } from "./pages/OperationLogPage";

export function Component() {
  return (
    <Routes>
      <Route path="operation-log" element={<RequirePerm any={["system.oplog:read"]}><OperationLogPage /></RequirePerm>} />
      <Route path="*" element={<Placeholder />} />
      <Route path="404" element={<NotFound />} />
    </Routes>
  );
}
