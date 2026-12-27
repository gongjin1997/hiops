// 路由守卫与整页状态（DESIGN.md「目录与依赖方向」）。
import { useEffect, useState } from 'react'
import { Navigate, Outlet, useLocation, useNavigate, useRouteError } from '@/lib/router'

import { msg } from '@/i18n'
import { loginUrl, useMe, usePermissions } from '@/lib/auth'
import { useEnvironments } from '@/lib/env'
import { SessionEnvironmentSelection } from '@/lib/env/selection'
import { isApiError } from '@/lib/request/errors'
import { enc } from '@/lib/request/client'
import { PixelLoader } from '@/components/common/pixel-mark'
import { copyText } from '@/lib/compat/clipboard'
import { Button, FormNavigation, NotFound, PageState } from '@/kit'

/** 未登录跳登录页并带返回地址。 */
export function RequireSession() {
  const me = useMe()
  const location = useLocation()
  if (me.isLoading) {
    return (
      <div
        className="flex min-h-screen items-center justify-center"
        role="status"
        aria-label={msg.common.loading}
      >
        <PixelLoader />
      </div>
    )
  }
  if (me.error) {
    if (isApiError(me.error) && me.error.status === 401) {
      return <Navigate to={loginUrl(location.pathname + location.search)} replace />
    }
    return (
      <div className="flex min-h-screen items-center justify-center">
        <PageState
          kind="error"
          description={me.error instanceof Error ? me.error.message : undefined}
          actions={
            <Button variant="outline" onClick={() => void me.refetch()}>
              {msg.common.retry}
            </Button>
          }
        />
      </div>
    )
  }
  // 须改密（临时密码或密码过期）：在路由守卫入口统一拦回登录页的改密步骤，避免 /console 等页提前请求业务接口触发 403（页面设计「首次改密」）
  if (me.data && (me.data.security?.mustChangePassword || me.data.security?.passwordExpired)) {
    return <Navigate to="/login" replace />
  }
  return (
    <FormNavigation>
      <SessionEnvironmentSelection />
      <Outlet />
    </FormNavigation>
  )
}

/** /console：进入会话默认环境的运维总览；没有任何环境时显示“尚未分配环境”。 */
export function ConsoleIndex() {
  const envs = useEnvironments()
  const navigate = useNavigate()
  const first = envs.data?.[0]
  useEffect(() => {
    if (first) navigate(`/console/env/${enc(first.id)}/home`, { replace: true })
  }, [first, navigate])
  if (envs.isLoading || first) return null
  if (envs.isError) {
    return (
      <div className="flex min-h-screen items-center justify-center">
        <PageState
          kind="error"
          actions={
            <Button variant="outline" onClick={() => void envs.refetch()}>
              {msg.common.retry}
            </Button>
          }
        />
      </div>
    )
  }
  return <Navigate to="/console/admin" replace />
}

/** 平台级首页：系统管理没有自己的页面，进入第一个有权限的二级菜单；无平台权限但有环境时显示无权限，没有任何环境时说明还没有分配环境。 */
export function AdminIndex() {
  const envs = useEnvironments()
  const navigate = useNavigate()
  const first = envs.data?.[0]
  const perms = usePermissions(first?.id)
  const order: [string, string][] = [
    ['system.environment:read', 'environments'],
    ['system.user:read', 'users'],
    ['system.menu:write', 'navigation'],
    ['system.integration:read', 'integrations'],
    ['system.oplog:read', 'operation-log'],
    ['system.upgrade:execute', 'upgrade'],
  ]
  if (perms.loading || envs.isLoading) return null
  const target = order.find(([p]) => perms.has(p))
  if (target) return <Navigate to={`/console/admin/${target[1]}`} replace />
  if (first) {
    return (
      <PageState
        kind="forbidden"
        actions={
          <Button variant="outline" onClick={() => navigate(`/console/env/${enc(first.id)}/home`)}>
            {msg.shell.states.backHome}
          </Button>
        }
      />
    )
  }
  return <PageState kind="noEnv" />
}

/** 路由级错误边界：一个页面崩溃不影响外壳；给出错误编号，可以复制给管理员。 */
export { NotFound }

export function RouteError() {
  const error = useRouteError()
  const [id] = useState(() => `ERR-${Date.now().toString(36).toUpperCase()}`)
  useEffect(() => {
    console.error(id, error)
  }, [id, error])
  if (isApiError(error) && error.status === 403) return <PageState kind="forbidden" />
  if (isApiError(error) && error.status === 404) return <NotFound />
  return (
    <PageState
      kind="crash"
      code={id}
      actions={
        <>
          <Button variant="outline" onClick={() => void copyText(id)}>
            {msg.shell.states.copyErrorId}
          </Button>
          <Button onClick={() => window.location.reload()}>{msg.shell.states.reload}</Button>
        </>
      }
    />
  )
}
