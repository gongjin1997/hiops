// 审计日志分组路由（DESIGN.md 2.3、7.10、7.16）：/console/env/{env}/audit
import { Route, Routes } from '@/lib/router'
import { AuditPage } from './pages/AuditPage'
import { NotFound, RequirePerm } from '@/kit'

export function Component() {
  return (
    <Routes>
      <Route
        index
        element={
          <RequirePerm any={['audit.log:read']}>
            <AuditPage />
          </RequirePerm>
        }
      />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
