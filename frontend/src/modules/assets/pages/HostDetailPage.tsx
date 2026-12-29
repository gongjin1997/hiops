// 主机详情（页面设计「主机资产」，对象详情模式）：左栏是这台主机的摘要、操作和分区导航，右栏是所选分区。
import { msg } from '@/i18n'
import { NotFound } from '@/kit'
import { useRequiredEnvId } from '@/lib/env'
import { useParams } from '@/lib/router'
import { AssetDetail } from '../sections/AssetDetail'
import { useHost, useTopology } from '../api'
import { History } from '../hosts/detail/History'
import { Overview } from '../hosts/detail/Overview'
import { Processes } from '../hosts/detail/Processes'
import { Runs } from '../hosts/detail/Runs'
import { Services } from '../hosts/detail/Services'
import { Usage } from '../hosts/detail/Usage'
import { useHostActions } from '../hosts/useHostActions'
import { nodeKinds } from '../places'

const D = msg.assets.hostDetail
const SECTIONS = ['overview', 'services', 'processes', 'runs', 'usage', 'history'] as const
type Section = (typeof SECTIONS)[number]

export function HostDetailPage() {
  const env = useRequiredEnvId()
  const { id = '', section = 'overview' } = useParams()
  const current = SECTIONS.find((name) => name === section)
  if (!current) return <NotFound />
  // 换主机就重新开始，不把上一台的表单带过来
  return <HostDetail key={JSON.stringify([env, id])} env={env} id={id} current={current} />
}

function HostDetail({ env, id, current }: { env: string; id: string; current: Section }) {
  const query = useHost(env, id)
  const topology = useTopology(env)
  const actions = useHostActions(env)
  const host = query.data
  const level = topology.data?.find((n) => n.id === host?.topologyNodeId)?.level
  return (
    <AssetDetail
      kind="host"
      env={env}
      query={query}
      item={host}
      current={current}
      sections={SECTIONS}
      labels={D.tabs}
      actions={host && actions.of(host)}
    >
      {host && (
        <>
          {current === 'overview' && (
            <Overview env={env} host={host} nodeKind={level ? nodeKinds[level] : 'module'} />
          )}
          {current === 'services' && <Services env={env} host={host} />}
          {current === 'processes' && <Processes env={env} host={host} />}
          {current === 'runs' && <Runs env={env} host={host} />}
          {current === 'usage' && <Usage env={env} host={host} />}
          {current === 'history' && <History env={env} id={host.id} />}
          {actions.dialog}
        </>
      )}
    </AssetDetail>
  )
}
