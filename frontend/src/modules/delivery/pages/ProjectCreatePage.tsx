// 新建交付工程（页面设计「新建工程」，整页表单模式）：选择场景、目标产品版本与工程信息，创建后进入步骤工作台。
// 两栏（D25）：右边摘要栏写这个场景会经过哪些步骤、选中的版本里有什么（服务分层、制品、参数、签名）。
import { useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from '@/lib/router'

import { msg } from '@/i18n'
import type { CreateProjectRequest } from '@/api/schema'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { formatTime } from '@/lib/format'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { usePageCrumbs } from '@/lib/page/meta'
import {
  createProject,
  useScenarios,
  type ScenarioDef,
  deliveryKeys,
  useEnvVersions,
  useLiveProducts,
  useProductVersion,
} from '../api'
import { tierOrder } from '../util'
import {
  AsideSection,
  Button,
  DescriptionList,
  ErrorState,
  Form,
  FormPage,
  Input,
  NumberedSteps,
  OptionCards,
  PageLoading,
  Select,
  StatusDot,
  Textarea,
  TextLink,
} from '@/kit'

const D = msg.delivery
const C = D.create

type CreateFormValues = Pick<
  CreateProjectRequest,
  'name' | 'targetVersionId' | 'product' | 'description'
>

export function ProjectCreatePage() {
  const env = useRequiredEnvId()
  usePageCrumbs([{ label: D.list.newProject }])
  const scenarios = useScenarios(env)
  // 从产品版本点过来时已经选好版本；停用了或者没有了就让人重新选
  const [search] = useSearchParams()
  const wanted = search.get('versionId')
  const versions = useEnvVersions(env, !!wanted)
  const version = versions.data?.find((v) => v.id === wanted && !v.disabledAt)
  if (scenarios.isLoading || versions.isLoading) return <PageLoading />
  if (scenarios.error || !scenarios.data?.length)
    return (
      <ErrorState
        error={scenarios.error ?? new Error(C.noScenarios)}
        onRetry={() => void scenarios.refetch()}
      />
    )
  return (
    <CreateForm
      key={env}
      env={env}
      scenarios={scenarios.data}
      targetVersionId={version?.id}
      services={search.getAll('service')}
    />
  )
}

function CreateForm({
  env,
  scenarios,
  targetVersionId,
  services,
}: {
  env: string
  scenarios: ScenarioDef[]
  targetVersionId?: string
  /** 只部署这几个服务；空的是全部 */
  services: string[]
}) {
  const navigate = useNavigate()
  const [form] = Form.useForm<CreateFormValues>()
  const [code, setCode] = useState<string>('deploy')
  const scenario = scenarios.find((entry) => entry.code === code)
  const needsVersion = !!scenario?.requiresVersion
  const versions = useEnvVersions(env, needsVersion)
  const products = useLiveProducts(env, !!scenario && !needsVersion)
  const options = needsVersion ? versions : products
  const failed = options.error && options
  const loading = options.isLoading
  const live = products.data ?? []
  const versionOptions = (versions.data ?? [])
    .filter((v) => !v.disabledAt)
    .map((v) => ({
      value: v.id,
      label: `${v.product} · ${v.version} (${v.signedVerified ? C.signed : C.unsigned})`,
      disabled: code === 'upgrade' && !v.upgradeAllowed,
      meta: v,
    }))
  const versionById = new Map(versionOptions.map((option) => [option.value, option]))
  const selected = versionById.get(Form.useWatch('targetVersionId', form) ?? '')
  // 范围是按带过来的那个版本定的，换了版本就不再适用
  const [scope, setScope] = useState(services)
  const only = needsVersion && selected?.value === targetVersionId ? scope : []
  const picked = useProductVersion(
    needsVersion && !versions.error && !selected?.disabled ? selected?.value : undefined,
  )
  const tierCounts = useMemo(() => {
    const m = new Map<string, number>()
    for (const sv of picked.data?.services ?? []) m.set(sv.tier, (m.get(sv.tier) ?? 0) + 1)
    return [...m.entries()].sort(([a], [b]) => tierOrder(a) - tierOrder(b))
  }, [picked.data])

  const create = useAction((body: CreateProjectRequest) => createProject(env, body), {
    invalidate: [deliveryKeys.projects(env)],
    success: C.created,
    form,
  })

  const submit = (values: CreateFormValues) => {
    if (!scenario || failed || loading || create.isPending) return
    const choice = versionById.get(values.targetVersionId ?? '')
    if (needsVersion && (!choice || choice.disabled)) {
      form.setFields([
        {
          name: 'targetVersionId',
          errors: [choice?.disabled ? C.cannotUpgrade : C.versionRequired],
        },
      ])
      return
    }
    if (!needsVersion && !live.includes(values.product ?? '')) {
      form.setFields([{ name: 'product', errors: [C.productRequired] }])
      return
    }
    create.mutate(
      {
        name: values.name.trim(),
        scenario: scenario.code,
        description: values.description?.trim(),
        ...(needsVersion ? { targetVersionId: choice?.value } : { product: values.product }),
        ...(only.length > 0 && { selectedServices: only }),
      },
      { onSuccess: (proj) => navigate(envHref(env, `delivery/projects/${enc(proj.id)}`)) },
    )
  }

  return (
    <FormPage
      actions={
        <>
          <Button variant="outline" onClick={() => navigate(envHref(env, 'delivery/projects'))}>
            {msg.common.cancel}
          </Button>
          <Button
            disabled={!scenario || !!failed || loading}
            loading={create.isPending}
            onClick={() => form.submit()}
          >
            {C.submit}
          </Button>
        </>
      }
      aside={
        <>
          <AsideSection title={C.flowTitle}>
            <NumberedSteps
              items={(scenario?.steps ?? []).map((stage) => ({
                key: stage.key,
                title: stage.label,
                detail:
                  stage.children?.map((item) => item.label).join(msg.common.listSep) ||
                  stage.description,
              }))}
            />
            <span className="text-13 text-muted-foreground">{C.flowNote}</span>
          </AsideSection>
          {needsVersion ? (
            <AsideSection title={C.versionTitle}>
              {picked.data ? (
                <DescriptionList
                  columns={2}
                  items={[
                    { label: C.versionFacts.product, value: picked.data.product },
                    { label: C.versionFacts.version, value: picked.data.version },
                    {
                      label: C.versionFacts.signature,
                      value: (
                        <StatusDot tone={picked.data.signedVerified ? 'success' : 'neutral'}>
                          {picked.data.signedVerified ? C.signed : C.unsigned}
                        </StatusDot>
                      ),
                    },
                    { label: C.versionFacts.importedAt, value: formatTime(picked.data.createdAt) },
                    {
                      label: C.versionFacts.services,
                      value: tierCounts.length
                        ? tierCounts.map(([t, n]) => C.tierCount(t, n)).join(msg.common.listSep)
                        : msg.common.empty,
                      span: 'all',
                    },
                    {
                      label: C.versionFacts.artifacts,
                      value: C.countOf(picked.data.artifacts?.length ?? 0),
                    },
                    {
                      label: C.versionFacts.params,
                      value: C.countOf(picked.data.parameters?.length ?? 0),
                    },
                  ]}
                />
              ) : (
                <span className="text-13 text-muted-foreground">{C.versionPick}</span>
              )}
            </AsideSection>
          ) : (
            <AsideSection title={C.versionSourceTitle}>
              <span className="text-13 text-muted-foreground">
                {code === 'rollback' ? C.versionRollback : C.versionFromLedger}
              </span>
            </AsideSection>
          )}
        </>
      }
    >
      <Form
        form={form}
        initialValues={{ targetVersionId }}
        onFinish={submit}
        disabled={create.isPending}
      >
        <Form.Item label={C.scenario}>
          <OptionCards
            label={C.scenario}
            columns={3}
            options={scenarios.map((item) => ({
              value: item.code,
              title: item.label,
              description: item.description,
              topic: item.code,
            }))}
            value={code}
            onChange={(next) => {
              form.resetFields(['product', 'targetVersionId'])
              setCode(next)
            }}
          />
        </Form.Item>

        <Form.Item
          name="name"
          label={C.name}
          rules={[
            { required: true, message: C.nameRequired },
            { max: 256, message: C.nameTooLong },
          ]}
        >
          <Input />
        </Form.Item>

        {failed ? (
          <ErrorState compact error={failed.error} onRetry={() => void failed.refetch()} />
        ) : needsVersion ? (
          <Form.Item
            name="targetVersionId"
            label={C.version}
            rules={[{ required: true, message: C.versionRequired }]}
            extra={
              <>
                {C.versionHelp}{' '}
                <TextLink to={envHref(env, 'delivery/versions')}>{C.importVersion}</TextLink>
              </>
            }
          >
            <Select
              searchable
              placeholder={C.versionPlaceholder}
              loading={loading}
              emptyText={C.noVersions}
              options={versionOptions}
              renderOption={(opt) => {
                const item = versionById.get(opt.value)
                if (!item) return opt.label
                return (
                  <div>
                    <div className="font-semibold">
                      {item.meta.product} · {item.meta.version}
                    </div>
                    <div className="text-13 text-muted-foreground">
                      <StatusDot tone={item.meta.signedVerified ? 'success' : 'neutral'}>
                        {item.meta.signedVerified ? C.signed : C.unsigned}
                      </StatusDot>{' '}
                      · {C.importedAt(formatTime(item.meta.createdAt))}
                      {item.disabled && ` · ${C.cannotUpgrade}`}
                    </div>
                  </div>
                )
              }}
            />
          </Form.Item>
        ) : (
          <Form.Item
            name="product"
            label={C.product}
            rules={[{ required: true, message: C.productRequired }]}
          >
            <Select
              searchable
              loading={loading}
              options={live.map((p) => ({ value: p, label: p }))}
            />
          </Form.Item>
        )}

        {only.length > 0 && (
          <Form.Item label={C.scope}>
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
              {C.scopeOnly(only)}
              <Button variant="outline" size="sm" onClick={() => setScope([])}>
                {C.scopeAll}
              </Button>
            </div>
          </Form.Item>
        )}

        <Form.Item
          name="description"
          label={C.description}
          rules={[{ max: 500, message: C.descriptionTooLong }]}
        >
          <Textarea rows={3} />
        </Form.Item>
      </Form>
    </FormPage>
  )
}
