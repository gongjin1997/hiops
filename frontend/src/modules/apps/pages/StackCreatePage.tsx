// 新建部署堆栈（页面设计「部署堆栈」，整页表单模式）：自动生成堆栈名、选部署模板、按模板声明渲染结构化参数输入（含 HostPicker / Switch），生产环境二次确认。
// 两栏（D25）：右边摘要栏列出模板会执行的步骤（缺执行条件的步骤标出原因和去配置）和目标主机；有步骤缺条件时不启动。
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Link, useNavigate, useSearchParams } from '@/lib/router'
import { RefreshCw, TriangleAlert } from 'lucide-react'
import { msg } from '@/i18n'
import { TargetHostList } from '@/domain/HostPicker/HostPicker'
import {
  envApi,
  envHref,
  productionConfirmMeta,
  useCurrentEnvironment,
  useEnvironments,
  useRequiredEnvId,
} from '@/lib/env'
import { formatTime } from '@/lib/format'
import { useAction } from '@/lib/query/action'
import { api, enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { StackParameterRow, ValueHint } from '../sections/ParameterFields'
import { ConnectionChoice } from '../sections/StepCandidates'
import { parameterError, paramKind, stackValues, type Override } from '../parameters'
import P from '../parameterMessages.json'
import { appsKeys, createStack, type DeployStack, type StepTypeDescriptor } from '../api'
import { authKeys, useNavigation, type Me } from '@/lib/auth'
import { skipToken, useQuery } from '@tanstack/react-query'
import { SourceFields } from '../stackSources/SourceFields'
import { useStackSources } from '../stackSources/useStackSources'
import { displayRows, manualInputs, sourceName } from '../stackSources/model'
import S from '../stackSources/messages.json'
import { StackTemplateCard } from '../stackTemplates/StackTemplateCard'
import { checkCurrent, inScope, type StackChoice } from '../stackTemplates/requests'
import M from '../stackTemplates/messages.json'
import {
  hasRevision,
  product,
  useDetail,
  useIntent,
  useVersions,
  versionHref,
} from '../versions/requests'
import L from '../versions/messages.json'
import W from '../legacySteps/messages.json'
import { hasUnsupportedType } from '../stepInputs'
import { containsCustom } from '../legacySteps/model'
import { fixPath, hostAction } from '../hostOperations/declarations'
import { missingConditions, stackScope, useStackConditions } from '../stackTemplates/conditions'
import { hostError } from '../hostOperations/errors'
import { HostActionNotice, HostStackRejectedError } from '../hostOperations/RegistrationGuidance'
import O from '../hostOperations/messages.json'
import { generateStackName } from '../util'
import s from '../apps.module.css'
import {
  AsideSection,
  Button,
  Checkbox,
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
  const envs = useEnvironments()
  const nav = useNavigation(env)
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken })
  const target = envs.data?.find((e) => e.id === env)
  const scope = stackScope(env, target, me.data?.user, nav.data)
  if (nav.isLoading || envs.isLoading) return <PageLoading />
  if (me.error || nav.error || envs.error || !target || !scope || !nav.data)
    return <Notice type="warning">{L.noAccess}</Notice>
  return (
    <StackForm
      key={scope}
      scope={scope}
      env={env}
      app={target.appId}
      permissions={nav.data.permissions}
    />
  )
}

