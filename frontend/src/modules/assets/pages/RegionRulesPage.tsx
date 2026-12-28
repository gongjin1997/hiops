// 区域规则（页面设计「业务拓扑」）：面包屑是“业务拓扑 / 区域规则”，按顺序匹配，命中第一条就停。
import { useMemo, useState } from 'react'
import { Plus, RefreshCw } from 'lucide-react'
import { msg } from '@/i18n'
import {
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  RowActions,
  StatusDot,
  Tag,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'
import { usePermissions } from '@/lib/auth'
import { useRequiredEnvId } from '@/lib/env'
import { useMasterData } from '@/lib/query/config'
import { usePageCrumbs } from '@/lib/page/meta'
import { useAction } from '@/lib/query/action'
import {
  assetKeys,
  deleteRegionRule,
  type RegionRule,
  saveRegionRule,
  useRegionRules,
  useTopology,
} from '../api'
import { labelLines } from '../hosts/labels'
import { RuleEditor } from '../region/RuleEditor'
import { ruleTargets, TargetNames } from '../region/targets'
import { ReclassifyModal } from '../sections/ReclassifyModal'

const T = msg.assets.topology
const R = T.rules
const SHOWN = 3

export function RegionRulesPage() {
  const env = useRequiredEnvId()
  usePageCrumbs([{ label: T.tabs.rules }])
  const canWrite = usePermissions(env).has('cmdb.region:write')
  // 换环境或失去权限时重新开始，不留下已经打开的表单
  return (
    <ConfirmProvider key={JSON.stringify([env, canWrite])}>
      <Rules env={env} canWrite={canWrite} />
    </ConfirmProvider>
  )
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

function Rules({ env, canWrite }: { env: string; canWrite: boolean }) {
  const confirm = useConfirm()
  const rules = useRegionRules(env)
  const master = useMasterData(env)
  const topology = useTopology(env)
  const targets = useMemo(
    () => ruleTargets(master.data, topology.data),
    [master.data, topology.data],
  )
  const [editing, setEditing] = useState<RegionRule | 'new'>()
  const [reclassifying, setReclassifying] = useState(false)
  const invalidate = [assetKeys.regionRules(env)]
  const remove = useAction((id: string) => deleteRegionRule(env, id), {
    invalidate,
    success: R.removed,
    errorToast: false,
  })
  const toggle = useAction(
    (r: RegionRule) =>
      saveRegionRule(env, r.id, {
        name: r.name,
        priority: r.priority,
        enabled: r.enabled === false,
        cidrs: r.cidrs,
        hostnamePatterns: r.hostnamePatterns,
        labels: r.labels,
        targetRegion: r.targetRegion,
        targetSecurityZone: r.targetSecurityZone,
        targetTopologyNode: r.targetTopologyNode,
        description: r.description,
      }),
    { invalidate, success: (r) => (r.enabled === false ? R.disabledDone : R.enabledDone) },
  )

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
        <span className="font-semibold" title={r.description || r.name}>
          {r.name}
        </span>
      ),
    },
    { key: 'match', title: R.cols.match, render: (_, r) => <Conditions rule={r} /> },
    {
      key: 'target',
      title: R.cols.target,
      render: (_, r) => <TargetNames rule={r} at={targets} />,
    },
    {
      key: 'en',
      title: R.cols.enabled,
      width: 92,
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
      showFrom: 1180,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
  ]
  if (canWrite)
    columns.push({
      key: 'ops',
      title: R.cols.actions,
      width: 132,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: 'edit', label: R.edit, onClick: () => setEditing(r) },
            {
              key: 'toggle',
              label: r.enabled === false ? R.enable : R.disable,
              onClick: () => !toggle.isPending && toggle.mutate(r),
            },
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
                  onOk: () => remove.mutateAsync(r.id),
                }),
            },
          ]}
        />
      ),
    })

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
              <Button onClick={() => setEditing('new')}>
                <Plus aria-hidden />
                {R.add}
              </Button>
            </>
          ),
        }}
        rowKey={(r) => r.id}
        columns={columns}
        data={rules.data}
        query={rules}
        empty={{ title: R.empty, description: R.emptyDesc }}
      />
      {canWrite && editing && (
        <RuleEditor
          env={env}
          record={editing === 'new' ? undefined : editing}
          targets={targets}
          onClose={() => setEditing(undefined)}
        />
      )}
      <ReclassifyModal
        env={env}
        open={canWrite && reclassifying}
        onClose={() => setReclassifying(false)}
      />
    </>
  )
}
