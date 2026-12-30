// 工程参数。部署目标与资源规格在同一条绑定中共同保存。
import { useLayoutEffect, useMemo, useRef, useState } from 'react'
import { hueOf } from '@/lib/kind'
import { useNavigate } from '@/lib/router'
import { resourceSummary } from '../specFields'
import R from '../planMessages.json'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { useDynamicGroups } from '@/lib/query/hosts'
import {
  saveSitePlan,
  planInvalidations,
  useEnvVersions,
  type DeliveryProject,
  useRunningSpecs,
  useSitePlan,
} from '../api'
import { parameterInput, parameterRows, type ParameterRow } from '../parameterDisplay'
import { labelOf } from '@/lib/status'
import { BindingHosts } from './BindingHosts'
import { ServicePlanEditor, type SpecDraft } from './ServicePlanEditor'
import { projectAllows } from '../util'
import {
  Button,
  type Column,
  DataTable,
  DescriptionList,
  useConfirm,
  EmptyState,
  type FilterDef,
  Form,
  FormDrawer,
  useDraftChanges,
  Input,
  Mono,
  Notice,
  Segmented,
  Select,
  PasswordInput,
  RowActions,
  StatusDot,
  Tag,
  Time,
  TIME_WIDTH,
  type ToolbarProps,
} from '@/kit'

const P = msg.delivery.params
const V = msg.delivery.versions
type PlanEdit =
  | (SpecDraft & { tab: 'plan' })
  | (Pick<SpecDraft, 'product' | 'versionId'> & { tab: ParameterRow['scope']; row: ParameterRow })

const D = msg.delivery.sitePlan
export function PlanningTabs({
  tab,
  onChange,
  history = false,
}: {
  tab: string
  onChange: (value: string) => void
  history?: boolean
}) {
  return (
    <Segmented
      value={tab}
      onChange={onChange}
      options={[
        { value: 'plan', label: P.tabs.plan },
        { value: 'environment', label: P.tabs.environment },
        { value: 'service', label: P.tabs.service },
        ...(history ? [{ value: 'history', label: P.tabs.history }] : []),
      ]}
    />
  )
}

export function ProjectPlanning({ env, project }: { env: string; project: DeliveryProject }) {
  const [tab, setTab] = useState('plan')
  const perms = usePermissions(env)
  if (!project.targetVersionId) return <Notice>{D.noVersion}</Notice>
  if (perms.loading) return <Notice>{msg.common.loading}</Notice>
  if (perms.error || !perms.has('delivery.param:read')) return <Notice>{D.noRead}</Notice>
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <PlanningTabs tab={tab} onChange={setTab} />
      <PlanWorkspace env={env} tab={tab} project={project} />
    </div>
  )
}

