// 运维作业分组路由（DESIGN.md「导航」、页面设计「运维作业」）：/console/env/{env}/ops/…
import { Navigate, Route, Routes } from '@/lib/router'
import { DispatchPage } from './pages/DispatchPage'
import { CollectPage } from './pages/CollectPage'
import { CommandsPage } from './pages/CommandsPage'
import { RunsPage } from './pages/RunsPage'
import { RunDetailPage } from './pages/RunDetailPage'
import { ScriptsPage } from './pages/ScriptsPage'
import { PackagesPage } from './pages/PackagesPage'
import { AccountsPage } from './pages/AccountsPage'
import { NotFound, pageGuard } from '@/kit'

const dispatch = pageGuard('ops.dispatch:execute')
const collect = pageGuard('ops.collect:execute')
const command = pageGuard('ops.command:execute')
const readRecord = pageGuard('ops.record:read')

export function Component() {
  return (
    <Routes>
      <Route path="dispatch" element={dispatch(<DispatchPage />)} />
      <Route path="collect" element={collect(<CollectPage />)} />
      <Route path="commands" element={command(<CommandsPage />)} />
      <Route path="runs" element={readRecord(<RunsPage />)} />
      <Route path="runs/:id" element={readRecord(<RunDetailPage />)} />
      <Route path="scripts" element={readRecord(<ScriptsPage />)} />
      <Route path="packages" element={readRecord(<PackagesPage />)} />
      <Route path="accounts" element={readRecord(<AccountsPage />)} />
      <Route index element={<Navigate to="runs" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
