import type { ReactNode } from 'react'
import { useParams } from '@/lib/router'

import { ConfirmProvider, ErrorState, ForbiddenState, Loading, Panel } from '@/kit'
import { msg } from '@/i18n'
import { useMe, useNavigation } from '@/lib/auth'
import { useEnvironments } from '@/lib/env'
import { usePageCrumbs } from '@/lib/page/meta'
import { EnvAppsSection } from './EnvAppsSection'

// 环境管理级只进入地址所指环境的应用分区。平台详情仍走原权限守卫。
export function AppsEntry({ platform }: { platform: ReactNode }) {
  const { id = '' } = useParams()
  const me = useMe()
  const envs = useEnvironments()
  const nav = useNavigation(id)
  if (me.isLoading || envs.isLoading || nav.isLoading || nav.isFetching) {
    return (
      <Panel>
        <Loading />
      </Panel>
    )
  }
  const failed = [me, envs, nav].find((query) => query.error)
  if (failed)
    return (
      <Panel>
        <ErrorState error={failed.error} onRetry={() => void failed.refetch()} />
      </Panel>
    )
  const actor = me.data?.user
  const env = envs.data?.find((item) => item.id === id)
  const grants = nav.data?.environmentId === id ? nav.data : undefined
  if (
    actor?.id &&
    actor.isAdmin &&
    grants?.platformPermissions?.includes('system.environment:read') &&
    grants.permissions?.includes('system.environment:read')
  )
    return <>{platform}</>
  if (
    !actor?.id ||
    !env ||
    !grants?.envPermissions?.includes('env.settings:write') ||
    !grants.permissions?.includes('env.settings:write')
  )
    return (
      <Panel>
        <ForbiddenState />
      </Panel>
    )

  const scope = JSON.stringify([actor.subjectType, actor.id, id])
  return (
    <ConfirmProvider key={scope}>
      <MemberApps id={id} name={env.name} scope={scope} />
    </ConfirmProvider>
  )
}

function MemberApps({ id, name, scope }: { id: string; name: string; scope: string }) {
  usePageCrumbs([{ label: name }, { label: msg.admin.env.sections.apps }])
  return (
    <Panel padding="none">
      <EnvAppsSection envId={id} scope={scope} />
    </Panel>
  )
}
