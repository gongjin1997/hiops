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
import { NotFound, RequirePerm } from '@/kit'

const EXEC_DISPATCH = ['ops.dispatch:execute']
const EXEC_COLLECT = ['ops.collect:execute']
const EXEC_CMD = ['ops.command:execute']
const READ_REC = ['ops.record:read']

export function Component() {
  return (
    <Routes>
      <Route
        path="dispatch"
        element={
          <RequirePerm any={EXEC_DISPATCH}>
            <DispatchPage />
          </RequirePerm>
        }
      />
      <Route
        path="collect"
        element={
          <RequirePerm any={EXEC_COLLECT}>
            <CollectPage />
          </RequirePerm>
        }
      />
      <Route
        path="commands"
        element={
          <RequirePerm any={EXEC_CMD}>
            <CommandsPage />
          </RequirePerm>
        }
      />
      <Route
        path="runs"
        element={
          <RequirePerm any={READ_REC}>
            <RunsPage />
          </RequirePerm>
        }
      />
      <Route
        path="runs/:id"
        element={
          <RequirePerm any={READ_REC}>
            <RunDetailPage />
          </RequirePerm>
        }
      />
      <Route
        path="scripts"
        element={
          <RequirePerm any={READ_REC}>
            <ScriptsPage />
          </RequirePerm>
        }
      />
      <Route
        path="packages"
        element={
          <RequirePerm any={READ_REC}>
            <PackagesPage />
          </RequirePerm>
        }
      />
      <Route
        path="accounts"
        element={
          <RequirePerm any={READ_REC}>
            <AccountsPage />
          </RequirePerm>
        }
      />
      <Route index element={<Navigate to="runs" replace />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  )
}
