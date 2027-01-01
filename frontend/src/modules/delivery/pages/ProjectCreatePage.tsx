// 新建交付工程（页面设计「新建工程」，整页表单模式）：选择场景、目标产品版本与工程信息，创建后进入步骤工作台。
// 两栏（D25）：右边摘要栏写这个场景会经过哪些步骤、选中的版本里有什么（服务分层、制品、参数、签名）。
import { useEffect, useMemo, useRef, useState } from 'react'
import { useVersionImport } from '../sections/useVersionImport'
import { useNavigate, useSearchParams } from '@/lib/router'

import { msg } from '@/i18n'
import { ProductName } from '../sections/ProductName'
import { VersionField } from '../sections/VersionField'
import type { CreateProjectRequest, ProductVersionListItem } from '@/api/schema'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { formatTime } from '@/lib/format'
import { useAction } from '@/lib/query/action'
import { manifestInvalidations } from '@/domain/Manifests/requests'
import { enc } from '@/lib/request/client'
import { usePageCrumbs } from '@/lib/page/meta'
import {
  createProject,
  useScenarios,
  type ScenarioDef,
  deliveryKeys,
  useVersionPage,
  useLiveProducts,
  useProductVersion,
} from '../api'
import { groupByTier, tierLabel } from '../util'
import {
  AsideSection,
  Button,
  DescriptionList,
  ErrorState,
  PageLoading,
  Form,
  FormPage,
  Input,
  NumberedSteps,
  Notice,
  Loading,
  OptionCards,
  Select,
  StatusDot,
  Textarea,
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
  const [search] = useSearchParams()
  const initialVersion = search.get('versionId') || undefined
  const initialServices = [...new Set(search.getAll('service'))]
  const scenarios = useScenarios(env)
  if (scenarios.isLoading) return <PageLoading />
  if (scenarios.error || !scenarios.data?.length)
    return (
      <ErrorState
        error={scenarios.error ?? new Error(C.noScenarios)}
        onRetry={() => void scenarios.refetch()}
      />
    )
  return (
    <CreateForm
      key={JSON.stringify([env, initialVersion, initialServices])}
      env={env}
      initialVersion={initialVersion}
      initialServices={initialServices}
      scenarios={scenarios.data}
    />
  )
}

