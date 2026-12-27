// 执行记录详情（页面设计「执行记录」，执行详情模式）：左栏对象摘要和目标列表，右栏执行进度、所选目标的信息和输出；
// 支持终止、重试，以及待核对目标的重新核对、人工确认成功和放弃。文件收集的右栏是逐机回执和下载。
import { useEffect, useState } from 'react'
import { useLocation, useParams, useSearchParams } from '@/lib/router'

import { msg } from '@/i18n'
import { usePageCrumbs } from '@/lib/page/meta'
import { usePermissions } from '@/lib/auth'
import { productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { formatActorName } from '@/lib/format'
import { useAction } from '@/lib/query/action'
import {
  executeKernelAction,
  opsKeys,
  useExecutionRun,
  type KernelRun,
  type KernelRunStep,
  type KernelRunTarget,
} from '../api'
import { hostAction } from '@/lib/executions/hostActions'
import { canRetryRun, isRunning, needsResolution } from '@/lib/executions/state'
import { isRecordType, validRunId } from '@/lib/executions/links'
import { CheckDetail, RecordDetail } from './RecordDetail'
import { collectionRows, isCollection } from '../collection'
import { CollectionResults } from '../CollectionResults'
import T from '../i18n/zh-CN/collect.json'
import { LogViewer, toLogLines } from '@/domain/Log/LogViewer'
import { labelOf, statusTone, type Tone } from '@/lib/status'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  ErrorState,
  LOADED,
  Loading,
  LogPane,
  Mono,
  NameLink,
  NotFound,
  Notice,
  ObjectSummary,
  Panel,
  PaneSection,
  Person,
  ReasonModal,
  RequirePerm,
  RowActions,
  SectionTitle,
  SegmentBar,
  type SegmentPart,
  SplitPanel,
  Status,
  StatusDot,
  Tag,
  Time,
  useConfirm,
} from '@/kit'

const D = msg.ops.runs.detailPage

type KernelAction = 'cancel' | 'retry' | 'reconcile' | 'confirm-succeeded' | 'abandon'

export function RunDetailPage() {
  const env = useRequiredEnvId()
  const { id } = useParams<{ id: string }>()
  const [params] = useSearchParams()
  const sources = params.getAll('source')
  if (!id || !validRunId(id) || sources.length > 1) return <NotFound />
  if (!sources.length) return <KernelDetail key={JSON.stringify([env, id])} env={env} id={id} />
  const source = sources[0]
  if (source === 'check') {
    return (
      <RequirePerm any={['observe.metric:read']}>
        <CheckDetail env={env} id={id} />
      </RequirePerm>
    )
  }
  if (!isRecordType(source)) return <NotFound />
  return <RecordDetail env={env} id={id} type={source} />
}

