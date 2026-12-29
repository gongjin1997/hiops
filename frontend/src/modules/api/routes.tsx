// 接口管理分组路由（DESIGN.md「导航」、页面设计「接口管理」）：/console/env/{env}/api/…
import { Navigate, Route, Routes } from '@/lib/router'
import { ApiListPage } from './pages/ApiListPage'
import { ApiDetailPage } from './pages/ApiDetailPage'
import { RoutersPage } from './pages/RoutersPage'
import { UpstreamsPage } from './pages/UpstreamsPage'
import { CallsPage } from './pages/CallsPage'
import { NotFound, pageGuard } from '@/kit'

const readRule = pageGuard('gateway.rule:read')
const readCall = pageGuard('gateway.call:read')

export function Component() {
  return (
    <Routes>
      <Route path="apis" element={readRule(<ApiListPage />)} />
      <Route path="apis/:id" element={readRule(<ApiDetailPage />)} />
      <Route path="apis/:id/:tab" element={readRule(<ApiDetailPage />)} />
      <Route path="routes" element={readRule(<RoutersPage />)} />
      <Route path="upstreams" element={readRule(<UpstreamsPage />)} />
      {/* 列表和详情是同一个路由：打开、关闭详情不重建列表，翻页记下的游标还在 */}
      <Route path="calls/:id?" element={readCall(<CallsPage />)} />
      <Route index element={<Navigate to="apis" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
