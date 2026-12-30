// 服务目录（页面设计「服务目录」，主从模式、对象详情模式）：按产品版本展示分层服务清单（M1/M2/M3）、检查项配置及现网实例台账（支持推断、确认、漂移检查）。
// 左栏是侧栏列表（版本下拉 + 搜索 + 按层级分组）；没有版本或服务时只在右栏放一个空态，带下一步。
import { useMemo, useState } from 'react'
import { hueOf } from '@/lib/kind'
import { useNavigate } from '@/lib/router'

import { msg } from '@/i18n'
import { useManifestCluster } from '@/lib/env/manifestCluster'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { formatTime } from '@/lib/format'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import {
  deliveryKeys,
  runK8sDriftCheck,
  useEnvVersions,
  useLiveInventory,
  useProductVersion,
  type CheckSpec,
  type LiveInventoryEntry,
  type ServiceSpec,
} from '../api'
import { InventoryDrawer } from '../sections/InventoryDrawer'
import { LiveSpecModal } from '../sections/LiveSpecModal'
import { labelOf } from '@/lib/status'
import { tierOrder } from '../util'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  Duration,
  EmptyState,
  ErrorState,
  Mono,
  NameLink,
  PageLoading,
  Panel,
  RowActions,
  Select,
  type SideGroup,
  SideList,
  SplitPanel,
  Status,
  StatusTag,
  Tag,
  Time,
  TIME_WIDTH,
  toast,
  Tooltip,
} from '@/kit'

const C = msg.delivery.catalog
const V = msg.delivery.versions