export function PlanWorkspace({
  env,
  tab,
  project,
  selectedVersionId,
  setSelectedVersionId,
}: {
  env: string
  tab: string
  project?: DeliveryProject
  selectedVersionId?: string
  setSelectedVersionId?: (id: string) => void
}) {
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const canWrite =
    !perms.error &&
    perms.has('delivery.param:write') &&
    (!project || projectAllows(project, 'plan'))
  const versions = useEnvVersions(env, !project)
  const selected = selectedVersionId
    ? versions.data?.find((v) => v.id === selectedVersionId)
    : versions.data?.length === 1
      ? versions.data[0]
      : undefined
  const activeVersionId = project?.targetVersionId ?? selected?.id ?? ''
  const product = project?.product ?? selected?.product ?? ''
  const projectId = project?.id
  const plan = useSitePlan(env, product, activeVersionId, project)
  const planQuery = !project && (versions.error || !versions.data) ? versions : plan
  const planReady = !!plan.data && !planQuery.error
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
  const draft = canWrite && editor?.tab === tab ? editor : null
  const editBinding = draft?.tab === 'plan' ? draft : null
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
  const serviceOptions = services.map(({ name }) => ({ value: name, label: name }))
  const planned = useMemo(
    () => (isParam && plan.data ? parameterRows(tab, plan.data) : undefined),
    [isParam, tab, plan.data],
  )
  const mergedParams = useMemo(() => {
    const kw = search.trim().toLowerCase()
    return planned?.filter(
      (r) =>
        (tab !== 'service' || !svcFilter || r.service === svcFilter) &&
        (!kw || r.key.toLowerCase().includes(kw) || r.service.toLowerCase().includes(kw)),
    )
  }, [planned, tab, search, svcFilter])

  // 列表自动刷新时可能切到另一产品。保留已填内容，禁止把草稿提交到新规划。
  const stale =
    !!draft &&
    (!planReady ||
      draft.product !== product ||
      draft.versionId !== activeVersionId ||
      ('row' in draft
        ? !planned?.some((r) => r.id === draft.row.id && r.updatedAt === draft.row.updatedAt)
        : !services.some((s) => s.name === draft.serviceName) ||
          draft.current?.updatedAt !== bindingBySvc.get(draft.serviceName)?.updatedAt))

  // 产品版本决定整页的服务清单：放在工具栏最左端，不可清空（页面设计「工程参数」）
  const versionOptions = (versions.data ?? []).map((v) => ({
    value: v.id,
    label: `${v.product} · ${v.version}`,
  }))
  const versionFilter: FilterDef[] =
    !project && activeVersionId
      ? [
          {
            key: 'version',
            label: P.version,
            required: true,
            width: 240,
            value: activeVersionId,
            onChange: (v) => {
              if (v) setSelectedVersionId?.(v)
            },
            searchable: true,
            options: versionOptions,
          },
        ]
      : []

  const paramCols: Column<ParameterRow>[] = [
    {
      key: 'k',
      title: P.paramCols.key,
      width: tab === 'service' ? 156 : 200,
      maxWidth: 280,
      render: (_, r) => <Mono>{r.key}</Mono>,
    },
    ...(tab === 'service'
      ? [{ key: 'svc', title: P.paramCols.service, width: 150, dataIndex: 'service' as const }]
      : []),
    {
      key: 'val',
      title: P.paramCols.value,
      render: (_, r) =>
        r.sensitive ? (
          <StatusDot tone={r.hasValue ? 'success' : 'neutral'}>
            {r.hasValue ? P.sensitive : P.notSet}
          </StatusDot>
        ) : r.value ? (
          <Mono>{r.value}</Mono>
        ) : (
          <span className="text-muted-foreground">{P.notSet}</span>
        ),
    },
    {
      key: 'src',
      title: P.paramCols.source,
      width: 132,
      render: (_, r) => (r.source ? <Tag>{r.source}</Tag> : msg.common.empty),
    },
    {
      key: 'upd',
      title: P.paramCols.updatedAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
    {
      key: 'ops',
      title: P.paramCols.actions,
      width: 100,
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

  const validationErrors = plan.data?.validationErrors ?? []
  const missingTargets = services.filter(
    (s) =>
      s.targetKind === 'host' &&
      !bindingBySvc.get(s.name)?.hosts?.length &&
      !bindingBySvc.get(s.name)?.groupHosts?.length,
  )
  const issues = [
    ...validationErrors,
    ...(missingTargets.length
      ? [D.missingTargets(missingTargets.map((s) => s.name).join(msg.common.listSep))]
      : []),
  ]
  const validationNotice =
    planReady && !plan.isFetching ? (
      issues.length ? (
        <Notice type="warning">{P.validation(issues.join(msg.common.listSep))}</Notice>
      ) : project ? (
        <Notice type={services.length ? 'success' : 'info'}>
          {services.length ? D.allGood : D.emptyPlan}
        </Notice>
      ) : undefined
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
        <div className="flex min-w-0 flex-col gap-3">
          <p>{P.adoptHint(product)}</p>
          <DescriptionList
            columns={1}
            items={suggested.map((r) => ({
              key: r.id,
              label: [r.service, r.key].filter(Boolean).join(msg.common.titleSep),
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
  const sharedToolbar: ToolbarProps = {
    actions:
      canWrite && planReady && suggested?.length ? (
        <Button disabled={saveParam.isPending} onClick={adopt}>
          {P.adoptCount(suggested.length)}
        </Button>
      ) : undefined,
    search: isParam ? { value: search, onChange: setSearch, placeholder: P.search } : undefined,
    filters: [
      ...versionFilter,
      ...(tab === 'service'
        ? [
            {
              key: 'svc',
              label: P.services,
              value: svcFilter,
              onChange: setSvcFilter,
              options: serviceOptions,
            },
          ]
        : []),
    ],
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

  const showPlanned = !!activeVersionId || versions.isLoading || !!versions.error
  return (
    <>
      {project && canWrite && <div className="text-13 text-muted-foreground">{D.shared}</div>}
      {!showPlanned && selectedVersionId ? (
        <EmptyState
          title={D.unavailable}
          action={<Button onClick={() => setSelectedVersionId?.('')}>{D.reselect}</Button>}
        />
      ) : !showPlanned && versionOptions.length ? (
        <EmptyState
          title={P.selectVersion}
          action={
            <Select
              searchable
              className="min-w-[16rem]"
              aria-label={P.version}
              placeholder={P.version}
              options={versionOptions}
              onChange={(v) => setSelectedVersionId?.(v)}
            />
          }
        />
      ) : !showPlanned ? (
        <EmptyState
          title={P.noVersionTitle}
          description={P.noVersionDesc}
          action={
            <Button onClick={() => navigate(envHref(env, 'delivery/versions'))}>
              {P.goVersions}
            </Button>
          }
        />
      ) : tab === 'plan' ? (
        <DataTable
          variant={variant}
          toolbar={sharedToolbar}
          notice={validationNotice}
          columns={[
            { key: 'svc', title: P.planCols.service, dataIndex: 'name' },
            {
              key: 'tier',
              title: P.planCols.tier,
              width: 76,
              render: (_, r) => <Tag hue={hueOf('tier', r.tier)}>{r.tier}</Tag>,
            },
            {
              key: 'mode',
              title: P.planCols.mode,
              width: 108,
              render: (_, r) =>
                labelOf(
                  V.mode,
                  r.targetKind === 'external' ? 'none' : r.targetKind,
                  'delivery.deployMode',
                ),
            },
            {
              key: 'hosts',
              title: P.planCols.hosts,
              render: (_, r) => {
                const binding = bindingBySvc.get(r.name)
                switch (r.targetKind) {
                  case 'database':
                    return <Mono>{P.databaseTarget(r.connection ?? '', r.sqlFile ?? '')}</Mono>
                  case 'container':
                    return <Mono>{r.containerManifest || P.containerTarget}</Mono>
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
                          <Tag>
                            {P.port} {binding.port}
                          </Tag>
                        ) : null}
                      </div>
                    )
                }
              },
            },
            {
              key: 'plan',
              title: P.specCols.planned,
              ellipsis: true,
              render: (_, r) => {
                const binding = bindingBySvc.get(r.name)
                if (r.targetKind === 'database' || r.targetKind === 'external')
                  return msg.common.empty
                const spec = Object.keys(binding?.spec ?? {}).length ? binding?.spec : r.defaultSpec
                const count = binding?.replicas || r.defaultReplicas || 1
                const summary = resourceSummary(spec)
                const total = resourceSummary(spec, count)
                const label = [P.instances(count), summary]
                  .filter(Boolean)
                  .join(msg.common.titleSep)
                return (
                  <span title={total ? label + msg.common.titleSep + R.total + ' ' + total : label}>
                    {label}
                  </span>
                )
              },
            },
            {
              key: 'run',
              title: P.specCols.running,
              ellipsis: true,
              render: (_, r) => {
                if (!readRunning || r.targetKind === 'database' || r.targetKind === 'external')
                  return msg.common.empty
                if (runningSpecs.error)
                  return <span className="text-destructive">{R.runningFailed}</span>
                if (runningSpecs.isPending) return msg.common.loading
                const run = runningBySvc.get(r.name)
                if (!run) return <span className="text-muted-foreground">{P.noRunningSpec}</span>
                const summary = run.mixed ? R.mixed : resourceSummary(run.runningSpec)
                const count = P.instances(run.runningReplicas)
                const text = summary ? count + msg.common.titleSep + summary : count
                return (
                  <span className={run.mixed ? 'text-warning' : undefined} title={text}>
                    {text}
                  </span>
                )
              },
            },
            {
              key: 'ops',
              title: P.paramCols.actions,
              width: 112,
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
          toolbar={sharedToolbar}
          notice={validationNotice}
          columns={paramCols}
          data={planReady ? mergedParams : undefined}
          rowKey={(r) => r.id}
          query={planQuery}
          empty={{ title: P.empty }}
        />
      )}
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
                : editParam?.configSource
                  ? P.fromConfig(editParam.configSource.revision, editParam.configSource.service)
                  : undefined
            }
          >
            {editParam?.sensitive ? <PasswordInput /> : <Input />}
          </Form.Item>
        </Form>
      </FormDrawer>
      {editBinding && (
        <ServicePlanEditor
          draft={editBinding}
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
