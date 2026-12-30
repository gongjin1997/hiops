// 编排流程（页面设计「编排流程」，P6-07）：编排模板列表（每行带最近一次运行），运行记录在抽屉里按模板列出；有向无环图依赖编辑器（带客户端环检测 ISS-03）、一键启动编排。
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { useNavigate } from '@/lib/router'

import type { WorkflowTemplateSummary, WorkflowRevisionOption } from '@/api/schema'
import { readWorkflowRevision, useRevisionOptions, useWorkflowRevision } from '../revisions'
import { Plus, Trash2 } from 'lucide-react'
import { msg } from '@/i18n'
import { formatActorName } from '@/lib/format'
import { WorkflowDuration } from '../WorkflowDuration'
import { useQueryClient } from '@tanstack/react-query'
import { useMe, useNavigation, usePermissions } from '@/lib/auth'
import { isApiError, type FieldError } from '@/lib/request/errors'
import { useEnvironments } from '@/lib/env'
import { context, current, reason, resolveProject, type Session } from '../flowProjects/lookup'
import { ProjectSelect } from '../flowProjects/ProjectSelect'
import M from '../flowProjects/messages.json'
import D from '../deploySteps/messages.json'
import { DeployFields } from '../deploySteps/Fields'
import { WorkflowSteps } from '../WorkflowSteps'
import {
  blank,
  graphOK,
  issue as releaseIssue,
  recheck,
  sameSteps,
  type Bindings,
} from '../deploySteps/model'
import { ScheduleBindings } from '../deploySteps/ScheduleBindings'
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { useCursorPager, useDisplayedPage, useListState, localPage } from '@/lib/list'
import { errorText, useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { compact } from '@/lib/utils'
import {
  releaseKeys,
  saveWorkflowTemplate,
  startWorkflowRun,
  useWorkflows,
  useWorkflowRunPage,
  type FlowNode,
  type FlowRunRow,
  type FlowTemplateRow,
} from '../api'
import { hasDependencyCycle } from '@/lib/executions/dependencies'
import { isValidSlug } from '../util'
import {
  Button,
  type Column,
  DataTable,
  Drawer,
  Field,
  FormDrawer,
  FormGroup,
  Hint,
  IconButton,
  Input,
  Mono,
  NameLink,
  Notice,
  PaneSection,
  Person,
  RemoteSelect,
  RowActions,
  Select,
  Status,
  Time,
  TIME_WIDTH,
  toast,
  useConfirm,
} from '@/kit'

const W = msg.release.workflows

function RevisionPick({
  session,
  row,
  deploy,
  disabled,
  onChange,
}: {
  session: Session
  row: WorkflowTemplateSummary
  deploy?: boolean
  disabled?: boolean
  onChange: (revision: number) => void
}) {
  const options = useRevisionOptions(session, { template: row.id, deploy })
  const [value, setValue] = useState(deploy ? row.deployRevision! : row.revision)
  const key = row.id + ':' + value
  return (
    <Field label={W.selectRevision}>
      <RemoteSelect<WorkflowRevisionOption>
        {...options}
        aria-label={W.selectRevision}
        placeholder={W.searchRevision}
        disabled={disabled}
        value={key}
        labels={{
          [key]:
            value === row.revision ? W.revisionOption(value, row.stepCount, true) : 'v' + value,
        }}
        itemLabel={(item) =>
          W.revisionOption(item.revision, item.stepCount, item.revision === row.revision)
        }
        onChange={(_, item) => {
          if (!item || item.template !== row.id || value === item.revision) return
          setValue(item.revision)
          onChange(item.revision)
        }}
      />
    </Field>
  )
}

function RevisionNotice({ query }: { query: ReturnType<typeof useWorkflowRevision> }) {
  return query.isFetching ? (
    <Hint>{msg.common.loading}</Hint>
  ) : (
    <Notice type="error">
      {W.revisionFailed}{' '}
      <Button variant="link" onClick={() => void query.refetch()}>
        {msg.common.retry}
      </Button>
    </Notice>
  )
}

export function WorkflowsPage() {
  const env = useRequiredEnvId()
  const nav = useNavigation(env)
  const me = useMe()
  const envs = useEnvironments()
  const session =
    !me.error && !nav.error && !envs.error && context(env, nav.data, me.data, envs.data)
  if (!session)
    return (
      <Notice>
        {nav.isLoading || me.isLoading || envs.isLoading ? msg.common.loading : M.unavailable}
      </Notice>
    )
  return <Workspace key={session.key} session={session} />
}

function WorkflowHistory({ session, template }: { session: Session; template: string }) {
  const { env } = session
  const [before, setBefore] = useState<string>()
  const query = useWorkflowRunPage(env, session.key, template, before)
  const current = query.error ? undefined : query.data
  const scope = JSON.stringify([session.key, template])
  const page = useDisplayedPage(scope, current, query.isFetching && !query.error)
  const pager = useCursorPager({ before: before ?? '', setBefore }, current?.nextCursor)
  const stale = !current
  const runHref = (id: string) => envHref(env, `release/workflows/runs/${enc(id)}`)
  const runCols: Column<FlowRunRow>[] = [
    {
      key: 'at',
      title: W.runCols.createdAt,
      width: TIME_WIDTH,
      render: (_, r) => (
        <NameLink disabled={stale} to={runHref(r.id)}>
          <Time value={r.createdAt} />
        </NameLink>
      ),
    },
    {
      key: 'rev',
      title: W.runCols.revision,
      width: 64,
      render: (_, r) => <Mono>v{r.revision}</Mono>,
    },
    {
      key: 'st',
      title: W.runCols.state,
      width: 112,
      render: (_, r) => <Status domain="workflowRun" value={r.state} />,
    },
    {
      key: 'own',
      title: W.runCols.owner,
      render: (_, r) => <Person name={formatActorName(r.owner)} />,
    },
    {
      key: 'dur',
      title: W.runCols.duration,
      width: 120,
      render: (_, r) => (
        <WorkflowDuration
          start={r.createdAt}
          end={r.endedAt}
          active={r.state === 'running' || r.state === 'cancelling'}
        />
      ),
    },
  ]

  return (
    <DataTable<FlowRunRow>
      variant="drawer"
      columns={runCols}
      data={page?.items}
      rowKey={(r) => r.id}
      query={query}
      cursor={
        before || page?.nextCursor
          ? { ...pager, hasPrev: !stale && pager.hasPrev, hasNext: !stale && pager.hasNext }
          : undefined
      }
      empty={{ title: W.emptyRuns, description: W.emptyRunsDesc }}
    />
  )
}

function Workspace({ session }: { session: Session }) {
  const { env } = session
  const client = useQueryClient()
  const { env: envObj } = useCurrentEnvironment()
  const prod = productionConfirmMeta(envObj, env)
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const confirm = useConfirm()
  const list = useListState()

  const canWrite = perms.has('flow.workflow:write')
  const canExec = perms.has('flow.workflow:execute')

  const query = useWorkflows(env, session.key)
  const [issue, setIssue] = useState<{ index?: number; text: string }>()
  const [serverErrors, setServerErrors] = useState<FieldError[]>([])
  const [opening, setOpening] = useState(false)
  const [busy, setBusy] = useState(false)
  const request = useRef<AbortController | null>(null)
  const panel = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => () => request.current?.abort(), [])
  useLayoutEffect(() => {
    if (busy || !panel.current) return
    if (serverErrors.length > 0) {
      for (const fe of serverErrors) {
        let container: HTMLElement | undefined
        if (fe.field === 'spec.name' || fe.field === 'name') {
          container = Array.from(panel.current.querySelectorAll<HTMLElement>('[data-field]')).find(
            (el) => el.dataset.field === 'spec.name',
          )
        } else {
          const m = /^(?:spec\.)?steps\[(\d+)\](?:\.(.+))?$/.exec(fe.field)
          if (m) {
            const idx = m[1]
            const sub = m[2] ?? ''
            const stepFallback = panel.current.querySelector<HTMLElement>(`[data-step="${idx}"]`)
            if (sub.startsWith('release.')) {
              const relSub = sub.slice('release.'.length)
              const depBox = panel.current.querySelector<HTMLElement>(`[data-deploy="${idx}"]`)
              container =
                (depBox
                  ? Array.from(depBox.querySelectorAll<HTMLElement>('[data-field]')).find(
                      (el) => el.dataset.field === relSub,
                    )
                  : undefined) ??
                depBox ??
                stepFallback ??
                undefined
            } else if (sub === 'release') {
              container =
                panel.current.querySelector<HTMLElement>(`[data-deploy="${idx}"]`) ??
                stepFallback ??
                undefined
            } else if (sub === 'deliveryProjectId') {
              container =
                panel.current.querySelector<HTMLElement>(`[data-project="${idx}"]`) ??
                stepFallback ??
                undefined
            } else if (sub) {
              container =
                Array.from(
                  panel.current.querySelectorAll<HTMLElement>(`[data-step="${idx}"][data-field]`),
                ).find((el) => el.dataset.field === sub) ??
                stepFallback ??
                undefined
            } else {
              container = stepFallback ?? undefined
            }
          }
        }
        if (container) {
          container.scrollIntoView?.({ block: 'center' })
          const control = container.querySelector<HTMLElement>(
            'input[role="combobox"]:not(:disabled), input:not(:disabled), textarea:not(:disabled), button:not(:disabled)',
          )
          if (control) {
            control.focus({ preventScroll: true })
            return
          }
        }
      }
      return
    }
    if (issue?.index !== undefined) {
      panel.current
        .querySelector<HTMLInputElement>(
          '[data-project="' +
            issue.index +
            '"] input, [data-deploy="' +
            issue.index +
            '"] input:not(:disabled)',
        )
        ?.focus()
    }
  }, [issue, serverErrors, busy])

  const [drawer, setDrawer] = useState<{
    id?: string
    expectedRevision: number
    initialSteps: FlowNode[]
  } | null>(null)
  const [tplName, setTplName] = useState('')
  const [tried, setTried] = useState(false)
  const [steps, setSteps] = useState<FlowNode[]>([])
  const nextStepUid = useRef(1)
  const [stepUids, setStepUids] = useState<number[]>([])
  const boundBox = useRef<HTMLDivElement>(null)

  const startRun = useAction(
    ({
      template,
      revision,
      confirmEnvironment,
      bindings,
    }: {
      template: string
      revision: number
      confirmEnvironment?: string
      bindings?: Bindings
    }) =>
      startWorkflowRun(env, {
        template,
        revision,
        confirmEnvironment,
        ...(bindings && Object.keys(bindings).length ? { bindings } : {}),
      }),
    {
      invalidate: [releaseKeys.workflows(env)],
      errorToast: false,
      success: W.started,
      onSuccess: (res) => navigate(envHref(env, `release/workflows/runs/${enc(res.id)}`)),
    },
  )

  const filteredTemplates = useMemo(() => {
    const kw = list.q.trim().toLowerCase()
    return (query.data?.templates ?? []).filter((t) => !kw || t.name.toLowerCase().includes(kw))
  }, [query.data, list.q])

  const lastRuns = useMemo(
    () => new Map(query.data?.latestRuns.map((run) => [run.template, run] as const)),
    [query.data],
  )
  const [runsOf, setRunsOf] = useState<WorkflowTemplateSummary | null>(null)
  const historyRevision = useWorkflowRevision(session, runsOf?.id, runsOf?.revision)
  // R-08：带参数启动，覆盖部署步骤的制品、配置版本或节点，只对这一次运行生效。
  const [boundOf, setBoundOf] = useState<{ row: WorkflowTemplateSummary; revision: number } | null>(
    null,
  )
  const revision = useWorkflowRevision(session, boundOf?.row.id, boundOf?.revision)
  const selected =
    !revision.error &&
    !revision.isFetching &&
    revision.data?.spec.steps.some((step) => step.kind === 'deploy')
      ? revision.data
      : undefined
  const [bound, setBound] = useState<Bindings>({})
  useEffect(() => {
    if (!boundOf || startRun.isPending || !isApiError(startRun.error) || !boundBox.current) return
    const target = startRun.error.fieldErrors.find((f) => f.field.startsWith('bindings.'))
    if (!target) return
    const rest = target.field.slice('bindings.'.length)
    const dot = rest.indexOf('.')
    const stepKey = dot >= 0 ? rest.slice(0, dot) : rest
    const subField = dot >= 0 ? rest.slice(dot + 1) : ''
    const stepEl = Array.from(
      boundBox.current.querySelectorAll<HTMLElement>('[data-binding-step]'),
    ).find((el) => el.dataset.bindingStep === stepKey)
    const fieldEl =
      subField && stepEl
        ? Array.from(stepEl.querySelectorAll<HTMLElement>('[data-field]')).find(
            (el) => el.dataset.field === subField,
          )
        : undefined
    const container = fieldEl ?? stepEl
    if (!container) return
    container.scrollIntoView?.({ block: 'center' })
    const control = container.querySelector<HTMLElement>(
      'input[role="combobox"]:not(:disabled), input:not([type="checkbox"]):not(:disabled), textarea:not(:disabled), input[type="checkbox"]:not(:disabled), button:not(:disabled)',
    )
    control?.focus({ preventScroll: true })
  }, [boundOf, startRun.error, startRun.isPending])
  const submitBound = () => {
    if (
      !boundOf ||
      !selected ||
      selected.id !== boundOf.row.id ||
      selected.revision !== boundOf.revision ||
      startRun.isPending ||
      !current(client, session)
    )
      return
    const run = { template: selected.id, revision: selected.revision, bindings: bound }
    if (prod.isProd) {
      void confirm({
        title: W.startTitle(boundOf.row.name, boundOf.revision),
        content: W.prodStartBody,
        okText: W.startConfirm,
        ...prod.confirmProps,
        onOk: () => startRun.mutateAsync({ ...run, confirmEnvironment: prod.confirmEnvironment }),
      })
      return
    }
    void startRun.mutateAsync(run).catch(() => undefined)
  }
  const hasCycle = useMemo(() => hasDependencyCycle(steps, (s) => s.after), [steps])

  const clearValidation = () => {
    setIssue(undefined)
    setServerErrors([])
  }

  const openTemplate = async (row?: WorkflowTemplateSummary) => {
    if (request.current || !canWrite || !current(client, session)) return
    let tpl: FlowTemplateRow | undefined
    if (row) {
      const c = new AbortController()
      request.current = c
      setOpening(true)
      try {
        tpl = await readWorkflowRevision(env, row.id, row.revision, c.signal)
        if (c.signal.aborted || !current(client, session)) return
        if (tpl.name !== row.name || tpl.spec.steps.length !== row.stepCount)
          throw new Error(W.revisionFailed)
      } catch {
        if (!c.signal.aborted && current(client, session)) void toast.error(W.revisionFailed)
        return
      } finally {
        if (request.current === c) {
          request.current = null
          setOpening(false)
        }
      }
    }
    setTplName(tpl?.name ?? '')
    const nextSteps: FlowNode[] = tpl
      ? tpl.spec.steps
      : [{ key: 'step-1', kind: 'checkpoint', after: [] }]
    setSteps(nextSteps)
    setStepUids(nextSteps.map(() => nextStepUid.current++))
    setTried(false)
    clearValidation()
    setDrawer({ id: tpl?.id, expectedRevision: tpl?.revision ?? 0, initialSteps: nextSteps })
  }

  const submitTemplate = async () => {
    if (request.current || !drawer || !canWrite || !current(client, session)) return
    clearValidation()
    if (!tplName.trim()) {
      setTried(true)
      return
    }
    if (steps.length === 0) {
      setIssue({ text: W.needStep })
      return
    }
    const invalidSlugIdx = steps.findIndex((st) => !isValidSlug(st.key))
    if (invalidSlugIdx >= 0) {
      setServerErrors([
        { field: `spec.steps[${invalidSlugIdx}].key`, message: msg.release.releases.invalidSlug },
      ])
      return
    }
    const seenKeys = new Set<string>()
    const dupIdx = steps.findIndex((st) => {
      if (seenKeys.has(st.key)) return true
      seenKeys.add(st.key)
      return false
    })
    if (dupIdx >= 0) {
      setServerErrors([{ field: `spec.steps[${dupIdx}].key`, message: D.graph }])
      return
    }
    const badAfterIdx = steps.findIndex(
      (st) =>
        !Array.isArray(st.after) ||
        new Set(st.after).size !== st.after.length ||
        st.after.some((dep) => dep === st.key || !seenKeys.has(dep)),
    )
    if (badAfterIdx >= 0) {
      setServerErrors([{ field: `spec.steps[${badAfterIdx}].after`, message: D.graph }])
      return
    }
    if (hasCycle) {
      setIssue({ text: W.cycleError })
      return
    }
    if (!graphOK(steps)) {
      setIssue({ text: D.graph })
      return
    }
    const deployments: { release: NonNullable<FlowNode['release']> }[] = []
    for (const [index, step] of steps.entries()) {
      if (step.kind !== 'deploy') continue
      const reason = session.deploy ? releaseIssue(step.release) : D.denied
      if (reason || !step.release) {
        setIssue({ index, text: reason || D.missing })
        return
      }
      deployments.push({ release: step.release })
    }
    const missing = steps.findIndex(
      (st) => st.kind === 'delivery_plan' && (!session.read || !st.deliveryProjectId),
    )
    if (missing >= 0) {
      setIssue({ index: missing, text: session.read ? W.needDeliveryProject : M.denied })
      return
    }
    if (hasCycle) {
      void toast.error(W.cycleError)
      return
    }
    const c = new AbortController()
    request.current = c
    const valid = () => !c.signal.aborted && current(client, session)
    setBusy(true)
    let sent = false
    try {
      const verified = new Set<string>()
      for (const [index, step] of steps.entries()) {
        if (
          step.kind !== 'delivery_plan' ||
          !step.deliveryProjectId ||
          verified.has(step.deliveryProjectId)
        )
          continue
        try {
          await resolveProject(env, step.deliveryProjectId, c.signal)
        } catch (e) {
          if (valid()) setIssue({ index, text: reason(e) })
          return
        }
        if (!valid()) return
        verified.add(step.deliveryProjectId)
      }
      if (!valid()) return
      if (deployments.length) {
        const reason = await recheck(env, deployments, c.signal)
        if (!valid()) return
        if (reason) {
          setIssue({ text: reason })
          return
        }
      }
      const name = tplName.trim()
      sent = true
      const receipt = await saveWorkflowTemplate(
        env,
        {
          id: drawer.id,
          expectedRevision: drawer.expectedRevision,
          spec: { name, steps },
        },
        c.signal,
      )
      if (!valid()) return
      if (
        !receipt?.id ||
        (drawer.id && receipt.id !== drawer.id) ||
        receipt.revision !== drawer.expectedRevision + 1
      )
        throw new Error(M.discard)
      await client.invalidateQueries({ queryKey: releaseKeys.workflows(env), refetchType: 'none' })
      const refreshed = await query.refetch()
      if (!valid()) return
      const latest = refreshed.data?.templates.find((row) => row.id === receipt.id)
      if (
        refreshed.error ||
        latest?.revision !== receipt.revision ||
        latest.name !== name ||
        latest.stepCount !== steps.length
      )
        throw new Error(M.discard)
      const saved = await readWorkflowRevision(env, receipt.id, receipt.revision, c.signal)
      if (!valid()) return
      if (saved.name !== name || !sameSteps(steps, saved.spec.steps)) throw new Error(M.discard)
      setDrawer(null)
      void toast.success(W.saved)
    } catch (e) {
      if (!valid()) return
      if (isApiError(e) && e.status === 422) {
        const list = e.fieldErrors
        if (list.length > 0) {
          setServerErrors(list)
          const unmapped = list.filter((f) => {
            if (f.field === 'spec.name' || f.field === 'name') return false
            const m = /^(?:spec\.)?steps\[(\d+)\](?:\.(.+))?$/.exec(f.field)
            if (!m) return true
            const idx = +m[1]
            return idx < 0 || idx >= steps.length
          })
          if (unmapped.length > 0) {
            setIssue({ text: unmapped.map((f) => f.message).join(msg.common.listSep) })
          }
        } else {
          setIssue({ text: e.message || (deployments.length ? D.failed : M.invalid) })
        }
      } else if (deployments.length && isApiError(e) && e.status === 400)
        setIssue({ text: D.failed })
      else
        setIssue({
          text:
            isApiError(e) && e.status === 409
              ? M.conflict
              : isApiError(e) && [401, 403, 404].includes(e.status)
                ? M.unavailable
                : sent
                  ? M.discard
                  : M.failure,
        })
    } finally {
      request.current = null
      if (valid()) setBusy(false)
    }
  }

  const tplCols = compact<Column<WorkflowTemplateSummary>>([
    {
      key: 'name',
      title: W.tplCols.name,
      render: (_, r) => <NameLink onClick={() => setRunsOf(r)}>{r.name}</NameLink>,
    },
    {
      key: 'rev',
      title: W.tplCols.revision,
      width: 80,
      render: (_, r) => <Mono>v{r.revision}</Mono>,
    },
    {
      key: 'cnt',
      title: W.tplCols.steps,
      width: 80,
      align: 'right',
      render: (_, r) => String(r.stepCount),
    },
    {
      key: 'last',
      title: W.tplCols.lastRun,
      width: 256,
      render: (_, r) => {
        const run = lastRuns.get(r.id)
        return run ? (
          <span className="inline-flex items-center gap-2">
            <Status domain="workflowRun" value={run.state} />
            <NameLink to={envHref(env, `release/workflows/runs/${enc(run.id)}`)}>
              <Time value={run.createdAt} />
            </NameLink>
          </span>
        ) : (
          <span className="text-muted-foreground">{W.neverRun}</span>
        )
      },
    },
    {
      key: 'at',
      title: W.tplCols.createdAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    (canWrite || canExec) && {
      key: 'ops',
      title: W.tplCols.actions,
      width: 224,
      render: (_, r) => {
        return (
          <RowActions
            actions={[
              canExec
                ? {
                    key: 'run',
                    label: W.startRun,
                    onClick: () => {
                      let pickedRevision = r.revision
                      const content =
                        r.revision > 1 ? (
                          <div className="flex flex-col gap-3">
                            {prod.isProd && <div>{W.prodStartBody}</div>}
                            <RevisionPick
                              session={session}
                              row={r}
                              onChange={(rev) => {
                                pickedRevision = rev
                              }}
                            />
                          </div>
                        ) : prod.isProd ? (
                          W.prodStartBody
                        ) : undefined
                      void confirm({
                        title:
                          r.revision > 1
                            ? W.startChooseTitle(r.name)
                            : W.startTitle(r.name, r.revision),
                        content,
                        okText: W.startConfirm,
                        ...prod.confirmProps,
                        onOk: () =>
                          startRun.mutateAsync({
                            template: r.id,
                            revision: pickedRevision,
                            confirmEnvironment: prod.confirmEnvironment,
                          }),
                      })
                    },
                  }
                : false,
              canExec && session.deploy && r.deployRevision
                ? {
                    key: 'bound',
                    label: W.startBound,
                    onClick: () => {
                      setBound({})
                      startRun.reset()
                      setBoundOf({ row: r, revision: r.deployRevision! })
                    },
                  }
                : false,
              canWrite
                ? { key: 'rev', label: W.editTemplate, onClick: () => void openTemplate(r) }
                : false,
            ]}
          />
        )
      },
    },
  ])

  const nameError =
    tried && !tplName.trim()
      ? msg.common.fieldRequired(W.name)
      : serverErrors.find((f) => f.field === 'spec.name' || f.field === 'name')?.message

  const stepFieldError = (idx: number, sub: string) => {
    const msgs = serverErrors
      .filter((f) => {
        const m = /^(?:spec\.)?steps\[(\d+)\]\.(.+)$/.exec(f.field)
        return m && +m[1] === idx && m[2] === sub
      })
      .map((f) => f.message)
    return msgs.length ? msgs.join(msg.common.listSep) : undefined
  }

  const deployStepFieldErrors = (idx: number) => {
    const map: Record<string, string> = {}
    for (const f of serverErrors) {
      const m = /^(?:spec\.)?steps\[(\d+)\]\.release\.(.+)$/.exec(f.field)
      if (!m || +m[1] !== idx) continue
      const sub = m[2]
      map[sub] = map[sub] ? `${map[sub]}${msg.common.listSep}${f.message}` : f.message
    }
    return map
  }

  return (
    <>
      <FormDrawer
        open={boundOf !== null}
        dirty={Object.keys(bound).length > 0}
        size={720}
        title={boundOf ? W.startBoundTitle(boundOf.row.name, boundOf.revision) : ''}
        submitText={W.startConfirm}
        submitting={startRun.isPending}
        submitDisabled={!selected}
        error={
          startRun.error && !(isApiError(startRun.error) && startRun.error.fieldErrors.length)
            ? errorText(startRun.error)
            : undefined
        }
        onClose={() => {
          if (!startRun.isPending) setBoundOf(null)
        }}
        onSubmit={submitBound}
      >
        <div className="flex flex-col gap-4" ref={boundBox}>
          {boundOf && boundOf.row.deployRevision! > 1 && (
            <RevisionPick
              session={session}
              row={boundOf.row}
              deploy
              disabled={startRun.isPending}
              onChange={(revision) => {
                setBound({})
                startRun.reset()
                setBoundOf({ row: boundOf.row, revision })
              }}
            />
          )}
          <Hint>{W.startBoundHint}</Hint>
          {boundOf && !selected && <RevisionNotice query={revision} />}
          {selected && (
            <ScheduleBindings
              anyTemplate
              session={session}
              template={selected}
              busy={startRun.isPending}
              errors={isApiError(startRun.error) ? startRun.error.fieldErrors : undefined}
              value={bound}
              update={(next) => {
                setBound(next)
                startRun.reset()
              }}
            />
          )}
        </div>
      </FormDrawer>
      <DataTable<WorkflowTemplateSummary>
        id="release.workflows"
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: W.search },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          actions: canWrite ? (
            <Button onClick={() => void openTemplate()}>
              <Plus />
              {W.createTemplate}
            </Button>
          ) : undefined,
        }}
        columns={tplCols}
        {...localPage(list, query.data && !query.error ? filteredTemplates : undefined)}
        rowKey={(r) => `${r.id}:${r.revision}`}
        query={query}
        empty={
          list.filtered
            ? { title: W.noMatch }
            : { title: W.emptyTemplates, description: W.emptyTemplatesDesc }
        }
      />
      <Drawer
        open={runsOf !== null}
        size={960}
        bodyClassName="flex flex-col overflow-hidden p-0"
        title={runsOf ? W.detailTitle(runsOf.name, runsOf.revision) : ''}
        onClose={() => setRunsOf(null)}
      >
        {runsOf && (
          <>
            {historyRevision.data && !historyRevision.error ? (
              <WorkflowSteps steps={historyRevision.data.spec.steps} />
            ) : (
              <PaneSection>
                <RevisionNotice query={historyRevision} />
              </PaneSection>
            )}
            <WorkflowHistory key={runsOf.id} session={session} template={runsOf.id} />
          </>
        )}
      </Drawer>
      <FormDrawer
        open={opening || drawer !== null}
        submitDisabled={opening}
        dirty={!!drawer && ((!drawer.id && !!tplName) || steps !== drawer.initialSteps)}
        title={opening || drawer?.id ? W.editTemplate : W.createTemplate}
        submitText={opening || drawer?.id ? msg.common.save : msg.common.create}
        size={720}
        submitting={busy}
        onClose={() => {
          if (opening) {
            request.current?.abort()
            request.current = null
            setOpening(false)
          } else if (!request.current) setDrawer(null)
        }}
        onSubmit={() => void submitTemplate()}
      >
        {opening ? (
          <Hint>{msg.common.loading}</Hint>
        ) : (
          <div className="flex flex-col gap-6" ref={panel} onChange={() => clearValidation()}>
            {issue && issue.index === undefined && <Notice type="error">{issue.text}</Notice>}
            {hasCycle && <Notice type="error">{W.cycleError}</Notice>}
            <Field data-field="spec.name" label={W.name} required error={nameError}>
              <Input
                aria-label={W.name}
                disabled={!!drawer?.id}
                value={tplName}
                aria-invalid={!!nameError}
                onChange={(e) => {
                  clearValidation()
                  setTplName(e.target.value)
                }}
              />
            </Field>
            {steps.map((st, idx) => (
              <FormGroup
                key={idx < stepUids.length ? stepUids[idx] : idx}
                title={W.stepTitle(idx + 1, st.key)}
                extra={
                  steps.length > 1 && (
                    <IconButton
                      danger
                      label={W.removeStep(idx + 1, st.key)}
                      icon={<Trash2 />}
                      onClick={() => {
                        clearValidation()
                        setSteps((prev) => prev.filter((_, i) => i !== idx))
                        setStepUids((prev) => prev.filter((_, i) => i !== idx))
                      }}
                    />
                  )
                }
              >
                <div className="flex flex-col gap-5">
                  <div className="grid grid-cols-12 gap-x-6 gap-y-5">
                    <div className="col-span-12 min-w-0 lg:col-span-6">
                      <Field
                        data-step={String(idx)}
                        data-field="key"
                        label={W.stepKey}
                        required
                        error={stepFieldError(idx, 'key')}
                      >
                        <Input
                          aria-label={W.stepKey}
                          value={st.key}
                          aria-invalid={!!stepFieldError(idx, 'key')}
                          onChange={(e) => {
                            clearValidation()
                            setSteps((prev) =>
                              prev.map((x, i) =>
                                i === idx ? { ...x, key: e.target.value.trim() } : x,
                              ),
                            )
                          }}
                        />
                      </Field>
                    </div>
                    <div className="col-span-12 min-w-0 lg:col-span-6">
                      <Field
                        data-step={String(idx)}
                        data-field="kind"
                        label={W.stepKind}
                        required
                        error={stepFieldError(idx, 'kind')}
                      >
                        <Select
                          aria-label={W.stepKind}
                          value={st.kind}
                          aria-invalid={!!stepFieldError(idx, 'kind')}
                          onChange={(kind) => {
                            clearValidation()
                            setSteps((prev) =>
                              prev.map((x, i) =>
                                i === idx
                                  ? {
                                      ...x,
                                      kind,
                                      release: kind === 'deploy' ? blank() : undefined,
                                      deliveryProjectId: undefined,
                                    }
                                  : x,
                              ),
                            )
                          }}
                          options={(['checkpoint', 'delivery_plan', 'deploy'] as const).map(
                            (k) => ({
                              value: k,
                              label: W.stepKinds[k],
                              disabled:
                                (k === 'delivery_plan' && !session.read) ||
                                (k === 'deploy' && !session.deploy),
                              title:
                                k === 'delivery_plan' && !session.read
                                  ? M.denied
                                  : k === 'deploy' && !session.deploy
                                    ? D.denied
                                    : undefined,
                            }),
                          )}
                        />
                      </Field>
                    </div>
                  </div>
                  {drawer && st.kind === 'deploy' && (
                    <div className="flex flex-col gap-4" data-deploy={idx}>
                      {issue?.index === idx && <Notice type="error">{issue.text}</Notice>}
                      <DeployFields
                        session={session}
                        busy={busy}
                        value={st.release ?? blank()}
                        groupError={stepFieldError(idx, 'release')}
                        fieldErrors={deployStepFieldErrors(idx)}
                        change={(release) => {
                          clearValidation()
                          setSteps((prev) =>
                            prev.map((x, i) => (i === idx ? { ...x, release } : x)),
                          )
                        }}
                      />
                    </div>
                  )}
                  {drawer && st.kind === 'delivery_plan' && (
                    <ProjectSelect
                      session={session}
                      id={st.deliveryProjectId}
                      index={idx}
                      error={
                        stepFieldError(idx, 'deliveryProjectId') ??
                        (issue?.index === idx ? issue.text : undefined)
                      }
                      change={(id) => {
                        clearValidation()
                        setSteps((prev) =>
                          prev.map((x, i) => (i === idx ? { ...x, deliveryProjectId: id } : x)),
                        )
                      }}
                    />
                  )}
                  <Field
                    data-step={String(idx)}
                    data-field="after"
                    label={W.stepAfter}
                    error={stepFieldError(idx, 'after')}
                  >
                    <Select
                      multiple
                      aria-label={W.stepAfter}
                      aria-invalid={!!stepFieldError(idx, 'after')}
                      value={st.after ?? []}
                      onChange={(keys) => {
                        const after = keys.map(String)
                        clearValidation()
                        setSteps((prev) => prev.map((x, i) => (i === idx ? { ...x, after } : x)))
                      }}
                      options={steps
                        .filter((_, i) => i !== idx)
                        .map((x) => ({ value: x.key, label: x.key }))}
                    />
                  </Field>
                </div>
              </FormGroup>
            ))}
            <Button
              variant="dashed"
              className="w-full"
              onClick={() => {
                clearValidation()
                setSteps((prev) => [
                  ...prev,
                  { key: `step-${prev.length + 1}`, kind: 'checkpoint', after: [] },
                ])
                setStepUids((prev) => [...prev, nextStepUid.current++])
              }}
            >
              <Plus />
              {W.addStep}
            </Button>
          </div>
        )}
      </FormDrawer>
    </>
  )
}