export function ServiceCatalogPage() {
  const env = useRequiredEnvId()
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const canExec = perms.has('delivery.project:execute')

  const cluster = useManifestCluster(env)
  const versions = useEnvVersions(env)
  const [selectedVersionId, setSelectedVersionId] = useState('')
  const activeVersionId =
    versions.data?.find((v) => v.id === selectedVersionId)?.id ?? versions.data?.[0]?.id ?? ''
  const version = useProductVersion(activeVersionId || undefined)
  const product = version.data?.product ?? ''

  const [q, setQ] = useState('')
  const [selectedService, setSelectedService] = useState('')
  const [detailTab, setDetailTab] = useState('basic')
  const [liveEntry, setLiveEntry] = useState<LiveInventoryEntry>()
  const [detail, setDetail] = useState<LiveInventoryEntry>()

  const services = useMemo(() => {
    const kw = q.trim().toLowerCase()
    return [...(version.data?.services ?? [])]
      .sort((a, b) => tierOrder(a.tier) - tierOrder(b.tier) || a.name.localeCompare(b.name))
      .filter(
        (sv) => !kw || sv.name.toLowerCase().includes(kw) || sv.app.toLowerCase().includes(kw),
      )
  }, [version.data, q])

  const activeSpec: ServiceSpec | undefined =
    services.find((sv) => sv.name === selectedService) ?? services[0]
  const showContainer = cluster.ready && activeSpec?.deployMode === 'container'
  const tierGroups: SideGroup[] = useMemo(() => {
    const by = new Map<string, ServiceSpec[]>()
    for (const sv of services) by.set(sv.tier, [...(by.get(sv.tier) ?? []), sv])
    return [...by.entries()].map(([tier, list]) => ({
      label: labelOf(msg.delivery.run.tierShort, tier, 'delivery.tier'),
      items: list.map((sv) => ({
        key: sv.name,
        label: sv.name,
        // 应用标识和服务名经常一样，一样就不写第二遍
        hint: sv.app === sv.name ? undefined : sv.app,
        title: sv.app === sv.name ? sv.name : msg.common.withNote(sv.name, sv.app),
      })),
    }))
  }, [services])
  const inventory = useLiveInventory(env, product)

  const svcInstances = useMemo(
    () => (inventory.data ?? []).filter((it) => !activeSpec || it.serviceName === activeSpec.name),
    [inventory.data, activeSpec],
  )

  const selected =
    detail &&
    svcInstances.find(
      (it) =>
        it.envId === detail.envId &&
        it.product === detail.product &&
        it.serviceName === detail.serviceName &&
        it.targetKey === detail.targetKey,
    )
  const k8sDrift = useAction((serviceName: string) => runK8sDriftCheck(env, serviceName), {
    invalidate: [deliveryKeys.inventory(env, product)],
    onSuccess: (res) => void toast.info(C.k8sDriftResult(res.checkedObjects, res.driftedCount)),
  })

  const checkCols: Column<CheckSpec>[] = [
    { key: 'n', title: C.checkCols.name, dataIndex: 'name' },
    {
      key: 'k',
      title: C.checkCols.kind,
      width: 84,
      render: (_, r) => (
        <Tag hue={hueOf('probe', r.kind)}>{labelOf(C.checkKind, r.kind, 'delivery.checkKind')}</Tag>
      ),
    },
    {
      key: 'ex',
      title: C.checkCols.execution,
      width: 80,
      render: (_, r) => labelOf(C.execution, r.execution, 'delivery.checkExec'),
    },
    { key: 't', title: C.checkCols.target, render: (_, r) => <Mono>{r.target}</Mono> },
    {
      key: 'exp',
      title: C.checkCols.expect,
      optional: true,
      width: 72,
      render: (_, r) =>
        r.expectedCode ? (
          <Mono>{String(r.expectedCode)}</Mono>
        ) : (
          r.expectedContent || msg.common.empty
        ),
    },
    {
      key: 'tm',
      title: C.timing,
      width: 212,
      render: (_, r) =>
        C.timingValue(r.startupWaitSeconds ?? 0, r.intervalSeconds ?? 5, r.timeoutSeconds ?? 10),
    },
  ]

  // 交付记录与节点回执分列，较窄窗口在实例详情中查看验收状态。
  const instCols: Column<LiveInventoryEntry>[] = [
    {
      key: 'tgt',
      title: C.instanceCols.target,
      ellipsis: true,
      render: (_, r) => (
        <NameLink pressed={selected === r} onClick={() => setDetail(r)}>
          <Mono>{r.targetKey}</Mono>
        </NameLink>
      ),
    },
    {
      key: 'kind',
      title: C.instanceCols.kind,
      width: 72,
      defaultHidden: true,
      render: (_, r) => (
        <Tag hue={hueOf('target', r.targetKind)}>
          {labelOf(C.kind, r.targetKind, 'delivery.targetKind')}
        </Tag>
      ),
    },
    {
      key: 'ver',
      title: C.instanceCols.version,
      width: 76,
      render: (_, r) => (
        <span
          title={
            r.previousVersion
              ? msg.common.withNote(
                  r.version,
                  `${C.instanceCols.previousVersion} ${r.previousVersion}`,
                )
              : r.version
          }
        >
          <Mono>{r.version}</Mono>
        </span>
      ),
    },
    {
      key: 'prev',
      title: C.instanceCols.previousVersion,
      width: 96,
      defaultHidden: true,
      render: (_, r) => (r.previousVersion ? <Mono>{r.previousVersion}</Mono> : msg.common.empty),
    },
    {
      key: 'installed',
      title: C.instanceCols.installation,
      width: 98,
      ellipsis: true,
      defaultHidden: showContainer,
      render: (_, r) =>
        r.installation ? (
          <NameLink onClick={() => setDetail(r)}>
            <Mono>{r.installation.artifactVersion}</Mono>
          </NameLink>
        ) : (
          msg.common.empty
        ),
    },
    {
      key: 'acceptance',
      title: C.instanceCols.acceptance,
      width: 100,
      showFrom: 870,
      render: (_, r) =>
        r.project ? <Status domain="project" value={r.project.status} /> : msg.common.empty,
    },
    {
      key: 'tpl',
      title: C.instanceCols.template,
      width: 100,
      ellipsis: true,
      render: (_, r) => {
        const ver = r.templateVersion?.trim()
        const ref = r.templateRef?.trim()
        const shown = ver || ref
        if (!shown) return msg.common.empty
        const tip = ver && ref && ver !== ref ? msg.common.withNote(ver, ref) : shown
        return (
          <span title={tip}>
            <Mono>{shown}</Mono>
          </span>
        )
      },
    },
    {
      key: 'art',
      title: C.instanceCols.artifact,
      width: 148,
      defaultHidden: true,
      render: (_, r) =>
        r.artifactDigest ? <CopyText value={r.artifactDigest} /> : msg.common.empty,
    },
    {
      key: 'params',
      title: C.instanceCols.params,
      width: 148,
      defaultHidden: true,
      render: (_, r) =>
        r.paramSnapshotDigest ? <CopyText value={r.paramSnapshotDigest} /> : msg.common.empty,
    },
    {
      key: 'exec',
      title: C.instanceCols.lastExecution,
      width: 80,
      render: (_, r) =>
        r.lastExecutionId && perms.has('ops.record:read') ? (
          <span title={r.lastExecutionId}>
            <NameLink to={envHref(env, `ops/runs/${enc(r.lastExecutionId)}`)}>
              {C.viewExecution}
            </NameLink>
          </span>
        ) : (
          msg.common.empty
        ),
    },
    {
      key: 'chk',
      title: C.instanceCols.lastCheck,
      width: 84,
      render: (_, r) =>
        r.lastCheckStatus ? (
          <Tooltip content={r.lastCheckAt ? formatTime(r.lastCheckAt) : undefined}>
            <span>
              <Status domain="check" value={r.lastCheckStatus} />
            </span>
          </Tooltip>
        ) : (
          <Time value={r.lastCheckAt} />
        ),
    },
    {
      key: 'chkAt',
      title: C.instanceCols.lastCheckAt,
      width: TIME_WIDTH,
      defaultHidden: true,
      render: (_, r) => <Time value={r.lastCheckAt} />,
    },
    {
      key: 'external',
      title: C.instanceCols.external,
      width: 104,
      render: (_, r) => (
        <NameLink onClick={() => setDetail(r)}>
          {r.externalChanges > 0 ? (
            <StatusTag tone="warning">{C.externalChangesBadge(r.externalChanges)}</StatusTag>
          ) : (
            C.openChanges
          )}
        </NameLink>
      ),
    },
    ...(showContainer
      ? [
          {
            key: 'ops',
            title: C.instanceCols.actions,
            width: 100,
            render: (_unknown: unknown, r: LiveInventoryEntry) =>
              r.targetKind === 'container' ? (
                <RowActions
                  max={1}
                  actions={[{ key: 'live', label: C.live.action, onClick: () => setLiveEntry(r) }]}
                />
              ) : (
                msg.common.empty
              ),
          },
        ]
      : []),
  ]

  // 还没有产品版本：整张卡片一个空态，不分栏（左右各写一遍“没有版本”没有意义）
  if (versions.isError)
    return (
      <Panel padding="none">
        <ErrorState error={versions.error} onRetry={() => void versions.refetch()} />
      </Panel>
    )
  if (versions.isLoading) return <PageLoading split />
  if (!activeVersionId) {
    return (
      <Panel padding="none">
        <EmptyState
          title={C.noVersionShort}
          description={C.noVersion}
          action={
            <Button onClick={() => navigate(envHref(env, 'delivery/versions'))}>
              {C.goVersions}
            </Button>
          }
        />
      </Panel>
    )
  }

  return (
    <SplitPanel
      side={
        <SideList
          label={C.listLabel}
          head={
            <Select
              placeholder={C.version}
              aria-label={C.version}
              value={activeVersionId || undefined}
              onChange={(v) => {
                setSelectedVersionId(v)
                setSelectedService('')
              }}
              options={(versions.data ?? []).map((v) => ({
                value: v.id,
                label: `${v.product} · ${v.version}`,
              }))}
              emptyText={C.noVersionShort}
            />
          }
          search={{ value: q, onChange: setQ, placeholder: C.search }}
          groups={tierGroups}
          selected={activeSpec?.name}
          onSelect={setSelectedService}
          empty={q ? C.noMatch : C.empty}
        />
      }
    >
      {!activeSpec ? (
        <EmptyState title={q ? C.noMatch : C.empty} description={q ? undefined : C.emptyDesc} />
      ) : (
        <Panel
          variant="plain"
          title={activeSpec.name}
          subtitle={activeSpec.app === activeSpec.name ? undefined : activeSpec.app}
          tabs={{
            active: detailTab,
            onChange: setDetailTab,
            items: [
              { key: 'basic', label: C.tabs.basic },
              { key: 'checks', label: C.tabs.checks, count: activeSpec.checks?.length },
              { key: 'instances', label: C.tabs.instances, count: svcInstances.length },
            ],
          }}
        >
          {detailTab === 'basic' && (
            <div className="flex flex-col gap-4">
              <DescriptionList
                items={[
                  { label: C.facts.app, value: <Mono>{activeSpec.app}</Mono> },
                  {
                    label: C.facts.tier,
                    value: <Tag hue={hueOf('tier', activeSpec.tier)}>{activeSpec.tier}</Tag>,
                  },
                  ...(activeSpec.deployMode !== 'container' || showContainer
                    ? [
                        {
                          label: C.facts.mode,
                          value: labelOf(V.mode, activeSpec.deployMode, 'delivery.deployMode'),
                        },
                      ]
                    : []),
                  {
                    label: C.facts.template,
                    value: activeSpec.templateRef ? (
                      <Mono>{activeSpec.templateRef}</Mono>
                    ) : (
                      msg.common.empty
                    ),
                  },
                  { label: C.facts.replicas, value: String(activeSpec.defaultReplicas) },
                  {
                    label: C.facts.timeout,
                    value: <Duration seconds={activeSpec.deployTimeoutSeconds} />,
                  },
                  {
                    label: C.cols.depends,
                    value: (activeSpec.dependsOn ?? []).join(', ') || msg.common.empty,
                  },
                ]}
              />
            </div>
          )}
          {detailTab === 'checks' && (
            <DataTable<CheckSpec>
              variant="inset"
              columns={checkCols}
              data={activeSpec.checks ?? []}
              rowKey={(r) => `${r.kind}:${r.name}`}
              query={version}
              empty={{ title: C.checksEmpty }}
            />
          )}
          {detailTab === 'instances' && (
            <DataTable<LiveInventoryEntry>
              id="delivery.catalog.instances"
              variant="inset"
              toolbar={{
                updatedAt: inventory.dataUpdatedAt,
                onRefresh: () => void inventory.refetch(),
                refreshing: inventory.isFetching,
                actions:
                  canExec && showContainer ? (
                    <Button
                      variant="outline"
                      loading={k8sDrift.isPending}
                      onClick={() => void k8sDrift.mutateAsync(activeSpec.name)}
                    >
                      {C.k8sDriftCheck}
                    </Button>
                  ) : undefined,
              }}
              columns={instCols}
              data={svcInstances}
              rowKey={(r) => `${r.serviceName}:${r.targetKey}`}
              query={inventory}
              empty={{ title: C.instancesEmpty }}
            />
          )}
          {selected && (
            <InventoryDrawer
              key={JSON.stringify([
                env,
                selected.product,
                selected.serviceName,
                selected.targetKey,
              ])}
              env={env}
              entry={selected}
              canExec={canExec}
              close={() => setDetail(undefined)}
            />
          )}
          {liveEntry && showContainer && liveEntry.serviceName === activeSpec.name && (
            <LiveSpecModal env={env} entry={liveEntry} onClose={() => setLiveEntry(undefined)} />
          )}
        </Panel>
      )}
    </SplitPanel>
  )
}
