// 个人账号（页面设计「个人账号」）：/account/{profile|security|sessions|tokens}，从页头的账号菜单进入。
import { Navigate, Route, Routes } from '@/lib/router'
import { AccountPage } from './AccountPage'

export function Component() {
  return (
    <Routes>
      <Route index element={<Navigate to="profile" replace />} />
      <Route path=":section" element={<AccountPage />} />
    </Routes>
  )
}
