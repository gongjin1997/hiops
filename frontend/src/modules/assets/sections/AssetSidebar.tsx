// 左栏的树：业务拓扑或资源分组。主机资产和业务拓扑两页共用，选中的节点写在地址里。
import { useMemo } from 'react'
import { msg } from '@/i18n'
import { Button, Notice, Segmented, SideTree } from '@/kit'
import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { useMasterData } from '@/lib/query/config'
import { useNavigate, useSearchParams } from '@/lib/router'
import { useHosts, useTopology } from '../api'
import { ALL, assetTree, type TreeKind } from '../assetTree'
import type { NodeActions } from '../topology/useNodeActions'

const T = msg.assets.topology
const B = T.business
const H = msg.assets.hosts

export function useAssetTree(env: string) {
  const [params, setParams] = useSearchParams()
  const kind: TreeKind = params.get('tree') === 'resource' ? 'resource' : 'business'
  const treeEnv = params.get('treeEnv')
  const key = treeEnv && treeEnv !== env ? ALL : params.get('node') || ALL
  const denied = !usePermissions(env).has('config.item:read') && kind === 'resource'
  const hosts = useHosts(env)
  const topology = useTopology(env)
  const master = useMasterData(env, kind === 'resource' && !denied)
  const query = kind === 'business' ? topology : master
  const tree = useMemo(
    () => assetTree(kind, topology.data ?? [], master.data ?? [], hosts.data ?? []),
    [kind, topology.data, master.data, hosts.data],
  )
  const selected = tree.byKey.get(key)
  const filtered = useMemo(
    () =>
      key === ALL
        ? (hosts.data ?? [])
        : (hosts.data ?? []).filter((h) => selected?.hostIds.has(h.id)),
    [key, selected, hosts.data],
  )
  const select = (id: string, next = kind) => {
    const to = new URLSearchParams(params)
    if (id === ALL) {
      to.delete('node')
      to.delete('treeEnv')
    } else {
      to.set('node', id)
      to.set('treeEnv', env)
    }
    if (next === 'resource') to.set('tree', next)
    else to.delete('tree')
    to.delete('page')
    setParams(to, { replace: true })
  }
  return {
    env,
    kind,
    key,
    selected,
    /** 选中的节点已经不在了，或者地址写错了 */
    missing: !denied && query.isSuccess && !selected,
    filtered,
    query,
    hosts,
    topology,
    tree,
    denied,
    select,
  }
}

export type TreeState = ReturnType<typeof useAssetTree>

export function AssetSidebar({ state, nodes }: { state: TreeState; nodes: NodeActions }) {
  const { env, kind, query, hosts, select, denied, tree } = state
  const business = kind === 'business'
  const navigate = useNavigate()
  const canMaintain = usePermissions(env).has('config.masterdata:write')
  return (
    <SideTree
      hidden={denied || query.isError}
      countText={B.hostCount}
      label={H.treeLabel}
      root={tree.root}
      selected={state.key}
      onSelect={(id) => select(id)}
      busy={query.isFetching || hosts.isFetching}
      head={
        <Segmented
          block
          value={kind}
          onChange={(v) => select(ALL, v as TreeKind)}
          options={[
            { value: 'business', label: H.treeBusiness },
            { value: 'resource', label: H.treeResource },
          ]}
        />
      }
      placeholder={business ? B.search : T.resource.search}
      noMatch={business ? B.noMatch : T.resource.noMatch}
      notice={
        denied ? (
          <Notice type="warning">{T.resource.denied}</Notice>
        ) : query.isSuccess && hosts.isSuccess && tree.unresolved ? (
          <Notice type="warning">{T.unresolved}</Notice>
        ) : (
          query.isError && (
            <Notice
              type="error"
              action={
                <Button variant="link" onClick={() => void query.refetch()}>
                  {msg.common.retry}
                </Button>
              }
            >
              {T.loadFailed}
            </Notice>
          )
        )
      }
      create={nodes.canWrite ? { label: B.add, onClick: () => nodes.add() } : undefined}
      menu={(id) => {
        const item = tree.byKey.get(id)
        if (!item?.resource) return nodes.of(item?.business)
        return [
          canMaintain && {
            key: 'maintain',
            label: T.resource.maintain,
            onClick: () =>
              navigate(envHref(env, 'config/master-data?q=' + encodeURIComponent(item.label))),
          },
        ]
      }}
    />
  )
}
