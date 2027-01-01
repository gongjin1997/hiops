import { UseFoundation } from './UseFoundation'
import F from './foundationMessages.json'
import { deploymentRecordHref } from '@/lib/executions/links'
import { ServiceScope, type ScopeProps } from './ServiceScope'
import { ClusterNotice } from '@/domain/Manifests/ClusterNotice'
import { useManifestCluster } from '@/lib/env/manifestCluster'
import { useServiceManifest } from './ServiceManifest'
// 工程参数。部署目标与资源规格在同一条绑定中共同保存。
import { type ReactNode, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { resourceSummary } from '../specFields'
import R from '../planMessages.json'
import { msg } from '@/i18n'
import { projectLink } from '@/domain/Project/projectEntry'
import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { Link } from '@/lib/router'
import { useAction } from '@/lib/query/action'
import { useDynamicGroups } from '@/lib/query/hosts'
import {
  saveSitePlan,
  planInvalidations,
  type ProductVersionListItem,
  type useVersionPage,
  type DeliveryProject,
  useRunningSpecs,
  useSitePlan,
} from '../api'
import { parameterInput, parameterRows, type ParameterRow } from '../parameterDisplay'
import { labelOf } from '@/lib/status'
import { RegisterConnection } from '@/domain/DatabaseSelect/RegisterConnection'
import { DatabaseBindings, type DatabaseDraft } from './DatabaseBindings'
import { BindingHosts } from './BindingHosts'
import { ServicePlanEditor, type SpecDraft } from './ServicePlanEditor'
import { projectAllows, planRows, tierLabel, type PlanRow } from '../util'
import { projectReadOnly } from '@/lib/overview/projectStage'
import type { RedactedParamEntry } from '@/api/schema'
import { cn } from '@/lib/utils'
import { OneLine, PlanPreview } from './PlanPreview'

import {
  Button,
  NameLink,
  type Column,
  DataTable,
  DescriptionList,
  ErrorState,
  Loading,
  Hint,
  LOADED,
  SectionTitle,
  useConfirm,
  Form,
  FormDrawer,
  useDraftChanges,
  Input,
  Mono,
  Digits,
  Notice,
  Segmented,
  Select,
  Field,
  PasswordInput,
  RowActions,
  StatusDot,
  Tag,
  Time,
  TIME_WIDTH,
  Toolbar,
  type ToolbarProps,
} from '@/kit'

const P = msg.delivery.params
const V = msg.delivery.versions
type PlanEdit =
  | (Pick<DatabaseDraft, 'env' | 'product' | 'versionId' | 'projectId'> & {
      tab: string
      foundation: true
    })
  | (DatabaseDraft & { tab: 'plan' })
  | (SpecDraft & { tab: 'plan' })
  | (Pick<SpecDraft, 'product' | 'versionId'> & { tab: ParameterRow['scope']; row: ParameterRow })

const D = msg.delivery.sitePlan
export function PlanningTabs({
  tab,
  onChange,
  history = false,
  scopeLabel,
  locked,
}: {
  tab: string
  onChange: (value: string) => void
  history?: boolean
  scopeLabel?: string
  locked?: boolean
}) {
  return (
    <Segmented
      value={tab}
      disabled={locked}
      onChange={onChange}
      options={[
        { value: 'plan', label: P.tabs.plan },
        { value: 'environment', label: P.tabs.environment },
        { value: 'service', label: P.tabs.service },
        ...(scopeLabel ? [{ value: 'scope', label: scopeLabel }] : []),
        ...(history ? [{ value: 'history', label: P.tabs.history }] : []),
      ]}
    />
  )
}

export function ProjectPlanning(props: ScopeProps) {
  const { env, project, scope } = props
  const [tab, setTab] = useState(scope.draft ? 'scope' : 'plan')
  const perms = usePermissions(env)
  const canRead = !perms.error && perms.has('delivery.param:read')
  if (project.planFrozen || projectReadOnly(project)) {
    const rows = planRows(project)
    return (
      <div className="flex min-w-0 flex-col gap-4">
        <Hint>{R.snapshotNote}</Hint>
        <PlanPreview env={env} project={project} rows={rows} />
        {perms.loading ? (
          <Loading rows={1} />
        ) : !canRead ? (
          <Notice>{D.noRead}</Notice>
        ) : !project.paramSnapshotId ? (
          <Hint>{R.noSnapshot}</Hint>
        ) : (
          <FrozenParameters env={env} project={project} rows={rows} />
        )}
      </div>
    )
  }
  if (!project.targetVersionId) return <Notice>{D.noVersion}</Notice>
  if (perms.loading) return <Notice>{msg.common.loading}</Notice>
  const tabs = (
    <PlanningTabs tab={tab} onChange={setTab} scopeLabel={R.scope} locked={scope.blocked} />
  )
  return (
    <div className="flex min-w-0 flex-col gap-4">
      {!canRead && <Notice>{D.noRead}</Notice>}
      {!canRead || tab === 'scope' ? (
        <>
          {canRead && tabs}
          <ServiceScope {...props} />
        </>
      ) : (
        <PlanWorkspace env={env} tab={tab} onTab={setTab} head={tabs} project={project} />
      )}
    </div>
  )
}

/** 规格分两行：实例数在上，CPU 和内存在下，不截断 */
function SpecCell({
  count,
  spec,
  title,
  warning,
}: {
  count: string
  spec?: string
  title?: string
  warning?: boolean
}) {
  return (
    <div className="flex min-w-0 flex-col leading-5" title={title || undefined}>
      <span>{count}</span>
      {spec && <Hint className={cn('whitespace-normal', warning && 'text-warning')}>{spec}</Hint>}
    </div>
  )
}

function FrozenParameters({
  env,
  project,
  rows,
}: {
  env: string
  project: DeliveryProject
  rows: PlanRow[]
}) {
  const [chosen, choose] = useState<string>()
  const query = useSitePlan(env, project.product, project.targetVersionId, project)
  if (query.isLoading) return <Loading rows={2} />
  if (query.error) return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  const view = query.data
  const snapshot = view?.snapshot
  const targets = rows.filter((r) => r.action !== 'skip')
  const ids = new Set(targets.map((r) => r.paramSnapshotId || project.paramSnapshotId))
  if (!ids.size) ids.add(project.paramSnapshotId)
  if (
    !snapshot ||
    view?.envId !== env ||
    view.product !== project.product ||
    view.projectId !== project.id ||
    view.versionId !== project.targetVersionId ||
    snapshot.id !== project.paramSnapshotId ||
    snapshot.entries?.some((e) => !e.snapshotId || !ids.has(e.snapshotId))
  ) {
    return <Notice type="warning">{R.staleSnapshot}</Notice>
  }
  const mixed = ids.size > 1 || new Set(targets.map((r) => r.toVersionId)).size > 1
  const target = mixed ? (targets.find((r) => r.id === chosen) ?? targets[0]) : undefined
  const entries = (snapshot.entries ?? []).filter(
    (r) =>
      !target ||
      (r.snapshotId === (target.paramSnapshotId || snapshot.id) &&
        (!r.versionId || r.versionId === target.toVersionId) &&
        (!r.serviceName || r.serviceName === target.serviceName) &&
        (!r.targetKind || r.targetKind === target.targetKind)),
  )
  return (
    <>
      <SectionTitle>{R.frozenParameters}</SectionTitle>
      {target && (
        <Field label={R.snapshotTarget} help={R.snapshotHelp}>
          <Select<string>
            searchable
            aria-label={R.snapshotTarget}
            value={target.id}
            onChange={choose}
            options={targets.map((r) => ({
              value: r.id,
              label: [r.serviceName, r.target, r.toVersion].filter(Boolean).join(' · '),
            }))}
          />
        </Field>
      )}
      <DataTable<RedactedParamEntry>
        data={entries}
        query={LOADED}
        variant="inset"
        rowKey={(row) =>
          JSON.stringify([row.versionId, row.serviceName, row.targetKind, row.scope, row.key])
        }
        columns={[
          {
            key: 'key',
            title: P.paramCols.key,
            render: (_, row) => <OneLine mono value={row.key} />,
          },
          {
            key: 'service',
            title: P.paramCols.service,
            render: (_, row) => <OneLine value={row.serviceName || P.tabs.environment} />,
          },
          {
            key: 'value',
            title: P.paramCols.value,
            render: (_, row) =>
              row.sensitive ? <Tag>{P.sensitive}</Tag> : <OneLine mono value={row.value} />,
          },
        ]}
        empty={{ title: R.emptySnapshot }}
      />
    </>
  )
}

type Workspace = {
  env: string
  tab: string
  onTab: (tab: string) => void
  /** 选版本、切页签的那一行：和刷新、部署这些页面操作排在同一行 */
  head: ReactNode
} & (
  | { project: DeliveryProject; selected?: never; versions?: never }
  | {
      project?: never
      selected?: ProductVersionListItem
      versions: ReturnType<typeof useVersionPage>
    }
)
export function PlanWorkspace({ env, tab, onTab, head, project, selected, versions }: Workspace) {
  const perms = usePermissions(env)
  const canWrite =
    !perms.error &&
    perms.has('delivery.param:write') &&
    (!project || projectAllows(project, 'plan'))
  const activeVersionId = project?.targetVersionId ?? selected?.id ?? ''
  const product = project?.product ?? selected?.product ?? ''
  const projectId = project?.id
  const plan = useSitePlan(env, product, activeVersionId, project)
  const planQuery = !project && (versions.error || !versions.data) ? versions : plan
  const planReady = !!plan.data && !plan.data.snapshot && !planQuery.error
  const variant = project ? 'inset' : 'bare'
  const readRunning = perms.has('delivery.project:read') && !perms.error
  const runningSpecs = useRunningSpecs(env, product, tab === 'plan' && readRunning)
  const showGroups =
    tab === 'plan' && !!activeVersionId && !perms.error && perms.has('cmdb.asset:read')
  const dynamicGroups = useDynamicGroups(env, showGroups)
  const isParam = tab === 'environment' || tab === 'service'
  const [search, setSearch] = useState('')
  const [svcFilter, setSvcFilter] = useState<string | undefined>(undefined)

  const target = { env, product, versionId: activeVersionId, projectId }
  const [editor, setEditor] = useState<PlanEdit | null>(null)
  const draft = editor?.tab === tab && (canWrite || 'databases' in editor) ? editor : null
  const editBinding = draft && 'serviceName' in draft ? draft : null
  const editDatabase = draft && 'databases' in draft ? draft : null
  const editParam = draft && 'row' in draft ? draft.row : null
  const closeEditor = () => setEditor(null)
  const [paramForm] = Form.useForm<{ value: string }>()

  const changes = useDraftChanges(!!editParam)
  const planInvalidate = planInvalidations(env, product, projectId)
  const saveParam = useAction(
    (payload: Parameters<typeof saveSitePlan>[1]) => saveSitePlan(env, payload),
    {
      invalidate: planInvalidate,
      success: P.saved,
      form: paramForm,
      fieldMap: (f) => {
        const m = /^parameters\[\d+\]\.(.+)$/.exec(f)
        return m ? m[1] : undefined
      },
      onSuccess: closeEditor,
    },
  )

  const bindingBySvc = useMemo(
    () => new Map((plan.data?.bindings ?? []).map((b) => [b.serviceName, b])),
    [plan.data],
  )
  const runningBySvc = useMemo(
    () => new Map((runningSpecs.data ?? []).map((r) => [r.serviceName, r])),
    [runningSpecs.data],
  )
  const groupById = useMemo(
    () => new Map((dynamicGroups.data ?? []).map((g) => [g.id, g])),
    [dynamicGroups.data],
  )

  const services = useMemo(() => plan.data?.services ?? [], [plan.data])
  const manifest = useServiceManifest({
    env,
    product,
    projectId,
    rows: tab === 'plan' && planReady ? services : undefined,
    target: (r) =>
      r.targetKind === 'container' ? { service: r.name, version: activeVersionId } : undefined,
    readOnly: !!project && !projectAllows(project, 'plan'),
  })
  const cluster = useManifestCluster(
    env,
    tab === 'plan' && planReady && services.some((s) => s.targetKind === 'container'),
  )
  const databases = plan.data?.databases ?? []
  const databaseByName = new Map(databases.map((d) => [d.name, d]))
  const missing = databases.filter((d) => !d.registered).map((d) => d.name)
  const plannedSpec = (service: (typeof services)[number]) => {
    const spec = bindingBySvc.get(service.name)?.spec
    return spec && Object.keys(spec).length ? spec : service.defaultSpec
  }
  const serviceOptions = services.map(({ name }) => ({ value: name, label: name }))
  const planned = useMemo(
    () => (plan.data ? parameterRows(plan.data, isParam ? tab : undefined) : undefined),
    [isParam, tab, plan.data],
  )
  const mergedParams = useMemo(() => {
    if (!isParam) return planned
    const kw = search.trim().toLowerCase()
    return planned?.filter(
      (r) =>
        (tab !== 'service' || !svcFilter || r.service === svcFilter) &&
        (!kw || r.key.toLowerCase().includes(kw) || r.service.toLowerCase().includes(kw)),
    )
  }, [isParam, planned, tab, search, svcFilter])

  // 列表自动刷新时可能切到另一产品。保留已填内容，禁止把草稿提交到新规划。
  const stale =
    !!draft &&
    (!planReady ||
      draft.product !== product ||
      draft.versionId !== activeVersionId ||
      ('foundation' in draft
        ? draft.env !== env || draft.projectId !== projectId
        : 'row' in draft
          ? !planned?.some((r) => r.id === draft.row.id && r.updatedAt === draft.row.updatedAt)
          : 'databases' in draft
            ? draft.env !== env ||
              draft.projectId !== projectId ||
              JSON.stringify(databases) !== JSON.stringify(draft.databases)
            : !services.some((s) => s.name === draft.serviceName) ||
              draft.current?.updatedAt !== bindingBySvc.get(draft.serviceName)?.updatedAt))

  const paramCols: Column<ParameterRow>[] = [
    {
      key: 'k',
      title: P.paramCols.key,
      width: tab === 'service' ? 142 : 200,
      maxWidth: 280,
      render: (_, r) => <OneLine value={r.key} mono />,
    },
    ...(tab === 'service'
      ? [
          {
            key: 'svc',
            title: P.paramCols.service,
            width: 112,
            maxWidth: 192,
            dataIndex: 'service' as const,
          },
        ]
      : []),
    {
      key: 'val',
      title: P.paramCols.value,
      render: (_, r) =>
        r.missing && !r.value ? (
          <StatusDot tone="warning">{P.needed}</StatusDot>
        ) : r.sensitive && r.hasValue ? (
          <StatusDot tone="success">{P.sensitive}</StatusDot>
        ) : r.value ? (
          <OneLine value={r.value} mono />
        ) : (
          <span className="text-muted-foreground">{P.notSet}</span>
        ),
    },
    {
      key: 'src',
      title: P.paramCols.source,
      optional: true,
      width: TIME_WIDTH,
      render: (_, r) => (
        <div className="flex flex-col items-start leading-5">
          {r.foundationStackId && perms.has('deploy.record:read') ? (
            <NameLink to={deploymentRecordHref(env, 'stack', r.foundationStackId)}>
              {r.source}
            </NameLink>
          ) : (
            r.source || msg.common.empty
          )}
          {r.source && r.updatedAt && (
            <Hint>
              <Time value={r.updatedAt} />
            </Hint>
          )}
        </div>
      ),
    },
    {
      key: 'ops',
      title: P.paramCols.actions,
      width: 80,
      render: (_, r) => (
        <RowActions
          actions={[
            canWrite
              ? {
                  key: 'edit',
                  label: P.edit,
                  onClick: () => {
                    paramForm.setFieldsValue({ value: r.sensitive ? '' : (r.value ?? '') })
                    setEditor({ ...target, tab: r.scope, row: r })
                  },
                }
              : false,
          ]}
        />
      ),
    },
  ]

  const issues = [
    ...(missing.length ? [P.databasePending(missing)] : []),
    ...(plan.data?.validationErrors ?? []),
    ...services.map((s) => s.targetIssue).filter(Boolean),
  ]
  const outdated =
    !project && readRunning
      ? (plan.data?.outdated ?? []).filter((s) => s.versionId === activeVersionId)
      : []
  const names = outdated.map((s) => s.service)
  const notices = [
    issues.length > 0 && P.validation(issues.join(msg.common.listSep)),
    names.length > 0 &&
      P.outdated(
        P.andMore([...new Set(outdated.flatMap((s) => s.changed))], P.paramUnit),
        P.andMore(names, P.serviceUnit),
      ),
  ].filter(Boolean)
  // 还没填的参数在哪一页，就从提示里直接过去
  const unfilled = useMemo(
    () => (plan.data ? parameterRows(plan.data).find((r) => r.missing && !r.value)?.scope : ''),
    [plan.data],
  )
  const validationNotice =
    planReady && !plan.isFetching && notices.length ? (
      <Notice
        type="warning"
        action={
          issues.length > 0 &&
          unfilled &&
          unfilled !== tab && (
            <Button variant="outline" size="sm" onClick={() => onTab(unfilled)}>
              {P.fill}
            </Button>
          )
        }
      >
        {notices.length > 1 ? notices.map((text, i) => <div key={i}>{text}</div>) : notices}
      </Notice>
    ) : planReady && project && !services.length ? (
      <Notice>{D.emptyPlan}</Notice>
    ) : undefined
  const suggested = useMemo(() => mergedParams?.filter((r) => r.configSource), [mergedParams])
  const confirm = useConfirm()
  const review = useRef<AbortController | null>(null)
  useLayoutEffect(
    () => () => {
      review.current?.abort()
    },
    [env, product, projectId, activeVersionId, canWrite, planReady, suggested],
  )
  function adopt() {
    if (!suggested?.length || !canWrite || !planReady || saveParam.isPending) return
    const controller = new AbortController()
    review.current = controller
    void confirm({
      title: P.adoptTitle,
      okText: P.adopt,
      signal: controller.signal,
      content: (
        <div className="flex min-w-0 flex-col gap-4">
          <p>{P.adoptHint(product)}</p>
          <DescriptionList
            columns={1}
            items={suggested.map((r) => ({
              key: r.id,
              label: [r.service || P.tabs.environment, r.key].join(msg.common.titleSep),
              value: <Mono>{r.value}</Mono>,
              hint: r.configSource && P.fromConfig(r.configSource.revision, r.configSource.service),
            }))}
          />
        </div>
      ),
      onOk: () =>
        saveParam.mutate({
          product,
          versionId: activeVersionId,
          projectId,
          parameters: suggested.map((r) => parameterInput(r, r.value)),
        }),
    })
  }
  const showDatabases = tab === 'plan' && databases.length > 0
  const showSuggestions = canWrite && !!suggested?.length
  const foundations = plan.data?.foundations?.filter(
    (f) =>
      !isParam ||
      mergedParams?.some(
        (r) => r.service === (f.service ?? '') && Object.keys(f.values).includes(r.key),
      ),
  )
  const showFoundations = canWrite && !!foundations?.length
  // 参数还没填、又没有能直接采用的实例：数据库、缓存的地址要先有服务，指一条去准备的路
  const prepare =
    isParam &&
    canWrite &&
    !showFoundations &&
    perms.has('deploy.template:read') &&
    !!planned?.some((r) => r.missing && !r.value)
  const deploy =
    selected &&
    !selected.disabledAt &&
    !plan.isFetching &&
    projectLink(env, perms, { versionId: selected.id, services: names })
  const headToolbar: ToolbarProps = {
    lead: head,
    actions:
      planReady && (showDatabases || showSuggestions || showFoundations || prepare || deploy) ? (
        <>
          {showDatabases && (
            <Button
              variant="outline"
              onClick={() => setEditor({ ...target, tab: 'plan', databases })}
            >
              {P.databasePlan(missing.length)}
            </Button>
          )}
          {showDatabases &&
            canWrite &&
            missing.length > 0 &&
            perms.all('env.settings:read', 'env.settings:write') && (
              <RegisterConnection key={JSON.stringify(target)} env={env} names={missing} />
            )}
          {showFoundations && (
            <Button
              variant="outline"
              disabled={saveParam.isPending || plan.isFetching}
              onClick={() => setEditor({ ...target, tab, foundation: true })}
            >
              {F.choose}
            </Button>
          )}
          {prepare && (
            <Button variant="outline" asChild>
              <Link to={envHref(env, 'apps/templates/software')}>{F.prepare}</Link>
            </Button>
          )}
          {showSuggestions && (
            <Button variant="outline" disabled={saveParam.isPending} onClick={adopt}>
              {P.adoptCount(suggested.length)}
            </Button>
          )}
          {deploy}
        </>
      ) : undefined,
    updatedAt: plan.dataUpdatedAt,

    onRefresh: () => {
      if (!project) void versions.refetch()
      if (activeVersionId) {
        void plan.refetch()
        if (tab === 'plan' && readRunning) void runningSpecs.refetch()
      }
    },
    refreshing: (!project && versions.isFetching) || plan.isFetching || runningSpecs.isFetching,
  }
  const paramToolbar: ToolbarProps = {
    search: { value: search, onChange: setSearch, placeholder: P.search },
    filters:
      tab === 'service'
        ? [
            {
              key: 'svc',
              label: P.services,
              value: svcFilter,
              onChange: setSvcFilter,
              options: serviceOptions,
            },
          ]
        : [],
  }

  if (plan.data?.snapshot) return <Notice type="warning">{R.staleSnapshot}</Notice>
  return (
    <>
      {/* 工程里的表格不留左右边，这一行也顶到边上 */}
      <div className={project && '-my-2.5'}>
        <Toolbar {...headToolbar} inset={!!project} />
      </div>
      {project && canWrite && <Hint>{D.shared}</Hint>}
      <ClusterNotice cluster={cluster} canPlan={canWrite} />
      {tab === 'plan' ? (
        <DataTable
          variant={variant}
          notice={validationNotice}
          columns={[
            {
              key: 'svc',
              title: P.planCols.service,
              width: 140,
              maxWidth: 240,
              render: (_, r) => (
                <div className="flex min-w-0 flex-col leading-5">
                  <div className="truncate">
                    <OneLine value={r.name} />
                  </div>
                  <Hint className="truncate">
                    {[
                      tierLabel(r.tier),
                      labelOf(
                        V.mode,
                        r.targetKind === 'external' ? 'none' : r.targetKind,
                        'delivery.deployMode',
                      ),
                    ].join(msg.common.titleSep)}
                  </Hint>
                </div>
              ),
            },
            {
              key: 'hosts',
              title: P.planCols.hosts,
              render: (_, r) => {
                const binding = bindingBySvc.get(r.name)
                switch (r.targetKind) {
                  case 'database': {
                    const d = databaseByName.get(r.connection ?? '')
                    return (
                      <div className="flex min-w-0 flex-col items-start leading-5">
                        <div className="max-w-full truncate">
                          <OneLine value={d?.connection ?? r.connection} />
                        </div>
                        {r.sqlFile && (
                          <Hint className="max-w-full truncate">
                            <OneLine value={r.sqlFile} />
                          </Hint>
                        )}
                        {d && !d.registered && (
                          <StatusDot tone="warning">{R.databaseMissing}</StatusDot>
                        )}
                      </div>
                    )
                  }
                  case 'container':
                    return (
                      <div className="flex min-w-0 items-center gap-2">
                        <span className="min-w-0 truncate">
                          <OneLine value={r.containerManifest || P.containerTarget} />
                        </span>
                        {manifest.button(r)}
                      </div>
                    )
                  case 'external':
                    return msg.common.empty
                  default:
                    return (
                      <div className="flex flex-wrap items-center gap-1">
                        <BindingHosts
                          binding={binding}
                          groupName={(id) => groupById.get(id)?.name}
                        />
                        {binding?.port ? (
                          <Hint>
                            <Digits>
                              {P.port} {binding.port}
                            </Digits>
                          </Hint>
                        ) : null}
                      </div>
                    )
                }
              },
            },
            {
              key: 'plan',
              title: P.specCols.planned,
              width: 148,
              maxWidth: 260,
              render: (_, r) => {
                const binding = bindingBySvc.get(r.name)
                if (r.targetKind === 'database' || r.targetKind === 'external')
                  return msg.common.empty
                const spec = plannedSpec(r)
                const count = binding?.replicas || r.defaultReplicas || 1
                const summary = resourceSummary(spec)
                const total = resourceSummary(spec, count)
                return (
                  <SpecCell
                    count={P.instances(count)}
                    spec={summary}
                    title={total && R.total + ' ' + total}
                  />
                )
              },
            },
            {
              key: 'run',
              title: P.specCols.running,
              width: 120,
              maxWidth: 260,
              render: (_, r) => {
                if (!readRunning || r.targetKind === 'database' || r.targetKind === 'external')
                  return msg.common.empty
                if (runningSpecs.error)
                  return <span className="text-destructive">{R.runningFailed}</span>
                if (runningSpecs.isPending) return msg.common.loading
                const run = runningBySvc.get(r.name)
                if (!run) return <span className="text-muted-foreground">{P.noRunningSpec}</span>
                const summary = run.mixed ? R.mixed : resourceSummary(run.runningSpec)
                const same = !run.mixed && !!summary && summary === resourceSummary(plannedSpec(r))
                return (
                  <SpecCell
                    count={P.instances(run.runningReplicas)}
                    spec={same ? R.sameAsPlan : summary}
                    title={summary}
                    warning={run.mixed}
                  />
                )
              },
            },
            {
              key: 'ops',
              title: P.paramCols.actions,
              width: 82,
              render: (_, r) => (
                <RowActions
                  actions={[
                    canWrite && (r.targetKind === 'host' || r.targetKind === 'container')
                      ? {
                          key: 'ed',
                          label: P.editBinding,
                          onClick: () =>
                            setEditor({
                              ...target,
                              tab: 'plan',
                              serviceName: r.name,
                              targetKind: r.targetKind === 'container' ? 'container' : 'host',
                              selectable: r.selectable,
                              defaultReplicas: r.defaultReplicas,
                              defaults: r.defaultSpec,
                              current: bindingBySvc.get(r.name),
                            }),
                        }
                      : false,
                  ]}
                />
              ),
            },
          ]}
          data={planReady ? services : undefined}
          rowKey={(r) => r.name}
          query={planQuery}
          empty={{ title: msg.delivery.scene.noServices }}
        />
      ) : (
        <DataTable<ParameterRow>
          variant={variant}
          toolbar={paramToolbar}
          notice={validationNotice}
          columns={paramCols}
          data={planReady ? mergedParams : undefined}
          rowKey={(r) => r.id}
          query={planQuery}
          empty={{ title: P.empty }}
        />
      )}
      {manifest.dialog}
      <FormDrawer
        open={!!editParam}
        error={stale ? R.stale : undefined}
        submitDisabled={stale}
        dirty={changes.dirty}
        title={editParam ? P.editTitle(editParam.key) : ''}
        size={480}
        submitting={saveParam.isPending}
        onClose={closeEditor}
        onSubmit={() => paramForm.submit()}
      >
        <Form
          form={paramForm}
          disabled={stale}
          onValuesChange={changes.markDirty}
          scrollToFirstError
          onFinish={(v) => {
            if (!editParam || stale || saveParam.isPending) return
            saveParam.mutate({
              product,
              versionId: activeVersionId,
              projectId,
              parameters: [parameterInput(editParam, v.value ?? '')],
            })
          }}
        >
          <Form.Item
            name="value"
            label={P.value}
            extra={
              editParam?.sensitive
                ? P.sensitiveHelp
                : editParam?.foundationStackId
                  ? F.edit
                  : editParam?.configSource
                    ? P.fromConfig(editParam.configSource.revision, editParam.configSource.service)
                    : undefined
            }
          >
            {editParam?.sensitive ? <PasswordInput /> : <Input />}
          </Form.Item>
        </Form>
      </FormDrawer>
      {draft && 'foundation' in draft && (
        <UseFoundation
          {...draft}
          options={stale ? [] : (foundations ?? [])}
          close={closeEditor}
          disabled={stale || saveParam.isPending || plan.isFetching}
        />
      )}
      {editDatabase && (
        <DatabaseBindings
          draft={editDatabase}
          services={services}
          close={closeEditor}
          readOnly={!canWrite}
          stale={stale}
        />
      )}
      {editBinding && (
        <ServicePlanEditor
          draft={editBinding}
          unplanned={services.filter((s) => !bindingBySvc.has(s.name))}
          groups={
            showGroups
              ? (dynamicGroups.data ?? []).map((g) => ({ value: g.id, label: g.name }))
              : undefined
          }
          close={closeEditor}
          stale={stale}
        />
      )}
    </>
  )
}