function KernelDetail({ env, id }: { env: string; id: string }) {
  const perms = usePermissions(env)
  const prod = productionConfirmMeta(useCurrentEnvironment().env, env)
  const confirm = useConfirm()
  const location = useLocation()

  const query = useExecutionRun(env, id)
  const run = query.data
  usePageCrumbs([run && { label: run.name }])

  const [modal, setModal] = useState<{
    action: 'cancel' | 'confirm-succeeded' | 'abandon'
    label: string
    targetId?: string
    stepId?: string
    attempt?: number
  } | null>(null)
  const [picked, setPicked] = useState<string>()

  const act = useAction(
    ({
      action,
      targetId,
      stepId,
      text,
      confirmEnvironment,
    }: {
      action: KernelAction
      targetId?: string
      stepId?: string
      text?: string
      confirmEnvironment?: string
    }) =>
      executeKernelAction(env, id, action, {
        targetId,
        stepId,
        rationale: text,
        confirmEnvironment,
      }),
    {
      invalidate: [opsKeys.execution(env, id), opsKeys.executions(env)],
      success: D.actionDone,
      onSuccess: () => setModal(null),
    },
  )

  const collecting = !!run && (location.state?.collection === id || isCollection(run))
  const rows = collecting && run ? collectionRows(env, id, run) : []
  // 控制命令与作业发起是两条路由。这里与执行内核的 actions 权限一致。
  const canControl = perms.has('deploy.stack:execute') && (!collecting || rows.length > 0)
  const running = isRunning(run?.status)
  const canResolve = run?.status === 'running' || needsResolution(run?.status)
  const steps = run?.steps ?? []
  // 回执可能在填写理由期间到达。依据只属于打开弹窗时的那一次尝试。
  const modalValid =
    !!modal &&
    canControl &&
    !query.error &&
    (modal.action === 'cancel'
      ? running
      : canResolve &&
        steps.some(
          (st) =>
            st.id === modal.stepId &&
            (modal.action !== 'confirm-succeeded' ||
              (!collecting && !hostAction(st.executorType))) &&
            st.targets?.some(
              (t) =>
                t.id === modal.targetId &&
                t.attemptCount === modal.attempt &&
                needsResolution(t.status),
            ),
        ))
  useEffect(() => {
    if (modal && !modalValid) setModal(null)
  }, [modal, modalValid])

  if (query.isLoading) {
    return (
      <SplitPanel
        side={
          <PaneSection>
            <Loading />
          </PaneSection>
        }
      >
        <PaneSection>
          <Loading rows={8} />
        </PaneSection>
      </SplitPanel>
    )
  }
  if (query.error || !run) {
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  }

  const missing =
    collecting &&
    ['succeeded', 'succeeded_with_warnings'].includes(run.status) &&
    (!rows.length || rows.some((row) => !row.file))
  const targets = collecting
    ? []
    : steps.flatMap((step) => (step.targets ?? []).map((target) => ({ target, step })))
  const unresolved = targets.find(({ target }) => needsResolution(target.status))
  const active = targets.find((t) => t.target.id === picked) ?? unresolved ?? firstToLook(targets)
  const settle = (r: KernelRunTarget, stepId: string | undefined, allowSuccess: boolean) => {
    const options: { key: string; label: string; onClick: () => void; danger?: boolean }[] = []
    if (!canControl || !needsResolution(r.status)) return options
    const ids = { targetId: r.id, stepId }
    options.push({
      key: 'rec',
      label: D.actions.reconcile,
      onClick: () => act.mutate({ action: 'reconcile', ...ids }),
    })
    if (!canResolve) return options
    if (allowSuccess) {
      options.push({
        key: 'ok',
        label: D.actions.confirmSucceeded,
        onClick: () =>
          setModal({
            action: 'confirm-succeeded',
            label: D.actions.confirmSucceeded,
            ...ids,
            attempt: r.attemptCount,
          }),
      })
    }
    options.push({
      key: 'ab',
      label: D.actions.abandon,
      danger: true,
      onClick: () =>
        setModal({
          action: 'abandon',
          label: D.actions.abandon,
          ...ids,
          attempt: r.attemptCount,
        }),
    })
    return options
  }
  const receiptRequired = !!active && hostAction(active.step.executorType)
  const decisions = active ? settle(active.target, active.step.id, !receiptRequired) : []

  const retryLabel =
    run.status === 'succeeded_with_warnings' ? D.actions.retryWarned : D.actions.retry
  const retry = () => {
    if (!prod.isProd) {
      act.mutate({ action: 'retry' })
      return
    }
    void confirm({
      title: D.prodRetryTitle(run.name),
      content: D.prodRetryBody,
      okText: retryLabel,
      ...prod.confirmProps,
      onOk: () => act.mutateAsync({ action: 'retry', confirmEnvironment: prod.confirmEnvironment }),
    })
  }

  const actions = canControl
    ? [
        running && (
          <Button
            variant="destructive-outline"
            key="cancel"
            loading={act.isPending}
            onClick={() => setModal({ action: 'cancel', label: D.actions.cancel })}
          >
            {D.actions.cancel}
          </Button>
        ),
        !collecting && canRetryRun(run.status, steps) && (
          <Button key="retry" loading={act.isPending} onClick={retry}>
            {retryLabel}
          </Button>
        ),
      ].filter(Boolean)
    : []
  const notices = (
    <>
      {unresolved && !decisions.length && <Notice type="warning">{D.unconfirmedHint}</Notice>}
      {run.errorMessage && <Notice type="error">{run.errorMessage}</Notice>}
    </>
  )

  return (
    <>
      <SplitPanel
        side={
          <>
            <ObjectSummary
              name={run.name}
              meta={
                missing ? (
                  <StatusDot tone="warning">{T.incomplete}</StatusDot>
                ) : (
                  <Status domain="execution" value={run.status} />
                )
              }
              facts={[
                { label: D.facts.kind, value: <Tag>{kindOf(run)}</Tag> },
                { label: D.facts.actor, value: <Person name={formatActorName(run.actor)} /> },
                { label: D.facts.createdAt, value: <Time value={run.createdAt} /> },
                { label: D.facts.finishedAt, value: <Time value={run.finishedAt} /> },
                { label: D.facts.runId, value: <CopyText value={run.id} /> },
              ]}
            />
            {!collecting && (
              <PaneSection>
                <TargetList steps={steps} active={active?.target.id} choose={setPicked} />
              </PaneSection>
            )}
          </>
        }
      >
        {/* 右栏（执行详情 P7）：卡片头是整次执行的操作；上面是进度和所选目标，下面的输出撑满余下高度 */}
        <Panel
          variant="plain"
          padding="none"
          title={D.progressTitle}
          extra={
            actions.length ? (
              <div className="flex flex-wrap items-center gap-2">{actions}</div>
            ) : undefined
          }
        >
          {collecting ? (
            <PaneSection>
              {notices}
              <CollectionResults
                key={JSON.stringify([env, id, run.actor])}
                env={env}
                run={run}
                rows={rows}
                controls={(r) => {
                  const actions = settle(r, r.stepId, false)
                  return actions.length ? <RowActions actions={actions} /> : msg.common.empty
                }}
              />
            </PaneSection>
          ) : (
            <LogPane>
              <PaneSection>
                {notices}
                {targets.length > 0 && (
                  <SegmentBar
                    total={targets.length}
                    parts={segments(targets.map((t) => t.target))}
                  />
                )}
                {active && (
                  <TargetFacts
                    target={active.target}
                    step={steps.length > 1 ? active.step : undefined}
                  />
                )}
                {decisions.length > 0 && (
                  <Notice
                    type="warning"
                    action={
                      <div className="flex flex-wrap gap-2">
                        {decisions.map((a) => (
                          <Button
                            variant={a.danger ? 'destructive-outline' : 'outline'}
                            size="sm"
                            key={a.key}
                            loading={a.key === 'rec' && act.isPending}
                            disabled={act.isPending}
                            onClick={a.onClick}
                          >
                            {a.label}
                          </Button>
                        ))}
                      </div>
                    }
                  >
                    {receiptRequired
                      ? D.nodeReceiptRequired
                      : canResolve
                        ? D.targetUnconfirmed
                        : D.unconfirmedHint}
                  </Notice>
                )}
              </PaneSection>
              <TargetOutput key={active?.target.id ?? ''} runId={run.id} target={active?.target} />
            </LogPane>
          )}
        </Panel>
      </SplitPanel>
      <ReasonModal
        open={modalValid}
        title={modal ? D.rationaleTitle(modal.label) : ''}
        label={D.rationaleLabel}
        submitText={modal?.label ?? msg.common.ok}
        danger={modal?.action === 'cancel' || modal?.action === 'abandon'}
        optional
        submitting={act.isPending}
        onClose={() => setModal(null)}
        onSubmit={(text) =>
          modal &&
          modalValid &&
          act.mutateAsync({
            action: modal.action,
            targetId: modal.targetId,
            stepId: modal.stepId,
            text,
          })
        }
      />
    </>
  )
}

