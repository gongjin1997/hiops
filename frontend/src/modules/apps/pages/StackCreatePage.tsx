import { useStepTypes } from '@/lib/query/steps'
import { publishedParameters } from '../stepInputs'
import stepText from '../stepMessages.json'
// 新建部署堆栈（页面设计「部署堆栈」，整页表单模式）：自动生成堆栈名、选部署模板、按模板声明渲染结构化参数输入（含 HostPicker / Switch），生产环境二次确认。
// 两栏（D25）：右边摘要栏列出模板会执行的步骤（缺执行条件的步骤标出原因和去配置）和目标主机；有步骤缺条件时不启动。
import { useIntent } from '../intent'
import { useEffect, useMemo, useRef, useState } from 'react'
import { Link, useNavigate } from '@/lib/router'
import { RefreshCw, TriangleAlert } from 'lucide-react'
import { msg } from '@/i18n'
import { TargetHostList } from '@/domain/HostPicker/HostPicker'
import { useNavigation } from '@/lib/auth'
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { deploymentRecordHref } from '@/lib/executions/links'
import { formatTime } from '@/lib/format'
import { useAction } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { appsKeys, createStack, type TemplateStep } from '../api'
import { StackParameterRow, ValueHint } from '../sections/ParameterFields'
import { Connection } from '../sources/Connection'
import { parameterError, stackValues, type Override } from '../parameters'
import P from '../parameterMessages.json'
import { SourceFields } from '../stackSources/SourceFields'
import { useStackSources } from '../stackSources/useStackSources'
import { displayRows, sourceName } from '../stackSources/model'
import S from '../stackSources/messages.json'
import { StackTemplateCard } from '../templatePicker/StackTemplateCard'
import M from '../templatePicker/messages.json'
import { useStackChoice, useStackDefinition } from '../stackSources/choice'
import { GroupDiagram } from '../sections/GroupDiagram'
import { deploymentGraph } from '../groupGraph'
import { runnable, versionHref, validVersion, type TemplateChoice } from '../versions/requests'
import L from '../versions/messages.json'
import { fixPath, hostAction, stepType } from '../hostOperations/declarations'
import { stepBlocked } from '../hostOperations/validate'
import { HostActionNotice } from '../hostOperations/RegistrationGuidance'
import O from '../hostOperations/messages.json'
import { generateStackName } from '../util'
import s from '../apps.module.css'
import {
  AsideSection,
  Button,
  Checkbox,
  ConfirmProvider,
  DescriptionList,
  ErrorState,
  Field,
  FormLock,
  FormPage,
  Hint,
  Input,
  Loading,
  Notice,
  NumberedSteps,
  PageLoading,
  SectionTitle,
  toast,
  useConfirm,
  useErrorFocus,
  useUnsavedGuard,
} from '@/kit'
import { usePageCrumbs } from '@/lib/page/meta'

const C = msg.apps.stacks.createPage

export function StackCreatePage() {
  const env = useRequiredEnvId()
  usePageCrumbs([{ label: C.title }])
  const nav = useNavigation(env)
  if (nav.isLoading) return <PageLoading />
  if (nav.error) return <ErrorState error={nav.error} onRetry={() => void nav.refetch()} />
  const permissions = nav.data?.permissions ?? []
  if (!permissions.includes('deploy.template:read'))
    return <Notice type="warning">{L.noAccess}</Notice>
  return <StackForm key={env} env={env} permissions={permissions} />
}

/** 数据库连接直接引用某个参数时，这个参数用连接选择器填写。 */
function connectionParams(steps: TemplateStep[]) {
  return new Set(
    steps.flatMap((st) => {
      const ref = st.type === 'sqlTool' && !st.disable ? st.config?.connectionRef : undefined
      const match = typeof ref === 'string' && /^\$\{([A-Za-z_][A-Za-z0-9_.-]{0,127})\}$/.exec(ref)
      return match ? [match[1]] : []
    }),
  )
}

