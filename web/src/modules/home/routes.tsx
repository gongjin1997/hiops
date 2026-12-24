// 运维总览分组路由（DESIGN.md「地址」、页面设计「运维总览」）。
import { Route, Routes } from '@/lib/router'
import { HomePage } from './pages/HomePage'
import { NotFound } from '@/kit'

export function Component() {
  return (
    <Routes>
      <Route index element={<HomePage />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
