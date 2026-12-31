// 版本定义来自已加载的清单，现网实例单独按当前环境和产品读取。
import { useState } from 'react'
import { hueOf } from '@/lib/kind'
import { useNavigate } from '@/lib/router'
import { serviceHref, type ServiceView } from '@/lib/env/product'

import { msg } from '@/i18n'
import { useManifestCluster } from '@/lib/env/manifestCluster'
import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { formatTarget, formatTime, namedTarget } from '@/lib/format'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import {
  deliveryKeys,
  runK8sDriftCheck,
  useLiveInventory,
  type ProductVersion,
  type CheckSpec,
  type LiveInventoryEntry,
  type ServiceSpec,
} from '../api'
import { InventoryDrawer } from './InventoryDrawer'
import { LiveSpecModal } from './LiveSpecModal'
import { labelOf } from '@/lib/status'
import { groupByTier, tierLabel } from '../util'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  EmptyState,
  Duration,
  Mono,
  NameLink,
  LOADED,
  rowExpansion,
  type FilterDef,
  RowActions,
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

type Props = { env: string; version: ProductVersion; view: ServiceView; service?: string }
export function VersionServices({ env, version, view, service }: Props) {
  const navigate = useNavigate()
  const services = groupByTier(version.services ?? []).flatMap(([, rows]) =>
    rows.sort((a, b) => a.name.localeCompare(b.name)),
  )
  if (!services.length) return <EmptyState title={msg.delivery.scene.noServices} />
  if (view === 'services')
    return (
      <Services
        env={env}
        versionId={version.id}
        services={services}
        templates={version.templates}
      />
    )

  const selected = service ? services.find((s) => s.name === service) : undefined
  const choose = (name?: string) => navigate(serviceHref(env, version.id, view, name))
  if (service && !selected)
    return (
      <EmptyState
        title={C.missingService}
        action={<Button onClick={() => choose()}>{C.allServices}</Button>}
      />
    )
  const rows = selected ? [selected] : services
  const filter: FilterDef = {
    key: 'service',
    label: C.pickService,
    value: service,
    searchable: true,
    options: services.map((s) => ({ value: s.name, label: s.name })),
    onChange: choose,
  }
  return view === 'checks' ? (
    <Checks services={rows} filter={filter} />
  ) : (
    <Instances env={env} product={version.product} services={rows} filter={filter} />
  )
}

function Services({
  env,
  versionId,
  services,
  templates,
}: {
  env: string
  versionId: string
  services: ServiceSpec[]
  templates: ProductVersion['templates']
}) {
  const [q, setQ] = useState('')
  const kw = q.trim().toLowerCase()
  const rows = services.filter(
    (s) => !kw || s.name.toLowerCase().includes(kw) || s.app.toLowerCase().includes(kw),
  )
  const detailLink = (name: string, tab: keyof typeof C.tabs, text: string) => (
    <NameLink to={serviceHref(env, versionId, tab, name)}>
      {text}
      <span className="sr-only">
        {name} · {C.tabs[tab]}
      </span>
    </NameLink>
  )
  const serviceCols: Column<ServiceSpec>[] = [
    { key: 'name', title: V.serviceCols.name, dataIndex: 'name' },
    {
      key: 'tier',
      title: V.serviceCols.tier,
      width: 84,
      render: (_, r) => <Tag hue={hueOf('tier', r.tier)}>{tierLabel(r.tier)}</Tag>,
    },
    {
      key: 'deps',
      title: V.serviceCols.depends,
      width: 98,
      maxWidth: 240,
      render: (_, r) => ((r.dependsOn ?? []).length ? r.dependsOn?.join(', ') : msg.common.empty),
    },
    {
      key: 'mode',
      title: V.serviceCols.mode,
      width: 156,
      render: (_, r) => labelOf(V.mode, r.deployMode, 'delivery.deployMode'),
    },

    {
      key: 'checks',
      title: C.tabs.checks,
      width: 100,
      render: (_, r) =>
        r.checks?.length ? detailLink(r.name, 'checks', C.viewChecks(r.checks.length)) : C.noChecks,
    },
    {
      key: 'instances',
      title: C.tabs.instances,
      width: 88,
      render: (_, r) => detailLink(r.name, 'instances', msg.common.view),
    },
  ]
  return (
    <DataTable
      variant="inset"
      columns={serviceCols}
      flexMinWidth={124}
      data={rows}
      rowKey={(r) => r.name}
      query={LOADED}
      empty={{ title: C.noMatch }}
      toolbar={{
        search: { value: q, onChange: setQ, placeholder: C.search },
        filtered: !!kw,
        onReset: () => setQ(''),
      }}
      expansion={rowExpansion<ServiceSpec>({
        show: C.show,
        hide: C.hide,
        name: (r) => r.name,
        render: (r) => {
          const template =
            templates && Object.hasOwn(templates, r.name) ? templates[r.name] : undefined
          const host = r.deployMode === 'host' || r.deployMode === 'dual'
          const container = r.deployMode === 'container' || r.deployMode === 'dual'
          return (
            <DescriptionList
              items={[
                { label: C.facts.app, value: <Mono>{r.app}</Mono> },
                !!r.templateRef &&
                  (host || r.deployMode === 'database') && {
                    label: host ? V.serviceCols.hostTemplate : V.serviceCols.databaseTemplate,
                    value: (
                      <span className="[overflow-wrap:anywhere]">
                        {template && [template.name, template.version].filter(Boolean).join(' · ')}{' '}
                        <Mono>{r.templateRef}</Mono>
                      </span>
                    ),
                  },
                !!template && {
                  label: msg.delivery.precheck.templateSteps,
                  value: template.steps.join(msg.common.listSep),
                  span: 'all',
                },
                host && {
                  label: V.serviceCols.artifacts,
                  value: r.artifactRefs?.join(msg.common.listSep) || msg.common.empty,
                },
                container && {
                  label: V.fileKind.container_manifest,
                  value: <Mono>{r.containerManifest || msg.common.empty}</Mono>,
                },
                container && { label: C.facts.replicas, value: String(r.defaultReplicas) },
                r.deployMode !== 'none' && {
                  label: C.facts.timeout,
                  value: <Duration seconds={r.deployTimeoutSeconds} />,
                },
              ]}
            />
          )
        },
      })}
    />
  )
}

