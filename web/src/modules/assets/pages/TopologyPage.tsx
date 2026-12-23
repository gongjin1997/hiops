// 业务拓扑（docs/design/页面设计.md 7.10，P2）：业务树、资源分组、区域规则与重新归类预览。
import { useState } from 'react'
import { Navigate, useLocation, useNavigate, useParams } from '@/lib/router'
import { Plus, RefreshCw } from 'lucide-react'
import { msg } from '@/i18n'
import { useMedia } from '@/lib/compat/useMedia'
import { ChannelTags } from '@/domain/HostPicker/HostPicker'
import { AssetSidebar, useAssetTree } from '../sections/AssetSidebar'
import { ALL, levelName, UNASSIGNED } from '../assetTree'
import M from '../treeMessages.json'
import { useNavigation } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { usePageCrumbs } from '@/lib/page/meta'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import {
  assetKeys,
  deleteRegionRule,
  masterLevel,
  useMasterData,
  useRegionRules,
  useTopology,
  type Host,
  type RegionRule,
} from '../api'
import { ReclassifyModal } from '../sections/ReclassifyModal'
import { RuleDrawer } from '../region/RuleDrawer'
import { canManage, ruleDefaults, validRule } from '../region/rules'
import L from '../region/messages.json'
import {
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  DescriptionList,
  EmptyState,
  Mono,
  NameLink,
  NotFound,
  Notice,
  Panel,
  PaneSection,
  RefreshButton,
  RowActions,
  SectionTitle,
  SplitPanel,
  StatusDot,
  Time,
  TIME_WIDTH,
  UpdatedAt,
  useConfirm,
} from '@/kit'

const T = msg.assets.topology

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

function TreeView({ env }: { env: string }) {
  usePageCrumbs([])
  const state = useAssetTree(env)
  const navigate = useNavigate()
  const { hosts, tree, selected, filtered, query, key, kind } = state
  const B = T.business
  const R = T.resource
  const regular = selected && key !== ALL && key !== UNASSIGNED
  const parent = selected?.parent && tree.byKey.get(selected.parent)
  const resource = selected?.resource
  const empty = !tree.nodes.length && !query.isLoading && !query.isError
  return (
    <SplitPanel side={<AssetSidebar state={state} />} phoneSideLabel={msg.assets.hosts.treeLabel}>
      <PaneSection>
        <SectionTitle
          extra={
            <>
              <Button
                variant="outline"
                onClick={() => navigate(envHref(env, 'assets/topology/rules'))}
              >
                {T.tabs.rules}
              </Button>
              {!state.denied && (
                <RefreshButton
                  refreshing={query.isFetching || hosts.isFetching}
                  onRefresh={() => {
                    void query.refetch()
                    void hosts.refetch()
                  }}
                />
              )}
            </>
          }
        >
          {selected?.label || T.tabs[kind]}
        </SectionTitle>
        {regular && (
          <DescriptionList
            columns={3}
            items={[
              { label: B.facts.level, value: levelName(selected) },
              {
                label: B.facts.parent,
                value: selected.unresolved ? M.unresolved : parent ? parent.label : B.root,
              },
              { label: B.facts.hosts, value: B.hostCount(filtered.length) },
              { label: B.facts.children, value: String(selected.children.length) },
              ...(resource
                ? [{ label: R.code, value: <Mono>{resource.code || msg.common.empty}</Mono> }]
                : []),
              { label: B.description, value: selected.description },
            ]}
          />
        )}
      </PaneSection>
      {state.denied || state.missing || (query.isError && key !== ALL) ? null : empty &&
        !filtered.length &&
        !hosts.isLoading &&
        !hosts.isError ? (
        <EmptyState title={T[kind].empty} description={T[kind].emptyDesc} />
      ) : (
        <DataTable<Host>
          variant="bare"
          rowKey={(r) => r.id}
          columns={[
            {
              key: 'name',
              title: msg.assets.hosts.cols.name,
              ellipsis: true,
              render: (_, r) => (
                <NameLink to={envHref(env, `assets/hosts/${enc(r.id)}`)}>{r.hostName}</NameLink>
              ),
            },
            {
              key: 'ip',
              title: msg.assets.hosts.cols.ip,
              width: 148,
              render: (_, r) => <Mono>{r.address}</Mono>,
            },
            {
              key: 'ch',
              title: msg.assets.hosts.cols.channel,
              width: 160,
              render: (_, r) => <ChannelTags host={r} />,
            },
          ]}
          data={filtered}
          query={hosts}
          empty={{ title: B.noHosts }}
        />
      )}
    </SplitPanel>
  )
}

/** 区域规则子页：面包屑是“业务拓扑 / 区域规则”，规则表撑满一张卡片。 */
function RegionRulesPage({ env }: { env: string }) {
  usePageCrumbs([{ label: T.tabs.rules }])
  const nav = useNavigation(env)
  const canWrite = !nav.error && canManage(env, nav.data)
  return (
    <Panel padding="none">
      <ConfirmProvider key={JSON.stringify([env, canWrite])}>
        <RuleList env={env} canWrite={canWrite} />
      </ConfirmProvider>
    </Panel>
  )
}

