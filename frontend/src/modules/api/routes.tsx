// 接口管理分组路由（DESIGN.md「导航」、页面设计「接口管理」）：/console/env/{env}/api/…
import { Navigate, Route, Routes } from '@/lib/router'
import { ApiListPage } from './pages/ApiListPage'
import { ApiDetailPage } from './pages/ApiDetailPage'
import { RoutersPage } from './pages/RoutersPage'
import { UpstreamsPage } from './pages/UpstreamsPage'
import { CallsPage } from './pages/CallsPage'
import { NotFound, RequirePerm } from '@/kit'

const READ_RULE = ['gateway.rule:read']
const READ_CALL = ['gateway.call:read']

export function Component() {
  return (
    <Routes>
      <Route
        path="apis"
        element={
          <RequirePerm any={READ_RULE}>
            <ApiListPage />
          </RequirePerm>
        }
      />
      <Route
        path="apis/:id"
        element={
          <RequirePerm any={READ_RULE}>
            <ApiDetailPage />
          </RequirePerm>
        }
      />
      <Route
        path="apis/:id/:tab"
        element={
          <RequirePerm any={READ_RULE}>
            <ApiDetailPage />
          </RequirePerm>
        }
      />
      <Route
        path="routes"
        element={
          <RequirePerm any={READ_RULE}>
            <RoutersPage />
          </RequirePerm>
        }
      />
      <Route
        path="upstreams"
        element={
          <RequirePerm any={READ_RULE}>
            <UpstreamsPage />
          </RequirePerm>
        }
      />
      {/* 原来的页签地址（D71）：路由回到接口路由，上游服务去自己的菜单 */}
      <Route path="routes/routers" element={<Navigate replace to=".." relative="path" />} />
      <Route
        path="routes/upstreams"
        element={<Navigate replace to="../../upstreams" relative="path" />}
      />
      {/* 列表和详情是同一个路由：打开、关闭详情不重建列表，翻页记下的游标还在 */}
      <Route
        path="calls/:id?"
        element={
          <RequirePerm any={READ_CALL}>
            <CallsPage />
          </RequirePerm>
        }
      />
      <Route index element={<Navigate to="apis" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
