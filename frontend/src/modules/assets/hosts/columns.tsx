// 主机列表的列。窄屏只留名称、IP、生命周期、接入状态和操作；宽屏自动多出业务节点、系统、配置和使用人。
import { AgentState } from '@/domain/HostPicker/AgentState'
import { msg } from '@/i18n'
import { type Column, KindName, Mono, NameLink, type RowActionDef, RowActions, Status } from '@/kit'
import { envHref } from '@/lib/env'
import type { SortFields } from '@/lib/list'
import { enc } from '@/lib/request/client'
import type { Host, TopologyNode } from '../api'
import { nodeKinds } from '../places'
import { formatMemoryBytes } from '../util'

const H = msg.assets.hosts
const C = H.cols
const or = (v: string | undefined) => v || msg.common.empty

/** 主机列表能排的字段，IP 按数字大小排 */
export const HOST_SORT: SortFields<Host> = {
  name: (h) => h.hostName,
  address: (h) => h.address,
}

export function hostColumns({
  env,
  topology = [],
  actions,
}: {
  env: string
  topology?: TopologyNode[]
  /** 不传时没有操作列 */
  actions?: (host: Host) => RowActionDef[]
}): Column<Host>[] {
  const kinds = new Map(topology.map((n) => [n.id, nodeKinds[n.level]]))
  const columns: Column<Host>[] = [
    {
      key: 'name',
      sort: 'name',
      title: C.name,
      render: (_, r) => (
        <NameLink to={envHref(env, `assets/hosts/${enc(r.id)}`)}>{r.hostName}</NameLink>
      ),
    },
    {
      key: 'ip',
      sort: 'address',
      title: C.ip,
      width: 132,
      render: (_, r) => <Mono>{r.address}</Mono>,
    },
    {
      key: 'node',
      title: msg.assets.places.node,
      width: 148,
      maxWidth: 280,
      showFrom: 860,
      render: (_, r) =>
        r.topologyNodeId ? (
          <KindName kind={kinds.get(r.topologyNodeId) ?? 'module'}>{r.topologyNodeName}</KindName>
        ) : (
          msg.common.empty
        ),
    },
    {
      key: 'region',
      title: msg.assets.places.region,
      width: 112,
      showFrom: 1100,
      render: (_, r) => or(r.regionName),
    },
    {
      key: 'zone',
      title: msg.assets.places.zone,
      width: 112,
      showFrom: 1480,
      render: (_, r) => or(r.securityZoneName),
    },
    {
      key: 'os',
      title: C.os,
      width: 160,
      maxWidth: 220,
      showFrom: 1260,
      render: (_, r) => or(r.osInfo),
    },
    {
      key: 'spec',
      title: C.spec,
      width: 124,
      showFrom: 985,
      render: (_, r) => or(H.spec(r.cpu ?? 0, formatMemoryBytes(r.memoryBytes))),
    },
    {
      key: 'user',
      title: C.user,
      width: 104,
      showFrom: 1480,
      render: (_, r) => or(r.activeUse?.userName),
    },
    {
      key: 'lc',
      title: C.lifecycle,
      width: 92,
      render: (_, r) => <Status domain="hostLifecycle" value={r.lifecycleStatus} />,
    },
    {
      key: 'access',
      phone: 'corner',
      title: C.access,
      width: 128,
      render: (_, r) => <AgentState host={r} />,
    },
  ]
  if (actions)
    columns.push({
      key: 'ops',
      title: C.actions,
      width: 156,
      render: (_, r) => <RowActions actions={actions(r)} />,
    })
  return columns
}
