// 部署模板编辑器（docs/design/页面设计.md 7.4，P6）：基础信息、步骤编排器、模板参数（含批量粘贴）、堆栈运维配置（命令 + 状态检查）。
// 基础信息页两栏（D25）：右边是模板概况（步骤、参数、运维的数量，缺执行条件的步骤）和接下来要做的事，点一下就切到对应页签。
import { useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useParams, useSearchParams } from '@/lib/router'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { useNavigation, usePermissions } from '@/lib/auth'
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { formatTime } from '@/lib/format'
import { errorText, useAction } from '@/lib/query/action'
import { apiSaveError } from '../apiStep/input'
import { useApiStep } from '../apiStep/useApiStep'
import { useConfigUpdates } from '../configUpdates'
import {
  checkRemoval,
  containsCustom,
  custom,
  legacyFailure,
  removal,
  removalIssues,
} from '../legacySteps/model'
import { LegacyNotice } from '../legacySteps/LegacyNotice'
import W from '../legacySteps/messages.json'
import { hostIssues } from '../hostOperations/validate'
import { hostError } from '../hostOperations/errors'
import { hostAction } from '../hostOperations/declarations'
import { HostActionNotice } from '../hostOperations/RegistrationGuidance'
import H from '../hostOperations/messages.json'
import { changes, forWrite } from '../hostOperations/accounts'
import { remainingIssues } from '../stepInputs'
import { isApiError, type FieldError } from '@/lib/request/errors'
import { enc } from '@/lib/request/client'
import {
  appsKeys,
  useStepTypes,
  useTemplateStackOps,
  type StackOpsCommand,
  type TemplateParam,
  type TemplateStep,
} from '../api'
import { CheckRow } from '../stackChecks/CheckRow'
import { scriptSession, useScriptAccess } from '../stackChecks/script/access'
import { checked, staleScript, type Draft as CheckDraft } from '../stackChecks/model'
import K from '../stackChecks/messages.json'
import { CommandRow } from '../stackMappings/CommandRow'
import { useCommands } from '../stackMappings/commands'
import { sameVersion } from '../stackMappings/model'
import O from '../stackMappings/messages.json'
import { common, copyIssue } from '../commonStep/plan'
import G from '../commonStep/messages.json'
import { StepOrchestrator } from '../sections/StepOrchestrator'
import { hasDependencyCycle } from '../util'
import { ParameterFields } from '../sections/ParameterFields'
import { parameterError } from '../parameters'
import P from '../parameterMessages.json'
import {
  createVersion,
  deleteVersion,
  hasCommon as containsCommon,
  useAppId,
  useIntent,
  versionHref,
  type TemplateVersion,
} from '../versions/requests'
import { useSelection, useTemplate } from '../versions/editor'
import { ImportVersion } from '../versions/importVersion/ImportVersion'
import {
  downloadVersion,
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
  Form,
  FormColumns,
  FormLock,
  FormModal,
  Hint,
  Input,
  Loading,
  Notice,
  NumberedSteps,
  PageLoading,
  Panel,
  SectionTitle,
  Textarea,
  toast,
  useConfirm,
  useUnsavedGuard,
} from '@/kit'
import { usePageCrumbs } from '@/lib/page/meta'

const T = msg.apps.templates

export function TemplateEditorPage() {
  const env = useRequiredEnvId()
  const { id } = useParams()
  const { version, revision } = useSelection()
  const app = useAppId(env)
  return (
    <TemplateEditor
      key={JSON.stringify([env, app, id, version, revision])}
      env={env}
      id={id}
      app={app}
    />
  )
}

