// 工程参数（页面设计「工程参数」，列表模式）：部署规划（使用共享 HostPicker）、环境参数、服务参数、结构化规格参数（D26）、证书到期、参数历史。
import { useEffect, useMemo, useState } from 'react'
import type { ParamKind } from '../paramImport/validate'
import { hueOf } from '@/lib/kind'
import { useCursorPager, useListState } from '@/lib/list'
import { useNavigate, useParams } from '@/lib/router'
import { siteBoundary, wallTime } from '@/lib/format/calendar'
import { resourceSummary, revisionLabel } from '../specFields'
import R from '../planMessages.json'
import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { HostPicker } from '@/domain/HostPicker/HostPicker'
import { usePermissions, useSiteTimezone } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { useDynamicGroups, useGroupMembers } from '@/lib/query/hosts'
import {
  deleteDeliveryParam,
  deliveryKeys,
  parameterChangeKeys,
  revealDeliveryParam,
  saveDeliveryParam,
  saveSitePlan,
  upsertSiteCert,
  useDeliveryParams,
  useDeliveryParamHistory,
  useEnvVersions,
  useProductVersion,
  useRunningSpecs,
  useSiteCerts,
  useSitePlan,
  type DeliveryParamView,
  type ParamHistoryEntry,
  type ServiceBinding,
  type SiteCertificate,
} from '../api'
import { parameterRows, type ParameterRow } from '../parameterDisplay'
import L from '../paramImport/messages.json'
import { ParamImport } from '../paramImport/ParamImport'
import { labelOf } from '@/lib/status'
import { BindingHosts, groupHint } from '../sections/BindingHosts'
import { SpecEditor, type SpecDraft } from '../sections/SpecEditor'
import {
  Button,
  errorContent,
  type Column,
  ComboInput,
  CopyText,
  DataTable,
  DateTimePicker,
  EmptyState,
  type FilterDef,
  Form,
  FormDrawer,
  useDraftChanges,
  Input,
  Modal,
  Mono,
  Hint,
  Notice,
  SectionTitle,
  NumberInput,
  Panel,
  PaneSection,
  PasswordInput,
  RowActions,
  Select,
  Status,
  StatusDot,
  Switch,
  Tag,
  Time,
  TIME_WIDTH,
  Toolbar,
  type ToolbarProps,
  useConfirm,
} from '@/kit'

const P = msg.delivery.params
const V = msg.delivery.versions
const encryptedValue = (
  <>
    <Tag>{L.savedEncrypted}</Tag> <Mono>{L.mask}</Mono>
  </>
)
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
        (r.scope === 'ALL'
          ? P.scopeAllEnvs
          : r.scope === env
            ? P.scopeCurrentEnv
            : r.scope || msg.common.empty),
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
              { value: 'global', label: P.historyCategory.global },
              { value: 'service', label: P.historyCategory.service },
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

/** 参数两张表的操作列一样宽 */
const PARAM_OPS = 148

/** 没有值：必填的要处理，用警告色；其他只是没填。 */
const NoValue = ({ needed }: { needed?: boolean }) =>
  needed ? (
    <StatusDot tone="warning">{P.needed}</StatusDot>
  ) : (
    <span className="text-muted-foreground">{P.notSet}</span>
  )

export function ParamsPage() {
  const env = useRequiredEnvId()
  return <ParamsWorkspace key={env} env={env} />
}

