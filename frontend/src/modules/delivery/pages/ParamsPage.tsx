// 工程参数（页面设计「工程参数」，列表模式）：部署规划（使用共享 HostPicker）、环境参数、服务参数、结构化规格参数（D26）、参数历史。
import { useMemo, useState } from 'react'
import { hueOf } from '@/lib/kind'
import { useCursorPager, useListState } from '@/lib/list'
import { useNavigate } from '@/lib/router'
import { resourceSummary, revisionLabel } from '../specFields'
import R from '../planMessages.json'
import { msg } from '@/i18n'
import { HostPicker } from '@/domain/HostPicker/HostPicker'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { useDynamicGroups, useGroupMembers } from '@/lib/query/hosts'
import {
  saveSitePlan,
  useDeliveryParamHistory,
  useEnvVersions,
  useProductVersion,
  useRunningSpecs,
  useSitePlan,
  type ParamHistoryEntry,
  type ServiceBinding,
} from '../api'
import { parameterRows, type ParameterRow } from '../parameterDisplay'
import { newProjectHref } from '../util'
import { labelOf } from '@/lib/status'
import { BindingHosts, groupHint } from '../sections/BindingHosts'
import { SpecEditor, type SpecDraft } from '../sections/SpecEditor'
import {
  Button,
  errorContent,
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
  NumberInput,
  Panel,
  PasswordInput,
  RowActions,
  Select,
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
  | (SpecDraft & { tab: 'plan' | 'spec' })
  | (Pick<SpecDraft, 'product' | 'versionId'> & { tab: ParameterRow['scope']; row: ParameterRow })

interface BindingFields {
  dynamicGroupId?: string
  replicas: number
  port?: number
  workPath?: string
}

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
    {
      key: 'k',
      phone: 'title',
      title: P.historyCols.key,
      render: (_, r) => <Mono>{r.paramKey}</Mono>,
    },
    {
      key: 'act',
      phone: 'corner',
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

/** 参数表的操作列宽 */
const PARAM_OPS = 148

/** 没有值：必填的要处理，用警告色；其他只是没填。 */
const NoValue = ({ needed }: { needed?: boolean }) =>
  needed ? (
    <StatusDot tone="warning">{P.needed}</StatusDot>
  ) : (
    <span className="text-muted-foreground">{P.notSet}</span>
  )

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
  const runningSpecs = useRunningSpecs(env, product, tab === 'spec' && !!product)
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
  const [bindingHosts, setBindingHosts] = useState<string[]>([])
  const [bindingForm] = Form.useForm<BindingFields>()

  const [paramForm] = Form.useForm<{ value: string }>()

  const changes = useDraftChanges(!!editBinding || !!editParam)
  const planInvalidate = [
    [env, 'delivery', 'site-plan', product],
    [env, 'delivery', 'param-history'],
  ] as const

  const saveBinding = useAction(
    (payload: Parameters<typeof saveSitePlan>[1]) => saveSitePlan(env, payload),
    {
      invalidate: planInvalidate,
      success: P.saved,
      form: bindingForm,
      fieldMap: (f) => {
        const m = /^bindings\[\d+\]\.(.+)$/.exec(f)
        return m ? m[1] : undefined
      },
      onSuccess: closeEditor,
    },
  )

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

  const pickedGroup = Form.useWatch('dynamicGroupId', bindingForm)
  const groupMembers = useGroupMembers(env, showGroups && editBinding ? pickedGroup : undefined)

  const services = useMemo(() => versionDetail.data?.services ?? [], [versionDetail.data])
  const serviceOptions = services.map(({ name }) => ({ value: name, label: name }))
  const openBindingEditor = (serviceName: string, defaultReplicas: number) => {
    const cur = bindingBySvc.get(serviceName)
    bindingForm.setFieldsValue({
      dynamicGroupId: cur?.dynamicGroupId || undefined,
      replicas: cur?.replicas || defaultReplicas || 1,
      port: cur?.port || undefined,
      workPath: cur?.workPath || '',
    })
    setBindingHosts(cur?.hosts ?? [])
    setEditor({ ...target, tab: 'plan', serviceName, current: cur })
  }

  const submitBinding = (v: BindingFields) => {
    if (!editBinding || stale || saveBinding.isPending) return
    const cur = editBinding.current
    const next: ServiceBinding = {
      ...(cur ?? {
        product,
        serviceName: editBinding.serviceName,
        hosts: [],
        replicas: 1,
      }),
      product,
      serviceName: editBinding.serviceName,
      hosts: bindingHosts,
      dynamicGroupId: v.dynamicGroupId || '',
      replicas: Number(v.replicas || 1),
      port: Number(v.port || 0),
      workPath: (v.workPath ?? '').trim(),
    }
    saveBinding.mutate({ product, versionId: activeVersionId, bindings: [next] })
  }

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
      width: tab === 'service' ? 168 : 240,
      render: (_, r) => <Mono>{r.key}</Mono>,
    },
    ...(tab === 'service'
      ? [{ key: 'svc', title: P.paramCols.service, width: 150, dataIndex: 'service' as const }]
      : []),
    {
      key: 'val',
      title: P.paramCols.value,
      render: (_, r) =>
        r.sensitive && r.hasValue ? (
          <StatusDot tone="success">{P.sensitive}</StatusDot>
        ) : r.value ? (
          <Mono>{r.value}</Mono>
        ) : (
          <NoValue needed={r.missing} />
        ),
    },
    {
      key: 'src',
      optional: true,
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
      width: PARAM_OPS,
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
  // 参数保存后不会自己生效。只看正在用这个版本的服务：别的版本要先升级，不在这里重装
  const outdated = (plan.data?.outdated ?? []).filter((s) => s.versionId === activeVersionId)
  const outdatedServices = outdated.map((s) => s.service)
  const notices = (validationErrors.length > 0 || outdated.length > 0) && (
    <div className="flex flex-col gap-2">
      {validationErrors.length > 0 && (
        <Notice type="warning">{P.validation(validationErrors.join(msg.common.listSep))}</Notice>
      )}
      {outdated.length > 0 && (
        <Notice
          action={
            !perms.error &&
            perms.has('delivery.project:write') && (
              <Button
                variant="outline"
                onClick={() => navigate(newProjectHref(env, activeVersionId, outdatedServices))}
              >
                {P.redeploy}
              </Button>
            )
          }
        >
          {P.outdated(
            P.andMore([...new Set(outdated.flatMap((s) => s.changed))], P.paramUnit),
            P.andMore(outdatedServices, P.serviceUnit),
          )}
        </Notice>
      )}
    </div>
  )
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
        if (tab === 'spec') void runningSpecs.refetch()
      }
    },
    refreshing:
      versions.isFetching || versionDetail.isFetching || plan.isFetching || runningSpecs.isFetching,
  }

  const plannedSpec = (service: (typeof services)[number]) => {
    const spec = bindingBySvc.get(service.name)?.spec
    return Object.keys(spec ?? {}).length ? spec : service.defaultSpec
  }
  const showPlanned = !!activeVersionId || versions.isLoading || !!versions.error
  return (
    <Panel
      padding="none"
      tabs={{
        active: tab,
        items: [
          { key: 'plan', label: P.tabs.plan, to: `${base}/plan` },
          { key: 'environment', label: P.tabs.environment, to: `${base}/environment` },
          { key: 'service', label: P.tabs.service, to: `${base}/service` },
          { key: 'spec', label: P.tabs.spec, to: `${base}/spec` },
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
          notice={notices}
          columns={[
            { key: 'svc', title: P.planCols.service, dataIndex: 'name' },
            {
              key: 'tier',
              phone: 'corner',
              title: P.planCols.tier,
              width: 76,
              render: (_, r) => <Tag hue={hueOf('tier', r.tier)}>{r.tier}</Tag>,
            },
            {
              key: 'mode',
              title: P.planCols.mode,
              width: 108,
              render: (_, r) => labelOf(V.mode, r.deployMode, 'delivery.deployMode'),
            },
            {
              key: 'hosts',
              title: P.planCols.hosts,
              render: (_, r) => (
                <BindingHosts
                  binding={bindingBySvc.get(r.name)}
                  groupName={(id) => groupById.get(id)?.name}
                />
              ),
            },
            {
              key: 'rep',
              title: P.planCols.replicas,
              width: 88,
              align: 'right',
              render: (_, r) => String(bindingBySvc.get(r.name)?.replicas ?? r.defaultReplicas),
            },
            {
              key: 'port',
              optional: true,
              title: P.planCols.port,
              width: 88,
              align: 'right',
              render: (_, r) => {
                const pt = bindingBySvc.get(r.name)?.port
                return pt ? <Mono>{String(pt)}</Mono> : msg.common.empty
              },
            },
            {
              key: 'ops',
              title: P.paramCols.actions,
              width: 112,
              render: (_, r) => (
                <RowActions
                  actions={[
                    canWrite
                      ? {
                          key: 'ed',
                          label: P.editBinding,
                          onClick: () => openBindingEditor(r.name, r.defaultReplicas),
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
      ) : tab === 'spec' ? (
        <DataTable
          variant="bare"
          toolbar={sharedToolbar}
          notice={notices}
          columns={[
            { key: 'svc', title: P.specCols.service, dataIndex: 'name', ellipsis: true },
            {
              key: 'replicas',
              title: P.replicas,
              width: 88,
              align: 'right',
              render: (_, r) => bindingBySvc.get(r.name)?.replicas || r.defaultReplicas || 1,
            },
            {
              key: 'plan',
              title: P.specCols.planned,
              ellipsis: true,
              render: (_, r) => {
                const binding = bindingBySvc.get(r.name)
                const spec = plannedSpec(r)
                const summary = resourceSummary(spec)
                const total = resourceSummary(spec, binding?.replicas || r.defaultReplicas || 1)
                return summary ? (
                  <span title={summary + ' · ' + R.total + ' ' + total}>{summary}</span>
                ) : (
                  msg.common.empty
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
                const same = !run.mixed && !!summary && summary === resourceSummary(plannedSpec(r))
                const count = P.instances(run.runningReplicas)
                // 和本次规格一样时不再重复一遍数字，不一样的才显眼
                const text = same ? R.sameAsPlan : summary
                const full = text ? count + msg.common.titleSep + text : count
                return (
                  <span
                    className={
                      run.mixed ? 'text-warning' : same ? 'text-muted-foreground' : undefined
                    }
                    title={full}
                  >
                    {full}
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
                    canWrite && !perms.error && plan.data && !plan.error
                      ? {
                          key: 'sp',
                          label: P.editSpec,
                          onClick: () =>
                            setEditor({
                              ...target,
                              tab: 'spec',
                              serviceName: r.name,
                              current: bindingBySvc.get(r.name),
                              defaults: r.defaultSpec,
                              defaultReplicas: r.defaultReplicas,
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
          notice={notices}
          columns={paramCols}
          data={planReady ? mergedParams : undefined}
          rowKey={(r) => r.id}
          query={planQuery}
          empty={{ title: P.empty }}
        />
      )}
      <FormDrawer
        open={!!editBinding}
        error={stale ? R.stale : undefined}
        submitDisabled={stale}
        dirty={changes.dirty}
        title={editBinding ? P.bindingTitle(editBinding.serviceName) : ''}
        size={720}
        submitting={saveBinding.isPending}
        onClose={closeEditor}
        onSubmit={() => bindingForm.submit()}
      >
        <Form
          form={bindingForm}
          disabled={stale}
          scrollToFirstError
          onFinish={submitBinding}
          onValuesChange={changes.markDirty}
        >
          <Form.Item label={P.hosts}>
            <HostPicker
              env={env}
              value={bindingHosts}
              onChange={(hosts) => {
                setBindingHosts(hosts)
                changes.markDirty()
              }}
              valueKey="hostName"
            />
          </Form.Item>
          <Form.Item
            name="dynamicGroupId"
            label={P.group}
            extra={
              groupMembers.error ? (
                <Notice type="error">{errorContent(groupMembers.error)}</Notice>
              ) : groupMembers.isLoading ? (
                msg.common.loading
              ) : (
                groupHint(groupMembers.data?.map((h) => h.hostName))
              )
            }
          >
            <Select
              clearable
              searchable
              disabled={!showGroups}
              options={(dynamicGroups.data ?? []).map((g) => ({ value: g.id, label: g.name }))}
            />
          </Form.Item>
          <Form.Item name="replicas" label={P.replicas}>
            <NumberInput min={1} max={256} />
          </Form.Item>
          <Form.Item name="port" label={P.port}>
            <NumberInput min={0} max={65535} />
          </Form.Item>
          <Form.Item name="workPath" label={P.workPath}>
            <Input />
          </Form.Item>
        </Form>
      </FormDrawer>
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
      {draft?.tab === 'spec' && <SpecEditor draft={draft} close={closeEditor} stale={stale} />}
    </Panel>
  )
}
