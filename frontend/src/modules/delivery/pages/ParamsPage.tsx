// 工程参数。部署目标与资源规格在同一条绑定中共同保存。
import { useMemo, useState } from 'react'
import { hueOf } from '@/lib/kind'
import { useCursorPager, useListState } from '@/lib/list'
import { useNavigate } from '@/lib/router'
import { resourceSummary, revisionLabel } from '../specFields'
import R from '../planMessages.json'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { useDynamicGroups } from '@/lib/query/hosts'
import {
  saveSitePlan,
  useDeliveryParamHistory,
  useEnvVersions,
  useProductVersion,
  useRunningSpecs,
  useSitePlan,
  type ParamHistoryEntry,
} from '../api'
import { parameterRows, type ParameterRow } from '../parameterDisplay'
import { labelOf } from '@/lib/status'
import { BindingHosts } from '../sections/BindingHosts'
import { ServicePlanEditor, type SpecDraft } from '../sections/ServicePlanEditor'
import { deploymentTarget } from '../deploymentTarget'
import {
  Button,
  type Column,
  DataTable,
  EmptyState,
  type FilterDef,
  Form,
  FormDrawer,
  useDraftChanges,
  Input,
  Mono,
  Notice,
  Panel,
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
const encryptedValue = <Tag>{P.sensitive}</Tag>
function historyValue(row: ParamHistoryEntry, value?: string) {
  if (!value) return msg.common.empty
  if (row.sensitive) return encryptedValue
  const label =
    row.category === 'spec' && row.paramKey === R.resourceKey ? revisionLabel(value) : value
  return (
    <span title={label}>
      <Mono>{label ?? msg.common.empty}</Mono>
    </span>
  )
}

type PlanEdit =
  | (SpecDraft & { tab: 'plan' })
  | (Pick<SpecDraft, 'product' | 'versionId'> & { tab: ParameterRow['scope']; row: ParameterRow })

function ParamHistory({ env }: { env: string }) {
  const list = useListState({ filterKeys: ['category'] })
  const category = list.filters.category
  const history = useDeliveryParamHistory(env, {
    category,
    q: list.q || undefined,
    before: list.before || undefined,
  })
  const pager = useCursorPager(list, history.data?.nextCursor)
  // 默认列在 1280 宽下放得下（DESIGN.md「表格」）：参数名占剩余宽度，变更前后的值定宽省略，悬停看全文
  const historyCols: Column<ParamHistoryEntry>[] = [
    {
      key: 'at',
      title: P.historyCols.at,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    {
      key: 'cat',
      title: P.historyCols.category,
      width: 104,
      render: (_, r) => (
        <Tag hue={hueOf('param', r.category)}>
          {labelOf(P.historyCategory, r.category, 'delivery.paramCategory')}
        </Tag>
      ),
    },
    {
      key: 'sc',
      title: P.historyCols.scope,
      width: 116,
      maxWidth: 200,
      render: (_, r) =>
        r.serviceName ||
        (r.scope === 'environment' ? P.tabs.environment : r.scope || msg.common.empty),
    },
    { key: 'k', title: P.historyCols.key, render: (_, r) => <Mono>{r.paramKey}</Mono> },
    {
      key: 'act',
      title: P.historyCols.action,
      width: 72,
      render: (_, r) => (
        <Tag hue={hueOf('change', r.action)}>
          {labelOf(P.historyAction, r.action, 'delivery.paramAction')}
        </Tag>
      ),
    },
    {
      key: 'old',
      title: P.historyCols.oldValue,
      width: 120,
      maxWidth: 300,
      ellipsis: true,
      render: (_, r) => historyValue(r, r.oldValue),
    },
    {
      key: 'new',
      title: P.historyCols.newValue,
      width: 120,
      maxWidth: 300,
      ellipsis: true,
      render: (_, r) => historyValue(r, r.newValue),
    },
    {
      key: 'actor',
      title: P.historyCols.actor,
      width: 104,
      render: (_, r) => r.actorName || r.actorId || msg.common.empty,
    },
  ]

  return (
    <DataTable<ParamHistoryEntry>
      id="delivery.paramHistory"
      toolbar={{
        search: { value: list.q, onChange: list.setQ, placeholder: P.search },
        filters: [
          {
            key: 'cat',
            label: P.historyCols.category,
            value: category,
            onChange: (v) => list.setFilter('category', v),
            options: [
              { value: 'site_plan', label: P.historyCategory.site_plan },
              { value: 'spec', label: P.historyCategory.spec },
            ],
          },
        ],
        filtered: list.filtered,
        onReset: list.reset,
        updatedAt: history.dataUpdatedAt,
        onRefresh: () => void history.refetch(),
        refreshing: history.isFetching,
      }}
      variant="bare"
      columns={historyCols}
      data={history.data?.items}
      rowKey={(r) => r.id}
      query={history}
      cursor={pager}
      empty={{ title: P.historyEmpty, description: P.historyEmptyDesc }}
    />
  )
}

export function ParamsPage({ tab = 'plan' }: { tab?: string }) {
  const env = useRequiredEnvId()
  return <ParamsWorkspace key={env} env={env} tab={tab} />
}

function ParamsWorkspace({ env, tab }: { env: string; tab: string }) {
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const canWrite = !perms.error && perms.has('delivery.param:write')
  const needsPlan = tab !== 'history'
  const versions = useEnvVersions(env, needsPlan)
  const [selectedVersionId, setSelectedVersionId] = useState<string>('')
  const selected = needsPlan
    ? (versions.data?.find((v) => v.id === selectedVersionId) ?? versions.data?.[0])
    : undefined
  const activeVersionId = selected?.id ?? ''
  const product = selected?.product ?? ''
  const versionDetail = useProductVersion(activeVersionId || undefined)
  const plan = useSitePlan(env, product, activeVersionId, !!activeVersionId)
  const planQuery =
    versions.error || !versions.data
      ? versions
      : versionDetail.error || !versionDetail.data
        ? versionDetail
        : plan
  const planReady = !!versionDetail.data && !!plan.data && !planQuery.error
  const runningSpecs = useRunningSpecs(env, product, tab === 'plan' && !!product)
  const showGroups =
    tab === 'plan' && !!activeVersionId && !perms.error && perms.has('cmdb.asset:read')
  const dynamicGroups = useDynamicGroups(env, showGroups)
  const isParam = tab === 'environment' || tab === 'service'
  const [search, setSearch] = useState('')
  const [svcFilter, setSvcFilter] = useState<string | undefined>(undefined)

  const target = { env, product, versionId: activeVersionId }
  const [editor, setEditor] = useState<PlanEdit | null>(null)
  const draft = canWrite && editor?.tab === tab ? editor : null
  const editBinding = draft?.tab === 'plan' ? draft : null
  const editParam = draft && 'row' in draft ? draft.row : null
  const closeEditor = () => setEditor(null)
  const [paramForm] = Form.useForm<{ value: string }>()

  const changes = useDraftChanges(!!editParam)
  const planInvalidate = [
    [env, 'delivery', 'site-plan', product],
    [env, 'delivery', 'param-history'],
  ] as const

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

  const services = useMemo(() => versionDetail.data?.services ?? [], [versionDetail.data])
  const serviceOptions = services.map(({ name }) => ({ value: name, label: name }))
  const planned = useMemo(
    () =>
      isParam && versionDetail.data && plan.data
        ? parameterRows(tab, versionDetail.data, plan.data)
        : undefined,
    [isParam, tab, plan.data, versionDetail.data],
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

  const base = envHref(env, 'delivery/params')

  // 产品版本决定整页的服务清单：放在工具栏最左端，不可清空（页面设计「工程参数」）
  const versionFilter: FilterDef[] = activeVersionId
    ? [
        {
          key: 'version',
          label: P.version,
          required: true,
          width: 240,
          value: activeVersionId,
          onChange: (v) => {
            if (v) setSelectedVersionId(v)
          },
          options: (versions.data ?? []).map((v) => ({
            value: v.id,
            label: `${v.product} · ${v.version}`,
          })),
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
            canWrite && !r.generated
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
  const validationNotice = validationErrors.length ? (
    <Notice type="warning">{P.validation(validationErrors.join(msg.common.listSep))}</Notice>
  ) : undefined
  const sharedToolbar: ToolbarProps = {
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
      void versions.refetch()
      if (activeVersionId) {
        void versionDetail.refetch()
        void plan.refetch()
        if (tab === 'plan') void runningSpecs.refetch()
      }
    },
    refreshing:
      versions.isFetching || versionDetail.isFetching || plan.isFetching || runningSpecs.isFetching,
  }

  const showPlanned = !!activeVersionId || versions.isLoading || !!versions.error
  return (
    <Panel
      padding="none"
      tabs={{
        active: tab,
        items: [
          { key: 'plan', label: P.tabs.plan, to: base },
          { key: 'environment', label: P.tabs.environment, to: `${base}/environment` },
          { key: 'service', label: P.tabs.service, to: `${base}/service` },
          { key: 'history', label: P.tabs.history, to: `${base}/history` },
        ],
      }}
    >
      {tab === 'history' ? (
        <ParamHistory env={env} />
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
          variant="bare"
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
                  deploymentTarget(r, bindingBySvc.get(r.name)),
                  'delivery.deployMode',
                ),
            },
            {
              key: 'hosts',
              title: P.planCols.hosts,
              render: (_, r) => {
                const binding = bindingBySvc.get(r.name)
                switch (deploymentTarget(r, binding)) {
                  case 'database':
                    return <Mono>{P.databaseTarget(r.connection ?? '', r.sqlFile ?? '')}</Mono>
                  case 'container':
                    return <Mono>{r.containerManifest || P.containerTarget}</Mono>
                  case 'none':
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
                if (r.deployMode === 'database' || r.deployMode === 'none') return msg.common.empty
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
                    canWrite && r.deployMode !== 'none' && r.deployMode !== 'database'
                      ? {
                          key: 'ed',
                          label: P.editBinding,
                          onClick: () =>
                            setEditor({
                              ...target,
                              tab: 'plan',
                              serviceName: r.name,
                              mode:
                                r.deployMode === 'dual'
                                  ? 'dual'
                                  : r.deployMode === 'container'
                                    ? 'container'
                                    : 'host',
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
          variant="bare"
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
              parameters: [
                {
                  key: editParam.key,
                  scope: editParam.scope,
                  service: editParam.service,
                  value: v.value ?? '',
                  sensitive: editParam.sensitive,
                },
              ],
            })
          }}
        >
          <Form.Item
            name="value"
            label={P.value}
            extra={editParam?.sensitive ? P.sensitiveHelp : undefined}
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
    </Panel>
  )
}
