import { useEffect, useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from '@/lib/router'
import { useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { useMe, useNavigation, usePermissions } from '@/lib/auth'
import { envHref, useEnvironments } from '@/lib/env'
import {
  assetKeys,
  deleteTopologyNode,
  useHosts,
  useMasterData,
  useTopology,
  type TopologyNode,
} from '../api'
import {
  allowsChild,
  allowsRename,
  canCreate,
  nestedIds,
  targetFor,
  type Target,
} from '../topology/create'
import { NewNode } from '../topology/NewNode'
import L from '../topology/messages.json'
import { RenameNode } from '../topology/RenameNode'
import R from '../topology/rename.json'
import { ALL, assetTree, type TreeKind } from '../assetTree'
import M from '../treeMessages.json'
import { useAction } from '@/lib/query/action'
import { Button, ConfirmProvider, Notice, Segmented, SideTree, toast, useConfirm } from '@/kit'

const T = msg.assets.topology
const B = T.business
const H = msg.assets.hosts

// 环境切换会保留查询串，节点选择只对所在环境有效。
export function useAssetTree(env: string, tab?: TreeKind) {
  const [sp, setSp] = useSearchParams()
  const stale = sp.has('treeEnv') && sp.get('treeEnv') !== env
  const kind: TreeKind = tab ?? (!stale && sp.get('tree') === 'resource' ? 'resource' : 'business')
  const key = stale ? ALL : sp.get('node') || ALL
  const perms = usePermissions(env)
  const canRead = !perms.error && perms.has('config.item:read')
  const denied = kind === 'resource' && !canRead
  const hosts = useHosts(env)
  const topology = useTopology(env, !tab || tab === 'business')
  const master = useMasterData(env, canRead && (!tab || tab === 'resource'))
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
  const selected = tree.byKey.get(key)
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
    if (!tab && next === 'resource') params.set('tree', next)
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
    tab,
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

type TreeState = ReturnType<typeof useAssetTree>

export function AssetSidebar({ state }: { state: TreeState }) {
  const { env, tab, kind, query, hosts, key, select, denied, missing, tree } = state
  const business = kind === 'business'
  const perms = usePermissions(env)
  const navigate = useNavigate()
  const nav = useNavigation(env)
  const me = useMe()
  const environments = useEnvironments()
  const target =
    business && !nav.error && !me.error && !environments.error
      ? targetFor(env, me.data, nav.data, environments.data)
      : undefined
  const canWrite =
    business &&
    !nav.error &&
    !me.error &&
    !environments.error &&
    canCreate(env, nav.data) &&
    query.isSuccess
  const canMaintain = !business && !denied && !query.isError && perms.has('config.masterdata:write')
  const [draft, setDraft] = useState<{
    target: Target
    parent?: TopologyNode
    rename?: TopologyNode
  }>()
  const nested = useMemo(() => nestedIds(state.topology.data ?? []), [state.topology.data])
  const [revision, resetSearch] = useState(0)
  const confirm = useConfirm()
  const client = useQueryClient()
  // 删除不在页面上推断能不能删：服务端在锁内核对子节点和引用，拒绝时原因留在确认框里。
  const remove = useAction((record: TopologyNode) => deleteTopologyNode(env, record.id), {
    success: L.removed,
    errorToast: false,
    onSuccess: (_, record) => {
      if (key === 'biz:' + encodeURIComponent(record.id)) select(ALL)
      void client.invalidateQueries({ queryKey: assetKeys.topology(env) })
    },
  })
  useEffect(() => {
    if (draft && draft.target.key !== target?.key) setDraft(undefined)
  }, [draft, target?.key])
  function add(parent?: TopologyNode) {
    if (!canWrite || draft) return
    if (!target) {
      void toast.warning(L.unavailable)
      return
    }
    setDraft({ target, parent })
  }
  const label = business ? T.tabs.business : T.tabs.resource
  return (
    <>
      <SideTree
        key={revision}
        hidden={denied || query.isError}
        countText={B.hostCount}
        label={tab ? label : H.treeLabel}
        root={tree.root}
        selected={key}
        onSelect={(id) => select(id)}
        busy={query.isFetching || hosts.isFetching}
        head={
          !tab && (
            <Segmented
              block
              value={kind}
              onChange={(v) => select(ALL, v as TreeKind)}
              options={[
                { value: 'business', label: H.treeBusiness },
                { value: 'resource', label: H.treeResource },
              ]}
            />
          )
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
              {missing && <Notice type="warning">{M.missing}</Notice>}
              {tree.unresolved && <Notice type="warning">{M.disconnected}</Notice>}
              {tree.ambiguous && <Notice type="warning">{M.ambiguous}</Notice>}
            </>
          )
        }
        create={canWrite ? { label: B.add, onClick: () => add() } : undefined}
        menu={(id) => {
          const item = tree.byKey.get(id)
          if (canMaintain && item?.resource && item.resource.appId !== 'cmdb_system')
            return [
              {
                key: 'maintain',
                label: M.maintain,
                onClick: () =>
                  navigate(envHref(env, 'config/master-data?q=' + encodeURIComponent(item.label))),
              },
            ]
          const record = item?.business
          if (!canWrite || !record) return []
          const actions: { key: string; label: string; danger?: boolean; onClick: () => void }[] =
            allowsChild(record, env, target?.appId)
              ? [{ key: 'child', label: B.addChild, onClick: () => add(record) }]
              : []
          // 列表不提供完整依赖证明，可见的子项和筛选结果都不能当成能删的依据，删不删由服务端定。
          if (target && allowsRename(record, target, nested))
            actions.push(
              {
                key: 'rename',
                label: R.rename,
                onClick: () => {
                  if (!draft) setDraft({ target, rename: record })
                },
              },
              {
                key: 'remove',
                label: L.remove,
                danger: true,
                onClick: () => {
                  if (draft) return
                  void confirm({
                    title: L.removeTitle.replace('{name}', record.name),
                    content: L.removeBody,
                    okText: L.remove,
                    danger: true,
                    onOk: () => remove.mutateAsync(record),
                  })
                },
              },
            )
          return actions
        }}
      />
      {draft && draft.target.key === target?.key && (
        <ConfirmProvider key={draft.target.key}>
          {draft.rename ? (
            <RenameNode
              target={draft.target}
              node={draft.rename}
              onClose={() => setDraft(undefined)}
              onSaved={() => {
                setDraft(undefined)
                resetSearch((n) => n + 1)
              }}
            />
          ) : (
            <NewNode
              target={draft.target}
              parent={draft.parent}
              hosts={hosts.isSuccess ? hosts.data : undefined}
              onClose={() => setDraft(undefined)}
              onCreated={(id) => {
                setDraft(undefined)
                resetSearch((n) => n + 1)
                select(id)
              }}
            />
          )}
        </ConfirmProvider>
      )}
    </>
  )
}