function CreateForm({
  env,
  scenarios,
  initialVersion,
  initialServices,
}: {
  env: string
  scenarios: ScenarioDef[]
  initialVersion?: string
  initialServices: string[]
}) {
  const navigate = useNavigate()
  const [form] = Form.useForm<CreateFormValues>()
  const [code, setCode] = useState<string>('deploy')
  const scenario = scenarios.find((entry) => entry.code === code)
  const needsVersion = !!scenario?.requiresVersion
  const watchedVersion = Form.useWatch('targetVersionId', form)
  const targetId = needsVersion
    ? watchedVersion || (code === 'deploy' ? initialVersion : undefined)
    : undefined
  // 不选版本的场景也读一页版本：现网产品只有编码，名称在版本清单里
  const versions = useVersionPage(env, '', '', { enabled: !!scenario, versionId: targetId })
  const products = useLiveProducts(env, !!scenario && !needsVersion)
  const options = needsVersion ? versions : products
  const failed = options.error && options
  const live = products.data ?? []
  const nameOf = (code: string) =>
    versions.data?.items.find((v) => v.product === code)?.name || code
  const selected = versions.data?.items.find((v) => v.id === targetId)
  const unavailable = (v: ProductVersionListItem) =>
    v.disabledAt
      ? C.unavailable
      : code === 'upgrade' && !v.upgradeAllowed
        ? C.cannotUpgrade
        : undefined
  const blocked =
    targetId && versions.isSuccess ? (selected ? unavailable(selected) : C.unavailable) : undefined
  const picked = useProductVersion(!versions.error && !blocked ? selected?.id : undefined)
  const details = picked.data
  const [scope, setScope] = useState(initialServices)
  const only = code === 'deploy' && initialVersion && initialVersion === selected?.id ? scope : []
  const invalidScope =
    !!details && only.some((name) => !details.services?.some((s) => s.name === name))
  const mismatch =
    !!selected &&
    !!details &&
    (details.id !== selected.id ||
      details.product !== selected.product ||
      details.version !== selected.version ||
      details.manifestSha256 !== selected.manifestSha256 ||
      !!details.disabledAt)
  const loading = options.isLoading || (!!selected && !blocked && picked.isLoading)
  const invalid = needsVersion && (!!blocked || !!picked.error || mismatch || invalidScope)
  const manualName = useRef(false)
  const [startedAt] = useState(() => formatTime(new Date()))
  const product = Form.useWatch('product', form)
  const target = needsVersion
    ? selected && !invalid
      ? `${selected.name || selected.product} ${selected.version}`
      : ''
    : product && nameOf(product)
  // 先替他选好：能用的版本里最近引入的一个，现网只有一个产品时就是它。选过的不动
  const suggested = needsVersion
    ? versions.data?.items.find((v) => !unavailable(v))?.id
    : live.length === 1
      ? live[0]
      : undefined
  const unpicked = needsVersion ? !targetId : !product
  useEffect(() => {
    if (unpicked && suggested && !failed)
      form.setFieldValue(needsVersion ? 'targetVersionId' : 'product', suggested)
  }, [form, needsVersion, suggested, unpicked, failed])
  useEffect(() => {
    if (!manualName.current && !failed) {
      const name =
        target && scenario
          ? C.suggestedName([...target].slice(0, 102).join(''), scenario.label, startedAt)
          : ''
      form.setFieldValue('name', name)
    }
  }, [form, target, scenario, startedAt, failed])
  const tierCounts = useMemo(() => groupByTier(picked.data?.services ?? []), [picked.data])

  const create = useAction((body: CreateProjectRequest) => createProject(env, body), {
    invalidate: [deliveryKeys.projects(env), ...manifestInvalidations(env)],
    success: C.created,
    form,
  })

  const importer = useVersionImport(env, {
    inline: true,
    disabled: create.isPending,
    onImported: (id) => {
      setScope([])
      form.setFieldValue('targetVersionId', id)
    },
  })
  const submit = (values: CreateFormValues) => {
    if (!scenario || failed || loading || invalid || create.isPending) return
    if (needsVersion && (!selected || !details || selected.id !== values.targetVersionId)) {
      form.setFields([{ name: 'targetVersionId', errors: [C.versionRequired] }])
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
        ...(only.length > 0 && { selectedServices: only }),
        ...(needsVersion ? { targetVersionId: selected?.id } : { product: values.product }),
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
            disabled={!scenario || !!failed || loading || invalid}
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
          </AsideSection>
          {needsVersion ? (
            <AsideSection title={C.versionTitle}>
              {picked.isLoading && !!selected && !blocked ? (
                <Loading />
              ) : picked.error ? (
                <ErrorState compact error={picked.error} onRetry={() => void picked.refetch()} />
              ) : mismatch ? (
                <Notice type="warning">{D.catalog.versionChanged}</Notice>
              ) : picked.data && selected && !blocked ? (
                <DescriptionList
                  columns={2}
                  items={[
                    {
                      label: C.versionFacts.product,
                      value: <ProductName name={picked.data.name} code={picked.data.product} />,
                    },
                    { label: C.versionFacts.version, value: picked.data.version },
                    {
                      label: C.versionFacts.signature,
                      value: (
                        <StatusDot tone={picked.data.signedVerified ? 'success' : 'neutral'}>
                          {picked.data.signedVerified ? C.signed : C.unsigned}
                        </StatusDot>
                      ),
                    },
                    {
                      label: C.versionFacts.importedAt,
                      value: formatTime(picked.data.createdAt),
                    },
                    {
                      label: C.versionFacts.services,
                      value: tierCounts.length
                        ? tierCounts
                            .map(([tier, services]) =>
                              C.tierCount(tierLabel(tier), services.length),
                            )
                            .join(msg.common.listSep)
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
        initialValues={{ targetVersionId: initialVersion }}
        onValuesChange={(changed) => {
          if ('name' in changed) manualName.current = true
          if ('targetVersionId' in changed && changed.targetVersionId !== initialVersion)
            setScope([])
        }}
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
              form.setFieldsValue({
                product: undefined,
                targetVersionId: next === 'deploy' ? initialVersion : undefined,
              })
              if (next !== code) setScope([])
              setCode(next)
            }}
          />
        </Form.Item>

        <Form.Item
          name="name"
          label={C.name}
          rules={[
            { required: true, whitespace: true, message: C.nameRequired },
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
                {blocked && <Notice type="warning">{blocked}</Notice>}
                {importer.button ? (
                  <>
                    {C.versionHelp} {importer.button}
                  </>
                ) : (
                  C.askAdmin
                )}
              </>
            }
          >
            <VersionField
              env={env}
              aria-label={C.version}
              placeholder={C.versionPlaceholder}
              loading={versions.isLoading}
              emptyHint={C.noVersions}
              first={!targetId ? versions.data : undefined}
              current={selected}
              itemDisabled={unavailable}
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
              emptyText={C.noProducts}
              options={live.map((p) => ({ value: p, label: nameOf(p) }))}
            />
          </Form.Item>
        )}

        {only.length > 0 && (
          <Form.Item label={C.scope}>
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
              {invalidScope ? <Notice type="warning">{C.scopeInvalid}</Notice> : C.scopeOnly(only)}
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
      {needsVersion && importer.dialog}
    </FormPage>
  )
}