type Located = { target: KernelRunTarget; step: KernelRunStep }

function firstToLook(targets: Located[]): Located | undefined {
  const rank = (t: Located) =>
    (({ error: 0, warning: 1, processing: 2 }) as Partial<Record<Tone, number>>)[
      statusTone('execution', t.target.status)
    ] ?? 3
  let best: Located | undefined
  let bestRank = Infinity
  for (const item of targets) {
    const priority = rank(item)
    if (priority < bestRank) {
      best = item
      bestRank = priority
      if (!priority) break
    }
  }
  return best
}

/** 类型：运维作业按步骤的执行器写成命令执行、文件分发、文件收集；其他按内核记下的来源。 */
function kindOf(run: KernelRun) {
  const job = run.kind === 'ops_job' ? run.steps?.[0]?.executorType : undefined
  if (job && Object.hasOwn(D.jobKinds, job)) return D.jobKinds[job]!
  return labelOf(D.kinds, run.kind, 'ops.kernelKind')
}

const SEGMENT_TONES = ['success', 'processing', 'warning', 'error', 'neutral'] as const
function segments(targets: KernelRunTarget[]): SegmentPart[] {
  return SEGMENT_TONES.map((tone) => ({
    tone,
    label: D.segments[tone],
    count: targets.filter((t) => statusTone('execution', t.status) === tone).length,
  })).filter((p) => p.count > 0)
}

