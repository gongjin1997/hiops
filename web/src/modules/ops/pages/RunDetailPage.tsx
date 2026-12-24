// 执行记录详情（docs/design/页面设计.md 7.10，P7）：左栏对象摘要和目标列表，右栏执行进度、所选目标的信息和输出；
// 支持终止、重试，以及待核对目标的重新核对、人工确认成功和放弃。文件收集的右栏是逐机回执和下载。
import { useState } from 'react'
import { useLocation, useParams, useSearchParams } from '@/lib/router'

import { msg } from '@/i18n'
import { usePageCrumbs } from '@/lib/page/meta'
import { usePermissions } from '@/lib/auth'
import { useRequiredEnvId } from '@/lib/env'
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
} from '@/kit'

const D = msg.ops.runs.detailPage

type KernelAction = 'cancel' | 'retry' | 'reconcile' | 'confirm-succeeded' | 'abandon'

export function RunDetailPage() {
  const env = useRequiredEnvId()
  const { id } = useParams<{ id: string }>()
  const [params] = useSearchParams()
  const sources = params.getAll('source')
  if (!id || !validRunId(id) || sources.length > 1) return <NotFound />
  if (!sources.length) return <KernelDetail key={id} env={env} id={id} />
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
  const location = useLocation()

  const query = useExecutionRun(env, id)
  const run = query.data
  usePageCrumbs([run && { label: run.name }])

  const [modal, setModal] = useState<{
    action: KernelAction
    label: string
    targetId?: string
    stepId?: string
  } | null>(null)
  const [picked, setPicked] = useState<string>()

  const act = useAction(
    ({
      action,
      targetId,
      stepId,
      text,
    }: {
      action: KernelAction
      targetId?: string
      stepId?: string
      text?: string
    }) => executeKernelAction(env, id, action, { targetId, stepId, rationale: text }),
    {
      invalidate: [opsKeys.execution(env, id)],
      success: D.actionDone,
      onSuccess: () => setModal(null),
    },
  )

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

  const collecting = location.state?.collection === id || isCollection(run)
  const rows = collecting ? collectionRows(env, id, run) : []
  const canControl = collecting
    ? rows.length > 0 && perms.has('deploy.stack:execute')
    : perms.has('deploy.stack:execute') || perms.has('ops.command:execute')
  const running = run.status === 'running' || run.status === 'pending'
  const missing =
    collecting &&
    ['succeeded', 'succeeded_with_warnings'].includes(run.status) &&
    (!rows.length || rows.some((row) => !row.file))
  const needsHuman = run.status === 'unconfirmed' || run.status === 'manual_intervention'
  const steps = run.steps ?? []
  const targets = steps.flatMap((step) => (step.targets ?? []).map((target) => ({ target, step })))
  // 没点过时打开最需要看的目标：先失败、待核对，再执行中，最后第一个
  const active = targets.find((t) => t.target.id === picked) ?? firstToLook(targets)
  const settle = (r: KernelRunTarget, step: KernelRunStep) =>
    canControl && waitsForHuman(r)
      ? [
          {
            key: 'rec',
            label: D.actions.reconcile,
            onClick: () =>
              void act.mutateAsync({ action: 'reconcile', targetId: r.id, stepId: step.id }),
          },
          {
            key: 'ok',
            label: D.actions.confirmSucceeded,
            onClick: () =>
              setModal({
                action: 'confirm-succeeded',
                label: D.actions.confirmSucceeded,
                targetId: r.id,
                stepId: step.id,
              }),
          },
          {
            key: 'ab',
            label: D.actions.abandon,
            danger: true,
            onClick: () =>
              setModal({
                action: 'abandon',
                label: D.actions.abandon,
                targetId: r.id,
                stepId: step.id,
              }),
          },
        ]
      : []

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
        !collecting && (run.status === 'failed' || run.status === 'cancelled' || needsHuman) && (
          <Button
            key="retry"
            loading={act.isPending}
            onClick={() => void act.mutateAsync({ action: 'retry' })}
          >
            {D.actions.retry}
          </Button>
        ),
      ].filter(Boolean)
    : []
  const notices = (
    <>
      {!collecting && needsHuman && <Notice type="warning">{D.unconfirmedHint}</Notice>}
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
                  if (
                    !canControl ||
                    (r.status !== 'unconfirmed' && r.status !== 'manual_intervention')
                  )
                    return msg.common.empty
                  const ids = { targetId: r.id, stepId: r.stepId }
                  return (
                    <RowActions
                      actions={[
                        {
                          key: 'rec',
                          label: D.actions.reconcile,
                          onClick: () => act.mutate({ action: 'reconcile', ...ids }),
                        },
                        {
                          key: 'ab',
                          label: D.actions.abandon,
                          danger: true,
                          onClick: () =>
                            setModal({ action: 'abandon', label: D.actions.abandon, ...ids }),
                        },
                      ]}
                    />
                  )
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
                {active && settle(active.target, active.step).length > 0 && (
                  <Notice
                    type="warning"
                    action={
                      <div className="flex flex-wrap gap-2">
                        {settle(active.target, active.step).map((a) => (
                          <Button
                            variant={a.danger ? 'destructive-outline' : 'outline'}
                            size="sm"
                            key={a.key}
                            loading={a.key === 'rec' && act.isPending}
                            onClick={a.onClick}
                          >
                            {a.label}
                          </Button>
                        ))}
                      </div>
                    }
                  >
                    {D.targetUnconfirmed}
                  </Notice>
                )}
              </PaneSection>
              <TargetOutput key={active?.target.id ?? ''} runId={run.id} target={active?.target} />
            </LogPane>
          )}
        </Panel>
      </SplitPanel>
      <ReasonModal
        open={modal !== null}
        title={modal ? D.rationaleTitle(modal.label) : ''}
        label={D.rationaleLabel}
        submitText={modal?.label ?? msg.common.ok}
        danger={modal?.action === 'cancel' || modal?.action === 'abandon'}
        optional
        submitting={act.isPending}
        onClose={() => setModal(null)}
        onSubmit={(text) =>
          modal &&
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

const waitsForHuman = (r: KernelRunTarget) =>
  r.status === 'unconfirmed' || r.status === 'manual_intervention'

function firstToLook(targets: Located[]): Located | undefined {
  const rank = (t: Located) =>
    (({ error: 0, warning: 1, processing: 2 }) as Partial<Record<Tone, number>>)[
      statusTone('execution', t.target.status)
    ] ?? 3
  return [...targets].sort((a, b) => rank(a) - rank(b))[0]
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
      width: 128,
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
      width: 96,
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