type StackProps = { env: string; permissions: string[] }

// 名称属于本次建栈。参数、标签、预览和确认框只属于当前模板版本。
function StackForm(props: StackProps) {
  const choice = useStackChoice(props.env)
  return (
    <ConfirmProvider
      key={JSON.stringify([choice.kind, choice.templateId, choice.version, choice.revision])}
    >
      <StackRequest {...props} choice={choice} />
    </ConfirmProvider>
  )
}

function StackRequest({
  env,
  permissions,
  choice,
}: StackProps & { choice: ReturnType<typeof useStackChoice> }) {
  const {
    kind,
    templateId,
    version,
    revision,
    list,
    select,
    name: [name, setName],
    service: [serviceName, setServiceName],
  } = choice
  const prod = productionConfirmMeta(useCurrentEnvironment().env, env)
  const navigate = useNavigate()
  const confirm = useConfirm()
  const intent = useIntent()
  const fields = useRef<HTMLDivElement>(null)

  const [overrides, setOverrides] = useState(new Map<string, Override>())
  const [onlyMissing, setOnlyMissing] = useState(false)
  const [editingKey, setEditingKey] = useState<string>()
  const [dropped, setDropped] = useState(false)
  const [tried, setTried] = useState(false)

  const { detail, template, deployment, invalid, replacement } = useStackDefinition(env, choice)
  const columns = useMemo(
    () => deployment && template && deploymentGraph(deployment),
    [deployment, template],
  )
  const stepTypes = useStepTypes(env)
  const registry = stepTypes.data
  const steps = template?.steps ?? []
  const unmet = steps.flatMap((st) => {
    const reason = registry && stepBlocked(st, registry)
    return reason ? [{ key: st.key, reason }] : []
  })
  const operations = steps.some((st) => hostAction(st.type) && !st.disable)
  const empty = !runnable(steps)
  const blocked =
    !template ||
    detail.isFetching ||
    stepTypes.isFetching ||
    !registry ||
    !!stepTypes.error ||
    empty ||
    !!unmet.length ||
    !!deployment?.issues?.length

  const connections = useMemo(() => connectionParams(template?.steps ?? []), [template])
  const { rows: localRows, inputs } = stackValues(template?.parameters ?? [], overrides)
  const sources = useStackSources(
    env,
    blocked ? undefined : template,
    permissions,
    localRows.flatMap((row) => (row.override === undefined ? [] : [row.param.key])),
    serviceName.trim(),
    kind,
  )
  const rows = sources.enabled ? displayRows(localRows, sources.preview) : localRows
  const emptyManual = sources.enabled && rows.some((row) => row.override === '')
  const missing = rows.filter((row) => row.missing)
  const missingRequired = missing.filter((row) => row.param.required)
  // 正在填写的未配置项保留到失焦，避免输入首个字符后行被过滤。
  const visibleRows = onlyMissing
    ? rows.filter((r) => r.missing || r.param.key === editingKey)
    : rows
  const targetHosts = [
    ...new Set(
      rows.flatMap((row) =>
        row.param.type === 'host' && row.resolved ? row.resolved.split(',').filter(Boolean) : [],
      ),
    ),
  ]

  // 刷新时仅保留当前模板里同名同类型的覆盖。已移除的键不能随请求带回。
  useEffect(() => {
    if (!template) return
    const types = new Map(template.parameters.map((p) => [p.key, p.type]))
    const kept = new Map([...overrides].filter(([key, item]) => types.get(key) === item.type))
    if (kept.size !== overrides.size) {
      setOverrides(kept)
      setDropped(true)
    }
  }, [template, overrides])

  const submitMutation = useAction(
    async (confirmEnvironment?: string) => {
      const body = {
        name: name.trim() || undefined,
        templateKind: kind,
        templateId,
        templateVersion: version,
        templateRevision: template?.revision,
        serviceName: serviceName.trim() || undefined,
        parameters: inputs,
        confirmEnvironment,
        ...sources.submission,
      }
      return createStack(env, body, intent.key(env, body))
    },
    {
      invalidate: [
        appsKeys.records(env),
        ...(kind
          ? [
              appsKeys.runGroups(env),
              ...(deployment?.members ?? []).map((m) => appsKeys.template(env, m.templateId)),
            ]
          : [appsKeys.template(env, templateId)]),
      ],
      success: L.accepted,
      errorToast: false,
    },
  )

  const dirty = overrides.size > 0 || sources.labels.length > 0
  useUnsavedGuard(dirty && !submitMutation.isPending && !submitMutation.isSuccess)
  // 等提交成功状态解除草稿离开保护后再进入回执页。
  const savedId = submitMutation.data?.id
  useEffect(() => {
    if (savedId) navigate(deploymentRecordHref(env, 'stack', savedId))
  }, [env, navigate, savedId])

  const changeTemplate = async (choice: TemplateChoice) => {
    if (
      kind === choice.kind &&
      templateId === choice.id &&
      version === choice.version &&
      revision === choice.revision
    )
      return
    if (
      dirty &&
      !(await confirm({
        title: P.switchTemplate,
        content: P.replace,
        okText: P.switchTemplate,
        warning: true,
      }))
    )
      return
    select(choice)
  }
  const refresh = () => {
    submitMutation.reset()
    sources.refresh()
    setDropped(false)
    void list.refetch()
    void stepTypes.refetch()
    if (version && validVersion(version)) void detail.refetch()
  }

  const errors = isApiError(submitMutation.error) ? submitMutation.error.fieldErrors : []
  const showErrors = useErrorFocus(fields, submitMutation.error)
  const handleSubmit = async () => {
    setTried(true)
    setOnlyMissing(false)
    showErrors()
    const problem = blocked
      ? templateId
        ? P.invalidTemplate
        : C.selectTemplateFirst
      : emptyManual
        ? S.emptyManual
        : sources.blocked
          ? S.blocked
          : missingRequired.length
            ? C.missingParams(missingRequired.length)
            : rows.some((row) => row.invalid) && P.boolInvalid
    if (problem) return void toast.error(problem)
    if (
      prod.isProd &&
      !(await confirm({
        title: C.prodConfirmTitle(name.trim() || (template?.name ?? '')),
        content: C.prodConfirmBody,
        okText: C.submit,
        ...prod.confirmProps,
      }))
    )
      return
    submitMutation.mutate(prod.confirmEnvironment, { onError: sources.reject })
  }

  return (
    <FormPage
      actions={
        <>
          <Button variant="outline" onClick={() => navigate(envHref(env, 'apps/records'))}>
            {msg.common.cancel}
          </Button>
          <Button
            disabled={emptyManual || sources.blocked || (!!templateId && blocked)}
            loading={submitMutation.isPending}
            onClick={() => void handleSubmit()}
          >
            {C.submit}
          </Button>
        </>
      }
      aside={
        !template ? (
          <AsideSection title={C.asideSteps}>
            <span className="text-13 text-muted-foreground">{C.asideNoTemplate}</span>
          </AsideSection>
        ) : (
          <>
            <AsideSection
              title={kind ? M.group : C.asideTemplate}
              extra={
                !kind && (
                  <Link to={versionHref(env, template.id, template.version)}>{C.editTemplate}</Link>
                )
              }
            >
              <DescriptionList
                columns={2}
                items={[
                  { label: C.facts.version, value: template.version },
                  { label: C.facts.params, value: C.countOf(template.parameters.length) },
                  { label: C.facts.updatedAt, value: formatTime(template.updatedAt) },
                ]}
              />
            </AsideSection>
            <AsideSection
              title={C.asideSteps}
              extra={
                <span className="text-13 text-muted-foreground">{C.countOf(steps.length)}</span>
              }
            >
              {empty && <Notice type="warning">{O.emptySteps}</Notice>}
              {stepTypes.isFetching ? (
                <Notice>{C.loadingSteps}</Notice>
              ) : stepTypes.error || unmet.length > 0 ? (
                <Notice
                  type="warning"
                  action={
                    <Button variant="outline" size="sm" onClick={() => void stepTypes.refetch()}>
                      {msg.common.retry}
                    </Button>
                  }
                >
                  {stepTypes.error ? C.unknownSteps : C.unmetWarn(unmet.length)}
                </Notice>
              ) : (
                operations && (
                  <HostActionNotice env={env} body={O.stackHint} version={template.version} />
                )
              )}
              {steps.length === 0 ? (
                <span className="text-13 text-muted-foreground">{C.asideNoSteps}</span>
              ) : (
                <NumberedSteps
                  items={steps.map((st) => {
                    const registered = publishedParameters(st)
                    const type = stepType(registry, st.type)
                    const typeLabel = type?.displayName ?? st.type
                    const reason = unmet.find((item) => item.key === st.key)?.reason
                    const href = type && fixPath(type)
                    return {
                      key: st.key,
                      title: st.name,
                      detail: registered.length
                        ? [stepText.registerResult, ...registered].join(msg.common.titleSep)
                        : typeLabel !== st.name
                          ? typeLabel
                          : undefined,
                      extra: reason && (
                        <span className={s.stepWarn}>
                          <TriangleAlert size={12} aria-hidden />
                          <span>{reason}</span>
                          {href && <Link to={href}>{C.goConfig}</Link>}
                        </span>
                      ),
                    }
                  })}
                />
              )}
            </AsideSection>
            {template.parameters.some((p) => p.type === 'host') && (
              <AsideSection title={C.asideHosts}>
                <TargetHostList env={env} value={targetHosts} valueKey="hostName" />
              </AsideSection>
            )}
          </>
        )
      }
    >
      <FormLock locked={submitMutation.isPending}>
        <div className="flex flex-col gap-5">
          <Field
            label={M.title}
            required
            help={templateId ? (kind ? M.groupRule : L.stackRule) : undefined}
          >
            <StackTemplateCard
              env={env}
              id={templateId}
              kind={kind}
              version={version}
              versions={list}
              template={template}
              loading={list.isLoading || detail.isLoading}
              busy={submitMutation.isPending}
              change={(choice) => void changeTemplate(choice)}
            />
          </Field>
          {invalid && (
            <Notice
              type="error"
              action={
                replacement && (
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => void changeTemplate(replacement)}
                  >
                    {M.loadRevision}
                  </Button>
                )
              }
            >
              {invalid}
            </Notice>
          )}
          {deployment?.issues?.length ? (
            <Notice type="error">{deployment.issues.join(msg.common.listSep)}</Notice>
          ) : null}
          {list.error && <ErrorState error={list.error} onRetry={() => void list.refetch()} />}
          <div className="grid grid-cols-12 gap-x-6 gap-y-5">
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Field label={C.name} htmlFor="stack-name">
                <div className="flex gap-2">
                  <Input id="stack-name" value={name} onChange={(e) => setName(e.target.value)} />
                  <Button
                    variant="outline"
                    size="icon"
                    aria-label={C.regenerate}
                    onClick={() => setName(generateStackName())}
                  >
                    <RefreshCw />
                  </Button>
                </div>
              </Field>
            </div>
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Field label={C.serviceName}>
                <Input value={serviceName} onChange={(e) => setServiceName(e.target.value)} />
              </Field>
            </div>
          </div>
          {!!template?.parameters.length && (
            <SourceFields
              env={env}
              state={sources}
              clearError={() => submitMutation.reset()}
              labelError={
                [...errors.map((f) => f.field), ...sources.fields].some((field) =>
                  field.startsWith('configLabelIds'),
                )
                  ? S.labelError
                  : undefined
              }
            />
          )}
          <SectionTitle
            extra={
              templateId && (
                <Button
                  variant="outline"
                  size="sm"
                  onClick={refresh}
                  loading={detail.isFetching || stepTypes.isFetching}
                >
                  <RefreshCw />
                  {P.refresh}
                </Button>
              )
            }
          >
            {C.paramsTitle}
          </SectionTitle>
          {sources.error && <Notice type="error">{sources.error}</Notice>}
          {dropped && <Notice type="warning">{P.badType}</Notice>}
          {!templateId ? (
            <Hint>{C.selectTemplateFirst}</Hint>
          ) : detail.error ? (
            <ErrorState error={detail.error} onRetry={() => void detail.refetch()} />
          ) : !template ? (
            !invalid && !list.error && <Loading />
          ) : !rows.length ? (
            <Hint>{C.paramsEmpty}</Hint>
          ) : (
            <div ref={fields}>
              <div className="flex flex-wrap items-center justify-between gap-2">
                <Checkbox checked={onlyMissing} onChange={(next) => setOnlyMissing(next)}>
                  {P.onlyMissing} ({missing.length})
                </Checkbox>
                <Hint>{sources.enabled ? S.priority : P.keep}</Hint>
              </div>
              {sources.enabled && !!sources.preview && sources.blocked && (
                <Notice type="error">{S.blocked}</Notice>
              )}
              {missingRequired.length > 0 && !sources.loading && !sources.blocked && (
                <Notice type="warning">{C.missingParams(missingRequired.length)}</Notice>
              )}
              {onlyMissing && !visibleRows.length && <Notice>{P.noneMissing}</Notice>}
              {visibleRows.map(({ param, value, override, missing }) => {
                const source = sources.preview?.items.get(param.key)
                const members = deployment?.parameterMembers?.[param.key]
                const error =
                  (sources.enabled && override === '' ? S.emptyManual : undefined) ||
                  errors.find((e) => e.field === 'parameters.' + param.key)?.message ||
                  (sources.fields.includes('parameters.' + param.key) ? S.field : source?.issue) ||
                  (tried && param.required && missing ? P.missingRequired : undefined)
                const change = (next?: string) => {
                  if (submitMutation.isError) submitMutation.reset()
                  setOverrides((prev) => {
                    const updated = new Map(prev)
                    if (next === undefined) updated.delete(param.key)
                    else updated.set(param.key, { type: param.type, value: next })
                    return updated
                  })
                }
                const resetLabel = sources.enabled
                  ? S.clear
                  : param.defaultValue
                    ? msg.common.restoreDefault
                    : P.reset
                return (
                  <StackParameterRow
                    key={param.key}
                    env={env}
                    param={param}
                    value={value}
                    error={error}
                    onChange={change}
                    onFocusChange={(inside) => setEditingKey(inside ? param.key : undefined)}
                    hints={
                      <>
                        {!!members?.length && (
                          <Hint>{msg.apps.templates.execParamFrom(members)}</Hint>
                        )}
                        {sources.enabled ? (
                          <Hint>{override !== undefined ? S.manual : sourceName(source)}</Hint>
                        ) : (
                          <ValueHint param={param} override={override} missing={missing} />
                        )}
                      </>
                    }
                    control={
                      connections.has(param.key) && param.type === 'string' && !param.sensitive ? (
                        <Connection env={env} value={value ?? ''} onSelect={change} />
                      ) : undefined
                    }
                    reset={
                      override === undefined
                        ? undefined
                        : { onClick: () => change(), label: resetLabel }
                    }
                  />
                )
              })}
            </div>
          )}
          {columns && <GroupDiagram columns={columns} />}
          {!!submitMutation.error && !sources.error && (
            <Notice type="error">{parameterError(submitMutation.error)}</Notice>
          )}
        </div>
      </FormLock>
    </FormPage>
  )
}