function RuleList({ env, canWrite }: { env: string; canWrite: boolean }) {
  const R = T.rules
  const confirm = useConfirm()
  const rules = useRegionRules(env)
  const compact = useMedia('(max-width: 575px)') && canWrite
  const refresh = () => void rules.refetch()
  const master = useMasterData(env)
  const topo = useTopology(env)

  const rows = (rules.data ?? []).filter((row) => validRule(row, env))
  const [editing, setEditing] = useState<RegionRule | 'new' | null>(null)
  const [reclassifyOpen, setReclassifyOpen] = useState(false)

  const del = useAction((id: string) => deleteRegionRule(env, id), {
    invalidate: [assetKeys.regionRules(env)],
    success: R.removed,
  })

  const cols: Column<RegionRule>[] = [
    {
      key: 'name',
      title: R.cols.name,
      render: (_, r) => <span className="font-semibold">{r.name}</span>,
    },
    {
      key: 'prio',
      title: R.cols.priority,
      width: 80,
      align: 'right',
      render: (_, r) => ruleDefaults(r)?.priority,
    },
    {
      key: 'match',
      title: R.cols.match,
      render: (_, r) => {
        const parts: string[] = []
        if (r.cidrs?.length) parts.push(R.matchCidr(r.cidrs.join(', ')))
        if (r.hostnamePatterns?.length) parts.push(R.matchName(r.hostnamePatterns.join(', ')))
        const count = Object.keys(r.labels ?? {}).length
        if (count) parts.push(L.labelCount.replace('{n}', String(count)))
        return parts.join(msg.common.listSep) || R.none
      },
    },
    {
      key: 'target',
      title: R.cols.target,
      ellipsis: true,
      // 区域、安全域、拓扑节点写成一行文字，长了省略、悬停看全，不用一排标签把列撑出去
      render: (_, r) => {
        const text = [r.targetRegion, r.targetSecurityZone, r.targetTopologyNode]
          .filter(Boolean)
          .join(' / ')
        return <span title={text}>{text || msg.common.empty}</span>
      },
    },
    {
      key: 'en',
      title: R.cols.enabled,
      width: 84,
      render: (_, r) => (
        <StatusDot tone={r.enabled !== false ? 'success' : 'neutral'}>
          {r.enabled !== false ? msg.admin.common.enabled : msg.admin.common.disabled}
        </StatusDot>
      ),
    },
    {
      key: 'upd',
      title: R.cols.updated,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
    {
      key: 'ops',
      title: R.cols.actions,
      width: compact ? 112 : 132,
      render: (_, r) =>
        canWrite ? (
          <RowActions
            actions={[
              { key: 'edit', label: R.edit, onClick: () => setEditing(r) },
              {
                key: 'del',
                label: R.remove,
                danger: true,
                onClick: () =>
                  void confirm({
                    title: R.removeTitle(r.name),
                    content: R.removeBody,
                    okText: R.remove,
                    danger: true,
                    onOk: () => del.mutateAsync(r.id),
                  }),
              },
            ]}
          />
        ) : null,
    },
  ]

  const options = (level: 'region' | 'zone') =>
    (master.data ?? [])
      .filter((m) => masterLevel(m.sourceType) === level)
      .map((m) => ({
        value: m.sourceId || m.sourceName || m.code || m.id,
        label: m.sourceName || m.code || m.sourceId || m.id,
      }))
  const nodes = (topo.data ?? []).map((n) => ({ value: n.name, label: n.name }))

  return (
    <>
      <DataTable<RegionRule>
        id="assets.topologyRules"
        toolbar={{
          updatedAt: compact ? undefined : rules.dataUpdatedAt,
          onRefresh: compact ? undefined : refresh,
          refreshing: rules.isFetching,
          actions: canWrite && (
            <>
              <Button variant="outline" onClick={() => setReclassifyOpen(true)}>
                <RefreshCw aria-hidden />
                {R.reclassify}
              </Button>
              <Button onClick={() => setEditing('new')}>
                <Plus aria-hidden />
                {R.add}
              </Button>
            </>
          ),
          children: compact && (
            <>
              <UpdatedAt at={rules.dataUpdatedAt} />
              <RefreshButton onRefresh={refresh} refreshing={rules.isFetching} />
            </>
          ),
        }}
        notice={
          rules.data &&
          rows.length !== rules.data.length && <Notice type="error">{L.invalidRow}</Notice>
        }
        variant="bare"
        rowKey={(r) => r.id}
        columns={cols}
        data={rows}
        query={rules}
        empty={{ title: R.empty, description: R.emptyDesc }}
      />
      {canWrite && editing && (
        <RuleDrawer
          env={env}
          editing={editing === 'new' ? null : editing}
          regions={options('region')}
          zones={options('zone')}
          nodes={nodes}
          onClose={() => setEditing(null)}
        />
      )}
      <ReclassifyModal env={env} open={reclassifyOpen} onClose={() => setReclassifyOpen(false)} />
    </>
  )
}