function ParamsWorkspace({ env }: { env: string }) {
  const { tab = 'plan' } = useParams<{ tab?: string }>()
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const canWrite = !perms.error && perms.has('delivery.param:write')
  const canReveal = !perms.error && perms.has('delivery.param:reveal')
  const confirm = useConfirm()

  const [certOpen, setCertOpen] = useState(false)
  const needsPlan = tab !== 'history' && (tab !== 'certs' || (certOpen && canWrite))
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
  const certs = useSiteCerts(env, tab === 'certs')
  const runningSpecs = useRunningSpecs(env, product, tab === 'spec' && !!product)
  const showGroups =
    tab === 'plan' && !!activeVersionId && !perms.error && perms.has('cmdb.asset:read')
  const dynamicGroups = useDynamicGroups(env, showGroups)
  const kind = tab === 'environment' ? 'global' : 'service'
  const custom = tab === 'environment' || tab === 'service'
  const params = useDeliveryParams(env, kind, custom)
  const customParams = custom ? params : undefined
  const [search, setSearch] = useState('')
  const [svcFilter, setSvcFilter] = useState<string | undefined>(undefined)

  const [editCustom, setEditCustom] = useState<{
    kind: ParamKind
    id?: string
    key?: string
    saved?: { appid: string; mapping?: string; hasValue: boolean }
  } | null>(null)
  const [customForm] = Form.useForm<{
    appid: string
    mapping?: string
    key: string
    value: string
    description?: string
    sensitive?: boolean
  }>()
  const target = { env, product, versionId: activeVersionId }
  const [editor, setEditor] = useState<PlanEdit | null>(null)
  const draft = canWrite && editor?.tab === tab ? editor : null
  const editBinding = draft?.tab === 'plan' ? draft : null
  const editParam = draft && 'row' in draft ? draft.row : null
  const closeEditor = () => setEditor(null)
  const [bindingHosts, setBindingHosts] = useState<string[]>([])
  const [bindingForm] = Form.useForm<BindingFields>()

  const [paramForm] = Form.useForm<{ value: string }>()

  const zone = useSiteTimezone()
  const [editingCert, setEditingCert] = useState<SiteCertificate>()
  const [certForm] = Form.useForm<{
    name: string
    serviceName?: string
    subject?: string
    expiresAt?: string
  }>()

  const changes = useDraftChanges(!!editBinding || !!editParam)
  const customDraft = useDraftChanges(editCustom !== null)
  const certDraft = useDraftChanges(certOpen)

  function openCert(cert?: SiteCertificate) {
    setEditingCert(cert)
    certForm.resetFields()
    if (cert)
      certForm.setFieldsValue({
        name: cert.name,
        subject: cert.subject,
        serviceName: cert.serviceName,
        expiresAt: wallTime(Date.parse(cert.expiresAt), zone),
      })
    setCertOpen(true)
  }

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

  const saveCert = useAction((v: Parameters<typeof upsertSiteCert>[1]) => upsertSiteCert(env, v), {
    invalidate: [deliveryKeys.certs(env), [env, 'delivery', 'precheck']],
    success: P.certSaved,
    form: certForm,
    onSuccess: () => {
      setCertOpen(false)
      certForm.resetFields()
    },
  })

  const saveCustom = useAction(
    (request: Parameters<typeof saveDeliveryParam>[1]) => saveDeliveryParam(env, request),
    {
      invalidate: (_, request) => parameterChangeKeys(env, request.kind),
      success: P.saved,
      form: customForm,
      onSuccess: () => {
        setEditCustom(null)
        customForm.resetFields()
      },
    },
  )
  type ParamTarget = { kind: ParamKind; id: string }
  const deleteCustom = useAction(
    (target: ParamTarget) => deleteDeliveryParam(env, target.kind, target.id),
    {
      invalidate: (_, target) => parameterChangeKeys(env, target.kind),
      success: P.deleted,
    },
  )
  const reveal = useAction((target: ParamTarget) =>
    revealDeliveryParam(env, target.kind, target.id),
  )
  const resetReveal = reveal.reset
  useEffect(() => {
    resetReveal()
  }, [tab, canReveal, resetReveal])
  const revealed =
    canReveal && customParams && reveal.variables?.kind === kind ? reveal.data : undefined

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
  const serviceOptions = useMemo(() => {
    const seen = new Set<string>()
    const add = (name?: string) => {
      const trimmed = name?.trim()
      if (trimmed) seen.add(trimmed)
    }
    for (const sv of services) add(sv.name)
    for (const b of plan.data?.bindings ?? []) add(b.serviceName)
    if (kind === 'service') for (const item of params.data?.items ?? []) add(item.mapping)
    for (const cert of certs.data ?? []) add(cert.serviceName)
    return [...seen].map((name) => ({ value: name, label: name }))
  }, [services, plan.data?.bindings, kind, params.data, certs.data])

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
      custom && versionDetail.data && plan.data
        ? parameterRows(tab, versionDetail.data, plan.data)
        : undefined,
    [custom, tab, plan.data, versionDetail.data],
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

  const openCustomParam = (item?: DeliveryParamView) => {
    customForm.resetFields()
    customForm.setFieldsValue({
      appid: item?.appid === 'ALL' ? 'ALL' : env,
      mapping: item?.mapping ?? svcFilter ?? services[0]?.name ?? '',
      key: item?.key,
      value: item?.sensitive ? '' : (item?.value ?? ''),
      description: item?.description ?? '',
      sensitive: item?.sensitive ?? false,
    })
    setEditCustom({ kind, id: item?.id, key: item?.key, saved: item?.sensitive ? item : undefined })
  }

  const filteredParams = useMemo(() => {
    const kw = search.trim().toLowerCase()
    return (customParams?.data?.items ?? []).filter((row) => {
      if (kind === 'service' && svcFilter && row.mapping !== svcFilter) return false
      return (
        !kw ||
        [row.key, row.mapping, row.description].some((value) => value?.toLowerCase().includes(kw))
      )
    })
  }, [customParams?.data, kind, search, svcFilter])

  // 两张表上下相邻：参数、值、更新时间和操作的列宽一致，竖着对得齐
  const customCols: Column<DeliveryParamView>[] = [
    {
      key: 'k',
      title: P.paramCols.key,
      width: kind === 'service' ? 168 : 240,
      render: (_, r) => <Mono>{r.key}</Mono>,
    },
    ...(kind === 'service'
      ? [{ key: 'map', title: P.paramMapping, width: 150, dataIndex: 'mapping' } as const]
      : []),
    {
      key: 'val',
      title: P.paramCols.value,
      render: (_, r) =>
        r.sensitive && r.hasValue ? encryptedValue : r.value ? <Mono>{r.value}</Mono> : <NoValue />,
    },
    {
      key: 'app',
      title: P.paramScopeApp,
      width: 132,
      render: (_, r) => (
        <Tag>
          {r.appid === 'ALL' ? P.scopeAllEnvs : r.appid === env ? P.scopeCurrentEnv : r.appid}
        </Tag>
      ),
    },
    {
      key: 'desc',
      optional: true,
      title: P.paramDesc,
      width: 120,
      maxWidth: 280,
      // 服务参数多一列所属服务，窄屏先收起说明
      showFrom: kind === 'service' ? 1100 : undefined,
      ellipsis: true,
      render: (_, r) => r.description || msg.common.empty,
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
          max={kind === 'service' ? 2 : 3}
          actions={[
            canReveal && r.sensitive && r.hasValue
              ? { key: 'rev', label: P.reveal, onClick: () => reveal.mutate({ kind, id: r.id }) }
              : false,
            canWrite ? { key: 'ed', label: P.edit, onClick: () => openCustomParam(r) } : false,
            canWrite
              ? {
                  key: 'del',
                  label: msg.common.delete,
                  danger: true,
                  onClick: () =>
                    void confirm({
                      title: P.deleteParamTitle(r.key),
                      content: P.deleteParamBody,
                      danger: true,
                      okText: msg.common.delete,
                      onOk: async () => {
                        await deleteCustom.mutateAsync({ kind, id: r.id })
                      },
                    }),
                }
              : false,
          ]}
        />
      ),
    },
  ]

  const certCols: Column<SiteCertificate>[] = [
    { key: 'n', title: P.certCols.name, ellipsis: true, dataIndex: 'name' },
    {
      key: 'svc',
      title: P.certCols.service,
      ellipsis: true,
      width: 152,
      maxWidth: 220,
      render: (_, r) => r.serviceName || msg.common.empty,
    },
    {
      key: 'sub',
      title: P.certCols.subject,
      ellipsis: true,
      render: (_, r) =>
        r.subject ? (
          <span title={r.subject}>
            <Mono>{r.subject}</Mono>
          </span>
        ) : (
          msg.common.empty
        ),
    },
    {
      key: 'exp',
      title: P.certCols.expiresAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.expiresAt} />,
    },
    {
      key: 'days',
      title: P.certCols.days,
      width: 96,
      align: 'right',
      render: (_, r) => (
        <span className="tabular-nums">{P.certDays(Number(r.daysRemaining) || 0)}</span>
      ),
    },
    {
      key: 'st',
      title: P.certCols.status,
      width: 96,
      render: (_, r) => <Status domain="cert" value={r.expiryStatus} />,
    },
    {
      key: 'upd',
      title: P.certCols.updatedAt,
      width: TIME_WIDTH,
      defaultHidden: true,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
  ]
  if (canWrite)
    certCols.push({
      key: 'ops',
      title: P.paramCols.actions,
      width: 88,
      render: (_, r) => (
        <RowActions
          actions={[{ key: 'edit', label: msg.common.edit, onClick: () => openCert(r) }]}
        />
      ),
    })

  const validationErrors = plan.data?.validationErrors ?? []
  const warnings = [
    validationErrors.length > 0 && P.validation(validationErrors.join(msg.common.listSep)),
    customParams?.data?.truncated && P.partial,
  ].filter(Boolean)
  const validationNotice = warnings.length ? (
    <Notice type="warning">{warnings.join(' ')}</Notice>
  ) : undefined

  const customActions = canWrite && customParams && (
    <>
      <ParamImport
        key={tab}
        env={env}
        kind={kind}
        existing={customParams.data?.items}
        truncated={customParams.data?.truncated}
        unavailable={!!customParams.error}
        onImported={() => {
          setSearch('')
          setSvcFilter(undefined)
        }}
      />
      <Button onClick={() => openCustomParam()}>
        <Plus />
        {P.addParam}
      </Button>
    </>
  )

  const sharedToolbar: ToolbarProps = {
    search: custom ? { value: search, onChange: setSearch, placeholder: P.search } : undefined,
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
    updatedAt: Math.max(plan.dataUpdatedAt, customParams?.dataUpdatedAt ?? 0),

    onRefresh: () => {
      void versions.refetch()
      if (activeVersionId) {
        void versionDetail.refetch()
        void plan.refetch()
        if (tab === 'spec') void runningSpecs.refetch()
      }
      void customParams?.refetch()
    },
    refreshing:
      versions.isFetching ||
      versionDetail.isFetching ||
      plan.isFetching ||
      !!customParams?.isFetching ||
      runningSpecs.isFetching,
    actions: customActions || undefined,
  }

  const plannedSpec = (service: (typeof services)[number]) => {
    const spec = bindingBySvc.get(service.name)?.spec
    return Object.keys(spec ?? {}).length ? spec : service.defaultSpec
  }
  const showPlanned = !!activeVersionId || versions.isLoading || !!versions.error
  const showDualTables =
    showPlanned && ((customParams?.data?.items.length ?? 0) > 0 || !!customParams?.error)
  const plannedTable = showPlanned && customParams && (
    <DataTable<ParameterRow>
      variant="bare"
      toolbar={showDualTables ? undefined : sharedToolbar}
      notice={showDualTables ? undefined : validationNotice}
      columns={paramCols}
      data={planReady ? mergedParams : undefined}
      rowKey={(r) => r.id}
      query={planQuery}
      empty={{ title: P.empty }}
    />
  )
  const customTable = customParams && (
    <DataTable<DeliveryParamView>
      variant="bare"
      toolbar={showDualTables ? undefined : sharedToolbar}
      notice={showDualTables ? undefined : validationNotice}
      columns={customCols}
      data={customParams.data && filteredParams}
      rowKey={(row) => row.id}
      query={customParams}
      empty={{ title: L.emptyList }}
      noMatch={
        (!!search || !!svcFilter) && {
          title: P.noMatch,
          onClear: () => {
            setSearch('')
            setSvcFilter(undefined)
          },
        }
      }
    />
  )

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
          { key: 'certs', label: P.tabs.certs, to: `${base}/certs` },
          { key: 'history', label: P.tabs.history, to: `${base}/history` },
        ],
      }}
    >
      {tab === 'history' ? (
        <ParamHistory env={env} />
      ) : tab === 'certs' ? (
        <>
          <DataTable<SiteCertificate>
            id="delivery.certificates"
            toolbar={{
              updatedAt: certs.dataUpdatedAt,
              onRefresh: () => void certs.refetch(),
              refreshing: certs.isFetching,
              create: canWrite ? { label: P.addCert, onClick: () => openCert() } : undefined,
            }}
            variant="bare"
            columns={certCols}
            data={certs.data}
            rowKey={(r) => r.id}
            query={certs}
            empty={{ title: msg.common.empty }}
          />
        </>
      ) : !showPlanned && !customParams ? (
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
          notice={validationNotice}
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
      ) : showDualTables ? (
        <>
          <Toolbar {...sharedToolbar} actions={undefined} />
          <Panel height="auto" variant="plain" padding="none">
            <PaneSection>
              <div className="flex flex-col gap-1">
                <SectionTitle>{P.versionParams}</SectionTitle>
                <Hint>{P.versionParamsNote}</Hint>
              </div>
              {validationNotice}
            </PaneSection>
            {plannedTable}
            <PaneSection>
              <div className="flex flex-col gap-1 pt-4">
                <SectionTitle extra={customActions}>{P.customParams}</SectionTitle>
                <Hint>{P.customParamsNote}</Hint>
              </div>
            </PaneSection>
            {customTable}
          </Panel>
        </>
      ) : (
        plannedTable || customTable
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
      <FormDrawer
        open={!!editCustom && canWrite && !!customParams && editCustom.kind === kind}
        dirty={customDraft.dirty}
        title={
          editCustom
            ? editCustom.id
              ? editCustom.kind === 'global'
                ? P.editGlobalTitle(editCustom.key ?? '')
                : P.editServiceTitle(editCustom.key ?? '')
              : editCustom.kind === 'global'
                ? P.addGlobalTitle
                : P.addServiceTitle
            : ''
        }
        submitText={editCustom?.id ? msg.common.save : msg.common.create}
        size={480}
        submitting={saveCustom.isPending}
        onClose={() => setEditCustom(null)}
        onSubmit={() => customForm.submit()}
      >
        <Form
          form={customForm}
          scrollToFirstError
          onFinish={(v) => {
            if (
              !editCustom ||
              editCustom.kind !== kind ||
              !canWrite ||
              !customParams ||
              saveCustom.isPending
            )
              return
            const { id } = editCustom
            const body = {
              appid: v.appid || env,
              key: v.key.trim(),
              value: v.value ?? '',
              description: (v.description ?? '').trim(),
              sensitive: !!v.sensitive,
            }
            saveCustom.mutate(
              kind === 'global'
                ? { kind, id, body }
                : { kind, id, body: { ...body, mapping: (v.mapping ?? '').trim() } },
            )
          }}
          onValuesChange={(delta) => {
            customDraft.markDirty()
            if (
              ('sensitive' in delta || 'appid' in delta || 'mapping' in delta) &&
              customForm.getFieldError('value').includes(P.reenterValue)
            ) {
              customForm.setFields([{ name: 'value', errors: [] }])
            }
          }}
        >
          <Form.Item name="appid" label={P.paramScopeApp} rules={[{ required: true }]}>
            <Select
              options={[
                { value: env, label: P.scopeCurrentEnv },
                { value: 'ALL', label: P.scopeAllEnvs },
              ]}
            />
          </Form.Item>
          {editCustom?.kind === 'service' && (
            <Form.Item name="mapping" label={P.paramMapping} rules={[{ required: true }]}>
              <ComboInput clearable options={serviceOptions} />
            </Form.Item>
          )}
          <Form.Item name="key" label={P.paramKey} rules={[{ required: true }]}>
            <Input disabled={!!editCustom?.id} />
          </Form.Item>
          <Form.Item name="sensitive" label={P.paramSensitive} valuePropName="checked">
            <Switch />
          </Form.Item>
          <Form.Item noStyle dependencies={['sensitive', 'appid', 'mapping']}>
            {() => {
              const sensitive = customForm.getFieldValue('sensitive')
              const saved = editCustom?.saved
              const moved =
                saved?.hasValue &&
                (saved.appid !== customForm.getFieldValue('appid') ||
                  (editCustom?.kind === 'service' &&
                    saved.mapping !== customForm.getFieldValue('mapping')?.trim()))
              const reason = saved && !sensitive ? P.unsealValue : moved ? P.moveValue : undefined
              return (
                <Form.Item
                  name="value"
                  label={P.value}
                  rules={reason ? [{ required: true, message: P.reenterValue }] : undefined}
                  extra={reason ?? (saved?.hasValue ? P.sensitiveHelp : undefined)}
                >
                  {sensitive ? <PasswordInput /> : <Input />}
                </Form.Item>
              )
            }}
          </Form.Item>
          <Form.Item name="description" label={P.paramDesc}>
            <Input />
          </Form.Item>
        </Form>
      </FormDrawer>
      <FormDrawer
        open={certOpen && canWrite && tab === 'certs'}
        dirty={certDraft.dirty}
        title={editingCert ? R.editCert : P.addCert}
        submitText={editingCert ? msg.common.save : msg.common.register}
        size={480}
        submitting={saveCert.isPending}
        onClose={() => setCertOpen(false)}
        onSubmit={() => certForm.submit()}
      >
        <Form
          form={certForm}
          onValuesChange={certDraft.markDirty}
          scrollToFirstError
          onFinish={(v) => {
            if (!canWrite || tab !== 'certs' || saveCert.isPending) return
            const wall = v.expiresAt
            const expiresAt = siteBoundary(wall, zone, false)
            if (
              !expiresAt ||
              !expiresAt.endsWith('Z') ||
              wallTime(Date.parse(expiresAt), zone) !== wall
            ) {
              certForm.setFields([{ name: 'expiresAt', errors: [R.badTime] }])
              return
            }
            saveCert.mutate({
              id: editingCert?.id,
              updatedAt: editingCert?.updatedAt,
              name: v.name.trim(),
              serviceName: v.serviceName?.trim(),
              subject: v.subject?.trim(),
              expiresAt,
            })
          }}
        >
          <div className="mb-5">
            <Hint>{R.certNote}</Hint>
          </div>
          <Form.Item name="name" label={P.certName} rules={[{ required: true, whitespace: true }]}>
            <Input disabled={!!editingCert} />
          </Form.Item>
          <Form.Item name="serviceName" label={P.certService}>
            <ComboInput clearable options={serviceOptions} />
          </Form.Item>
          <Form.Item name="subject" label={P.certSubject}>
            <Input />
          </Form.Item>
          <Form.Item
            name="expiresAt"
            label={P.certExpires}
            extra={R.timeZone + msg.common.titleSep + zone}
            rules={[{ required: true }]}
          >
            <DateTimePicker placeholder={P.certExpiresPick} />
          </Form.Item>
        </Form>
      </FormDrawer>
      <Modal
        open={!!revealed}
        title={revealed && P.revealTitle(revealed.key)}
        width={440}
        onClose={resetReveal}
      >
        {revealed && <CopyText value={revealed.value} />}
      </Modal>
    </Panel>
  )
}
