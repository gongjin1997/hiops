// 部署模板编辑器（页面设计「部署模板」，编排器模式）：基础信息、步骤编排器、模板参数（含批量粘贴）、堆栈运维配置（命令 + 状态检查）。
// 基础信息页两栏（D25）：右边是模板概况（步骤、参数、运维的数量，缺执行条件的步骤）和接下来要做的事，点一下就切到对应页签。
import { useStepTypes } from '@/lib/query/steps'
import { useIntent } from '../intent'
import type { TemplateParam, TemplateVersionRow } from '@/api/schema'
import { useEffect, useRef, useState } from 'react'
import { useNavigate, useParams, useSearchParams } from '@/lib/router'

import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { formatTime } from '@/lib/format'
import { errorText, useAction } from '@/lib/query/action'
import { useApiStep } from '../apiStep/useApiStep'
import { hostIssues, stepBlocked } from '../hostOperations/validate'
import { hostAction, stepType } from '../hostOperations/declarations'
import { HostActionNotice } from '../hostOperations/RegistrationGuidance'
import H from '../hostOperations/messages.json'
import { changes, forWrite } from '../hostOperations/accounts'
import { remainingIssues } from '../stepInputs'
import { isApiError, type FieldError } from '@/lib/request/errors'
import { enc } from '@/lib/request/client'
import { appsKeys, type TemplateStep } from '../api'
import { OpsEditor } from '../stackOps/OpsEditor'
import { useOpsDraft } from '../stackOps/useOpsDraft'
import O from '../stackOps/messages.json'
import { Preparation } from '../preparation/Preparation'
import { StepOrchestrator } from '../sections/StepOrchestrator'
import { hasDependencyCycle } from '@/lib/executions/dependencies'
import { ParameterFields } from '../sections/ParameterFields'
import { parameterError } from '../parameters'
import P from '../parameterMessages.json'
import {
  createVersion,
  deleteVersion,
  deployHref,
  runnable,
  versionHref,
} from '../versions/requests'
import { downloadTemplate, previewTemplate } from '../exportFile'
import { useTemplate } from '../versions/editor'
import I from '../exportFileMessages.json'
import {
  VersionDialog,
  VersionSelect,
  VersionTable,
  type VersionFields,
} from '../versions/VersionControls'
import L from '../versions/messages.json'
import Steps from '../stepMessages.json'
import {
  AsideSection,
  Button,
  CopyText,
  DescriptionList,
  ErrorState,
  Field,
  FileButton,
  Hint,
  FormColumns,
  Input,
  Notice,
  NumberedSteps,
  PageLoading,
  Panel,
  Textarea,
  toast,
  useConfirm,
  useUnsavedGuard,
} from '@/kit'
import { usePageCrumbs } from '@/lib/page/meta'

const T = msg.apps.templates
const E = msg.apps.editor

export function TemplateEditorPage() {
  const env = useRequiredEnvId()
  const { id, version, revision } = useParams()
  const [search] = useSearchParams()
  if (search.has('version') || search.has('revision'))
    return <Notice type="warning">{L.unavailable}</Notice>
  return <TemplateEditor key={JSON.stringify([env, id, version, revision])} env={env} id={id} />
}

