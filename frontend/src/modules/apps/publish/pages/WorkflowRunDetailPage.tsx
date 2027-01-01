// 编排运行详情（页面设计「编排流程」，执行详情模式）：展示各步骤状态、关联发布链接与事件日志，支持逐步决定人工检查点、重试失败步骤、续跑与终止。
import { useState } from 'react'
import { Link, useParams, useSearchParams } from '@/lib/router'

import { msg } from '@/i18n'
import { middleEllipsis } from '@/lib/format'
import { usePhone } from '@/lib/compat/useMedia'
import T from '../../foundation/messages.json'
import { WorkflowDuration } from '../WorkflowDuration'
import { usePageCrumbs } from '@/lib/page/meta'
import { LogViewer } from '@/domain/Log/LogViewer'
import { envHref, productionConfirmMeta, useRequiredEnvId } from '@/lib/env'
import { deploymentRecordHref } from '@/lib/executions/links'
import { validSegment } from '@/lib/request/identifiers'
import { enc } from '@/lib/request/client'
import type { FlowStepRow } from '../api'
import { useRunAccess, type RunAccess } from '../checkpoint/access'
import { denied, useRun } from '../checkpoint/useRun'
import { lastEvent, validRun, waiting } from '../checkpoint/rules'
import { DecisionDialog } from '../checkpoint/DecisionDialog'
import { WaitingSteps } from '../checkpoint/WaitingSteps'
import L from '../checkpoint/messages.json'
import { flowEventsToLogLines } from '../util'
import { hueOf } from '@/lib/kind'
import { labelOf } from '@/lib/status'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  Digits,
  EmptyState,
  ErrorState,
  ForbiddenState,
  LOADED,
  LogPane,
  Mono,
  Notice,
  ObjectSummary,
  PageLoading,
  Panel,
  PaneSection,
  Person,
  ReasonModal,
  SplitPanel,
  Status,
  StatusBadge,
  Tag,
  Time,
  TIME_WIDTH,
  Tooltip,
  useConfirm,
} from '@/kit'

const W = msg.release.workflows
const D = W.detailPage

export function WorkflowRunDetailPage() {
  const env = useRequiredEnvId()
  const { id = '' } = useParams<{ id: string }>()
  const { access, loading } = useRunAccess(env, id)
  if (loading) return <PageLoading split />
  if (!access) return <ForbiddenState description={L.denied} />
  return <RunDetail key={access.key} access={access} />
}

