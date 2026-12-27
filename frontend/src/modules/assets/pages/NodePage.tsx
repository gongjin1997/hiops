// 节点详情（页面设计「执行节点」，对象详情模式）：左栏是节点的摘要、操作和分区导航，右栏是所选分区。
import { ChevronDown } from 'lucide-react'
import { msg } from '@/i18n'
import {
  ActionMenu,
  Button,
  CopyText,
  ErrorState,
  Loading,
  Mono,
  NotFound,
  ObjectGone,
  ObjectSummary,
  Panel,
  PaneSection,
  SectionNav,
  SplitPanel,
  Status,
  Time,
} from '@/kit'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { usePageCrumbs } from '@/lib/page/meta'
import { enc } from '@/lib/request/client'
import { useParams } from '@/lib/router'
import { agentStatus, useAgentNodes } from '../api'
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
  const { id = '' } = useParams()
  return <NodeDetail key={JSON.stringify([env, id])} env={env} id={id} />
}

function NodeDetail({ env, id }: { env: string; id: string }) {
  const { section = 'overview' } = useParams()
  const list = useAgentNodes(env)
  const actions = useAgentActions(env)
  const nodes = (list.data ?? []).filter((n) => n.projectId === env)
  const node = nodes.find((n) => n.id === id)
  const known = SECTIONS.includes(section as Section)
  const current = section as Section
  const base = envHref(env, `assets/nodes/agents/${enc(id)}`)
  usePageCrumbs([
    node && { label: node.name, to: `${base}/overview` },
    known && { label: N.detail.sections[current] },
  ])

  if (!known) return <NotFound />
  if (list.isLoading)
    return (
      <Panel padding="none">
        <PaneSection>
          <Loading />
        </PaneSection>
      </Panel>
    )
  if (!node && list.error)
    return (
      <Panel padding="none">
        <ErrorState error={list.error} onRetry={() => void list.refetch()} />
      </Panel>
    )
  if (!node)
    return (
      <ObjectGone
        what={N.detail.what}
        listLabel={N.detail.list}
        listTo={envHref(env, 'assets/nodes')}
      />
    )

  const [first, ...more] = actions.of(node)
  return (
    <SplitPanel
      side={
        <>
          <ObjectSummary
            kind="agent"
            name={node.name}
            meta={node.address && <CopyText value={node.address} />}
            facts={[
              {
                label: N.agents.cols.status,
                value: <Status domain="agent" value={agentStatus(node)} />,
              },
              { label: N.agents.cols.target, value: node.environment || N.agents.noTarget },
              {
                label: N.agents.cols.version,
                value: node.agentVersion ? <Mono>{node.agentVersion}</Mono> : N.detail.noVersion,
              },
              { label: N.agents.cols.seen, value: <Time value={node.lastSeen} relative /> },
            ]}
            actions={
              first && (
                <>
                  <Button size="sm" variant="outline" onClick={first.onClick}>
                    {first.label}
                  </Button>
                  {more.length > 0 && (
                    <ActionMenu align="start" items={more}>
                      <Button size="sm" variant="outline">
                        {msg.common.more}
                        <ChevronDown aria-hidden />
                      </Button>
                    </ActionMenu>
                  )}
                </>
              )
            }
          />
          <SectionNav
            label={node.name}
            active={current}
            groups={[
              {
                items: SECTIONS.map((k) => ({
                  key: k,
                  label: N.detail.sections[k],
                  to: `${base}/${k}`,
                })),
              },
            ]}
          />
        </>
      }
    >
      {current === 'overview' && <Overview env={env} node={node} />}
      {current === 'maintenance' && <Maintenance env={env} node={node} />}
      {current === 'service' && <LocalService env={env} node={node} />}
      {current === 'peers' && <PeerChecks env={env} node={node} nodes={nodes} />}
      {actions.dialog}
    </SplitPanel>
  )
}