function TemplateEditor({ env, id }: { env: string; id?: string }) {
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const canWrite = !perms.error && perms.has('deploy.template:write')

  const isNew = !id
  const query = useTemplate(env, id)
  usePageCrumbs([isNew ? { label: E.newTitle } : query.data && { label: query.data.name }])
  const { saveTemplate, saveAsTemplate } = query
  const confirm = useConfirm()
  const prod = productionConfirmMeta(useCurrentEnvironment().env, env)
  const stepTypes = useStepTypes(env)

  const [search] = useSearchParams()
  const [tab, setTab] = useState(search.get('tab') === 'ops' ? 'ops' : 'basic')
  const [name, setName] = useState('')
  const [version, setVersion] = useState('1.0.0')
  const [description, setDescription] = useState('')
  const [stepsDirty, setInserted] = useState(false)
  const [stepErrors, setStepErrors] = useState<FieldError[]>([])
  const [steps, setSteps] = useState<TemplateStep[]>([])
  const [params, setParams] = useState<TemplateParam[]>([])
  const [initialized, setInitialized] = useState(isNew)

  const [paramsDirty, setParamsDirty] = useState(false)

  const opsReadable = !!id && !query.frozen && perms.has('deploy.template:read')
  const ops = useOpsDraft(env, id ?? '', query.data?.version ?? '', opsReadable && !!query.data)
  const [branchOpen, setBranchOpen] = useState(false)
  const intent = useIntent()
  const [branchError, setBranchError] = useState<unknown>()
  const [previousBranch, setPreviousBranch] = useState<string>()
  const [basicDirty, setBasicDirty] = useState(false)
  const [basicError, setBasicError] = useState('')
  const [basicFocusTick, setBasicFocusTick] = useState(0)
  const basicBox = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (query.data && !initialized) {
      setName(query.data.name)
      setVersion(query.data.version)
      setDescription(query.data.description ?? '')
      setSteps(query.data.steps)
      setParams(query.data.parameters)
      setInitialized(true)
    }
  }, [query.data, initialized])

  const readOnly = !canWrite || !!query.data?.readOnly
  const apiState = useApiStep({
    env,
    steps,
    registry: stepTypes.isError ? undefined : stepTypes.data,
    scope: JSON.stringify(['template', id, version]),
    readOnly,
    editing: tab === 'steps',
  })
  const registry = stepTypes.isError || stepTypes.isFetching ? undefined : stepTypes.data
  const unmet = registry ? steps.filter((st) => stepBlocked(st, registry)) : []

  const preview = useAction((file: File) => previewTemplate(env, file), {
    errorToast: false,
    onSuccess: ({ template, issues = [] }) => {
      if (isNew) {
        setName(template.name)
        setVersion(template.version || '1.0.0')
      }
      setDescription(template.description ?? '')
      setSteps(
        template.steps.map((step) => ({ ...step, key: step.key ?? '', name: step.name ?? '' })),
      )
      setParams(template.parameters ?? [])
      setStepErrors(issues)
      setInserted(true)
      setBasicError('')
      setBranchError(undefined)
      setPreviousBranch(undefined)
      setTab(issues.length ? 'steps' : 'basic')
    },
  })
  const versionFile = !isNew && preview.isSuccess
  const issues = () =>
    hostIssues(
      steps,
      params,
      stepTypes.isError ? undefined : stepTypes.data,
      versionFile ? [] : query.data?.steps,
    )
  const save = useAction(
    () =>
      saveTemplate({
        name: name.trim(),
        version: version.trim() || '1.0.0',
        description: description.trim(),
        steps,
        parameters: params,
      }),
    {
      invalidate: [appsKeys.templates(env), ...(id ? [appsKeys.template(env, id)] : [])],
      success: E.saved,
      errorToast: false,
      onSuccess: (saved) => {
        query.accept(saved)
        setBasicDirty(false)
        setBasicError('')
        setName(saved.name)
        setDescription(saved.description ?? '')
        setSteps(saved.steps)
        setInserted(false)
        setParamsDirty(false)
        setParams(saved.parameters)
        if (isNew) navigate(envHref(env, `apps/templates/${enc(saved.id)}/edit`), { replace: true })
      },
    },
  )

  const branch = useAction(
    async (fields: VersionFields) => {
      if (!id || !query.data || !query.expectedRevision) throw new Error(L.unverified)
      const edit = {
        ...fields,
        name: name.trim(),
        steps,
        parameters: params,
        baseVersion: query.data.version,
        baseRevision: query.data.revision,
        expectedRevision: query.expectedRevision,
      }
      return createVersion(env, id, forWrite(edit), intent.key(env, id, edit, changes(steps)))
    },
    {
      invalidate: [appsKeys.templates(env), appsKeys.template(env, id ?? '')],
      success: L.branchSuccess,
      errorToast: false,
      onSuccess: () => {
        setParamsDirty(false)
        setBranchOpen(false)
        intent.reset()
      },
    },
  )
  const removeVersion = useAction((row: TemplateVersionRow) => deleteVersion(env, id ?? '', row), {
    errorToast: false,
    success: L.deleted,
    onSuccess: () => void query.list.refetch(),
  })
  const switched = branch.isSuccess ? branch.data : undefined
  useEffect(() => {
    if (switched) navigate(versionHref(env, switched.id, switched.version), { replace: true })
  }, [switched, env, navigate])
  const inserted = !switched && (stepsDirty || basicDirty || ops.dirty || branchOpen)

  const dirty = inserted || paramsDirty
  useUnsavedGuard(dirty && !save.isPending)

  const saveAs = useAction(() => saveAsTemplate({ name: `${name}-copy`, version }), {
    invalidate: [appsKeys.templates(env)],
    success: T.savedAs,
    errorToast: false,
    onSuccess: (created) => navigate(envHref(env, `apps/templates/${enc(created.id)}/edit`)),
  })

  const opsLocked = readOnly || query.stale || preview.isPending
  const busy =
    preview.isPending || save.isPending || saveAs.isPending || branch.isPending || ops.pending
  const reject = (err: unknown) => {
    apiState.rejected(err)
    if (!isApiError(err)) return
    if (err.fieldErrors.some((e) => e.field.startsWith('parameters'))) setTab('params')
    else if (err.fieldErrors.some((e) => e.field.startsWith('steps'))) setTab('steps')
    else if (err.fieldErrors.length) setTab('basic')
  }

  useEffect(() => {
    if (tab !== 'basic' || save.isPending || !basicBox.current) return
    const hitField = basicError
      ? 'name'
      : isApiError(save.error)
        ? save.error.fieldErrors.find(
            (f) => f.field === 'name' || f.field === 'version' || f.field === 'description',
          )?.field
        : undefined
    if (!hitField) return
    const fieldEl = Array.from(basicBox.current.querySelectorAll<HTMLElement>('[data-field]')).find(
      (el) => el.dataset.field === hitField,
    )
    fieldEl?.scrollIntoView?.({ block: 'center' })
    fieldEl
      ?.querySelector<HTMLElement>('input:not(:disabled), textarea:not(:disabled)')
      ?.focus({ preventScroll: true })
  }, [tab, save.isPending, save.error, basicError, basicFocusTick])

  if (!isNew && (query.isLoading || (query.data && !initialized))) return <PageLoading />
  if (!isNew && query.error) {
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  }

  const changeParameters = (next: TemplateParam[]) => {
    setBranchError(undefined)
    setParams(next)
    setParamsDirty(true)
    if (save.isError) save.reset()
  }

  const validateDraft = () => {
    setStepErrors([])
    if (!name.trim()) {
      setBasicError(E.required(E.name))
      setBasicFocusTick((n) => n + 1)
      setTab('basic')
      return false
    }
    if (hasDependencyCycle(steps, (step) => step.dependsOn)) {
      void toast.error(E.cycleError)
      setTab('steps')
      return false
    }
    // 历史版本只核对主机操作，步骤内容由服务端校验。
    const errors = readOnly ? issues() : [...apiState.validate(params), ...issues()]
    if (!errors.length) return true
    if (save.isError) save.reset()
    setStepErrors(errors)
    setTab('steps')
    return false
  }
  const handleSave = () => {
    if (readOnly || versionFile || busy || !validateDraft()) return
    if (!id) {
      save.mutate(undefined, { onError: reject })
      return
    }
    void confirm({
      title: name + ' · ' + version,
      content: L.overwrite,
      warning: true,
      okText: L.confirm,
    }).then((ok) => {
      if (ok) save.mutate(undefined, { onError: reject })
    })
  }

  const select = (value: string) => {
    if (!id || busy) return
    if (value === version && !query.frozen && query.stale) void reload()
    else if (value === version && !query.frozen) setTab('basic')
    else navigate(versionHref(env, id, value))
  }
  const openBranch = () => {
    if (!query.canBranch || busy) return
    if (ops.dirty) {
      setTab('ops')
      void toast.error(O.unsaved)
      return
    }
    if (!validateDraft()) return
    setBranchError(undefined)
    branch.reset()
    setBranchOpen(true)
  }
  const markBasic = () => {
    setBasicDirty(true)
    setBasicError('')
    setBranchError(undefined)
    if (save.isError) save.reset()
  }
  const reload = async () => {
    if (busy) return
    if (
      dirty &&
      !(await confirm({
        title: L.retry,
        content: L.reloadQuestion,
        okText: L.discardRead,
        cancelText: msg.common.continueEditing,
        warning: true,
      }))
    )
      return
    preview.reset()
    setInitialized(false)
    ops.discard()
    setInserted(false)
    setParamsDirty(false)
    setBasicDirty(false)
    setStepErrors([])
    setBranchError(undefined)
    setPreviousBranch(undefined)
    save.reset()
    branch.reset()
    query.refetch()
  }
  const conflict =
    query.stale || [save.error, branchError].some((e) => isApiError(e) && e.status === 409)
  const fieldError = (key: string) =>
    isApiError(save.error)
      ? save.error.fieldErrors.find((f) => f.field === key)?.message
      : undefined
  // 堆栈运维是单独保存的配置：在这个页签里页脚的主操作换成“保存运维配置”，一个视图只有一个主按钮（DESIGN.md「按钮」，D45）
  const selected = query.data
  const ready =
    selected &&
    !dirty &&
    !query.frozen &&
    !query.stale &&
    query.expectedRevision &&
    !query.list.error &&
    perms.has('deploy.stack:execute') &&
    runnable(selected.steps)
  const opsFooter = tab === 'ops' && !isNew
  const canImport = !readOnly && !preview.isSuccess
  // 还没有步骤和参数时，可以由安装、检查脚本生成一份草稿
  const canPrepare =
    !readOnly &&
    !busy &&
    !steps.length &&
    !params.length &&
    perms.has('ops.record:read') &&
    !!stepType(stepTypes.data, 'script')
  const importFile = (
    <>
      <FileButton
        inputLabel={I.file}
        accept=".json,application/json"
        disabled={
          dirty || busy || query.stale || (!isNew && (!!query.list.error || query.list.isFetching))
        }
        loading={preview.isPending}
        onPick={(file) => {
          if (!busy && !dirty) preview.mutate(file)
        }}
      >
        {isNew ? T.import : I.version}
      </FileButton>
      {!!preview.error && <Notice type="error">{parameterError(preview.error)}</Notice>}
    </>
  )
  return (
    <Panel
      status={dirty ? msg.common.unsavedChanges : undefined}
      tabs={{
        active: tab,
        onChange: setTab,
        extra: id && !query.data?.foundation && !versionFile && (
          <>
            {readOnly && canWrite && (
              <Button loading={saveAs.isPending} onClick={() => saveAs.mutate()}>
                {T.saveAs}
              </Button>
            )}
            <VersionSelect
              list={query.list}
              version={version}
              onChange={select}
              disabled={busy}
              frozen={query.frozen}
            />
            {query.canBranch && (
              <Button
                variant="outline"
                onClick={openBranch}
                disabled={busy || (!readOnly && !!apiState.warning)}
              >
                {L.branch}
              </Button>
            )}
          </>
        ),
        items: [
          { key: 'basic', label: E.tabs.basic },
          { key: 'steps', label: E.tabs.steps, count: steps.length },
          { key: 'params', label: E.tabs.params, count: params.length },
          ...(!versionFile && !query.data?.foundation
            ? [{ key: 'ops', label: E.tabs.ops, count: ops.count }]
            : []),
          ...(id && !query.data?.foundation && !versionFile
            ? [{ key: 'versions', label: L.title, count: query.list.data?.items.length }]
            : []),
        ],
      }}
      footer={
        <>
          <Button variant="outline" onClick={() => navigate(envHref(env, 'apps/templates'))}>
            {E.back}
          </Button>
          {ready && !opsFooter && (
            <Button
              variant="outline"
              disabled={busy || query.list.isFetching}
              onClick={() => navigate(deployHref(env, selected))}
            >
              {L.deploy}
            </Button>
          )}
          {opsFooter
            ? (!opsLocked || ops.dirty) &&
              ops.query.isSuccess && (
                <>
                  {ops.dirty && (
                    <Button
                      variant="outline"
                      disabled={busy}
                      onClick={() =>
                        void confirm({
                          title: O.discard,
                          content: msg.common.leaveBody,
                          okText: O.discard,
                          warning: true,
                        }).then((ok) => {
                          if (ok) ops.discard()
                        })
                      }
                    >
                      {O.discard}
                    </Button>
                  )}
                  <Button
                    disabled={opsLocked || ops.conflict || !ops.dirty || (busy && !ops.pending)}
                    loading={ops.pending}
                    onClick={ops.save}
                  >
                    {O.save}
                  </Button>
                </>
              )
            : !readOnly && (
                <Button
                  disabled={
                    !!apiState.warning ||
                    preview.isPending ||
                    (versionFile && (query.stale || !query.canBranch))
                  }
                  loading={save.isPending || branch.isPending}
                  onClick={versionFile ? openBranch : handleSave}
                >
                  {versionFile ? L.branch : E.save}
                </Button>
              )}
        </>
      }
    >
      <div className="flex flex-col gap-4">
        {readOnly && query.data && (
          <Notice type="info">{canWrite ? query.readonlyNotice : P.readonly}</Notice>
        )}
        {!readOnly && tab !== 'steps' && apiState.warning && (
          <Notice type="warning">{apiState.warning}</Notice>
        )}
        {apiState.hasApi &&
          save.isError &&
          !(
            isApiError(save.error) &&
            save.error.fieldErrors.some((f) => f.field.startsWith('steps['))
          ) && <Notice type="error">{errorText(save.error)}</Notice>}
        {!!saveAs.error && <Notice type="error">{parameterError(saveAs.error)}</Notice>}

        {id && !query.expectedRevision && !dirty && (
          <Notice
            type="warning"
            action={
              <Button variant="link" onClick={() => void reload()}>
                {L.retry}
              </Button>
            }
          >
            {query.list.error ? errorText(query.list.error) : L.unverified}
          </Notice>
        )}
        {conflict && (
          <Notice
            type="warning"
            action={
              <Button variant="link" onClick={() => void reload()}>
                {L.retry}
              </Button>
            }
          >
            {L.stale}
          </Notice>
        )}
        {!apiState.hasApi && !!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        {!!branchError && !branchOpen && <Notice type="error">{errorText(branchError)}</Notice>}
        {id && tab === 'versions' && query.canBranch && canImport && (
          <div className="flex flex-wrap items-center gap-2">
            {importFile}
            {dirty && <Hint>{I.dirty}</Hint>}
          </div>
        )}
        {preview.isSuccess && (
          <Notice
            action={
              versionFile && (
                <Button size="sm" variant="outline" disabled={busy} onClick={() => void reload()}>
                  {I.discard}
                </Button>
              )
            }
          >
            {versionFile ? I.target.replace('{name}', name) : I.review}
          </Notice>
        )}
        {id && tab === 'versions' && (
          <VersionTable
            list={query.list}
            onView={select}
            onExport={(row) =>
              void downloadTemplate(env, { ...row, id, name }).catch((err) =>
                toast.error(errorText(err)),
              )
            }
            onDelete={
              canWrite
                ? (row) =>
                    void confirm({
                      title: L.deleteTitle + ' ' + row.version,
                      content: L.deleteBody,
                      okText: L.delete,
                      danger: true,
                      typeToConfirm: prod.isProd ? row.version : undefined,
                      onOk: () => removeVersion.mutateAsync(row),
                    })
                : undefined
            }
          />
        )}
        {id && branchOpen && query.canBranch && (
          <VersionDialog
            list={query.list}
            description={description}
            previous={
              previousBranch
                ? { version: previousBranch, description }
                : versionFile
                  ? { version: preview.data.template.version ?? '', description }
                  : undefined
            }
            onEdit={() => {
              if (branch.isError) branch.reset()
            }}
            pending={branch.isPending}
            error={branch.error}
            onClose={() => {
              setBranchOpen(false)
              setPreviousBranch(undefined)
            }}
            onSubmit={(fields) => {
              if (!busy)
                branch.mutate(fields, {
                  onError: (err) => {
                    setBranchError(err)
                    reject(err)
                    if (
                      isApiError(err) &&
                      err.fieldErrors.some((f) => /^(steps|parameters)/.test(f.field))
                    ) {
                      setDescription(fields.description)
                      setPreviousBranch(fields.version)
                      save.reset()
                      setStepErrors(err.fieldErrors)
                      setBranchOpen(false)
                    }
                  },
                })
            }}
          />
        )}

        {tab === 'basic' && (
          <FormColumns
            aside={
              <>
                <AsideSection title={E.overview.title}>
                  <DescriptionList
                    columns={2}
                    items={[
                      { label: E.overview.steps, value: E.overview.count(steps.length) },
                      { label: E.overview.params, value: E.overview.count(params.length) },
                      {
                        label: E.overview.ops,
                        value: isNew
                          ? E.overview.count(0)
                          : ops.count === undefined
                            ? msg.common.empty
                            : E.overview.count(ops.count),
                      },
                      ...(query.data?.revision
                        ? [
                            {
                              label: L.revision,
                              value: <CopyText value={query.data.revision} />,
                              span: 'all' as const,
                            },
                          ]
                        : []),
                      ...(query.data?.updatedAt
                        ? [
                            {
                              label: E.overview.updatedAt,
                              value: formatTime(query.data.updatedAt),
                              span: 'all' as const,
                            },
                          ]
                        : []),
                    ]}
                  />
                  {unmet.length > 0 && (
                    <Notice
                      type="warning"
                      action={
                        <Button variant="link" onClick={() => setTab('steps')}>
                          {E.overview.goSteps}
                        </Button>
                      }
                    >
                      {unmet.some((st) => st.type === 'sqlTool')
                        ? Steps.sqlSave
                        : E.overview.unmet(unmet.length)}
                    </Notice>
                  )}
                  {unmet.length === 0 && steps.some((st) => hostAction(st.type) && !st.disable) && (
                    <HostActionNotice
                      env={env}
                      body={H.templateHint}
                      version={version.trim() || undefined}
                    />
                  )}
                </AsideSection>
                {steps.length > 0 ? (
                  <AsideSection
                    title={E.overview.steps}
                    extra={
                      <Button variant="link" onClick={() => setTab('steps')}>
                        {E.overview.goSteps}
                      </Button>
                    }
                  >
                    <NumberedSteps
                      items={steps.map((step) => {
                        const type = stepType(registry, step.type)?.displayName ?? step.type
                        return {
                          key: step.key,
                          title: step.name || type,
                          detail: type === step.name ? undefined : type,
                        }
                      })}
                    />
                  </AsideSection>
                ) : (
                  !readOnly && (
                    <AsideSection title={E.overview.next}>
                      <NumberedSteps
                        items={[
                          {
                            key: 'steps',
                            title: (
                              <Button variant="link" onClick={() => setTab('steps')}>
                                {E.tabs.steps}
                              </Button>
                            ),
                            detail: E.overview.nextSteps,
                          },
                          {
                            key: 'params',
                            title: (
                              <Button variant="link" onClick={() => setTab('params')}>
                                {E.tabs.params}
                              </Button>
                            ),
                            detail: E.overview.nextParams,
                          },
                          {
                            key: 'ops',
                            title: (
                              <Button variant="link" onClick={() => setTab('ops')}>
                                {E.tabs.ops}
                              </Button>
                            ),
                            detail: E.overview.nextOps,
                          },
                        ]}
                      />
                    </AsideSection>
                  )
                )}
              </>
            }
          >
            <div ref={basicBox} className="flex flex-col gap-5">
              {isNew && ((canImport && !dirty) || canPrepare) && (
                <div className="flex flex-wrap items-center gap-2">
                  <Hint>{E.startFrom}</Hint>
                  {canImport && !dirty && importFile}
                  {canPrepare && (
                    <Preparation
                      env={env}
                      canPublish={
                        perms.has('config.item:read') &&
                        perms.has('config.item:write') &&
                        !!stepType(registry, 'updateConfig')?.available
                      }
                      onCreate={(draft) => {
                        markBasic()
                        if (!name.trim()) setName(draft.name)
                        if (!description.trim()) setDescription(draft.description)
                        changeParameters(draft.parameters)
                        setSteps(draft.steps)
                        setStepErrors([])
                        setInserted(true)
                      }}
                    />
                  )}
                </div>
              )}
              <div className="grid grid-cols-12 gap-x-6 gap-y-5">
                <div className="col-span-12 min-w-0 lg:col-span-6">
                  <Field
                    data-field="name"
                    label={E.name}
                    required={!readOnly}
                    error={basicError || fieldError('name')}
                  >
                    <Input
                      aria-label={E.name}
                      disabled={readOnly || busy || versionFile}
                      value={name}
                      aria-invalid={!!(basicError || fieldError('name'))}
                      onChange={(e) => {
                        markBasic()
                        setName(e.target.value)
                      }}
                    />
                  </Field>
                </div>
                <div className="col-span-12 min-w-0 lg:col-span-6">
                  <Field
                    data-field="version"
                    label={versionFile ? I.base : E.version}
                    error={fieldError('version')}
                  >
                    <Input
                      aria-label={versionFile ? I.base : E.version}
                      disabled={!isNew || readOnly || busy}
                      value={version}
                      aria-invalid={!!fieldError('version')}
                      onChange={(e) => {
                        markBasic()
                        setVersion(e.target.value)
                      }}
                    />
                  </Field>
                </div>
              </div>
              <Field
                data-field="description"
                label={E.description}
                error={fieldError('description')}
              >
                <Textarea
                  aria-label={E.description}
                  disabled={readOnly || busy}
                  rows={4}
                  value={description}
                  aria-invalid={!!fieldError('description')}
                  onChange={(e) => {
                    markBasic()
                    setDescription(e.target.value)
                  }}
                />
              </Field>
            </div>
          </FormColumns>
        )}

        {tab === 'steps' && (
          <StepOrchestrator
            env={env}
            addHostParam={
              !readOnly && !busy ? (param) => changeParameters([...params, param]) : undefined
            }
            steps={steps}
            params={params}
            apiState={apiState}
            readOnly={readOnly || busy}
            errors={isApiError(save.error) ? save.error.fieldErrors : stepErrors}
            onChange={(next) => {
              setInserted(true)
              setStepErrors(
                remainingIssues(
                  isApiError(save.error) ? save.error.fieldErrors : stepErrors,
                  steps,
                  next,
                ),
              )
              if (save.isError) save.reset()
              setSteps(next)
            }}
          />
        )}

        {tab === 'params' && (
          <ParameterFields
            env={env}
            params={params}
            readOnly={readOnly || busy}
            error={save.error ?? branchError}
            onChange={changeParameters}
          />
        )}

        {tab === 'ops' &&
          (isNew ? (
            <Notice>{O.saveFirst}</Notice>
          ) : query.frozen ? (
            <Notice>{O.separate}</Notice>
          ) : (
            <OpsEditor
              env={env}
              ops={ops}
              params={query.data?.parameters ?? []}
              locked={opsLocked || ops.conflict}
            />
          ))}
      </div>
    </Panel>
  )
}