function TemplateEditor({ env, id, app }: { env: string; id?: string; app?: string }) {
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const nav = useNavigation(env)
  const canWrite = !perms.error && perms.has('deploy.template:write')

  const isNew = !id
  const query = useTemplate(env, id)
  usePageCrumbs([
    isNew ? { label: msg.apps.editor.newTitle } : query.data && { label: query.data.name },
  ])
  const { saveTemplate, saveAsTemplate } = query
  const E = {
    ...msg.apps.editor,
    readonlyNotice: query.readonlyNotice ?? msg.apps.editor.readonlyNotice,
  }
  const confirm = useConfirm()
  const prod = productionConfirmMeta(useCurrentEnvironment().env, env)
  const stepTypes = useStepTypes(env)

  const route = useParams()
  const [search] = useSearchParams()
  const [tab, setTab] = useState(() => {
    const tabs = search.getAll('tab')
    return route.version &&
      !route.revision &&
      !search.has('revision') &&
      tabs.length === 1 &&
      tabs[0] === 'ops'
      ? 'ops'
      : 'basic'
  })
  const [name, setName] = useState('')
  const [version, setVersion] = useState('1.0.0')
  const [description, setDescription] = useState('')
  const [confirmed, setConfirmed] = useState<string[]>([])
  const [stepsDirty, setInserted] = useState(false)
  const [stepErrors, setStepErrors] = useState<FieldError[]>([])
  const [steps, setSteps] = useState<TemplateStep[]>([])
  const [params, setParams] = useState<TemplateParam[]>([])
  const [initialized, setInitialized] = useState(isNew)

  const [converted, setConverted] = useState(false)
  const [copyOpen, setCopyOpen] = useState(false)
  const hasCommon = steps.some(common)
  const [paramsDirty, setParamsDirty] = useState(false)

  const [opsCommands, setOpsCommands] = useState<StackOpsCommand[]>([])
  const [opsChecks, setOpsChecks] = useState<CheckDraft[]>([])
  // 刚添加、还没改过的命令和检查项先不报错；一改就换成新对象，不在集合里了
  const [fresh] = useState(() => new WeakSet<object>())
  const added = <T extends object>(row: T) => {
    fresh.add(row)
    return row
  }
  const [opsLoaded, setOpsLoaded] = useState(false)

  const [opsOriginal, setOpsOriginal] = useState('')
  const opsDirty = opsLoaded && opsOriginal !== JSON.stringify([opsCommands, opsChecks])
  const canReadOps =
    !nav.error && nav.data?.environmentId === env && perms.has('deploy.template:read')
  const opsVersion = query.data?.version ?? ''
  const stackOpsQuery = useTemplateStackOps(
    env,
    query.frozen || !canReadOps ? undefined : id,
    opsVersion,
  )
  const verifiedOps = sameVersion(stackOpsQuery.data, id, opsVersion)
  const [branchOpen, setBranchOpen] = useState(false)
  const intent = useIntent()
  const [branchError, setBranchError] = useState<unknown>()
  const [previousBranch, setPreviousBranch] = useState<VersionFields>()
  const [basicDirty, setBasicDirty] = useState(false)
  const [basicError, setBasicError] = useState('')
  const [basicFocusTick, setBasicFocusTick] = useState(0)
  const basicBox = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (query.data && !initialized) {
      setName(query.data.name)
      setVersion(query.data.version)
      setDescription(query.data.description ?? '')
      setSteps(query.data.steps ?? [])
      setParams(query.data.parameters ?? [])
      setInitialized(true)
    }
  }, [query.data, initialized])

  useEffect(() => {
    if (stackOpsQuery.data && verifiedOps && !opsLoaded) {
      setOpsOriginal(
        JSON.stringify([stackOpsQuery.data.commands ?? [], stackOpsQuery.data.statusChecks ?? []]),
      )
      setOpsCommands(stackOpsQuery.data.commands ?? [])
      setOpsChecks(stackOpsQuery.data.statusChecks ?? [])
      setOpsLoaded(true)
    }
  }, [stackOpsQuery.data, verifiedOps, opsLoaded])

  const readOnly =
    !canWrite ||
    !!query.data?.readOnly ||
    !!query.data?.sourceVersionId ||
    ((hasCommon || converted) && (!id || query.data?.id !== id || nav.data?.environmentId !== env))
  const legacy = containsCustom(query.data?.steps)
  const mayRemove =
    legacy &&
    query.canBranch &&
    !!id &&
    query.data?.id === id &&
    !query.stale &&
    !query.list.error &&
    nav.data?.environmentId === env &&
    canWrite &&
    !hasCommon
  const stepReadOnly = legacy ? !mayRemove || !confirmed.length : readOnly
  const configState = useConfigUpdates(
    env,
    steps,
    JSON.stringify(['template', id, version]),
    stepTypes.isError ? undefined : stepTypes.data,
    stepReadOnly,
  )
  const apiState = useApiStep({
    env,
    steps,
    registry: stepTypes.isError ? undefined : stepTypes.data,
    scope: JSON.stringify(['template', id, version]),
    readOnly: stepReadOnly,
    editing: tab === 'steps',
  })
  const unmet = useMemo(() => {
    if (stepTypes.isError || stepTypes.isFetching) return []
    const missing = new Set(
      (stepTypes.data ?? [])
        .filter((d) => !d.deprecated && d.available === false)
        .map((d) => d.type),
    )
    return steps.filter((st) => missing.has(st.type))
  }, [stepTypes.data, stepTypes.isFetching, stepTypes.isError, steps])

  const issues = () => [
    ...removalIssues(query.data, steps, confirmed),
    ...hostIssues(
      steps,
      params,
      stepTypes.isError ? undefined : stepTypes.data,
      converted ? [] : query.data?.steps,
    ),
  ]
  const safeError = (err: unknown) => {
    const safe = hostError(apiSaveError(err, steps), steps)
    return legacy && query.data ? legacyFailure(safe, query.data.steps) : safe
  }
  const save = useAction(
    (copyName?: string) => {
      // V1 的旧模板 GET 不是完整原件。转换后的草稿只新建本地副本，绝不 PUT 回旧记录。
      if (readOnly || stepReadOnly || hasCommon || converted !== !!copyName)
        throw new Error(G.locked)
      const problem = issues()[0]
      if (problem) throw new Error(problem.message)
      return saveTemplate(
        env,
        converted ? undefined : id,
        {
          name: copyName || name.trim(),
          version: version.trim() || '1.0.0',
          description: description.trim(),
          steps,
          parameters: params,
        },
        confirmed,
      ).catch((err) => {
        throw safeError(err)
      })
    },
    {
      invalidate: [appsKeys.templates(env), ...(id ? [appsKeys.template(env, id)] : [])],
      success: E.saved,
      errorToast: false,
      onSuccess: (saved) => {
        query.accept(saved)
        setConfirmed([])
        setBasicDirty(false)
        setBasicError('')
        setName(saved.name)
        setDescription(saved.description ?? '')
        if (saved.steps) setSteps(saved.steps)
        setInserted(false)
        setParamsDirty(false)
        setParams(saved.parameters ?? [])
        if (isNew) navigate(envHref(env, `apps/templates/${enc(saved.id)}/edit`), { replace: true })
      },
    },
  )

  const branch = useAction(
    async (fields: VersionFields) => {
      if (
        !id ||
        !query.data ||
        !query.canBranch ||
        !query.expectedRevision ||
        opsDirty ||
        containsCommon(steps)
      )
        throw new Error(L.unverified)
      if (legacy && !mayRemove) throw new Error(W.conflict)
      const disposition = removal(query.data, steps, confirmed)
      const edit = {
        ...fields,
        name: name.trim(),
        steps,
        parameters: params,
        baseVersion: query.data.version,
        expectedRevision: query.expectedRevision,
        ...disposition,
      }
      const problem = issues()[0]
      if (problem) throw new Error(problem.message)
      const result = await createVersion(
        env,
        id,
        forWrite(edit),
        intent.key(env, id, edit, changes(steps)),
      ).catch((err) => {
        throw safeError(err)
      })
      return checkRemoval(result, steps, disposition)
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
  const removeVersion = useAction((row: TemplateVersion) => deleteVersion(env, id ?? '', row), {
    errorToast: false,
    success: L.deleted,
    onSuccess: () => void query.list.refetch(),
  })
  const switched = branch.isSuccess ? branch.data : undefined
  useEffect(() => {
    if (switched) navigate(versionHref(env, switched.id, switched.version), { replace: true })
  }, [switched, env, navigate])
  const inserted = !switched && (stepsDirty || basicDirty || opsDirty || branchOpen)

  const dirty = inserted || paramsDirty
  useUnsavedGuard(dirty && !save.isPending)
  // 等待草稿状态和离开保护同步，快速返回的创建请求也无需二次确认。
  const createdId = converted && save.isSuccess && !dirty ? save.data.id : undefined
  useEffect(() => {
    if (createdId)
      navigate(envHref(env, `apps/templates/${enc(createdId)}/edit`), { replace: true })
  }, [createdId, env, navigate])

  const saveAs = useAction(
    () =>
      saveAsTemplate(env, id ?? '', { name: `${name || 'template'}-copy`, version }).catch(
        (err) => {
          throw safeError(err)
        },
      ),
    {
      invalidate: [appsKeys.templates(env)],
      success: T.savedAs,
      errorToast: false,
      onSuccess: (created) => navigate(envHref(env, `apps/templates/${enc(created.id)}/edit`)),
    },
  )

  const opsLocked =
    readOnly ||
    query.common ||
    query.frozen ||
    !canReadOps ||
    query.stale ||
    !verifiedOps ||
    !!stackOpsQuery.error ||
    version !== opsVersion
  const access = useScriptAccess(env, app, nav.data, !opsLocked && opsLoaded)
  const stale = opsChecks.some((row) => staleScript(row, access?.session))
  const validChecks = checked(opsChecks, access?.session)
  const commands = useCommands({
    env,
    app: opsCommands.length ? app : undefined,
    id,
    version: opsVersion,
    nav: nav.data,
    enabled: !opsLocked && opsLoaded && !stale,
    active: tab === 'ops',
    commands: opsCommands,
    checks: validChecks ?? [],
    accept: (saved) => {
      setOpsCommands(saved.commands)
      setOpsChecks(saved.statusChecks)
      setOpsOriginal(JSON.stringify([saved.commands, saved.statusChecks]))
    },
  })
  const busy = save.isPending || saveAs.isPending || branch.isPending || commands.pending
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

  const handleSave = (copyName?: string) => {
    if (readOnly || stepReadOnly || hasCommon || save.isPending) return
    setStepErrors([])
    if (!name.trim()) {
      setBasicError(E.required(E.name))
      setBasicFocusTick((n) => n + 1)
      void toast.error(E.required(E.name))
      setTab('basic')
      return
    }
    const problem =
      converted && copyIssue(steps, stepTypes.isError ? undefined : stepTypes.data, params)
    if (problem) {
      setCopyOpen(false)
      void toast.error(problem)
      setTab('steps')
      return
    }
    if (hasDependencyCycle(steps)) {
      void toast.error(E.cycleError)
      setTab('steps')
      return
    }
    if (busy || readOnly) return
    if (query.common && containsCommon(steps)) {
      void toast.error(L.common)
      return
    }
    const errors = [
      ...configState.validate(params, false),
      ...apiState.validate(params),
      ...issues(),
    ]
    if (!errors.length && id && !query.common) {
      void confirm({
        title: name + ' · ' + version,
        content: L.overwrite,
        warning: true,
        okText: L.confirm,
      }).then((ok) => {
        if (ok) save.mutate(undefined, { onError: reject })
      })
      return
    }
    if (errors.length) {
      if (save.isError) save.reset()
      setStepErrors(errors)
      setTab('steps')
      return
    }
    if (converted && !copyName) {
      setCopyOpen(true)
      return
    }
    setCopyOpen(false)
    save.mutate(copyName, { onError: reject })
  }

  const select = (value: string) => {
    if (!id || busy) return
    if (value === version && !query.frozen && query.stale) void reload()
    else if (value === version && !query.frozen) setTab('basic')
    else navigate(versionHref(env, id, value))
  }
  const openBranch = () => {
    if (!query.canBranch || busy || (legacy && stepReadOnly)) return
    if (opsDirty) {
      setTab('ops')
      void toast.error(L.opsDirty)
      return
    }
    if (!name.trim()) {
      setTab('basic')
      setBasicError(E.required(E.name))
      setBasicFocusTick((n) => n + 1)
      return
    }
    if (hasDependencyCycle(steps)) {
      setTab('steps')
      void toast.error(E.cycleError)
      return
    }
    {
      const errors = stepReadOnly
        ? issues()
        : [...configState.validate(params, false), ...apiState.validate(params), ...issues()]
      if (errors.length) {
        save.reset()
        setStepErrors(errors)
        setTab('steps')
        return
      }
    }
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
    if (busy || query.common) return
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
    setConfirmed([])
    setInitialized(false)
    setOpsLoaded(false)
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
  // 堆栈运维是单独保存的配置：在这个页签里页脚的主操作换成“保存运维配置”，一个视图只有一个主按钮（DESIGN.md 5.1，D45）
  const opsFooter =
    tab === 'ops' &&
    !converted &&
    !isNew &&
    !readOnly &&
    !query.common &&
    !query.frozen &&
    canReadOps &&
    !stackOpsQuery.error &&
    !(stackOpsQuery.data && !verifiedOps) &&
    opsLoaded
  return (
    <Panel
      status={dirty ? msg.common.unsavedChanges : undefined}
      tabs={{
        active: tab,
        onChange: setTab,
        extra: id && (
          <>
            {readOnly && canWrite && !hasCommon && !legacy && (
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
            {query.canBranch && !containsCommon(steps) && (
              <Button
                variant="outline"
                onClick={openBranch}
                disabled={
                  busy ||
                  (legacy && stepReadOnly) ||
                  (!stepReadOnly &&
                    (configState.unavailable || configState.busy || !!apiState.warning))
                }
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
          {
            key: 'ops',
            label: E.tabs.ops,
            count: opsLoaded ? opsCommands.length + opsChecks.length : undefined,
          },
          ...(id
            ? [{ key: 'versions', label: L.title, count: query.list.data?.items.length }]
            : []),
        ],
      }}
      footer={
        <>
          <Button variant="outline" onClick={() => navigate(envHref(env, 'apps/templates'))}>
            {E.back}
          </Button>
          {opsFooter ? (
            <>
              {opsDirty && (
                <Button
                  variant="outline"
                  disabled={busy}
                  onClick={() =>
                    void confirm({
                      title: L.discard,
                      content: msg.common.leaveBody,
                      okText: L.discard,
                      warning: true,
                    }).then((ok) => {
                      if (ok) setOpsLoaded(false)
                    })
                  }
                >
                  {L.discard}
                </Button>
              )}
              <Button
                disabled={
                  !validChecks || commands.blocked || opsLocked || (busy && !commands.pending)
                }
                loading={commands.pending}
                onClick={() =>
                  !busy &&
                  validChecks &&
                  (!opsChecks.some((row) => row[scriptSession]) || access?.valid()) &&
                  void commands.save()
                }
              >
                {E.ops.saveOps}
              </Button>
            </>
          ) : (
            !readOnly && (
              <Button
                aria-label={converted ? G.copy : E.save}
                disabled={
                  stepReadOnly ||
                  hasCommon ||
                  configState.unavailable ||
                  configState.busy ||
                  !!apiState.warning
                }
                loading={save.isPending}
                onClick={() => void handleSave()}
              >
                {converted ? G.copy : E.save}
              </Button>
            )
          )}
        </>
      }
    >
      <div className="flex flex-col gap-4">
        {legacy && query.data && (
          <LegacyNotice
            original={query.data.steps}
            confirmed={confirmed}
            history={readOnly && mayRemove}
            remove={
              mayRemove && !busy
                ? (keys) => {
                    setConfirmed(keys)
                    setSteps((current) => current.filter((st) => !custom(st)))
                    setTab('steps')
                    setStepErrors([])
                    setInserted(true)
                  }
                : undefined
            }
          />
        )}
        {hasCommon && <Notice type="warning">{G.locked}</Notice>}
        {converted && !hasCommon && <Notice>{G.copyHelp}</Notice>}
        {readOnly && query.data && !legacy && (
          <Notice type="info">{canWrite && !hasCommon ? E.readonlyNotice : P.readonly}</Notice>
        )}
        {!readOnly && tab !== 'steps' && apiState.warning && (
          <Notice type="warning">{apiState.warning}</Notice>
        )}
        {!readOnly && configState.warning && <Notice type="warning">{configState.warning}</Notice>}
        {apiState.hasApi &&
          save.isError &&
          !(
            isApiError(save.error) &&
            save.error.fieldErrors.some((f) => f.field.startsWith('steps['))
          ) && <Notice type="error">{errorText(save.error)}</Notice>}
        {!!saveAs.error && <Notice type="error">{parameterError(saveAs.error)}</Notice>}

        {id && !query.expectedRevision && !query.common && !dirty && (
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
        {conflict && !query.common && (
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
        {query.common && <Notice type="info">{L.common}</Notice>}
        {!apiState.hasApi && !!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        {!!branchError && !branchOpen && <Notice type="error">{errorText(branchError)}</Notice>}
        {id &&
          tab === 'versions' &&
          query.data &&
          query.canBranch &&
          !legacy &&
          !readOnly &&
          !converted &&
          !containsCommon(steps) && (
            <ImportVersion
              env={env}
              record={query.data}
              list={query.list}
              dirty={dirty}
              disabled={busy || query.stale}
              reload={() => void reload()}
            />
          )}
        {id && tab === 'versions' && (
          <VersionTable
            list={query.list}
            onView={select}
            onExport={(row) =>
              void downloadVersion(env, id, row.version, row.revision).catch((err) =>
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
            previous={previousBranch}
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
                      setPreviousBranch(fields)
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
                        value:
                          isNew || opsLoaded
                            ? E.overview.count(opsCommands.length + opsChecks.length)
                            : msg.common.empty,
                      },
                      {
                        label: E.overview.source,
                        value: query.product ? E.overview.sourceVersion : E.overview.sourceLocal,
                      },
                      ...(query.data?.sourceVersionId
                        ? [
                            {
                              label: L.source,
                              value: <CopyText value={query.data.sourceVersionId} />,
                              span: 'all' as const,
                            },
                          ]
                        : []),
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
                      permissions={nav.data?.environmentId === env ? nav.data.permissions : []}
                      body={H.templateHint}
                      version={version.trim() || undefined}
                    />
                  )}
                </AsideSection>
                {!readOnly && (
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
                )}
              </>
            }
          >
            <div ref={basicBox}>
              <div className="grid grid-cols-12 gap-x-6">
                <div className="col-span-12 min-w-0 lg:col-span-6">
                  <Field
                    data-field="name"
                    label={E.name}
                    required={!readOnly}
                    error={basicError || fieldError('name')}
                  >
                    <Input
                      aria-label={E.name}
                      disabled={readOnly || busy}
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
                  <Field data-field="version" label={E.version} error={fieldError('version')}>
                    <Input
                      aria-label={E.version}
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
            reserved={confirmed}
            addHostParam={
              !readOnly && !busy && !hasCommon && !converted && nav.data?.environmentId === env
                ? (param) => changeParameters([...params, param])
                : undefined
            }
            onConvert={
              !legacy && !readOnly && !save.isPending && id && query.data?.id === id
                ? (next) => {
                    setSteps(next)
                    setConverted(true)
                    setInserted(true)
                    setStepErrors([])
                    if (save.isError) save.reset()
                  }
                : undefined
            }
            steps={steps}
            params={params}
            configState={configState}
            apiState={apiState}
            readOnly={stepReadOnly || busy}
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
            readOnly={readOnly || save.isPending}
            error={save.error ?? branchError}
            onChange={changeParameters}
          />
        )}

        {tab === 'ops' &&
          (converted ? (
            <Notice>{G.operation}</Notice>
          ) : isNew ? (
            <Notice type="info">{E.ops.needSaveFirst}</Notice>
          ) : (
            <div className="flex flex-col gap-5">
              {query.frozen ? (
                <Notice>{L.ops}</Notice>
              ) : !canReadOps ? (
                <Notice type="warning">{O.stale}</Notice>
              ) : stackOpsQuery.error ? (
                <ErrorState
                  error={stackOpsQuery.error}
                  onRetry={() => void stackOpsQuery.refetch()}
                />
              ) : stackOpsQuery.data && !verifiedOps ? (
                <Notice type="error">{O.stale}</Notice>
              ) : !opsLoaded ? (
                <Loading />
              ) : (
                <FormLock locked={busy}>
                  <div className="flex flex-col gap-6">
                    <Notice>{L.ops}</Notice>
                    <SectionTitle>{E.ops.commandsTitle}</SectionTitle>
                    {!opsLocked && !!opsCommands.length && commands.denied && (
                      <Notice
                        action={
                          commands.retry && (
                            <Button
                              variant="outline"
                              size="sm"
                              onClick={() => void commands.retry?.()}
                            >
                              {msg.common.retry}
                            </Button>
                          )
                        }
                      >
                        {commands.denied}
                      </Notice>
                    )}
                    {opsCommands.length === 0 && <Hint>{E.ops.emptyCommands}</Hint>}
                    {opsCommands.map((cmd, idx) => (
                      <CommandRow
                        key={(cmd.id || idx) + '|' + commands.scope}
                        index={idx}
                        command={cmd}
                        scripts={commands.scripts}
                        locked={opsLocked}
                        unavailable={commands.denied}
                        current={commands.valid}
                        fresh={fresh.has(cmd)}
                        change={(next) =>
                          setOpsCommands((prev) => prev.map((item) => (item === cmd ? next : item)))
                        }
                        remove={() => setOpsCommands((prev) => prev.filter((item) => item !== cmd))}
                      />
                    ))}
                    {!opsLocked && (
                      <Button
                        variant="dashed"
                        className="w-full"
                        onClick={() =>
                          setOpsCommands((prev) => [
                            ...prev,
                            added({ commandName: '', scriptId: '', timeoutSeconds: 300 }),
                          ])
                        }
                      >
                        <Plus />
                        {E.ops.addCommand}
                      </Button>
                    )}

                    <SectionTitle>{E.ops.checksTitle}</SectionTitle>
                    {opsChecks.length >= 64 && <Notice>{K.limit}</Notice>}
                    {opsChecks.length === 0 && <Hint>{E.ops.emptyChecks}</Hint>}
                    {opsChecks.map((check, idx) => (
                      <CheckRow
                        key={check.id || idx}
                        index={idx}
                        row={check}
                        rows={opsChecks}
                        access={access}
                        locked={opsLocked || busy}
                        fresh={fresh.has(check)}
                        change={(next) =>
                          setOpsChecks((prev) => prev.map((item) => (item === check ? next : item)))
                        }
                        remove={() => setOpsChecks((prev) => prev.filter((item) => item !== check))}
                      />
                    ))}
                    {!opsLocked && (
                      <Button
                        variant="dashed"
                        className="w-full"
                        disabled={opsChecks.length >= 64}
                        onClick={() =>
                          setOpsChecks((prev) => [
                            ...prev,
                            added({
                              name: '',
                              checkType: 'http',
                              config: { url: '' },
                              timeoutSeconds: 10,
                            }),
                          ])
                        }
                      >
                        <Plus />
                        {E.ops.addCheck}
                      </Button>
                    )}

                    {!readOnly && !query.common && commands.error && (
                      <Notice type="error">{commands.error}</Notice>
                    )}
                  </div>
                </FormLock>
              )}
            </div>
          ))}
      </div>
      {converted && copyOpen && !readOnly && !hasCommon && (
        <SaveCopy
          original={query.data?.name ?? name}
          onClose={() => setCopyOpen(false)}
          onSave={handleSave}
        />
      )}
    </Panel>
  )
}

function SaveCopy({
  original,
  onClose,
  onSave,
}: {
  original: string
  onClose: () => void
  onSave: (name: string) => void
}) {
  const [form] = Form.useForm<{ name: string }>()
  return (
    <FormModal
      open
      title={G.copyTitle}
      onClose={onClose}
      onSubmit={() => form.submit()}
      submitText={G.copy}
    >
      <div className="flex flex-col gap-4">
        <Notice>{G.copyHelp}</Notice>
        <Form form={form} onFinish={(v) => onSave(v.name.trim())}>
          <Form.Item
            name="name"
            label={G.copyName}
            rules={[
              { required: true, whitespace: true, message: G.distinct },
              {
                validator: (_, v?: string) =>
                  v?.trim() === original.trim()
                    ? Promise.reject(new Error(G.distinct))
                    : Promise.resolve(),
              },
            ]}
          >
            <Input />
          </Form.Item>
        </Form>
      </div>
    </FormModal>
  )
}
