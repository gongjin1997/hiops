// 配置管理分组的路由（DESIGN.md 2.3、7.10）：/console/env/{env}/config/…
import { Navigate, Route, Routes } from "react-router";
import { NotFound, RequirePerm } from "@/components/Guard/Guard";
import { ConfigCenterPage } from "./pages/ConfigCenterPage";
import { ConfigItemDetailPage } from "./pages/ConfigItemDetailPage";
import { ConfigItemFormPage } from "./pages/ConfigItemFormPage";
import { ConfigFilesPage } from "./pages/ConfigFilesPage";
import { MasterDataPage } from "./pages/MasterDataPage";
import { DictionaryPage } from "./pages/DictionaryPage";

const READ_ITEM = ["config.item:read"];
const WRITE_ITEM = ["config.item:write"];
const READ_FILE = ["config.file:read"];

export function Component() {
  return (
    <Routes>
      <Route path="items" element={<RequirePerm any={READ_ITEM}><ConfigCenterPage tab="items" /></RequirePerm>} />
      <Route path="items/items" element={<RequirePerm any={READ_ITEM}><ConfigCenterPage tab="items" /></RequirePerm>} />
      <Route path="items/groups" element={<RequirePerm any={READ_ITEM}><ConfigCenterPage tab="groups" /></RequirePerm>} />
      <Route path="items/new" element={<RequirePerm any={WRITE_ITEM}><ConfigItemFormPage /></RequirePerm>} />
      <Route path="items/:id" element={<RequirePerm any={READ_ITEM}><ConfigItemDetailPage /></RequirePerm>} />
      <Route path="items/:id/edit" element={<RequirePerm any={WRITE_ITEM}><ConfigItemFormPage /></RequirePerm>} />
      <Route path="files" element={<RequirePerm any={READ_FILE}><ConfigFilesPage /></RequirePerm>} />
      <Route path="files/:id" element={<RequirePerm any={READ_FILE}><ConfigFilesPage /></RequirePerm>} />
      <Route path="files/manifests" element={<RequirePerm any={READ_FILE}><ConfigFilesPage section="manifests" /></RequirePerm>} />
      <Route path="files/manifests/:service" element={<RequirePerm any={READ_FILE}><ConfigFilesPage section="manifests" /></RequirePerm>} />
      <Route path="master-data" element={<RequirePerm any={READ_ITEM}><MasterDataPage /></RequirePerm>} />
      <Route path="dictionary" element={<RequirePerm any={READ_ITEM}><DictionaryPage /></RequirePerm>} />
      <Route index element={<Navigate to="items" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  );
}