function RunDetail({ access }: { access: RunAccess }) {
  const { env, id, execute: canExec } = access
  const phone = usePhone()
  const prod = productionConfirmMeta(access.current, env)
  const confirm = useConfirm()
  const [params] = useSearchParams()
  const keys = params.getAll('step')
  const act = useRun(access)
  const { query, choice, result, busy, locked } = act
  const named = query.data?.run
  usePageCrumbs([named && { label: named.spec?.name || named.id }])
  const [modal, setModal] = useState<{
    action: 'cancel' | 'retry'
    label: string
  } | null>(null)

  if (query.isLoading) {
    return <PageLoading split />
  }
  if (act.invalid || denied(query.error)) return <ForbiddenState description={L.denied} />
  const data = query.data
  if (query.error || !validRun(data, id)) {
    return (
      <ErrorState
        error={null}
        title={result?.uncertain ? L.unknown : L.invalid}
        onRetry={() => void act.refresh()}
      />
    )
  }

  const { run, steps } = data
  const logLines = flowEventsToLogLines(data.events)
  const running = run.state === 'running' || run.state === 'cancelling'
  const hasRetryable = steps.some((st) => st.state === 'failed' || st.state === 'skipped')

  const requested = canExec && keys.length === 1 && waiting(data, keys[0]) ? keys[0] : undefined
  const kind = (row: FlowStepRow) => labelOf(W.stepKinds, row.kind, 'release.stepKind')
  const releaseLink = (id: string) => {
    const shown = middleEllipsis(id, 8, 4)
    const link =
      access.deploy && validSegment(id) ? (
        <Link to={deploymentRecordHref(env, 'release', id)}>
          <Mono>{shown}</Mono>
        </Link>
      ) : (
        <Mono>{shown}</Mono>
      )
    return shown !== id ? <Tooltip content={id}>{link}</Tooltip> : link
  }
  const reference = (step: FlowStepRow) => {
    if (step.kind === 'foundation' && access.deploy && validSegment(step.stackId))
      return <Link to={deploymentRecordHref(env, 'stack', step.stackId)}>{T.record}</Link>
    if (step.kind === 'deploy' && step.releaseId) return releaseLink(step.releaseId)
    if (step.kind === 'wait_acceptance' && access.project && validSegment(step.deliveryProjectId))
      return (
        <Link to={envHref(env, `delivery/projects/${enc(step.deliveryProjectId)}`)}>
          {W.openProject}
        </Link>
      )
  }
  const specs = new Map(run.spec?.steps?.map((s) => [s.key, s.foundation]))
  const links = new Map(steps.map((row) => [row.key, reference(row)]))
  const hasLink = steps.some((row) => links.get(row.key))
  const software = steps.some((step) => step.target)
  const linkWidth =
    software && !steps.some((step) => step.releaseId || step.deliveryProjectId) ? 96 : 128
  const baseWidth = 544 + (hasLink ? linkWidth : 0)
  const stepCols: Column<FlowStepRow>[] = [
    {
      key: 'k',
      title: D.stepCols.key,
      width: 112,
      render: (_, r) => {
        const key = <Mono>{r.key}</Mono>
        // 卡片标题带上类型和发布链接，给状态、开始、耗时和说明留出四行。
        return phone ? (
          <span className="flex flex-wrap items-center gap-2">
            <span className="min-w-0 break-all">{key}</span>
            <Tag hue={hueOf('flowStep', r.kind)}>{kind(r)}</Tag>
            {links.get(r.key)}
          </span>
        ) : (
          <span title={r.key + msg.common.titleSep + kind(r)}>{key}</span>
        )
      },
    },
    {
      key: 'kind',
      title: D.stepCols.kind,
      width: 112,
      showFrom: baseWidth,
      render: (_, r) => <Tag hue={hueOf('flowStep', r.kind)}>{kind(r)}</Tag>,
    },
    {
      key: 'st',
      title: D.stepCols.state,
      width: 92,
      render: (_, r) => <Status domain="workflowStep" value={r.state} />,
    },
    {
      key: 'started',
      title: D.stepCols.started,
      showFrom: phone ? undefined : baseWidth + TIME_WIDTH,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.startedAt} />,
    },
    {
      key: 'duration',
      optional: true,
      title: W.runCols.duration,
      width: software ? 92 : 116,
      align: 'right',
      render: (_, r) => (
        <WorkflowDuration
          start={r.startedAt}
          end={r.endedAt}
          active={
            running && (r.state === 'running' || r.state === 'waiting' || r.state === 'unconfirmed')
          }
        />
      ),
    },
    {
      key: 'ref',
      title: D.stepCols.ref,
      width: linkWidth,
      render: (_, r) => links.get(r.key) ?? msg.common.empty,
    },
    {
      key: 'reason',
      optional: true,
      title: D.stepCols.reason,
      dataIndex: 'reason',
      ellipsis: !software,
      render: (v, r) =>
        r.target ? (
          <span className="whitespace-normal break-words" title={r.reason}>
            {[
              T[r.target.action],
              specs.get(r.key)?.instance,
              r.target.host,
              (phone || r.state !== 'succeeded') && v,
            ]
              .filter(Boolean)
              .join(msg.common.titleSep)}
          </span>
        ) : v ? (
          String(v)
        ) : (
          msg.common.empty
        ),
    },
  ]

  return (
    <>
      <SplitPanel
        side={
          <ObjectSummary
            name={run.spec?.name || run.id}
            meta={<StatusBadge domain="workflowRun" value={run.state} />}
            facts={[
              { label: W.runCols.id, value: <CopyText value={run.id} /> },
              { label: D.facts.revision, value: <Digits>v{run.revision}</Digits> },
              { label: D.facts.owner, value: <Person name={run.owner} /> },
              { label: D.facts.createdAt, value: <Time value={run.createdAt} /> },
              {
                label: W.runCols.duration,
                value: (
                  <WorkflowDuration start={run.createdAt} end={run.endedAt} active={running} />
                ),
              },
            ]}
          />
        }
      >
        {/* 右栏（执行详情 P7）：卡片头是步骤状态和运行的操作，日志撑满下面的高度，标题放在日志工具条里。 */}
        <Panel
          variant="plain"
          padding="none"
          title={D.stepsTitle}
          extra={
            <div className="flex flex-wrap items-center gap-2">
              {canExec && (run.state === 'failed' || run.state === 'running') && hasRetryable && (
                <Button
                  disabled={locked}
                  onClick={() => setModal({ action: 'retry', label: D.retry })}
                >
                  {D.retry}
                </Button>
              )}
              {canExec && run.state === 'running' && (
                <Button
                  variant="destructive-outline"
                  disabled={locked}
                  onClick={() => setModal({ action: 'cancel', label: D.cancel })}
                >
                  {D.cancel}
                </Button>
              )}
            </div>
          }
        >
          <LogPane>
            <PaneSection>
              {result && (
                <Notice
                  type={result.type}
                  action={
                    result.uncertain && (
                      <Button
                        variant="outline"
                        size="sm"
                        loading={query.isFetching}
                        onClick={() => void act.refresh()}
                      >
                        {L.refresh}
                      </Button>
                    )
                  }
                >
                  {result.text}
                </Notice>
              )}
              {keys.length > 0 && !requested && !result && (
                <Notice type="warning">{L.changed}</Notice>
              )}
              {canExec && (
                <WaitingSteps
                  data={data}
                  requested={requested}
                  locked={locked}
                  onChoose={(action, key) =>
                    act.choose({ action, key, revision: run.revision, since: lastEvent(data, key) })
                  }
                />
              )}
              <DataTable<FlowStepRow>
                variant="inset"
                noFoot
                columns={stepCols.filter((c) => {
                  if (c.key === 'ref') return hasLink && !phone
                  if (c.key === 'kind') return !phone
                  return true
                })}
                flexMinWidth={112}
                data={steps}
                rowKey={(r) => r.key}
                query={LOADED}
                empty={{ title: msg.common.empty }}
              />
            </PaneSection>
            {logLines.length === 0 ? (
              <EmptyState title={D.noEvents} />
            ) : (
              <LogViewer
                lines={logLines}
                running={running}
                filename={`workflow-${run.id}.log`}
                ariaLabel={D.eventsTitle}
                title={<span className="font-medium">{D.eventsTitle}</span>}
              />
            )}
          </LogPane>
        </Panel>
      </SplitPanel>
      {choice && (
        <DecisionDialog
          choice={choice}
          data={data}
          error={act.error}
          busy={busy}
          refreshing={query.isFetching}
          onClose={act.close}
          submit={(reason) =>
            void act.submit({ action: choice.action, key: choice.key, reason }, choice)
          }
        />
      )}
      <ReasonModal
        open={modal !== null}
        title={modal ? D.actionTitle(modal.label, run.spec?.name || run.id) : ''}
        optional
        submitText={modal?.label ?? msg.common.ok}
        danger={modal?.action === 'cancel'}
        submitting={busy || (modal !== null && query.isFetching)}
        onClose={() => setModal(null)}
        onSubmit={(text) => {
          if (!modal || locked) return
          const perform = (confirmEnvironment?: string) => {
            setModal(null)
            return act.submit({ action: modal.action, reason: text, confirmEnvironment })
          }
          if (prod.isProd && modal.action !== 'cancel') {
            return confirm({
              title: D.prodActionTitle(modal.label, run.spec?.name || run.id),
              content: D.prodActionBody,
              okText: modal.label,
              ...prod.confirmProps,
              onOk: () => perform(prod.confirmEnvironment),
            })
          }
          return perform()
        }}
      />
    </>
  )
}
