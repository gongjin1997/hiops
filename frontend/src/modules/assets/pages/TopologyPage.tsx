// 业务拓扑（页面设计「业务拓扑」，主从模式）：左栏的树选中一个节点，右栏看它的下级节点或主机。
import { type Key, useMemo, useState } from 'react'
import { ChevronDown, Plus } from 'lucide-react'
import { msg } from '@/i18n'
import {
  ActionMenu,
  Button,
  type Column,
  DataTable,
  DescriptionList,
  EmptyState,
  KindIcon,
  Mono,
  NameLink,
  NotFound,
  PaneSection,
  RowActions,
  SectionTitle,
  SplitPanel,
  StatRow,
  StatTile,
  SubTabs,
} from '@/kit'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useListState } from '@/lib/list'
import { usePageCrumbs } from '@/lib/page/meta'
import { Navigate, useLocation, useNavigate, useParams, useSearchParams } from '@/lib/router'
import type { Host } from '../api'
import { ALL, type AssetNode, levelName, UNASSIGNED } from '../assetTree'
import { AssignModal } from '../hosts/AssignModal'
import { hostColumns } from '../hosts/columns'
import { levelKind } from '../places'
import { AssetSidebar, type TreeState, useAssetTree } from '../sections/AssetSidebar'
import { type NodeActions, useNodeActions } from '../topology/useNodeActions'
import M from '../treeMessages.json'
import { RegionRulesPage } from './RegionRulesPage'

const T = msg.assets.topology
const B = T.business

/**
 * 业务拓扑不分页签（D55）：侧栏的切换在业务树和资源分组之间换树（?tree=resource），
 * 区域规则是从右侧标题进入的子页 topology/rules。旧的 topology/business、topology/resource 转到对应的树。
 */
export function TopologyPage() {
  const env = useRequiredEnvId()
  const { tab } = useParams()
  const { search } = useLocation()
  if (tab === 'business' || tab === 'resource') {
    const params = new URLSearchParams(search)
    if (tab === 'resource') {
      params.set('tree', 'resource')
      params.set('treeEnv', env)
    } else params.delete('tree')
    const query = params.toString()
    return <Navigate to={envHref(env, 'assets/topology') + (query ? `?${query}` : '')} replace />
  }
  if (tab === 'rules') return <RegionRulesPage env={env} />
  if (tab) return <NotFound />
  return <TreeView key={env} env={env} />
}

type Shown = 'children' | 'hosts'

function TreeView({ env }: { env: string }) {
  usePageCrumbs([])
  const state = useAssetTree(env)
  const nodes = useNodeActions(state)
  const navigate = useNavigate()
  const [params, setParams] = useSearchParams()
  const { hosts, tree, selected, query, key, kind } = state

  const children = (selected?.children ?? []).filter((c) => c.key !== UNASSIGNED)
  const asked = params.get('show') as Shown | null
  const show: Shown = children.length ? (asked ?? 'children') : 'hosts'
  const setShow = (next: Shown) => {
    const to = new URLSearchParams(params)
    to.set('show', next)
    to.delete('page')
    to.delete('q')
    setParams(to, { replace: true })
  }
  const actions = nodes.of(selected?.business)
  const empty = !tree.nodes.length && query.isSuccess && !hosts.data?.length

  return (
    <>
      <SplitPanel
        side={<AssetSidebar key={kind} state={state} nodes={nodes} />}
        phoneSideLabel={msg.assets.hosts.treeLabel}
      >
        <PaneSection>
          <SectionTitle
            level={4}
            extra={
              <>
                <Button
                  variant="outline"
                  onClick={() => navigate(envHref(env, 'assets/topology/rules'))}
                >
                  {T.tabs.rules}
                </Button>
                {actions.length > 0 && (
                  <ActionMenu items={actions}>
                    <Button variant="outline">
                      {B.manage}
                      <ChevronDown aria-hidden />
                    </Button>
                  </ActionMenu>
                )}
                {selected?.business && actions.length > 0 ? (
                  <Button onClick={() => nodes.addHosts(selected.business!)}>
                    <Plus aria-hidden />
                    {B.addHosts}
                  </Button>
                ) : (
                  nodes.canWrite &&
                  key === ALL && (
                    <Button onClick={() => nodes.add()}>
                      <Plus aria-hidden />
                      {B.add}
                    </Button>
                  )
                )}
              </>
            }
          >
            <span className="inline-flex items-center gap-2">
              {selected?.kind && <KindIcon kind={selected.kind} tile="sm" />}
              {key === ALL ? T.tabs[kind] : selected?.label}
            </span>
          </SectionTitle>
          {key === ALL ? (
            <Totals state={state} />
          ) : (
            selected && <Facts state={state} node={selected} />
          )}
        </PaneSection>
        {state.denied || state.missing || (query.isError && key !== ALL) ? null : empty ? (
          <EmptyState title={T[kind].empty} description={T[kind].emptyDesc} />
        ) : (
          <>
            {children.length > 0 && (
              <SubTabs
                aria-label={B.show}
                active={show}
                onChange={(v) => setShow(v as Shown)}
                items={[
                  { key: 'children', label: B.facts.children, count: children.length },
                  { key: 'hosts', label: B.facts.host, count: selected?.count ?? 0 },
                ]}
              />
            )}
            {show === 'children' ? (
              <Children key={key} state={state} rows={children} nodes={nodes} />
            ) : (
              <NodeHosts key={key} state={state} canWrite={nodes.canWrite} />
            )}
          </>
        )}
      </SplitPanel>
      {nodes.dialog}
    </>
  )
}

