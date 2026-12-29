// 节点详情（页面设计「执行节点」，对象详情模式）：左栏是节点的摘要、操作和分区导航，右栏是所选分区。
import { msg } from '@/i18n'
import { NotFound } from '@/kit'
import { useRequiredEnvId } from '@/lib/env'
import { useParams } from '@/lib/router'
import { AssetDetail } from '../sections/AssetDetail'
import { useAgentNodes } from '../api'
import { LocalService } from '../nodes/detail/LocalService'
import { Maintenance } from '../nodes/detail/Maintenance'
import { Overview } from '../nodes/detail/Overview'
import { PeerChecks } from '../nodes/detail/PeerChecks'
import { useAgentActions } from '../nodes/useAgentActions'

const N = msg.assets.nodes
const SECTIONS = ['overview', 'maintenance', 'service', 'peers'] as const

type Section = (typeof SECTIONS)[number]

export function NodePage() {
  const env = useRequiredEnvId()
  const { id = '', section = 'overview' } = useParams()
  const current = SECTIONS.find((k) => k === section)
  if (!current) return <NotFound />
  return <NodeDetail key={JSON.stringify([env, id])} env={env} id={id} current={current} />
}

function NodeDetail({ env, id, current }: { env: string; id: string; current: Section }) {
  const list = useAgentNodes(env, current === 'peers' ? undefined : id, !!id)
  const actions = useAgentActions(env)
  const nodes = list.data ?? []
  const node = nodes.find((n) => n.id === id)
  return (
    <AssetDetail
      kind="agent"
      env={env}
      query={list}
      item={node}
      current={current}
      sections={SECTIONS}
      labels={N.detail.sections}
      actions={node && actions.of(node)}
    >
      {node && (
        <>
          {current === 'overview' && <Overview env={env} node={node} />}
          {current === 'maintenance' && <Maintenance env={env} node={node} />}
          {current === 'service' && <LocalService env={env} node={node} />}
          {current === 'peers' && <PeerChecks env={env} node={node} nodes={nodes} />}
          {actions.dialog}
        </>
      )}
    </AssetDetail>
  )
}
