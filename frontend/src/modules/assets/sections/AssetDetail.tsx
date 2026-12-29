// 资源详情只复用当前环境同一对象的缓存。权限撤销或对象消失时，摘要、面包屑和操作一起收起。
import type { ReactNode } from 'react'
import type { UseQueryResult } from '@tanstack/react-query'
import { AgentState } from '@/domain/HostPicker/AgentState'
import { msg } from '@/i18n'
import {
  Button,
  CopyText,
  ErrorState,
  Loading,
  Mono,
  Notice,
  ObjectGone,
  ObjectSummary,
  Panel,
  PaneSection,
  RowActions,
  SectionNav,
  SplitPanel,
  Status,
  Time,
  type ActionDef,
} from '@/kit'
import { envHref } from '@/lib/env'
import { usePageCrumbs } from '@/lib/page/meta'
import { enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { agentStatus, type AgentNode, type Host } from '../api'

type Asset = { kind: 'host'; item?: Host } | { kind: 'agent'; item?: AgentNode }
type Props<K extends string> = Asset & {
  env: string
  query: Pick<UseQueryResult, 'error' | 'isLoading' | 'refetch'>
  current: K
  sections: readonly K[]
  labels: Record<K, string>
  actions?: ActionDef[]
  children: ReactNode
}

const H = msg.assets.hostDetail
const N = msg.assets.nodes

function facts(asset: Asset) {
  if (asset.kind === 'host') {
    const host = asset.item
    return (
      host && [
        {
          label: H.overview.lifecycle,
          value: <Status domain="hostLifecycle" value={host.lifecycleStatus} />,
        },
        { label: msg.assets.hosts.cols.access, value: <AgentState host={host} /> },
        ...(host.activeUse ? [{ label: H.usage.user, value: host.activeUse.userName }] : []),
      ]
    )
  }
  const node = asset.item
  return (
    node && [
      { label: N.agents.cols.status, value: <Status domain="agent" value={agentStatus(node)} /> },
      {
        label: N.agents.cols.version,
        value: node.agentVersion ? <Mono>{node.agentVersion}</Mono> : N.detail.noVersion,
      },
      { label: N.agents.cols.seen, value: <Time value={node.lastSeen} relative /> },
    ]
  )
}

export function AssetDetail<K extends string>(props: Props<K>) {
  const { env, kind, item, query, current, sections, labels, actions, children } = props
  const detail = kind === 'host' ? H : N.detail
  const listTo = envHref(env, kind === 'host' ? 'assets/hosts' : 'assets/nodes')
  const base = item && `${listTo}${kind === 'host' ? '' : '/agents'}/${enc(item.id)}`
  const { error } = query
  const keep = !!item && isApiError(error) && (error.status === 0 || error.status >= 500)
  const name = kind === 'host' ? item?.hostName : item?.name
  usePageCrumbs([
    name !== undefined && (!error || keep) && { label: name, to: `${base}/overview` },
    { label: labels[current] },
  ])
  const retry = () => void query.refetch()
  if (query.isLoading)
    return (
      <Panel padding="none">
        <PaneSection>
          <Loading />
        </PaneSection>
      </Panel>
    )
  if (error && !keep && (!isApiError(error) || error.status !== 404))
    return (
      <Panel padding="none">
        <ErrorState error={error} onRetry={retry} />
      </Panel>
    )
  if (!item || (isApiError(error) && error.status === 404))
    return <ObjectGone what={detail.what} listLabel={detail.list} listTo={listTo} />
  return (
    <SplitPanel
      side={
        <>
          <ObjectSummary
            kind={kind}
            name={name}
            meta={item.address && <CopyText value={item.address} />}
            facts={facts(props)}
            actions={actions?.length ? <RowActions max={2} actions={actions} /> : undefined}
          />
          <SectionNav
            label={name ?? ''}
            active={current}
            groups={[
              { items: sections.map((k) => ({ key: k, label: labels[k], to: `${base}/${k}` })) },
            ]}
          />
        </>
      }
    >
      {error && (
        <div className="shrink-0 px-5 pt-5 max-md:px-4">
          <Notice
            type="error"
            action={
              <Button variant="outline" size="sm" onClick={retry}>
                {msg.common.retry}
              </Button>
            }
          >
            {msg.common.staleRows}
          </Notice>
        </div>
      )}
      {children}
    </SplitPanel>
  )
}