function StackForm({
  env,
  app,
  scope,
  permissions,
}: {
  env: string
  app: string
  scope: string
  permissions: string[]
}) {
  const { env: envObj } = useCurrentEnvironment()
  const prod = productionConfirmMeta(envObj, env)
  const navigate = useNavigate()
  const [sp, setSp] = useSearchParams()
  const confirm = useConfirm()

  const [name, setName] = useState(() => generateStackName())
  const templateId = sp.get('templateId') ?? ''
  const manual = sp.has('chooseVersion')
  const requested = sp.getAll('templateVersion')
  const explicit = requested.length > 1 || sp.getAll('templateId').length > 1 ? '' : requested[0]
  const intent = useIntent()
  const [chosen, setChosen] = useState<{ id: string; version: string }>()
  const list = useVersions(env, templateId)
  const version = explicit ?? (!manual && chosen?.id === templateId ? chosen.version : undefined)
  useEffect(() => {
    if (!manual && version === undefined && list.data?.currentVersion)
      setChosen({ id: templateId, version: list.data.currentVersion })
  }, [manual, version, templateId, list.data])
  const [accepted, setAccepted] = useState<StackChoice>()
  const [checking, setChecking] = useState(false)
  const [stale, setStale] = useState(false)
  const [serviceName, setServiceName] = useState('')
  const [overrides, setOverrides] = useState(new Map<string, Override>())
  const [onlyMissing, setOnlyMissing] = useState(false)
  const [editingKey, setEditingKey] = useState<string>()
  const [dropped, setDropped] = useState(false)
  const active = useRef(true)
  const pending = useRef(false)
  const fields = useRef<HTMLDivElement>(null)
  const controller = useRef<AbortController | null>(null)
  useLayoutEffect(() => {
    active.current = true
    return () => {
      active.current = false
      controller.current?.abort()
    }
  }, [templateId, version])
  const [tried, setTried] = useState(false)

  const templateDetail = useDetail(env, version === undefined ? undefined : templateId, { version })
  const row = list.data?.items.find((item) => item.version === version)
  const scopeOK =
    inScope(list.data, env, envObj?.appId) && inScope(templateDetail.data, env, envObj?.appId)
  const template =
    scopeOK && !list.error && !templateDetail.isError ? templateDetail.data : undefined
  const expected =
    accepted?.id === templateId && accepted.version === version ? accepted.revision : undefined
  const verified =
    hasRevision(row?.revision) &&
    row.revision === template?.revision &&
    (expected === undefined || expected === row.revision) &&
    !stale
  const conditions = useStackConditions(
    env,
    app,
    scope,
    templateId,
    version,
    verified ? row?.revision : undefined,
  )
  const stepTypes = conditions.query
  const registry = stepTypes.isFetchedAfterMount && !stepTypes.error ? stepTypes.data : undefined
  const typeOf = useMemo(() => new Map((registry ?? []).map((d) => [d.type, d])), [registry])
  const steps = template?.steps ?? []
  const connectionParams = useMemo(() => {
    const keys = new Set<string>()
    for (const st of template?.steps ?? []) {
      if (st.type !== 'sqlTool' || st.disable) continue
      const raw = typeof st.config?.connectionRef === 'string' ? st.config.connectionRef.trim() : ''
      const m = /^\$\{([A-Za-z_][A-Za-z0-9_.-]{0,127})\}$/.exec(raw)
      if (m) keys.add(m[1])
    }
    return keys
  }, [template?.steps])
  const operations = steps.some((st) => hostAction(st.type) && !st.disable)
  const empty = !steps.some((st) => !st.disable)
  const unsupported = hasUnsupportedType(steps)
  const unknown = !unsupported && missingConditions(steps, registry)
  const unmetSteps = steps.filter((st) => !st.disable && typeOf.get(st.type)?.available === false)
  const blocked =
    !verified ||
    list.isFetching ||
    templateDetail.isFetching ||
    templateDetail.isError ||
    !template ||
    unsupported ||
    empty ||
    unknown ||
    unmetSteps.length > 0
  const { rows: localRows, inputs } = stackValues(template?.parameters ?? [], overrides)
  const ordinary = template && !product(template) ? template : undefined
  const sources = useStackSources(
    env,
    envObj?.appId,
    blocked ? undefined : ordinary,
    permissions,
    inputs,
  )
  const rows = sources.enabled ? displayRows(localRows, sources.preview) : localRows
  useLayoutEffect(() => () => controller.current?.abort(), [sources.request, row?.revision])
  const missingRequired = rows.filter((row) => row.param.required && row.missing)
  const missing = rows.filter((row) => row.missing)
  // 正在填写的未配置项保留到失焦，避免输入首个字符后行被过滤。
  const visibleRows = onlyMissing
    ? rows.filter((r) => r.missing || r.param.key === editingKey)
    : rows
  const targetHosts = [
    ...new Set(
      rows.flatMap((row) =>
        paramKind(row.param) === 'host' && row.resolved
          ? row.resolved.split(',').filter(Boolean)
          : [],
      ),
    ),
  ]

  // 刷新时仅保留当前模板里同名同类型的覆盖。已移除的键不能随请求带回。
  useEffect(() => {
    if (!template || !verified) return
    const types = new Map(template.parameters?.map((p) => [p.key, paramKind(p)]))
    const kept = new Map([...overrides].filter(([key, item]) => types.get(key) === item.type))
    if (kept.size !== overrides.size) {
      setOverrides(kept)
      setDropped(true)
    }
  }, [template, verified, overrides])

  const approved = useRef<StepTypeDescriptor[] | undefined>(undefined)
  const submitMutation = useAction(
    (confirmEnvironment?: string) => {
      if (
        !active.current ||
        controller.current?.signal.aborted ||
        !conditions.ready(steps, approved.current) ||
        !version ||
        !template ||
        sources.blocked
      )
        throw new Error(L.unavailable)
      const body = {
        name: name.trim() || undefined,
        templateId,
        templateVersion: version,
        serviceName: serviceName.trim() || undefined,
        parameters: inputs,
        confirmEnvironment,
      }
      const enriched = sources.submission && {
        ...body,
        ...sources.submission,
        parameters: manualInputs(template, inputs),
      }
      const request = enriched || body
      const create =
        enriched || operations
          ? api.post<DeployStack>(envApi(env, '/deploy/stacks'), request, {
              idempotencyKey: intent.key(env, request),
              expectedStatus: 202,
            })
          : createStack(env, body, intent.key(env, body))
      return create
        .catch((err) => {
          if (!operations) throw err
          if (!isApiError(err) || !err.status || err.status >= 500 || err.status < 400)
            throw new Error(O.unknown)
          if (err.status === 422) throw new HostStackRejectedError(O.notAccepted)
          throw hostError(err, steps)
        })
        .then((stack) => {
          if (
            operations &&
            (typeof stack?.id !== 'string' ||
              !stack.id.trim() ||
              typeof stack.executionRunId !== 'string' ||
              !stack.executionRunId.trim() ||
              (stack.templateId != null && stack.templateId !== templateId) ||
              (stack.templateRevision != null && stack.templateRevision !== row?.revision) ||
              (stack.run && (stack.run.id !== stack.executionRunId || stack.run.envId !== env)) ||
              (stack.templateVersion != null && stack.templateVersion !== version))
          )
            throw new Error(O.unknown)
          if (!stack?.id) throw new Error(L.invalidResponse)
          if (enriched) sources.complete()
          return stack
        })
    },
    {
      invalidate: [appsKeys.stacks(env), appsKeys.template(env, templateId)],
      success: L.accepted,
      errorToast: false,
    },
  )

  useUnsavedGuard(
    (overrides.size > 0 || sources.labels.length > 0) &&
      !submitMutation.isPending &&
      !submitMutation.isSuccess,
  )
  // 等提交成功状态解除草稿离开保护后再进入回执页。
  const savedId = submitMutation.data?.id
  useEffect(() => {
    if (submitMutation.isSuccess && savedId && active.current)
      navigate(envHref(env, `apps/stacks/${enc(savedId)}`))
  }, [env, navigate, savedId, submitMutation.isSuccess])
  const changeTemplate = async (choice: StackChoice) => {
    if (
      pending.current ||
      (templateId === choice.id &&
        version === choice.version &&
        verified &&
        row?.revision === choice.revision)
    )
      return
    const nextCheck = new AbortController()
    controller.current = nextCheck
    pending.current = true
    setChecking(true)
    try {
      if (
        overrides.size &&
        !(await confirm({
          title: P.switchTemplate,
          content: P.replace,
          okText: P.switchTemplate,
          warning: true,
        }))
      )
        return
      if (nextCheck.signal.aborted) return
      const valid = await checkCurrent(env, envObj?.appId, choice, nextCheck.signal)
      if (nextCheck.signal.aborted) return
      if (!valid) {
        void toast.error(M.changed)
        return
      }
      const next = new URLSearchParams(sp)
      next.set('templateId', choice.id)
      next.set('templateVersion', choice.version)
      next.delete('chooseVersion')
      setOverrides(new Map())
      setChosen(undefined)
      setAccepted(choice)
      setStale(false)
      setSp(next, { replace: true })
      setEditingKey(undefined)
      setTried(false)
      setOnlyMissing(false)
      setDropped(false)
      submitMutation.reset()
    } catch {
      if (!nextCheck.signal.aborted) void toast.error(M.unavailable)
    } finally {
      pending.current = false
      setChecking(false)
    }
  }
  const errors = isApiError(submitMutation.error) ? submitMutation.error.fieldErrors : []
  const showErrors = useErrorFocus(fields, submitMutation.error)

  const handleSubmit = async () => {
    if (pending.current) return
    setTried(true)
    setOnlyMissing(false)
    showErrors()
    if (!templateId || blocked || stepTypes.isFetching || !conditions.ready(steps, registry)) {
      void toast.error(templateId ? P.invalidTemplate : C.selectTemplateFirst)
      return
    }
    if (sources.blocked) {
      void toast.error(S.blocked)
      return
    }
    if (missingRequired.length > 0) {
      void toast.error(C.missingParams(missingRequired.length))
      return
    }
    if (rows.some((row) => row.invalid)) {
      void toast.error(P.boolInvalid)
      return
    }
    pending.current = true
    const submitCheck = new AbortController()
    controller.current = submitCheck
    setChecking(true)
    try {
      if (
        prod.isProd &&
        !(await confirm({
          title: C.prodConfirmTitle(name.trim() || templateId),
          content: C.prodConfirmBody,
          okText: C.submit,
          ...prod.confirmProps,
        }))
      )
        return
      if (submitCheck.signal.aborted || !version || !row || !conditions.ready(steps, registry))
        return
      const current = await checkCurrent(
        env,
        app,
        { id: templateId, version, revision: row.revision },
        submitCheck.signal,
        steps,
      )
      if (submitCheck.signal.aborted) return
      if (!current) {
        setStale(true)
        return
      }
      if (!conditions.current()) return
      const fresh = await stepTypes.refetch()
      if (submitCheck.signal.aborted || fresh.error || !conditions.ready(steps, fresh.data)) return
      approved.current = fresh.data
      await submitMutation.mutateAsync(prod.confirmEnvironment).catch(sources.reject)
    } catch {
      if (!submitCheck.signal.aborted) void toast.error(M.unavailable)
    } finally {
      approved.current = undefined
      pending.current = false
      setChecking(false)
    }
  }

  return (
    <FormPage
      actions={
        <>
          <Button variant="outline" onClick={() => navigate(envHref(env, 'apps/stacks'))}>
            {msg.common.cancel}
          </Button>
          <Button
            disabled={
              checking || sources.blocked || (!!templateId && (blocked || stepTypes.isFetching))
            }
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
              title={C.asideTemplate}
              extra={
                <Link to={versionHref(env, template.id, template.version)}>{C.editTemplate}</Link>
              }
            >
              <DescriptionList
                columns={2}
                items={[
                  { label: C.facts.version, value: template.version },
                  {
                    label: C.facts.source,
                    value: product(template) ? C.facts.sourceVersion : C.facts.sourceLocal,
                  },
                  { label: C.facts.params, value: C.countOf(template.parameters?.length ?? 0) },
                  {
                    label: C.facts.updatedAt,
                    value: template.updatedAt ? formatTime(template.updatedAt) : msg.common.empty,
                  },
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
              {containsCustom(steps) && <Notice type="warning">{W.warning}</Notice>}
              {verified &&
                !containsCustom(steps) &&
                (stepTypes.isFetching ? (
                  <Notice>{M.loadingSteps}</Notice>
                ) : unknown || unmetSteps.length > 0 ? (
                  <Notice
                    type="warning"
                    action={
                      <Button
                        variant="outline"
                        size="sm"
                        disabled={checking}
                        onClick={() => void stepTypes.refetch()}
                      >
                        {msg.common.retry}
                      </Button>
                    }
                  >
                    {unmetSteps.length
                      ? C.unmetWarn(unmetSteps.length)
                      : operations
                        ? O.missing
                        : M.unknownSteps}
                  </Notice>
                ) : (
                  operations && (
                    <HostActionNotice
                      env={env}
                      permissions={permissions}
                      body={O.stackHint}
                      version={template.version}
                    />
                  )
                ))}
              {steps.length === 0 ? (
                <span className="text-13 text-muted-foreground">{C.asideNoSteps}</span>
              ) : (
                <NumberedSteps
                  items={steps.map((st) => {
                    const d = stepTypes.isFetching ? undefined : typeOf.get(st.type)
                    const href = d && fixPath(env, d)
                    const title = st.name || st.key
                    const typeLabel = d?.displayName ?? st.type
                    return {
                      key: st.key,
                      title,
                      detail: typeLabel !== title ? typeLabel : undefined,
                      extra: !st.disable && !st.legacyCustom && d?.available === false && (
                        <span className={s.stepWarn}>
                          <TriangleAlert size={12} aria-hidden />
                          <span>{d.unavailableReason}</span>
                          {href && <Link to={href}>{C.goConfig}</Link>}
                        </span>
                      ),
                    }
                  })}
                />
              )}
            </AsideSection>
            {(template.parameters ?? []).some((p) => paramKind(p) === 'host') && (
              <AsideSection title={C.asideHosts}>
                <TargetHostList env={env} value={targetHosts} valueKey="hostName" />
              </AsideSection>
            )}
          </>
        )
      }
    >
      <FormLock locked={checking || submitMutation.isPending}>
        <div className="flex flex-col gap-5">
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

          <Field
            label={M.title}
            required
            help={templateId ? (manual && !version ? L.choose : L.stackRule) : undefined}
          >
            <StackTemplateCard
              env={env}
              id={templateId}
              version={version}
              versions={list}
              manual={manual}
              template={verified ? template : undefined}
              loading={list.isLoading || templateDetail.isLoading}
              busy={checking || submitMutation.isPending}
              change={changeTemplate}
            />
          </Field>

          {templateId &&
            (list.error ? (
              <ErrorState error={list.error} onRetry={() => void list.refetch()} />
            ) : !list.isFetching && !list.data?.items.length ? (
              <Notice>{L.empty}</Notice>
            ) : null)}
          {templateId && !scopeOK && <Notice type="error">{M.unavailable}</Notice>}
          {templateId && template && !verified && <Notice type="warning">{L.changed}</Notice>}
          {templateId && unsupported && <Notice type="warning">{L.unsupported}</Notice>}
          {verified && !!ordinary?.parameters.length && (
            <SourceFields
              env={env}
              app={envObj?.appId}
              state={sources}
              clearError={() => submitMutation.reset()}
              labelError={
                errors.some((f) => f.field.startsWith('configLabelIds')) ||
                sources.fields.some((field) => field.startsWith('configLabelIds'))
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
                  onClick={() => {
                    submitMutation.reset()
                    sources.refresh()
                    setDropped(false)
                    setStale(false)
                    setAccepted(undefined)
                    void list.refetch()
                    if (version !== undefined) void templateDetail.refetch()
                  }}
                  loading={templateDetail.isFetching}
                >
                  <RefreshCw />
                  {P.refresh}
                </Button>
              )
            }
          >
            {C.paramsTitle}
          </SectionTitle>
          {dropped && <Notice type="warning">{P.badType}</Notice>}
          {!templateId ? (
            <Hint>{C.selectTemplateFirst}</Hint>
          ) : templateDetail.isLoading || list.isLoading ? (
            <Loading />
          ) : templateDetail.isError ? (
            <ErrorState
              error={templateDetail.error}
              onRetry={() => void templateDetail.refetch()}
            />
          ) : !template ? null : !rows.length ? (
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
                const server = errors.find((e) => e.field === 'parameters.' + param.key)?.message
                const source = sources.preview?.items.get(param.key)
                const previewError = sources.fields.includes('parameters.' + param.key)
                  ? S.field
                  : source?.issue
                const error =
                  server ||
                  previewError ||
                  (tried && param.required && missing ? P.missingRequired : undefined)
                const change = (next?: string) => {
                  if (submitMutation.isError) submitMutation.reset()
                  setOverrides((prev) => {
                    const updated = new Map(prev)
                    if (next === undefined || (sources.enabled && next === ''))
                      updated.delete(param.key)
                    else updated.set(param.key, { type: paramKind(param), value: next })
                    return updated
                  })
                }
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
                      sources.enabled ? (
                        <Hint>{override ? S.manual : sourceName(source)}</Hint>
                      ) : (
                        <ValueHint param={param} override={override} missing={missing} />
                      )
                    }
                    control={
                      connectionParams.has(param.key) &&
                      paramKind(param) === 'string' &&
                      !param.sensitive ? (
                        <ConnectionChoice
                          env={env}
                          value={value ?? ''}
                          onSelect={(next) => change(next)}
                        />
                      ) : undefined
                    }
                    reset={
                      override !== undefined
                        ? {
                            onClick: () => change(),
                            label: sources.enabled
                              ? S.clear
                              : param.defaultValue
                                ? msg.common.restoreDefault
                                : P.reset,
                          }
                        : undefined
                    }
                  />
                )
              })}
            </div>
          )}
          {!!submitMutation.error &&
            !sources.error &&
            (submitMutation.error instanceof HostStackRejectedError ? (
              <HostActionNotice
                env={env}
                permissions={permissions}
                type="error"
                title={submitMutation.error.message}
                body={O.notAcceptedGuide}
                version={template?.version}
              />
            ) : (
              <Notice type="error">{parameterError(submitMutation.error)}</Notice>
            ))}
        </div>
      </FormLock>
    </FormPage>
  )
}
