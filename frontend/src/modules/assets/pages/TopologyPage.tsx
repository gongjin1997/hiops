// 业务拓扑（页面设计「业务拓扑」，主从模式）：左栏的树选中一个节点，右栏看它的下级节点或主机。
import { type Key, useState } from 'react'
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
import { useNavigate, useSearchParams } from '@/lib/router'
import { matchesHost, splitHostList } from '@/domain/HostPicker/hosts'
import type { Host } from '../api'
import { ALL, type AssetNode, levelName, UNASSIGNED } from '../assetTree'
import { hostColumns } from '../hosts/columns'
import { useHostActions } from '../hosts/useHostActions'
import { AssetSidebar, type TreeState, useAssetTree } from '../sections/AssetSidebar'
import { type NodeActions, useNodeActions } from '../topology/useNodeActions'

const T = msg.assets.topology
const B = T.business

/**
 * 业务拓扑不分页签（D55）：侧栏的切换在业务树和资源分组之间换树（?tree=resource），
 * 区域规则是从右侧标题进入的子页 topology/rules。
 */
export function TopologyPage() {
  const env = useRequiredEnvId()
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
              <NodeHosts key={key} state={state} />
            )}
          </>
        )}
      </SplitPanel>
      {nodes.dialog}
    </>
  )
}

const L = msg.config.masterData.levels
const businessLevels = [
  ['business', B.levels.business],
  ['set', B.levels.cluster],
  ['module', B.levels.module],
] as const
const resourceLevels = [
  ['enterprise', L.enterprise],
  ['region', L.region],
  ['zone', L.security_domain],
] as const

/** 没选节点时：每一层有多少个，还有多少台主机没归进来。 */
function Totals({ state }: { state: TreeState }) {
  const { kind, tree, hosts, select, denied, query } = state
  if (denied || query.isError || !hosts.isSuccess || !query.isSuccess) return null
  const levels = kind === 'business' ? businessLevels : resourceLevels
  const loose = tree.byKey.get(UNASSIGNED)?.count ?? 0
  return (
    <StatRow>
      {levels.map(([kind, label]) => (
        <StatTile
          key={kind}
          kind={kind}
          label={label}
          value={tree.nodes.filter((n) => n.kind === kind).length}
          unit={B.unit}
        />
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

const descriptionOf = ({ business, resource }: AssetNode) => (business ?? resource)?.description

function Facts({ state, node }: { state: TreeState; node: AssetNode }) {
  if (node.key === UNASSIGNED) return null
  const { parent } = node
  return (
    <DescriptionList
      columns={3}
      items={[
        { label: B.facts.level, value: levelName(node) },
        {
          label: B.facts.parent,
          value: parent ? (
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
        node.resource && {
          label: T.resource.code,
          value: <Mono>{node.resource.code || msg.common.empty}</Mono>,
        },
        { label: B.description, value: descriptionOf(node) },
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
      render: (_, r) => descriptionOf(r) || msg.common.empty,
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

function NodeHosts({ state }: { state: TreeState }) {
  const { env, hosts, topology, filtered } = state
  const list = useListState()
  const [selected, setSelected] = useState<Key[]>([])
  const terms = splitHostList(list.q)
  const rows = filtered.filter((h) => matchesHost(h, terms))
  const picked = rows.filter((h) => selected.includes(h.id))
  const actions = useHostActions(env, () => setSelected([]))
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
        columns={hostColumns({ env, topology: topology.data })}
        selection={
          actions.canWrite
            ? {
                selected: picked.map((h) => h.id),
                onChange: setSelected,
                unit: msg.assets.hosts.unit,
                actions: actions.batch(picked),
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
      {actions.dialog}
    </>
  )
}
