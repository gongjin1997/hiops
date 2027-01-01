import { useSectionPanel } from '@/lib/env/useSectionPanel'
// 编排流程（页面设计「编排流程」，P6-07）：编排模板列表（每行带最近一次运行），运行记录在抽屉里按模板列出；有向无环图依赖编辑器（带客户端环检测 ISS-03）、一键启动编排。
import { useLayoutEffect, useMemo, useRef, useState } from 'react'

import type { WorkflowTemplateSummary } from '@/api/schema'
import { readWorkflowRevision, useWorkflowRevision } from '../revisions'
import { Plus, Trash2 } from 'lucide-react'
import { msg } from '@/i18n'
import { WorkflowDuration } from '../WorkflowDuration'
import { useQueryClient } from '@tanstack/react-query'
import { useMe, useNavigation } from '@/lib/auth'
import { isApiError, type FieldError } from '@/lib/request/errors'
import { useEnvironments } from '@/lib/env'
import { context, current, type Session } from '../workflowSession'
import M from '../flowProjects/messages.json'
import D from '../deploySteps/messages.json'
import { Editor as SoftwareEditor } from '../software/Editor'
import { newDeclaration, rename, validDeclaration } from '../software/model'
import R from '../software/messages.json'
import { DeployFields } from '../deploySteps/Fields'
import { StartWorkflow } from '../StartWorkflow'
import { Definition } from '../definition/Definition'
import { WorkflowSteps, RevisionNotice } from '../WorkflowSteps'
import { blank, graphOK, issue as releaseIssue, recheck, sameSteps } from '../deploySteps/model'
import { useRequiredEnvId } from '@/lib/env'
import { useCursorPager, useDisplayedPage, useListState, localPage } from '@/lib/list'
import { workflowRunHref } from '@/lib/executions/links'
import { compact } from '@/lib/utils'
import {
  releaseKeys,
  saveWorkflowTemplate,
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
  Digits,
  Drawer,
  Field,
  FormDrawer,
  FormGroup,
  Hint,
  IconButton,
  Input,
  NameLink,
  Notice,
  PaneSection,
  Person,
  RowActions,
  Select,
  Status,
  Time,
  TIME_WIDTH,
  toast,
} from '@/kit'