type Selection = { services: ServiceSpec[]; filter: FilterDef }
type CheckRow = CheckSpec & { context: string; key: string }
function Checks({ services, filter }: Selection) {
  const rows = services.flatMap((s) =>
    (s.checks ?? []).map((check, index) => ({
      ...check,
      context: [
        !filter.value && s.name,
        s.deployMode === 'dual' && V.mode[check.targetKind ?? 'dual'],
      ]
        .filter(Boolean)
        .join(' · '),
      key: `${s.name}:${index}`,
    })),
  )
  const checkCols: Column<CheckRow>[] = [
    {
      key: 'n',
      title: C.checkCols.name,
      render: (_, r) => (
        <div>
          <div className="truncate" title={r.name}>
            {r.name}
          </div>
          {r.context && (
            <div className="truncate text-13 text-muted-foreground" title={r.context}>
              {r.context}
            </div>
          )}
        </div>
      ),
    },
    {
      key: 'k',
      title: C.checkCols.kind,
      width: 112,
      render: (_, r) => (
        <div>
          <Tag hue={hueOf('probe', r.kind)}>
            {labelOf(C.checkKind, r.kind, 'delivery.checkKind')}
          </Tag>
          <div className="text-13 text-muted-foreground">
            {labelOf(C.execution, r.execution, 'delivery.checkExec')}
          </div>
        </div>
      ),
    },
    {
      key: 't',
      title: C.checkCols.target,
      width: 146,
      maxWidth: 360,
      render: (_, r) =>
        r.target ? (
          <span title={r.target}>
            <Mono>{r.target}</Mono>
          </span>
        ) : r.kind === 'connection' ? (
          C.databaseBinding
        ) : (
          C.appliedWorkload
        ),
    },
    {
      key: 'exp',
      title: C.checkCols.expect,
      width: 106,
      maxWidth: 240,
      render: (_, r) =>
        [r.expectedCode, r.expectedContent].filter(Boolean).join(' · ') || msg.common.empty,
    },
    {
      key: 'tm',
      title: C.timing,
      width: 166,
      maxWidth: 324,
      render: (_, r) =>
        C.timingValue(r.startupWaitSeconds, r.retries, r.intervalSeconds, r.timeoutSeconds),
    },
  ]

  return (
    <DataTable
      variant="inset"
      columns={checkCols}
      data={rows}
      rowKey={(r) => r.key}
      toolbar={{
        filters: [filter],
        filtered: !!filter.value,
        onReset: () => filter.onChange(undefined),
      }}
      query={LOADED}
      empty={{ title: C.checksEmpty }}
    />
  )
}

