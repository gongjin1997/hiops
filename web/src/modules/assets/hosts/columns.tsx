// 主机列表的列。窄屏只留名称、IP、状态、通道和操作；宽屏自动多出业务节点、系统、配置和使用人。
import { ChannelTags } from '@/domain/HostPicker/ChannelTags'
import { msg } from '@/i18n'
import { type Column, Hint, KindName, Mono, NameLink, RowActions, Status } from '@/kit'
import { envHref } from '@/lib/env'
import type { Kind } from '@/lib/kind'
import { enc } from '@/lib/request/client'
import type { Host } from '../api'
import { formatMemoryBytes } from '../util'
import { hostActions, type HostIntent } from './hostActions'

const H = msg.assets.hosts
const C = H.cols
const or = (v: string | undefined) => v || msg.common.empty

export function hostColumns({
  env,
  canWrite,
  production,
  kindOfNode,
  start,
}: {
  env: string
  canWrite: boolean
  production?: string
  /** 业务节点是业务、集群还是模块 */
  kindOfNode: (id: string) => Kind
  start: (host: Host, intent: HostIntent) => void
}): Column<Host>[] {
  const columns: Column<Host>[] = [
    {
      key: 'name',
      title: C.name,
      render: (_, r) => (
        <NameLink to={envHref(env, `assets/hosts/${enc(r.id)}`)}>{r.hostName}</NameLink>
      ),
    },
    { key: 'ip', title: C.ip, width: 132, render: (_, r) => <Mono>{r.address}</Mono> },
    {
      key: 'node',
      title: C.node,
      width: 148,
      showFrom: 900,
      render: (_, r) =>
        r.topologyNodeId ? (
          <KindName kind={kindOfNode(r.topologyNodeId)}>
            {r.topologyNodeName || r.businessGroup}
          </KindName>
        ) : r.businessGroup ? (
          <Hint>
            <span title={H.looseNode}>{r.businessGroup}</span>
          </Hint>
        ) : (
          msg.common.empty
        ),
    },
    {
      key: 'region',
      title: C.region,
      width: 112,
      showFrom: 1180,
      render: (_, r) => or(r.regionName),
    },
    {
      key: 'zone',
      title: C.zone,
      width: 112,
      showFrom: 1500,
      render: (_, r) => or(r.securityZoneName),
    },
    { key: 'os', title: C.os, width: 160, showFrom: 1300, render: (_, r) => or(r.osInfo) },
    {
      key: 'spec',
      title: C.spec,
      width: 124,
      showFrom: 1040,
      render: (_, r) => or(H.spec(r.cpu ?? 0, formatMemoryBytes(r.memoryBytes))),
    },
    {
      key: 'user',
      title: C.user,
      width: 104,
      showFrom: 1500,
      render: (_, r) => or(r.activeRequest?.requesterName || r.activeRequest?.requester),
    },
    {
      key: 'lc',
      title: C.lifecycle,
      width: 92,
      render: (_, r) => <Status domain="hostLifecycle" value={r.lifecycleStatus} />,
    },
    { key: 'ch', title: C.channel, width: 128, render: (_, r) => <ChannelTags host={r} /> },
  ]
  if (canWrite)
    columns.push({
      key: 'ops',
      title: C.actions,
      width: 156,
      render: (_, r) => (
        <RowActions actions={hostActions(r, (intent) => start(r, intent), production)} />
      ),
    })
  return columns
}
