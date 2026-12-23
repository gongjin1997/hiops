// 服务目录（docs/design/页面设计.md 7.10，P2/P3）：按产品版本展示分层服务清单（M1/M2/M3）、检查项配置及现网实例台账（支持推断、确认、漂移检查）。
// 左栏是侧栏列表（版本下拉 + 搜索 + 按层级分组）；没有版本或服务时只在右栏放一个空态，带下一步。
import { useMemo, useState } from 'react'
import { useNavigate } from '@/lib/router'

import { msg } from '@/i18n'
import { useManifestCluster } from '@/lib/env/manifestCluster'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { formatTime } from '@/lib/format'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import {
  acknowledgeInventoryExternalEvents,
  bootstrapInferredInventory,
  confirmInferredInventory,
  deliveryKeys,
  runK8sDriftCheck,
  useEnvVersions,
  useLiveInventory,
  useProductVersion,
  type CheckSpec,
  type LiveInventoryEntry,
  type ServiceSpec,
} from '../api'
import { LiveSpecModal } from '../sections/LiveSpecModal'
import { labelOf } from '@/lib/status'
import { tierOrder } from '../util'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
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
  useConfirm,
} from '@/kit'

const C = msg.delivery.catalog
const V = msg.delivery.versions

export function ServiceCatalogPage() {
  const env = useRequiredEnvId()
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const canWrite = perms.has('delivery.project:write')
  const canExec = perms.has('delivery.project:execute')
  const confirm = useConfirm()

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
      label: tier,
      items: list.map((sv) => ({
        key: sv.name,
        label: sv.name,
        hint: sv.app,
        title: msg.common.withNote(sv.name, sv.app),
      })),
    }))
  }, [services])
  const inventory = useLiveInventory(env, product, '', !!env)

  const svcInstances = useMemo(
    () => (inventory.data ?? []).filter((it) => !activeSpec || it.serviceName === activeSpec.name),
    [inventory.data, activeSpec],
  )

  const bootstrap = useAction(() => bootstrapInferredInventory(env, product), {
    invalidate: [deliveryKeys.inventory(env, product, '')],
    onSuccess: (res) => void toast.success(C.bootstrapped(res.inserted, res.skipped ?? 0)),
  })
  const confirmEntry = useAction(
    ({ serviceName, targetKey }: { serviceName: string; targetKey: string }) =>
      confirmInferredInventory(env, serviceName, targetKey),
    {
      invalidate: [deliveryKeys.inventory(env, product, '')],
      success: C.confirmed,
    },
  )
  const ackExternal = useAction(
    (targetKey: string) => acknowledgeInventoryExternalEvents(env, targetKey),
    {
      invalidate: [deliveryKeys.inventory(env, product, '')],
      success: C.acknowledgedExternal,
    },
  )
  const k8sDrift = useAction((serviceName: string) => runK8sDriftCheck(env, serviceName), {
    invalidate: [deliveryKeys.inventory(env, product, '')],
    onSuccess: (res) => void toast.info(C.k8sDriftResult(res.checkedObjects, res.driftedCount)),
  })

  const checkCols: Column<CheckSpec>[] = [
    { key: 'n', title: C.checkCols.name, dataIndex: 'name' },
    {
      key: 'k',
      title: C.checkCols.kind,
      width: 84,
      render: (_, r) => <Tag>{labelOf(C.checkKind, r.kind, 'delivery.checkKind')}</Tag>,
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
      width: 96,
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
      width: 188,
      render: (_, r) =>
        C.timingValue(r.startupWaitSeconds ?? 0, r.intervalSeconds ?? 5, r.timeoutSeconds ?? 10),
    },
  ]

  // 1280 宽下服务目录右栏约 722px：默认列放得下（DESIGN.md 5.6），形态、上一版本、制品摘要、参数快照和检查时间可在列设置里打开
  const instCols: Column<LiveInventoryEntry>[] = [
    {
      key: 'tgt',
      title: C.instanceCols.target,
      ellipsis: true,
      render: (_, r) => (
        <span title={r.targetKey}>
          <Mono>{r.targetKey}</Mono>
        </span>
      ),
    },
    {
      key: 'kind',
      title: C.instanceCols.kind,
      width: 72,
      defaultHidden: true,
      render: (_, r) => <Tag>{labelOf(C.kind, r.targetKind, 'delivery.targetKind')}</Tag>,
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
        r.lastExecutionId ? (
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
      key: 'src',
      title: C.instanceCols.source,
      width: 92,
      render: (_, r) => (
        <div className="flex flex-wrap items-center gap-1.5">
          <Status domain="sourceVerification" value={r.sourceStatus} />
          {(r.externalChanges ?? 0) > 0 && (
            <Tooltip
              content={
                <div className="flex flex-col gap-1">
                  {(r.recentExternalEvents ?? []).slice(0, 3).map((ev) => (
                    <span key={ev.id}>
                      {C.externalEventLine(
                        labelOf(C.externalSource, ev.sourceKind, 'delivery.externalSource'),
                        formatTime(ev.at),
                        ev.actor || msg.common.empty,
                      )}
                    </span>
                  ))}
                </div>
              }
            >
              <span>
                <StatusTag tone="warning">{C.externalChangesBadge}</StatusTag>
              </span>
            </Tooltip>
          )}
        </div>
      ),
    },
    {
      key: 'ops',
      title: C.instanceCols.actions,
      width: 92,
      render: (_, r) => (
        <RowActions
          max={1}
          actions={[
            showContainer && (r.targetKind === 'container' || r.targetKind === 'k8s')
              ? { key: 'live', label: C.live.action, onClick: () => setLiveEntry(r) }
              : false,
            canWrite && r.sourceStatus === 'inferred'
              ? {
                  key: 'confirm',
                  label: C.confirm,
                  onClick: () =>
                    void confirm({
                      title: C.confirmTitle(r.serviceName, r.targetKey),
                      okText: C.confirm,
                      onOk: () =>
                        confirmEntry.mutateAsync({
                          serviceName: r.serviceName,
                          targetKey: r.targetKey,
                        }),
                    }),
                }
              : false,
            canExec && (r.externalChanges ?? 0) > 0
              ? {
                  key: 'ackExternal',
                  label: C.acknowledgeExternal,
                  onClick: () =>
                    void confirm({
                      title: C.acknowledgeExternalTitle(r.targetKey),
                      okText: C.acknowledgeExternal,
                      onOk: () => ackExternal.mutateAsync(r.targetKey),
                    }),
                }
              : false,
          ]}
        />
      ),
    },
  ]

  // 还没有产品版本：整张卡片一个空态，不分栏（左右各写一遍“没有版本”没有意义）
  if (versions.isError)
    return (
      <Panel padding="none">
        <ErrorState error={versions.error} onRetry={() => void versions.refetch()} />
      </Panel>
    )
  if (versions.isLoading) return <PageLoading />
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
          subtitle={activeSpec.app}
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
                  { label: C.facts.name, value: activeSpec.name },
                  { label: C.facts.app, value: <Mono>{activeSpec.app}</Mono> },
                  { label: C.facts.tier, value: <Tag>{activeSpec.tier}</Tag> },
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
                  { label: C.facts.timeout, value: C.seconds(activeSpec.deployTimeoutSeconds) },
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
                  canWrite || (canExec && showContainer) ? (
                    <>
                      {canWrite && (
                        <Button
                          variant="outline"
                          loading={bootstrap.isPending}
                          disabled={!product}
                          onClick={() => void bootstrap.mutateAsync()}
                        >
                          {C.bootstrap}
                        </Button>
                      )}
                      {canExec && showContainer && (
                        <Button
                          variant="outline"
                          loading={k8sDrift.isPending}
                          onClick={() => void k8sDrift.mutateAsync(activeSpec.name)}
                        >
                          {C.k8sDriftCheck}
                        </Button>
                      )}
                    </>
                  ) : undefined,
              }}
              columns={instCols}
              data={svcInstances}
              rowKey={(r) => `${r.serviceName}:${r.targetKey}`}
              query={inventory}
              empty={{ title: C.instancesEmpty }}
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