function Instances({
  env,
  product,
  services,
  filter,
}: Selection & { env: string; product: string }) {
  const perms = usePermissions(env)
  const canExec = perms.has('delivery.project:execute')
  const cluster = useManifestCluster(env)
  const [liveEntry, setLiveEntry] = useState<LiveInventoryEntry>()
  const [detail, setDetail] = useState<LiveInventoryEntry>()
  const inventory = useLiveInventory(env, product)
  const names = new Set(services.map((s) => s.name))
  const svcInstances = (inventory.data ?? []).filter(
    (it) => it.envId === env && it.product === product && names.has(it.serviceName),
  )
  const hasInstallation = svcInstances.some((i) => i.installation)
  const showContainer = cluster.ready && svcInstances.some((i) => i.targetKind === 'container')
  const selectedName = filter.value || (services.length === 1 ? services[0].name : undefined)
  const current = (row?: LiveInventoryEntry) =>
    row &&
    svcInstances.find((it) => it.serviceName === row.serviceName && it.targetKey === row.targetKey)
  const selected = current(detail)
  const live = current(liveEntry)
  const k8sDrift = useAction((serviceName: string) => runK8sDriftCheck(env, product, serviceName), {
    invalidate: [deliveryKeys.inventory(env, product)],
    onSuccess: (res) => void toast.info(C.k8sDriftResult(res.checkedObjects, res.driftedCount)),
  })

  // 交付记录与独立软件发布回执分列，较窄窗口在实例详情中查看验收状态。
  const instCols: Column<LiveInventoryEntry>[] = [
    {
      key: 'tgt',
      title: C.instanceCols.target,
      ellipsis: true,
      render: (_, r) => (
        <div>
          <NameLink pressed={selected === r} onClick={() => setDetail(r)}>
            <Mono>{formatTarget(r)}</Mono>
          </NameLink>
          {!filter.value && namedTarget(r)?.name !== r.serviceName && (
            <div className="truncate text-13 text-muted-foreground" title={r.serviceName}>
              {r.serviceName}
            </div>
          )}
        </div>
      ),
    },
    {
      key: 'kind',
      title: C.instanceCols.kind,
      width: 72,
      defaultHidden: true,
      render: (_, r) => (
        <Tag hue={hueOf('target', r.targetKind)}>
          {labelOf(msg.common.targetKinds, r.targetKind, 'delivery.targetKind')}
        </Tag>
      ),
    },
    {
      key: 'ver',
      title: C.instanceCols.version,
      width: 92,
      maxWidth: 164,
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
      width: 104,
      defaultHidden: !hasInstallation,
      showFrom: showContainer ? 800 : undefined,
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
      width: 120,
      showFrom: 800,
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
      width: 88,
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
      width: 108,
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
      width: 110,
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
            width: 116,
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

  return (
    <div className="flex flex-col gap-2">
      <span className="text-13 text-muted-foreground">{C.inventoryHint}</span>
      <DataTable<LiveInventoryEntry>
        id="delivery.versions.instances"
        variant="inset"
        toolbar={{
          filters: [filter],
          filtered: !!filter.value,
          onReset: () => filter.onChange(undefined),
          updatedAt: inventory.dataUpdatedAt,
          onRefresh: () => void inventory.refetch(),
          refreshing: inventory.isFetching,
          actions:
            canExec && showContainer && selectedName ? (
              <Button
                variant="outline"
                loading={k8sDrift.isPending}
                onClick={() => k8sDrift.mutate(selectedName)}
              >
                {C.k8sDriftCheck}
              </Button>
            ) : undefined,
        }}
        columns={instCols}
        flexMinWidth={170}
        data={svcInstances}
        rowKey={(r) => `${r.serviceName}:${r.targetKey}`}
        query={inventory}
        empty={{ title: C.instancesEmpty }}
      />
      {selected && (
        <InventoryDrawer
          key={JSON.stringify([env, selected.product, selected.serviceName, selected.targetKey])}
          env={env}
          entry={selected}
          canExec={canExec}
          close={() => setDetail(undefined)}
        />
      )}
      {live && showContainer && live.targetKind === 'container' && (
        <LiveSpecModal env={env} entry={live} onClose={() => setLiveEntry(undefined)} />
      )}
    </div>
  )
}