const W = msg.release.workflows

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
  const runCols: Column<FlowRunRow>[] = [
    {
      key: 'at',
      title: W.runCols.createdAt,
      width: TIME_WIDTH,
      render: (_, r) => (
        <NameLink disabled={stale} to={workflowRunHref(env, r.id)}>
          <Time value={r.createdAt} />
        </NameLink>
      ),
    },
    {
      key: 'rev',
      title: W.runCols.revision,
      width: 64,
      render: (_, r) => <Digits>v{r.revision}</Digits>,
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
      render: (_, r) => <Person name={r.owner} />,
    },
    {
      key: 'dur',
      optional: true,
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
  const panelHeader = useSectionPanel(env, 'apps.workflows', 'workflows')
  const client = useQueryClient()
  const list = useListState()

  const { write: canWrite, execute: canExec } = session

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
        .querySelector<HTMLInputElement>(`[data-deploy="${issue.index}"] input:not(:disabled)`)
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
  // 单次改名过程中即便一度与别的步骤同名，也只改原有引用。
  const renaming = useRef<FlowNode[] | null>(null)
  const nextStepUid = useRef(1)
  const [stepUids, setStepUids] = useState<number[]>([])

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
  const [starting, setStarting] = useState<WorkflowTemplateSummary>()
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
      if (step.kind === 'foundation' && (!session.software || !validDeclaration(step.foundation))) {
        setServerErrors([
          {
            field: `spec.steps[${index}].foundation`,
            message: session.software ? R.wrong : R.needsSoftware,
          },
        ])
        return
      }
      if (step.kind !== 'deploy') continue
      const reason = session.deploy ? releaseIssue(step.release) : D.denied
      if (reason || !step.release) {
        setIssue({ index, text: reason || D.missing })
        return
      }
      deployments.push({ release: step.release })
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
      sort: 'name',
      title: W.tplCols.name,
      render: (_, r) => <NameLink onClick={() => setRunsOf(r)}>{r.name}</NameLink>,
    },
    {
      key: 'rev',
      title: W.tplCols.revision,
      width: 80,
      render: (_, r) => <Digits>v{r.revision}</Digits>,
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
      sort: '-lastRunAt',
      title: W.tplCols.lastRun,
      width: 256,
      render: (_, r) => {
        const run = lastRuns.get(r.id)
        return run ? (
          <span className="inline-flex items-center gap-2">
            <Status domain="workflowRun" value={run.state} />
            <NameLink to={workflowRunHref(env, run.id)}>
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
      sort: '-createdAt',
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
                    onClick: () => setStarting(r),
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
      {starting && canExec && (
        <StartWorkflow row={starting} session={session} close={() => setStarting(undefined)} />
      )}
      <DataTable<WorkflowTemplateSummary>
        id="deploy.workflows"
        panel={panelHeader}
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: W.search },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          create: canWrite
            ? { label: W.createTemplate, onClick: () => void openTemplate() }
            : undefined,
        }}
        columns={tplCols}
        {...localPage(
          list,
          query.data && !query.error ? filteredTemplates : undefined,
          {
            name: (r) => r.name,
            lastRunAt: (r) => lastRuns.get(r.id)?.createdAt,
            createdAt: (r) => r.createdAt,
          },
          'name',
        )}
        rowKey={(r) => `${r.id}:${r.revision}`}
        query={query}
        noMatch={list.filtered && { title: W.noMatch, onClear: list.reset }}
        empty={{ title: W.emptyTemplates, description: W.emptyTemplatesDesc }}
      />
      <Drawer
        open={runsOf !== null}
        size={960}
        flush
        title={runsOf ? W.detailTitle(runsOf.name, runsOf.revision) : ''}
        onClose={() => setRunsOf(null)}
      >
        {runsOf && (
          <>
            {historyRevision.data && !historyRevision.error ? (
              <WorkflowSteps
                steps={historyRevision.data.spec.steps}
                extra={<Definition spec={historyRevision.data.spec} />}
              />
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
            <div className="flex flex-wrap items-end gap-3">
              <div className="min-w-0 flex-1">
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
              </div>
              {drawer && (
                <Definition
                  spec={{ name: tplName, steps }}
                  fixed={!!drawer.id}
                  apply={(spec) => {
                    clearValidation()
                    setTried(false)
                    setTplName(spec.name)
                    setSteps(spec.steps)
                    setStepUids(spec.steps.map(() => nextStepUid.current++))
                  }}
                />
              )}
            </div>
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
                        if (
                          st.key &&
                          steps.some((s, i) => i !== idx && s.after?.includes(st.key))
                        ) {
                          setServerErrors([
                            { field: `spec.steps[${idx}].key`, message: R.consumed },
                          ])
                          return
                        }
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
                          onFocus={() => {
                            renaming.current = steps
                          }}
                          onBlur={() => {
                            renaming.current = null
                          }}
                          aria-invalid={!!stepFieldError(idx, 'key')}
                          onChange={(e) => {
                            clearValidation()
                            const key = e.target.value.trim()
                            setSteps(rename(renaming.current ?? steps, idx, key))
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
                                      foundation:
                                        kind === 'foundation' ? newDeclaration() : undefined,
                                    }
                                  : x,
                              ),
                            )
                          }}
                          options={(
                            ['foundation', 'deploy', 'wait_acceptance', 'checkpoint'] as const
                          ).map((k) => {
                            const title =
                              k === 'deploy' && !session.deploy
                                ? D.denied
                                : k === 'foundation' && !session.software
                                  ? R.needsSoftware
                                  : undefined
                            return { value: k, label: W.stepKinds[k], disabled: !!title, title }
                          })}
                        />
                      </Field>
                    </div>
                  </div>
                  {drawer && st.kind === 'foundation' && (
                    <div
                      className="flex flex-col gap-4"
                      data-step={String(idx)}
                      data-field="foundation"
                    >
                      {stepFieldError(idx, 'foundation') && (
                        <Notice type="error">{stepFieldError(idx, 'foundation')}</Notice>
                      )}
                      {session.software ? (
                        <SoftwareEditor
                          env={env}
                          value={st.foundation ?? newDeclaration()}
                          change={(foundation) => {
                            clearValidation()
                            setSteps((prev) =>
                              prev.map((x, i) => (i === idx ? { ...x, foundation } : x)),
                            )
                          }}
                        />
                      ) : (
                        <Notice type="warning">{R.needsSoftware}</Notice>
                      )}
                    </div>
                  )}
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
                  {st.kind === 'wait_acceptance' && <Hint>{W.acceptanceHint}</Hint>}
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
                setSteps((prev) => {
                  let n = prev.length + 1
                  while (prev.some((s) => s.key === `step-${n}`)) n++
                  return [...prev, { key: `step-${n}`, kind: 'checkpoint', after: [] }]
                })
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