/** 没选节点时：每一层有多少个，还有多少台主机没归进来。 */
function Totals({ state }: { state: TreeState }) {
  const { kind, tree, hosts, select, denied, query } = state
  if (denied || query.isError || !hosts.isSuccess || !query.isSuccess) return null
  const counts = new Map<string, { node: AssetNode; count: number }>()
  for (const node of tree.nodes) {
    const name = levelName(node)
    const entry = counts.get(name) ?? { node, count: 0 }
    entry.count++
    counts.set(name, entry)
  }
  const loose = tree.byKey.get(UNASSIGNED)?.count ?? 0
  return (
    <StatRow>
      {[...counts].slice(0, 3).map(([name, { node, count }]) => (
        <StatTile key={name} kind={node.kind} label={name} value={count} unit={B.unit} />
      ))}
      <StatTile kind="host" label={B.facts.host} value={tree.root.count ?? 0} unit={B.hostUnit} />
      <StatTile
        label={msg.assets.hosts.unassigned}
        value={loose}
        unit={B.hostUnit}
        tone={loose && kind === 'business' ? 'warning' : undefined}
        onClick={loose ? () => select(UNASSIGNED) : undefined}
      />
    </StatRow>
  )
}

function Facts({ state, node }: { state: TreeState; node: AssetNode }) {
  if (node.key === UNASSIGNED) return null
  const parent = node.parent && state.tree.byKey.get(node.parent)
  return (
    <DescriptionList
      columns={3}
      items={[
        { label: B.facts.level, value: levelName(node) },
        {
          label: B.facts.parent,
          value: node.unresolved ? (
            M.unresolved
          ) : parent ? (
            <NameLink
              icon={parent.kind && <KindIcon kind={parent.kind} />}
              onClick={() => state.select(parent.key)}
            >
              {parent.label}
            </NameLink>
          ) : (
            B.root
          ),
        },
        ...(node.resource
          ? [
              {
                label: T.resource.code,
                value: <Mono>{node.resource.code || msg.common.empty}</Mono>,
              },
            ]
          : []),
        { label: B.description, value: node.description },
      ]}
    />
  )
}

