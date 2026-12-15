// 运维总览分组路由（DESIGN.md 2.8、7.2）。
import { Route, Routes } from "react-router";
import { NotFound } from "@/components/Guard/Guard";
import { HomePage } from "./pages/HomePage";
import { VersionDistribution } from "./versionDistribution/VersionDistribution";

export function Component() {
  return (
    <Routes>
      <Route index element={<VersionDistribution><HomePage /></VersionDistribution>} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  );
}
