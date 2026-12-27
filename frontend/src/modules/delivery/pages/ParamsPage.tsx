// 工程参数（页面设计「工程参数」，列表模式）：部署规划（使用共享 HostPicker）、环境参数、服务参数、结构化规格参数（D26）、证书到期、参数历史。
import { useMemo, useState } from 'react'
import { useNavigate, useParams } from '@/lib/router'
import { siteBoundary, wallTime } from '@/lib/format/calendar'
import { resourceSummary, revisionLabel } from '../specFields'
import R from '../planMessages.json'
import { Plus } from 'lucide-react'
import type { CandidateItem } from '@/api/schema'
import { accessError, readCandidates } from '@/domain/EnvironmentCandidate/api'
import { msg } from '@/i18n'
import { candidates as C } from '@/i18n/zh-CN/features/candidates'
import { HostPicker } from '@/domain/HostPicker/HostPicker'
import { usePermissions, useSiteTimezone } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import {
  deleteDeliveryGlobalParam,
  deleteDeliveryServiceParam,
  deliveryKeys,
  parameterChangeKeys,
  revealDeliveryGlobalParam,
  revealDeliveryServiceParam,
  saveDeliveryGlobalParam,
  saveDeliveryServiceParam,
  saveSitePlan,
  upsertSiteCert,
  useDeliveryGlobalParams,
  useDeliveryParamHistory,
  useDeliveryServiceParams,
  useDynamicGroupOptions,
  useEnvVersions,
  useProductVersion,
  useRunningSpecs,
  useSiteCerts,
  useSitePlan,
  type GlobalParamItem,
  type ParamHistoryEntry,
  type ParamValueView,
  type ServiceBinding,
  type ServiceParamItem,
  type SiteCertificate,
} from '../api'
import { parameterDisplay } from '../parameterDisplay'
import L from '../paramImport/messages.json'
import { ParamImport } from '../paramImport/ParamImport'
import { labelOf } from '@/lib/status'
import { BindingHosts, groupHint } from '../sections/BindingHosts'
import { SpecEditor, type SpecDraft } from '../sections/SpecEditor'
import {
  Button,
  type Column,
  ComboInput,
  CopyText,
  DataTable,
  DateTimePicker,
  EmptyState,
  type FilterDef,
  Form,
  FormDrawer,
  Input,
  Loading,
  Modal,
  Mono,
  Notice,
  NumberInput,
  Panel,
  PaneSection,
  PasswordInput,
  RemoteSelect,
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

function TargetEnvironmentField({
  id,
  env,
  canReadTargets,
  value,
  onChange,
}: {
  id?: string
  env: string
  canReadTargets: boolean
  value?: string
  onChange?: (next: string) => void
}) {
  const saved = value?.trim()
  return (
    <RemoteSelect<CandidateItem>
      key={`${env}:${canReadTargets ? '1' : '0'}`}
      id={id}
      aria-label={P.target}
      queryKey={[env, 'candidates', 'environment']}
      fetchPage={(q, cursor, signal) => readCandidates(env, 'environment', q, cursor, signal)}
      blockedText={!canReadTargets ? C.forbidden : undefined}
      deniedText={accessError}
      texts={{ failed: C.failed }}
      clearable
      placeholder={C.placeholder(C.environment)}
      value={saved || undefined}
      labels={saved ? { [saved]: saved } : undefined}
      onChange={(next, item) => {
        if (!next) onChange?.('')
        else if (item && !item.disabled) onChange?.(item.id)
      }}
    />
  )
}

interface BindingFields {
  targetEnvironment?: string
  dynamicGroupId?: string
  replicas: number
  port?: number
  workPath?: string
}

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
  const canReadTargets = !perms.error && perms.has('env.settings:read')
  const confirm = useConfirm()
  const [revealed, setRevealed] = useState<{ key: string; value: string }>()

  const versions = useEnvVersions(env)
  const [selectedVersionId, setSelectedVersionId] = useState<string>('')
  const activeVersionId = selectedVersionId || versions.data?.[0]?.id || ''
  const versionDetail = useProductVersion(activeVersionId || undefined)
  const product =
    versionDetail.data?.product ??
    versions.data?.find((v) => v.id === activeVersionId)?.product ??
    ''

  const plan = useSitePlan(env, product, activeVersionId, !!activeVersionId)
  const certs = useSiteCerts(env, tab === 'certs')
  const runningSpecs = useRunningSpecs(env, product, tab === 'spec' && !!product)
  const dynamicGroups = useDynamicGroupOptions(env)
  const globalParams = useDeliveryGlobalParams(env, tab === 'environment')
  const serviceParams = useDeliveryServiceParams(env, tab === 'service')

  const customParams =
    tab === 'environment' ? globalParams : tab === 'service' ? serviceParams : undefined

  const [search, setSearch] = useState('')
  const [svcFilter, setSvcFilter] = useState<string | undefined>(undefined)
  const [histCat, setHistCat] = useState<string>('')
  const [histQ, setHistQ] = useState('')
  const paramHistory = useDeliveryParamHistory(env, histCat, histQ, tab === 'history')

  const [editCustom, setEditCustom] = useState<{
    kind: 'global' | 'service'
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
  const [editBinding, setEditBinding] = useState<{
    serviceName: string
    current?: ServiceBinding
  } | null>(null)
  const [bindingHosts, setBindingHosts] = useState<string[]>([])
  const [bindingForm] = Form.useForm<BindingFields>()

  const [editParam, setEditParam] = useState<{
    key: string
    scope: string
    service?: string
    sensitive: boolean
  } | null>(null)
  const [paramForm] = Form.useForm<{ value: string }>()

  const [editSpec, setEditSpec] = useState<SpecDraft | null>(null)
  const zone = useSiteTimezone()
  const [certOpen, setCertOpen] = useState(false)
  const [editingCert, setEditingCert] = useState<SiteCertificate>()
  const [certForm] = Form.useForm<{
    name: string
    serviceName?: string
    subject?: string
    expiresAt?: string
  }>()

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
      onSuccess: () => setEditBinding(null),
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
      onSuccess: () => setEditParam(null),
    },
  )

  const saveCert = useAction((v: Parameters<typeof upsertSiteCert>[1]) => upsertSiteCert(env, v), {
    invalidate: [deliveryKeys.certs(env), [env, 'delivery', 'site-plan']],
    success: P.certSaved,
    form: certForm,
    onSuccess: () => {
      setCertOpen(false)
      certForm.resetFields()
    },
  })

  const saveCustomGlobal = useAction(
    (v: {
      id?: string
      appid: string
      key: string
      value: string
      description?: string
      sensitive?: boolean
    }) =>
      saveDeliveryGlobalParam(env, v.id, {
        appid: v.appid,
        key: v.key,
        value: v.value,
        description: v.description,
        sensitive: v.sensitive,
      }),
    {
      invalidate: parameterChangeKeys(env, 'global'),
      success: P.saved,
      form: customForm,
      onSuccess: () => {
        setEditCustom(null)
        customForm.resetFields()
      },
    },
  )

  const saveCustomService = useAction(
    (v: {
      id?: string
      appid: string
      mapping: string
      key: string
      value: string
      description?: string
      sensitive?: boolean
    }) =>
      saveDeliveryServiceParam(env, v.id, {
        appid: v.appid,
        mapping: v.mapping,
        key: v.key,
        value: v.value,
        description: v.description,
        sensitive: v.sensitive,
      }),
    {
      invalidate: parameterChangeKeys(env, 'service'),
      success: P.saved,
      form: customForm,
      onSuccess: () => {
        setEditCustom(null)
        customForm.resetFields()
      },
    },
  )

  const delGlobal = useAction((id: string) => deleteDeliveryGlobalParam(env, id), {
    invalidate: parameterChangeKeys(env, 'global'),
    success: P.deleted,
  })

  const delService = useAction((id: string) => deleteDeliveryServiceParam(env, id), {
    invalidate: parameterChangeKeys(env, 'service'),
    success: P.deleted,
  })

  const revealGlobal = useAction((id: string) => revealDeliveryGlobalParam(env, id), {
    onSuccess: (res) => {
      setRevealed(res)
    },
  })

  const revealService = useAction((id: string) => revealDeliveryServiceParam(env, id), {
    onSuccess: (res) => {
      setRevealed(res)
    },
  })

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

  const services = useMemo(() => versionDetail.data?.services ?? [], [versionDetail.data])
  const serviceOptions = useMemo(() => {
    const seen = new Set<string>()
    const add = (name?: string) => {
      const trimmed = name?.trim()
      if (trimmed) seen.add(trimmed)
    }
    for (const sv of services) add(sv.name)
    for (const b of plan.data?.bindings ?? []) add(b.serviceName)
    for (const item of serviceParams.data?.items ?? []) add(item.mapping)
    for (const cert of certs.data ?? []) add(cert.serviceName)
    return [...seen].map((name) => ({ value: name, label: name }))
  }, [services, plan.data?.bindings, serviceParams.data, certs.data])

  const openBindingEditor = (serviceName: string, defaultReplicas: number) => {
    const cur = bindingBySvc.get(serviceName)
    bindingForm.setFieldsValue({
      targetEnvironment: cur?.targetEnvironment || undefined,
      dynamicGroupId: cur?.dynamicGroupId || undefined,
      replicas: cur?.replicas || defaultReplicas || 1,
      port: cur?.port || undefined,
      workPath: cur?.workPath || '',
    })
    setBindingHosts(cur?.hosts ?? [])
    setEditBinding({ serviceName, current: cur })
  }

  const submitBinding = (v: BindingFields) => {
    if (!editBinding || !canWrite || tab !== 'plan' || saveBinding.isPending) return
    const cur = editBinding.current
    const next: ServiceBinding = {
      ...(cur ?? {
        product,
        serviceName: editBinding.serviceName,
        targetEnvironment: '',
        hosts: [],
        replicas: 1,
      }),
      product,
      serviceName: editBinding.serviceName,
      targetEnvironment: (v.targetEnvironment ?? '').trim(),
      hosts: bindingHosts,
      dynamicGroupId: v.dynamicGroupId || '',
      replicas: Number(v.replicas || 1),
      port: Number(v.port || 0),
      workPath: (v.workPath ?? '').trim(),
    }
    saveBinding.mutate({ product, versionId: activeVersionId, bindings: [next] })
  }

  const mergedParams = useMemo(() => {
    const targetScope = tab === 'environment' ? 'environment' : 'service'
    const kw = search.trim().toLowerCase()
    const valueMap = new Map<string, ParamValueView>()
    for (const p of plan.data?.parameters ?? []) {
      valueMap.set(`${p.scope}:${p.service ?? ''}:${p.key}`, p)
    }
    const suggestMap = new Map(
      (plan.data?.suggestions ?? []).map((s) => [
        `${s.scope}:${s.service ?? ''}:${s.key}`,
        s.value,
      ]),
    )
    const defs = (versionDetail.data?.parameters ?? []).filter((d) => d.scope === targetScope)
    const rows = defs.map((d) => {
      const id = `${d.scope}:${d.service ?? ''}:${d.key}`
      const val = valueMap.get(id)
      // D-02: an unsaved planned parameter is prefilled from this tab's own
      // parameters (the ones deploy templates use) when one has the same name.
      const suggestion = val ? undefined : suggestMap.get(id)
      return {
        key: d.key,
        scope: d.scope,
        service: d.service ?? '',
        ...parameterDisplay(d, val, suggestion),
        generated: !!val?.generated,
        updatedAt: val?.updatedAt,
      }
    })
    return rows.filter((r) => {
      if (targetScope === 'service' && svcFilter && r.service !== svcFilter) return false
      if (!kw) return true
      return r.key.toLowerCase().includes(kw) || r.service.toLowerCase().includes(kw)
    })
  }, [tab, plan.data, versionDetail.data, search, svcFilter])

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

  const paramCols: Column<ParamValueView>[] = [
    { key: 'k', title: P.paramCols.key, render: (_, r) => <Mono>{r.key}</Mono> },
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
      render: (_, r) =>
        r.generated ? (
          <Tag>{P.generated}</Tag>
        ) : r.suggested ? (
          <Tag>{P.suggested}</Tag>
        ) : (
          msg.common.empty
        ),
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
                    setEditParam({
                      key: r.key,
                      scope: r.scope,
                      service: r.service,
                      sensitive: r.sensitive,
                    })
                  },
                }
              : false,
          ]}
        />
      ),
    },
  ]

  const openNewCustomParam = (kind: 'global' | 'service') => {
    customForm.resetFields()
    customForm.setFieldsValue({
      appid: env,
      mapping: svcFilter || services[0]?.name || '',
      sensitive: false,
    })
    setEditCustom({ kind })
  }

  const openEditGlobalParam = (item: GlobalParamItem) => {
    customForm.setFieldsValue({
      appid: item.appid === 'ALL' ? 'ALL' : env,
      key: item.key,
      value: item.sensitive ? '' : (item.value ?? ''),
      description: item.description ?? '',
      sensitive: item.sensitive,
    })
    setEditCustom({
      kind: 'global',
      id: item.id,
      key: item.key,
      saved: item.sensitive ? { appid: item.appid, hasValue: item.hasValue } : undefined,
    })
  }

  const openEditServiceParam = (item: ServiceParamItem) => {
    customForm.setFieldsValue({
      appid: item.appid === 'ALL' ? 'ALL' : env,
      mapping: item.mapping,
      key: item.key,
      value: item.sensitive ? '' : (item.value ?? ''),
      description: item.description ?? '',
      sensitive: item.sensitive,
    })
    setEditCustom({
      kind: 'service',
      id: item.id,
      key: item.key,
      saved: item.sensitive
        ? { appid: item.appid, mapping: item.mapping, hasValue: item.hasValue }
        : undefined,
    })
  }

  const filteredGlobalParams = useMemo(() => {
    const kw = search.trim().toLowerCase()
    return (globalParams.data?.items ?? []).filter(
      (r) =>
        !kw || r.key.toLowerCase().includes(kw) || (r.description ?? '').toLowerCase().includes(kw),
    )
  }, [globalParams.data, search])

  const filteredServiceParams = useMemo(() => {
    const kw = search.trim().toLowerCase()
    return (serviceParams.data?.items ?? []).filter((r) => {
      if (svcFilter && r.mapping !== svcFilter) return false
      if (!kw) return true
      return r.key.toLowerCase().includes(kw) || r.mapping.toLowerCase().includes(kw)
    })
  }, [serviceParams.data, search, svcFilter])

  const globalCols: Column<GlobalParamItem>[] = [
    { key: 'k', title: P.paramCols.key, render: (_, r) => <Mono>{r.key}</Mono> },
    {
      key: 'app',
      title: P.paramScopeApp,
      width: 112,
      render: (_, r) => <Tag>{r.appid === 'ALL' ? P.scopeAllEnvs : P.scopeCurrentEnv}</Tag>,
    },
    {
      key: 'val',
      title: P.paramCols.value,
      render: (_, r) =>
        r.sensitive ? (
          r.hasValue ? (
            encryptedValue
          ) : (
            <StatusDot tone="neutral">{P.notSet}</StatusDot>
          )
        ) : r.value ? (
          <Mono>{r.value}</Mono>
        ) : (
          <span className="text-muted-foreground">{P.notSet}</span>
        ),
    },
    {
      key: 'desc',
      title: P.paramDesc,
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
      width: 196,
      render: (_, r) => (
        <RowActions
          actions={[
            canReveal && r.sensitive && r.hasValue
              ? { key: 'rev', label: P.reveal, onClick: () => revealGlobal.mutate(r.id) }
              : false,
            canWrite ? { key: 'ed', label: P.edit, onClick: () => openEditGlobalParam(r) } : false,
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
                        await delGlobal.mutateAsync(r.id)
                      },
                    }),
                }
              : false,
          ]}
        />
      ),
    },
  ]

  // 默认列在 1280 宽下放得下（DESIGN.md「表格」）：操作列按 max={2} 收进“更多”，避免自定义服务参数表横向溢出裁切时间列
  const serviceParamCols: Column<ServiceParamItem>[] = [
    { key: 'k', title: P.paramCols.key, render: (_, r) => <Mono>{r.key}</Mono> },
    { key: 'map', title: P.paramMapping, width: 140, dataIndex: 'mapping' },
    {
      key: 'app',
      title: P.paramScopeApp,
      width: 96,
      render: (_, r) => (
        <Tag>
          {r.appid === 'ALL' ? P.scopeAllEnvs : r.appid === env ? P.scopeCurrentEnv : r.appid}
        </Tag>
      ),
    },
    {
      key: 'val',
      title: P.paramCols.value,
      width: 120,
      render: (_, r) =>
        r.sensitive ? (
          r.hasValue ? (
            encryptedValue
          ) : (
            <StatusDot tone="neutral">{P.notSet}</StatusDot>
          )
        ) : r.value ? (
          <Mono>{r.value}</Mono>
        ) : (
          <span className="text-muted-foreground">{P.notSet}</span>
        ),
    },
    {
      key: 'desc',
      title: P.paramDesc,
      width: 120,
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
      width: 148,
      render: (_, r) => (
        <RowActions
          max={2}
          actions={[
            canReveal && r.sensitive && r.hasValue
              ? { key: 'rev', label: P.reveal, onClick: () => revealService.mutate(r.id) }
              : false,
            canWrite ? { key: 'ed', label: P.edit, onClick: () => openEditServiceParam(r) } : false,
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
                        await delService.mutateAsync(r.id)
                      },
                    }),
                }
              : false,
          ]}
        />
      ),
    },
  ]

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
      width: 88,
      render: (_, r) => (
        <Tag>{labelOf(P.historyCategory, r.category, 'delivery.paramCategory')}</Tag>
      ),
    },
    {
      key: 'sc',
      title: P.historyCols.scope,
      width: 120,
      render: (_, r) =>
        r.serviceName ||
        (r.scope === 'ALL'
          ? P.scopeAllEnvs
          : r.scope === env
            ? P.scopeCurrentEnv
            : r.scope || msg.common.empty),
    },
    { key: 'k', title: P.historyCols.key, render: (_, r) => <Mono>{r.paramKey}</Mono> },
    {
      key: 'act',
      title: P.historyCols.action,
      width: 72,
      render: (_, r) => <Tag>{labelOf(P.historyAction, r.action, 'delivery.paramAction')}</Tag>,
    },
    {
      key: 'old',
      title: P.historyCols.oldValue,
      width: 128,
      ellipsis: true,
      render: (_, r) => historyValue(r, r.oldValue),
    },
    {
      key: 'new',
      title: P.historyCols.newValue,
      width: 128,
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

  const certCols: Column<SiteCertificate>[] = [
    { key: 'n', title: P.certCols.name, ellipsis: true, dataIndex: 'name' },
    {
      key: 'svc',
      title: P.certCols.service,
      ellipsis: true,
      width: 120,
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
    { key: 'days', title: P.certCols.days, width: 80, align: 'right', dataIndex: 'daysRemaining' },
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
    validationErrors.length > 0 && `${P.validation} (${validationErrors.join(msg.common.listSep)})`,
    customParams?.data?.truncated && P.partial,
  ].filter(Boolean)
  const validationNotice = warnings.length ? (
    <Notice type="warning">{warnings.join(' ')}</Notice>
  ) : undefined

  const sharedToolbar: ToolbarProps = {
    search:
      tab === 'environment' || tab === 'service'
        ? { value: search, onChange: setSearch, placeholder: P.search }
        : undefined,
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
      if (activeVersionId) void plan.refetch()
      if (tab === 'environment') void globalParams.refetch()
      if (tab === 'service') void serviceParams.refetch()
    },
    refreshing: plan.isFetching || globalParams.isFetching || serviceParams.isFetching,
    actions:
      canWrite && customParams ? (
        <>
          <ParamImport
            key={tab}
            env={env}
            kind={tab === 'environment' ? 'global' : 'service'}
            existing={customParams.data?.items}
            truncated={customParams.data?.truncated}
            unavailable={!!customParams.error}
            onImported={() => {
              setSearch('')
              setSvcFilter(undefined)
            }}
          />
          <Button onClick={() => openNewCustomParam(tab === 'environment' ? 'global' : 'service')}>
            <Plus />
            {P.addParam}
          </Button>
        </>
      ) : undefined,
  }

  const showDualTables =
    !!activeVersionId &&
    ((tab === 'environment' &&
      ((globalParams.data?.items.length ?? 0) > 0 || !!globalParams.error)) ||
      (tab === 'service' && ((serviceParams.data?.items.length ?? 0) > 0 || !!serviceParams.error)))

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
          { key: 'certs', label: P.tabs.certs, to: `${base}/certs`, count: certs.data?.length },
          { key: 'history', label: P.tabs.history, to: `${base}/history` },
        ],
      }}
    >
      {tab === 'history' ? (
        <>
          <DataTable<ParamHistoryEntry>
            id="delivery.paramHistory"
            toolbar={{
              search: { value: histQ, onChange: setHistQ, placeholder: P.search },
              filters: [
                {
                  key: 'cat',
                  label: P.historyCols.category,
                  value: histCat || undefined,
                  onChange: (v) => setHistCat(v ?? ''),
                  options: [
                    { value: 'site_plan', label: P.historyCategory.site_plan },
                    { value: 'global', label: P.historyCategory.global },
                    { value: 'service', label: P.historyCategory.service },
                    { value: 'spec', label: P.historyCategory.spec },
                  ],
                },
              ],
              updatedAt: paramHistory.dataUpdatedAt,
              onRefresh: () => void paramHistory.refetch(),
              refreshing: paramHistory.isFetching,
            }}
            variant="bare"
            columns={historyCols}
            data={paramHistory.data ?? []}
            rowKey={(r) => r.id}
            query={paramHistory}
            empty={{ title: P.historyEmpty, description: P.historyEmptyDesc }}
          />
        </>
      ) : tab === 'certs' ? (
        <>
          <DataTable<SiteCertificate>
            id="delivery.certificates"
            toolbar={{
              updatedAt: certs.dataUpdatedAt,
              onRefresh: () => void certs.refetch(),
              refreshing: certs.isFetching,
              actions: canWrite ? (
                <Button onClick={() => openCert()}>
                  <Plus />
                  {P.addCert}
                </Button>
              ) : undefined,
            }}
            variant="bare"
            columns={certCols}
            data={certs.data ?? []}
            rowKey={(r) => r.id}
            query={certs}
            empty={{ title: msg.common.empty }}
          />
        </>
      ) : !activeVersionId && !customParams ? (
        versions.isLoading ? (
          <PaneSection>
            <Loading rows={6} />
          </PaneSection>
        ) : (
          <EmptyState
            title={P.noVersionTitle}
            description={P.noVersionDesc}
            action={
              <Button onClick={() => navigate(envHref(env, 'delivery/versions'))}>
                {P.goVersions}
              </Button>
            }
          />
        )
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
              render: (_, r) => <Tag>{r.tier}</Tag>,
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
          data={services}
          rowKey={(r) => r.name}
          query={plan}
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
                const spec = Object.keys(binding?.spec ?? {}).length ? binding?.spec : r.defaultSpec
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
                const run = runningBySvc.get(r.name)?.runningSpec
                const entries = Object.entries(run ?? {}).filter(([, v]) => !!v)
                return entries.length > 0 ? (
                  <Mono>{entries.map(([k, v]) => `${k}=${v}`).join(' · ')}</Mono>
                ) : (
                  <span className="text-muted-foreground">{P.noRunningSpec}</span>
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
                            setEditSpec({
                              env,
                              product,
                              versionId: activeVersionId,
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
          data={services}
          rowKey={(r) => r.name}
          query={plan}
          empty={{ title: msg.delivery.scene.noServices }}
        />
      ) : showDualTables ? (
        <>
          <Toolbar {...sharedToolbar} />
          {validationNotice && <PaneSection>{validationNotice}</PaneSection>}
          <PaneSection>
            <Notice type="info">{P.twoStoresNote}</Notice>
          </PaneSection>
          <Panel height="auto" variant="plain" padding="none">
            <DataTable<ParamValueView>
              variant="bare"
              columns={paramCols}
              data={mergedParams}
              rowKey={(r) => `${r.scope}:${r.service ?? ''}:${r.key}`}
              query={plan}
              empty={{ title: P.empty }}
            />
            {tab === 'environment' && (filteredGlobalParams.length > 0 || !!globalParams.error) && (
              <DataTable<GlobalParamItem>
                variant="bare"
                columns={globalCols}
                data={globalParams.data && filteredGlobalParams}
                rowKey={(r) => r.id}
                query={globalParams}
                empty={{ title: L.emptyList }}
              />
            )}
            {tab === 'service' && (filteredServiceParams.length > 0 || !!serviceParams.error) && (
              <DataTable<ServiceParamItem>
                variant="bare"
                columns={serviceParamCols}
                data={serviceParams.data && filteredServiceParams}
                rowKey={(r) => r.id}
                query={serviceParams}
                empty={{ title: L.emptyList }}
              />
            )}
          </Panel>
        </>
      ) : activeVersionId ? (
        <DataTable<ParamValueView>
          variant="bare"
          toolbar={sharedToolbar}
          notice={validationNotice}
          columns={paramCols}
          data={mergedParams}
          rowKey={(r) => `${r.scope}:${r.service ?? ''}:${r.key}`}
          query={plan}
          empty={{ title: P.empty }}
        />
      ) : tab === 'environment' ? (
        <DataTable<GlobalParamItem>
          variant="bare"
          toolbar={sharedToolbar}
          notice={validationNotice}
          columns={globalCols}
          data={globalParams.data && filteredGlobalParams}
          rowKey={(r) => r.id}
          query={globalParams}
          empty={{ title: L.emptyList }}
        />
      ) : (
        <DataTable<ServiceParamItem>
          variant="bare"
          toolbar={sharedToolbar}
          notice={validationNotice}
          columns={serviceParamCols}
          data={serviceParams.data && filteredServiceParams}
          rowKey={(r) => r.id}
          query={serviceParams}
          empty={{ title: L.emptyList }}
        />
      )}
      <FormDrawer
        open={editBinding !== null && canWrite && tab === 'plan'}
        title={editBinding ? P.bindingTitle(editBinding.serviceName) : ''}
        size={720}
        submitting={saveBinding.isPending}
        onClose={() => setEditBinding(null)}
        onSubmit={() => bindingForm.submit()}
      >
        <Form form={bindingForm} scrollToFirstError onFinish={submitBinding}>
          <Form.Item name="targetEnvironment" label={P.target}>
            <TargetEnvironmentField env={env} canReadTargets={canReadTargets} />
          </Form.Item>
          <Form.Item label={P.hosts}>
            <HostPicker
              env={env}
              value={bindingHosts}
              onChange={setBindingHosts}
              valueKey="hostName"
            />
          </Form.Item>
          <Form.Item
            name="dynamicGroupId"
            label={P.group}
            extra={groupHint(groupById.get(pickedGroup ?? '')?.matchedHosts)}
          >
            <Select
              clearable
              searchable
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
        open={!!editParam && canWrite && tab === editParam.scope}
        title={editParam ? P.editTitle(editParam.key) : ''}
        size={480}
        submitting={saveParam.isPending}
        onClose={() => setEditParam(null)}
        onSubmit={() => paramForm.submit()}
      >
        <Form
          form={paramForm}
          scrollToFirstError
          onFinish={(v) => {
            if (!editParam || !canWrite || tab !== editParam.scope || saveParam.isPending) return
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
      {editSpec &&
        canWrite &&
        !perms.error &&
        tab === 'spec' &&
        env === editSpec.env &&
        product === editSpec.product &&
        activeVersionId === editSpec.versionId && (
          <SpecEditor
            draft={editSpec}
            close={() => setEditSpec(null)}
            stale={
              !!plan.error ||
              editSpec.current?.updatedAt !== bindingBySvc.get(editSpec.serviceName)?.updatedAt
            }
          />
        )}
      <FormDrawer
        open={
          !!editCustom &&
          canWrite &&
          tab === (editCustom.kind === 'global' ? 'environment' : 'service')
        }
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
        size={480}
        submitting={saveCustomGlobal.isPending || saveCustomService.isPending}
        onClose={() => setEditCustom(null)}
        onSubmit={() => customForm.submit()}
      >
        <Form
          form={customForm}
          scrollToFirstError
          onFinish={(v) => {
            if (
              !editCustom ||
              !canWrite ||
              !customParams ||
              saveCustomGlobal.isPending ||
              saveCustomService.isPending
            )
              return
            if (editCustom.kind === 'global') {
              saveCustomGlobal.mutate({
                id: editCustom.id,
                appid: v.appid || env,
                key: v.key.trim(),
                value: v.value ?? '',
                description: (v.description ?? '').trim(),
                sensitive: !!v.sensitive,
              })
            } else {
              saveCustomService.mutate({
                id: editCustom.id,
                appid: v.appid || env,
                mapping: (v.mapping ?? '').trim(),
                key: v.key.trim(),
                value: v.value ?? '',
                description: (v.description ?? '').trim(),
                sensitive: !!v.sensitive,
              })
            }
          }}
          onValuesChange={(delta) => {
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
        title={editingCert ? R.editCert : P.addCert}
        size={480}
        submitting={saveCert.isPending}
        onClose={() => setCertOpen(false)}
        onSubmit={() => certForm.submit()}
      >
        <Form
          form={certForm}
          scrollToFirstError
          onFinish={(v) => {
            if (!canWrite || tab !== 'certs' || saveCert.isPending) return
            const existing = certs.data?.find((c) => c.name === v.name.trim())
            if (
              editingCert
                ? existing?.id !== editingCert.id || existing.updatedAt !== editingCert.updatedAt
                : existing
            ) {
              certForm.setFields([
                { name: 'name', errors: [editingCert ? R.certConflict : R.duplicateCert] },
              ])
              return
            }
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
              name: v.name.trim(),
              serviceName: v.serviceName?.trim(),
              subject: v.subject?.trim(),
              expiresAt,
            })
          }}
        >
          <Notice>{R.certNote}</Notice>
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
        open={!!revealed && canReveal && !!customParams}
        title={revealed && P.revealTitle(revealed.key)}
        width={440}
        onClose={() => setRevealed(undefined)}
      >
        {revealed && canReveal && <CopyText value={revealed.value} />}
      </Modal>
    </Panel>
  )
}
