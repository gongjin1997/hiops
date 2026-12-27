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

export function RequirePerm({ any, children }: { any: string[]; children: React.ReactNode }) {
  const env = useEnvId()
  const envs = useEnvironments()
  const perms = usePermissions(env ?? envs.data?.[0]?.id)
  if (perms.loading) return null
  if (any.length && !perms.any(...any))
    return <PageState kind="forbidden" actions={<BackHome env={env} />} />
  return <>{children}</>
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