function Children({
  state,
  rows,
  nodes,
}: {
  state: TreeState
  rows: AssetNode[]
  nodes: NodeActions
}) {
  const list = useListState()
  const k = list.q.trim().toLowerCase()
  const found = rows.filter(
    (r) => !k || r.label.toLowerCase().includes(k) || r.keywords?.toLowerCase().includes(k),
  )
  const columns: Column<AssetNode>[] = [
    {
      key: 'name',
      title: B.name,
      ellipsis: true,
      render: (_, r) => (
        <NameLink icon={r.kind && <KindIcon kind={r.kind} />} onClick={() => state.select(r.key)}>
          {r.label}
        </NameLink>
      ),
    },
    { key: 'level', title: B.level, width: 96, render: (_, r) => levelName(r) },
    {
      key: 'children',
      title: B.facts.children,
      width: 96,
      align: 'right',
      render: (_, r) => r.children.length,
    },
    {
      key: 'hosts',
      title: B.facts.host,
      width: 88,
      align: 'right',
      render: (_, r) => r.count ?? 0,
    },
    {
      key: 'description',
      title: B.description,
      ellipsis: true,
      showFrom: 900,
      render: (_, r) => r.description || msg.common.empty,
    },
  ]
  if (nodes.canWrite)
    columns.push({
      key: 'ops',
      title: msg.assets.hosts.cols.actions,
      width: 156,
      render: (_, r) => <RowActions actions={nodes.of(r.business)} />,
    })
  return (
    <DataTable<AssetNode>
      id="assets.topologyChildren"
      variant="bare"
      toolbar={{
        search: { value: list.q, onChange: list.setQ, placeholder: B.searchChildren },
        filtered: list.filtered,
        onReset: list.reset,
        updatedAt: state.query.dataUpdatedAt,
        onRefresh: () => {
          void state.query.refetch()
          void state.hosts.refetch()
        },
        refreshing: state.query.isFetching || state.hosts.isFetching,
      }}
      rowKey={(r) => r.key}
      columns={columns}
      data={found.slice((list.page - 1) * list.pageSize, list.page * list.pageSize)}
      total={found.length}
      page={list.page}
      pageSize={list.pageSize}
      onPageChange={list.setPage}
      query={state.query}
      empty={{ title: B.noMatch }}
    />
  )
}

function NodeHosts({ state, canWrite }: { state: TreeState; canWrite: boolean }) {
  const { env, hosts, topology, filtered } = state
  const list = useListState()
  const [selected, setSelected] = useState<Key[]>([])
  const [assigning, setAssigning] = useState<Host[]>()
  const k = list.q.trim().toLowerCase()
  const rows = filtered.filter(
    (h) => !k || h.hostName.toLowerCase().includes(k) || h.address.includes(k),
  )
  const picked = rows.filter((h) => selected.includes(h.id) && h.lifecycleStatus !== 'retired')
  const kinds = useMemo(
    () => new Map((topology.data ?? []).map((n) => [n.id, levelKind(n.level)])),
    [topology.data],
  )
  const columns = hostColumns({
    env,
    canWrite: false,
    kindOfNode: (id) => kinds.get(id) ?? 'other',
    start: () => undefined,
  })
  return (
    <>
      <DataTable<Host>
        id="assets.topologyHosts"
        variant="bare"
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: msg.assets.hosts.search },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: hosts.dataUpdatedAt || undefined,
          onRefresh: () => void hosts.refetch(),
          refreshing: hosts.isFetching,
        }}
        rowKey={(r) => r.id}
        columns={columns}
        selection={
          canWrite
            ? {
                selected,
                onChange: setSelected,
                unit: msg.assets.hosts.unit,
                actions: [
                  {
                    key: 'assign',
                    label: msg.assets.hosts.assign.action,
                    disabled: !picked.length,
                    onClick: () => setAssigning(picked),
                  },
                ],
              }
            : undefined
        }
        data={rows.slice((list.page - 1) * list.pageSize, list.page * list.pageSize)}
        total={rows.length}
        page={list.page}
        pageSize={list.pageSize}
        onPageChange={list.setPage}
        query={hosts}
        empty={{ title: B.noHosts }}
        noMatch={list.filtered && { title: msg.assets.hosts.noMatch, onClear: list.reset }}
      />
      {assigning && (
        <AssignModal
          env={env}
          hosts={assigning}
          master={state.canRead ? state.master.data : undefined}
          topology={topology.data}
          onClose={() => setAssigning(undefined)}
          onDone={() => setSelected([])}
        />
      )}
    </>
  )
}
