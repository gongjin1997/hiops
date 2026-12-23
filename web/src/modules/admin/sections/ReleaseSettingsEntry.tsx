import type { ReactNode } from 'react'
import { useParams } from '@/lib/router'

import { ConfirmProvider, ErrorState, ForbiddenState, Loading, Panel } from '@/kit'
import { msg } from '@/i18n'
import { useMe, useNavigation } from '@/lib/auth'
import { useEnvironments } from '@/lib/env'
import { usePageCrumbs } from '@/lib/page/meta'
import { enc } from '@/lib/request/client'
import { EnvAppsSection, EnvTargetsSection } from './EnvTargetsAppsSection'

const sections = ['targets', 'apps'] as const
type Section = (typeof sections)[number]
const labels = msg.admin.env.sections

// 环境管理级只进入地址所指环境的两个发布分区。平台详情仍走原权限守卫。
export function ReleaseSettingsEntry({
  section,
  platform,
}: {
  section: Section
  platform: ReactNode
}) {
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
    <ConfirmProvider key={scope + section}>
      <MemberSettings id={id} name={env.name} scope={scope} section={section} />
    </ConfirmProvider>
  )
}

function MemberSettings({
  id,
  name,
  scope,
  section,
}: {
  id: string
  name: string
  scope: string
  section: Section
}) {
  usePageCrumbs([{ label: name }, { label: labels[section] }])
  const items = sections.map((key) => ({
    key,
    label: labels[key],
    to: `/console/admin/environments/${enc(id)}/${key}`,
  }))
  return (
    <Panel padding="none" tabs={{ active: section, items }}>
      {section === 'targets' ? (
        <EnvTargetsSection envId={id} scope={scope} />
      ) : (
        <EnvAppsSection envId={id} scope={scope} />
      )}
    </Panel>
  )
}
