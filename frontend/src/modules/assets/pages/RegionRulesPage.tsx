// 区域规则（页面设计「业务拓扑」）：面包屑是“业务拓扑 / 区域规则”，按顺序匹配，命中第一条就停。
import { useMemo, useState } from 'react'
import { RefreshCw } from 'lucide-react'
import {
  DefinitionPage,
  type DefinitionScope,
  useDefinitionEditor,
  useDefinitionPlaces,
} from '../definitions/DefinitionPage'
import { msg } from '@/i18n'
import { Button, type Column, DataTable, KindName, StatusDot, Tag, Time, TIME_WIDTH } from '@/kit'
import { usePageCrumbs } from '@/lib/page/meta'
import { useAction } from '@/lib/query/action'
import {
  assetKeys,
  deleteRegionRule,
  type RegionRule,
  saveRegionRule,
  useRegionRules,
} from '../api'
import { labelLines } from '../hosts/labels'
import { RuleEditor } from '../region/RuleEditor'
import { regionPlaces, topologyPlaces, zonePlaces } from '../places'
import { ReclassifyModal } from '../sections/ReclassifyModal'

const T = msg.assets.topology
const R = T.rules
const SHOWN = 3

export function RegionRulesPage() {
  usePageCrumbs([{ label: T.tabs.rules }])
  return <DefinitionPage permission="cmdb.region:write" page={Rules} />
}

/** 条件很多时只写前几条，其余写个数。 */
function Conditions({ rule }: { rule: RegionRule }) {
  const all = [
    ...(rule.cidrs ?? []),
    ...(rule.hostnamePatterns ?? []),
    ...labelLines(rule.labels).split('\n').filter(Boolean),
  ]
  return (
    <span className="flex flex-wrap gap-1 whitespace-normal py-1" title={all.join('\n')}>
      {all.slice(0, SHOWN).map((text) => (
        <Tag key={text}>{text}</Tag>
      ))}
      {all.length > SHOWN && <Tag>{R.more(all.length - SHOWN)}</Tag>}
    </span>
  )
}

/** 归到哪里。只定了安全域时不重复写区域：安全域的名称里带着区域。 */
function Target({ rule, names }: { rule: RegionRule; names: Map<string, string> }) {
  const at = [
    ['region', rule.securityZoneId ? '' : rule.regionId],
    ['zone', rule.securityZoneId],
    ['module', rule.topologyNodeId],
  ] as const
  return (
    <span className="flex min-w-0 flex-wrap gap-x-3 gap-y-1 whitespace-normal py-1">
      {at.map(
        ([kind, id]) =>
          id && (
            <KindName key={kind} kind={kind}>
              {names.get(id)}
            </KindName>
          ),
      )}
    </span>
  )
}

function Rules(scope: DefinitionScope) {
  const { env, canWrite } = scope
  const rules = useRegionRules(env)
  const { master, topology } = useDefinitionPlaces(scope)
  const names = useMemo(
    () =>
      new Map(
        [...regionPlaces(master), ...zonePlaces(master), ...topologyPlaces(topology)].map((p) => [
          p.value,
          p.label,
        ]),
      ),
    [master, topology],
  )
  const [reclassifying, setReclassifying] = useState(false)
  const invalidate = [assetKeys.regionRules(env)]

  const toggle = useAction(
    ({ id, updatedAt: _, updatedBy: __, ...rule }: RegionRule) =>
      saveRegionRule(env, id, { ...rule, enabled: !rule.enabled }),
    { invalidate, success: (r) => (r.enabled ? R.enabledDone : R.disabledDone) },
  )

  const { actions, add, editor } = useDefinitionEditor<RegionRule>(scope, {
    labels: R,
    remove: deleteRegionRule,
    invalidate: assetKeys.regionRules(env),
    extra: (r) => ({
      key: 'toggle',
      label: r.enabled ? R.disable : R.enable,
      onClick: () => !toggle.isPending && toggle.mutate(r),
    }),
  })

  const columns: Column<RegionRule>[] = [
    {
      key: 'prio',
      title: R.cols.priority,
      width: 72,
      align: 'right',
      render: (_, r) => r.priority,
    },
    {
      key: 'name',
      title: R.cols.name,
      width: 180,
      ellipsis: true,
      render: (_, r) => (
        <span className="font-medium" title={r.description || r.name}>
          {r.name}
        </span>
      ),
    },
    { key: 'match', title: R.cols.match, render: (_, r) => <Conditions rule={r} /> },
    {
      key: 'target',
      title: R.cols.target,
      render: (_, r) => <Target rule={r} names={names} />,
    },
    {
      key: 'en',
      title: R.cols.enabled,
      width: 92,
      render: (_, r) => (
        <StatusDot tone={r.enabled ? 'success' : 'neutral'}>
          {r.enabled ? msg.admin.common.enabled : msg.admin.common.disabled}
        </StatusDot>
      ),
    },
    {
      key: 'upd',
      title: R.cols.updated,
      width: TIME_WIDTH,
      showFrom: 1180,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
  ]
  if (actions) columns.push(actions)

  return (
    <>
      <DataTable<RegionRule>
        id="assets.topologyRules"
        toolbar={{
          updatedAt: rules.dataUpdatedAt,
          onRefresh: () => void rules.refetch(),
          refreshing: rules.isFetching,
          actions: canWrite && (
            <>
              <Button variant="outline" onClick={() => setReclassifying(true)}>
                <RefreshCw aria-hidden />
                {R.reclassify}
              </Button>
              {add}
            </>
          ),
        }}
        rowKey={(r) => r.id}
        columns={columns}
        data={rules.data}
        query={rules}
        empty={{ title: R.empty, description: R.emptyDesc }}
      />
      {editor && <RuleEditor {...editor} />}
      {canWrite && reclassifying && (
        <ReclassifyModal env={env} onClose={() => setReclassifying(false)} />
      )}
    </>
  )
}
