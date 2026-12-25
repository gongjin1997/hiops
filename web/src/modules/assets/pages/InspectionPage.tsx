// 巡检（页面设计「执行节点」）：按主机巡检的结果，统计卡一行加结果卡片；登记概况在抽屉里（D54）。
import { useState } from 'react'
import { msg } from '@/i18n'
import { Button, ForbiddenState, FormDrawer, PageLoading, Panel } from '@/kit'
import { useMe, useNavigation } from '@/lib/auth'
import { useRequiredEnvId } from '@/lib/env'
import { usePageCrumbs } from '@/lib/page/meta'
import { canInspect, canInspectHosts, hasNodeAccess } from '../access'
import { HostInspection } from '../inspection/HostInspection'
import H from '../inspection/messages.json'
import { Registry } from '../inspection/Registry'
import R from '../inspection/registry.json'
import { useRegistry } from '../inspection/useRegistry'

export function InspectionPage() {
  const env = useRequiredEnvId()
  usePageCrumbs([{ label: msg.assets.nodes.pages.inspection }])
  const nav = useNavigation(env)
  const me = useMe()
  const user = me.data?.user
  if (nav.isLoading || nav.isFetching || me.isLoading) return <PageLoading />
  if (me.error || nav.error || !user?.id || !canInspect(nav.data, env))
    return (
      <Panel>
        <ForbiddenState description={R.denied} />
      </Panel>
    )
  // 换环境、换账号都从头开始，不把上一次的结果留在屏幕上
  return (
    <Inspection
      key={JSON.stringify([env, user.id, user.subjectType])}
      env={env}
      actor={user.id}
      subject={user.subjectType}
    />
  )
}

function Inspection({ env, actor, subject }: { env: string; actor: string; subject?: string }) {
  const nav = useNavigation(env)
  const registry = useRegistry(env, actor, subject)
  const [open, setOpen] = useState(false)
  const close = () => setOpen(false)
  return (
    <>
      <HostInspection
        env={env}
        allowed={registry.hostAllowed}
        canStart={canInspectHosts(nav.data, env)}
        canDispatch={hasNodeAccess(nav.data, env, 'node.salt:write')}
        overview={
          <Button variant="outline" onClick={() => setOpen(true)}>
            {H.overview}
          </Button>
        }
      />
      <FormDrawer
        open={open}
        readOnly
        size={720}
        title={H.overview}
        onClose={close}
        onSubmit={close}
      >
        <Registry inspect={registry} />
      </FormDrawer>
    </>
  )
}
