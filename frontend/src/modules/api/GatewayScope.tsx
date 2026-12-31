// 接口路由、上游服务共用的读写范围：身份、环境或写权限一变就重建里面的内容，旧抽屉和旧确认不会接着写。
import { Fragment, type ReactNode } from 'react'
import { useMe, useNavigation } from '@/lib/auth'
import { useRequiredEnvId } from '@/lib/env'
import { PageLoading, ForbiddenState } from '@/kit'

export function GatewayScope({
  write,
  children,
}: {
  write: string
  children: (env: string, canWrite: boolean) => ReactNode
}) {
  const env = useRequiredEnvId()
  const me = useMe(),
    nav = useNavigation(env)
  if (me.isFetching || nav.isFetching) return <PageLoading />
  if (
    me.error ||
    nav.error ||
    !me.data?.user.id ||
    nav.data?.environmentId !== env ||
    !nav.data.permissions.includes('gateway.rule:read')
  )
    return <ForbiddenState />
  const canWrite = nav.data.permissions.includes(write)
  return (
    <Fragment key={JSON.stringify([env, me.data.user.id, me.data.user.subjectType, canWrite])}>
      {children(env, canWrite)}
    </Fragment>
  )
}