function outputOf(target: KernelRunTarget | undefined) {
  const out = target?.output
  if (!out || typeof out !== 'object') return { text: '', exitCode: undefined }
  const { message, exitCode } = out as { message?: unknown; exitCode?: unknown }
  return {
    text: typeof message === 'string' ? message : '',
    exitCode: typeof exitCode === 'number' ? exitCode : undefined,
  }
}

/** 左栏的目标：每个步骤一组（只有一个步骤时不写步骤名），目标名是按钮，点了在右栏看它的信息和输出。 */
function TargetList({
  steps,
  active,
  choose,
}: {
  steps: KernelRunStep[]
  active?: string
  choose: (id: string) => void
}) {
  const cols: Column<KernelRunTarget>[] = [
    {
      key: 'name',
      title: D.targetCols.target,
      width: 112,
      ellipsis: true,
      render: (_, r) => (
        <NameLink pressed={active === r.id} onClick={() => choose(r.id)}>
          <Mono>{r.targetKey}</Mono>
        </NameLink>
      ),
    },
    {
      key: 'st',
      title: D.targetCols.status,
      width: 144,
      render: (_, r) => <Status domain="execution" value={r.status} />,
    },
  ]
  const total = steps.reduce((n, st) => n + (st.targets?.length ?? 0), 0)
  if (!total) return <span className="text-muted-foreground">{D.noTargets}</span>
  return (
    <div className="flex flex-col gap-4">
      {steps
        .filter((st) => st.targets?.length)
        .map((st) => (
          <div className="flex flex-col gap-2" key={st.id}>
            <SectionTitle
              extra={steps.length > 1 ? <Status domain="execution" value={st.status} /> : undefined}
            >
              {steps.length > 1 ? st.name : `${D.targetsTitle} · ${total}`}
            </SectionTitle>
            <div className="-mx-5 max-md:-mx-4">
              <DataTable<KernelRunTarget>
                variant="bare"
                noFoot
                density="compact"
                columns={cols}
                data={st.targets ?? []}
                query={LOADED}
                rowKey={(r) => r.id}
                empty={{ title: msg.common.empty }}
                onRow={(r) => ({
                  onClick: (e) => {
                    if (!(e.target as HTMLElement).closest('button, a')) choose(r.id)
                  },
                })}
              />
            </div>
          </div>
        ))}
    </div>
  )
}

/** 所选目标的状态、退出码、尝试和说明；目标名在左栏高亮、在输出的工具条里写着，这里不重复。 */
function TargetFacts({ target, step }: { target: KernelRunTarget; step?: KernelRunStep }) {
  const { exitCode } = outputOf(target)
  return (
    <DescriptionList
      columns={3}
      items={[
        {
          label: D.targetCols.kind,
          value: labelOf(D.targetKinds, target.targetKind, 'ops.targetKind'),
        },
        { label: D.targetCols.status, value: <Status domain="execution" value={target.status} /> },
        { label: D.targetCols.exitCode, value: exitCode ?? msg.common.empty },
        { label: D.targetCols.attempts, value: `${target.attemptCount}/${target.maxAttempts}` },
        ...(step ? [{ label: D.targetCols.step, value: step.name }] : []),
        { label: D.targetCols.message, value: target.errorMessage || msg.common.empty },
      ]}
    />
  )
}

/** 所选目标的输出（节点回报的标准输出和错误），到终态后最后一行写退出码。 */
function TargetOutput({ runId, target }: { runId: string; target?: KernelRunTarget }) {
  const { text, exitCode } = outputOf(target)
  const running = !!target && statusTone('execution', target.status) === 'processing'
  return (
    <LogViewer
      lines={text ? toLogLines(text) : []}
      running={running}
      endNote={!running && exitCode !== undefined ? D.exitCode(exitCode) : undefined}
      empty={running ? D.outputRunning : D.noOutput}
      filename={`run-${runId}-${target?.targetKey ?? 'target'}.log`}
      ariaLabel={D.outputTitle}
      title={
        <div className="flex items-center gap-2">
          <span className="font-medium">{D.outputTitle}</span>
          {target && <Mono>{target.targetKey}</Mono>}
        </div>
      }
    />
  )
}
