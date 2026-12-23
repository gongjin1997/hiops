// 个人账号（docs/design/页面设计.md 7.10）：/account/{profile|security|sessions|tokens}，从页头的账号菜单进入。
import { Navigate, Route, Routes } from "@/lib/router";
import { AccountPage } from "./AccountPage";

export function Component() {
  return (
    <Routes>
      <Route index element={<Navigate to="profile" replace />} />
      <Route path=":section" element={<AccountPage />} />
    </Routes>
  );
}
