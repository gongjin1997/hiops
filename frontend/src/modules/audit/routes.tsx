// 审计日志分组路由（DESIGN.md「导航」、页面设计「审计日志」）：/console/env/{env}/audit
import { Route, Routes } from '@/lib/router'
import { AuditPage } from './pages/AuditPage'
import { NotFound, pageGuard } from '@/kit'

const readAudit = pageGuard('audit.log:read')

export function Component() {
  return (
    <Routes>
      <Route index element={readAudit(<AuditPage />)} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
