// 左栏的树：业务拓扑或资源分组。主机资产和业务拓扑两页共用，选中的节点写在地址里。
import { useEffect, useMemo } from 'react'
import { msg } from '@/i18n'
import { Button, Notice, Segmented, SideTree } from '@/kit'
import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { useNavigate, useSearchParams } from '@/lib/router'
import { useHosts, useMasterData, useTopology } from '../api'
import { ALL, assetTree, type TreeKind } from '../assetTree'
import type { NodeActions } from '../topology/useNodeActions'
import M from '../treeMessages.json'

const T = msg.assets.topology
const B = T.business
const H = msg.assets.hosts

// 环境切换会保留查询串，节点选择只对所在环境有效。
export function useAssetTree(env: string) {
  const [sp, setSp] = useSearchParams()
  const stale = sp.has('treeEnv') && sp.get('treeEnv') !== env
  const kind: TreeKind = !stale && sp.get('tree') === 'resource' ? 'resource' : 'business'
  const ref = stale ? ALL : sp.get('node') || ALL
  const perms = usePermissions(env)
  const canRead = !perms.error && perms.has('config.item:read')
  const denied = kind === 'resource' && !canRead
  const hosts = useHosts(env)
  const topology = useTopology(env)
  const master = useMasterData(env, canRead)
  const query = kind === 'business' ? topology : master
  const tree = useMemo(
    () =>
      assetTree(
        kind,
        !topology.isError ? (topology.data ?? []) : [],
        canRead && !master.isError ? (master.data ?? []) : [],
        !hosts.isError ? (hosts.data ?? []) : [],
      ),
    [
      kind,
      topology.data,
      topology.isError,
      master.data,
      master.isError,
      hosts.data,
      hosts.isError,
      canRead,
    ],
  )
  // 地址里可以是树里的地址，也可以是节点编号（主机详情的链接）
  const selected = tree.byKey.get(ref) ?? tree.find(ref)
  const key = selected?.key ?? ref
  const missing = !denied && !query.isLoading && !query.isError && !selected
  const filtered = useMemo(() => {
    if (hosts.isError || denied || (key !== ALL && (query.isError || !query.data || !selected)))
      return []
    return key === ALL
      ? (hosts.data ?? [])
      : (hosts.data ?? []).filter((h) => selected?.hostIds.has(h.id))
  }, [denied, key, query.isError, query.data, selected, hosts.data, hosts.isError])

  const select = (id: string, next = kind) => {
    const params = new URLSearchParams(sp)
    if (id === ALL) params.delete('node')
    else params.set('node', id)
    if (next === 'resource') params.set('tree', next)
    else params.delete('tree')
    if (params.has('node') || params.has('tree')) params.set('treeEnv', env)
    else params.delete('treeEnv')
    params.delete('page')
    params.delete('before')
    setSp(params, { replace: true })
  }
  useEffect(() => {
    if (!stale && (sp.has('treeEnv') || (!sp.has('node') && !sp.has('tree')))) return
    const next = new URLSearchParams(sp)
    if (stale) {
      for (const key of ['tree', 'node', 'treeEnv', 'page', 'before', 'region']) next.delete(key)
    } else next.set('treeEnv', env)
    setSp(next, { replace: true })
  }, [env, stale, sp, setSp])

  return {
    env,
    kind,
    key,
    selected,
    filtered,
    query,
    hosts,
    topology,
    master,
    tree,
    denied,
    canRead,
    missing,
    select,
  }
}

export type TreeState = ReturnType<typeof useAssetTree>

export function AssetSidebar({ state, nodes }: { state: TreeState; nodes: NodeActions }) {
  const { env, kind, query, hosts, key, select, denied, tree } = state
  const business = kind === 'business'
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const canMaintain = !business && !denied && !query.isError && perms.has('config.masterdata:write')
  return (
    <SideTree
      hidden={denied || query.isError}
      countText={B.hostCount}
      label={H.treeLabel}
      root={tree.root}
      selected={key}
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
          <Notice type="warning">{M.noRead}</Notice>
        ) : query.isError ? (
          <Notice
            type="error"
            action={
              <Button variant="link" onClick={() => void query.refetch()}>
                {msg.common.retry}
              </Button>
            }
          >
            {M.retry}
          </Notice>
        ) : (
          <>
            {tree.unresolved && <Notice type="warning">{M.disconnected}</Notice>}
            {tree.ambiguous && <Notice type="warning">{M.ambiguous}</Notice>}
          </>
        )
      }
      create={nodes.canWrite ? { label: B.add, onClick: () => nodes.add() } : undefined}
      menu={(id) => {
        const item = tree.byKey.get(id)
        if (item?.resource)
          return canMaintain && item.resource.appId !== 'cmdb_system'
            ? [
                {
                  key: 'maintain',
                  label: M.maintain,
                  onClick: () =>
                    navigate(
                      envHref(env, 'config/master-data?q=' + encodeURIComponent(item.label)),
                    ),
                },
              ]
            : []
        return nodes.of(item?.business)
      }}
    />
  )
}
