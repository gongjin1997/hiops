import type * as React from 'react'
import { Button } from '@/components/ui/button'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { useEnvId, useEnvironments } from '@/lib/env'
import { enc } from '@/lib/request/client'
import { useNavigate } from '@/lib/router'
import { PageState } from './states'

/* 页面级的权限守卫和“页面不存在”。隐藏入口只为界面整洁，安全由服务端保证。 */

function BackHome({ env }: { env?: string }) {
  const navigate = useNavigate()
  return (
    <Button
      variant="outline"
      onClick={() => void navigate(env ? `/console/env/${enc(env)}/home` : '/console')}
    >
      {msg.shell.states.backHome}
    </Button>
  )
}

export function RequirePerm({
  env: target,
  any,
  children,
}: {
  /** 系统管理里某个环境的页面：地址不带当前环境，要写明看哪个环境的权限 */
  env?: string
  any: string[]
  children: React.ReactNode
}) {
  const current = useEnvId()
  const envs = useEnvironments()
  const env = target ?? current
  const perms = usePermissions(env ?? envs.data?.[0]?.id)
  if (perms.loading) return null
  if (any.length && !perms.any(...any))
    return <PageState kind="forbidden" actions={<BackHome env={current} />} />
  return <>{children}</>
}

// 只复用路由的权限声明。切换环境或权限变更后，仍由 RequirePerm 读取当前授权。
export function pageGuard(permission: string) {
  const any = [permission]
  return (page: React.ReactElement) => <RequirePerm any={any}>{page}</RequirePerm>
}

export function NotFound() {
  const env = useEnvId()
  return <PageState kind="notFound" actions={<BackHome env={env} />} />
}

/** 对象不存在：“工程不存在或已被删除”，附“返回工程列表”。 */
export function ObjectGone({
  what,
  listLabel,
  listTo,
}: {
  what: string
  listLabel: string
  listTo: string
}) {
  const navigate = useNavigate()
  return (
    <PageState
      kind="objectGone"
      title={msg.shell.states.objectGone(what)}
      actions={
        <Button variant="outline" onClick={() => void navigate(listTo)}>
          {msg.shell.states.backToList(listLabel)}
        </Button>
      }
    />
  )
}
