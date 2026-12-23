// 编排运行详情（docs/design/页面设计.md 7.14，P7）：展示各步骤状态、关联发布/变更链接与事件日志，支持逐步决定人工检查点、重试失败步骤、续跑与终止。
import { useEffect, useRef, useState } from 'react'
import { Link, useParams, useSearchParams } from '@/lib/router'

import { msg } from '@/i18n'
import { formatActorName, middleEllipsis } from '@/lib/format'
import { usePageCrumbs } from '@/lib/page/meta'
import { LogViewer } from '@/domain/Log/LogViewer'
import { envHref, productionConfirmMeta, useRequiredEnvId } from '@/lib/env'
import { enc } from '@/lib/request/client'
import type { FlowStepRow } from '../api'
import { useRunAccess, type RunAccess } from '../checkpoint/access'
import { denied, useRun } from '../checkpoint/useRun'
import { lastEvent, validRun, waiting } from '../checkpoint/rules'
import { DecisionDialog } from '../checkpoint/DecisionDialog'
import L from '../checkpoint/messages.json'
import { flowEventsToLogLines } from '../util'
import { labelOf } from '@/lib/status'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  EmptyState,
  ErrorState,
  ForbiddenState,
  LOADED,
  Loading,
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
  Tooltip,
  useConfirm,
} from '@/kit'

const W = msg.release.workflows
const D = W.detailPage

export function WorkflowRunDetailPage() {
  const env = useRequiredEnvId()
  const { id = '' } = useParams<{ id: string }>()
  const { access, loading } = useRunAccess(env, id)
  if (loading) return <PageLoading />
  if (!access) return <ForbiddenState description={L.denied} />
  return <RunDetail key={access.key} access={access} />
}

function LocatedStep({ step }: { step: string }) {
  const target = useRef<HTMLSpanElement>(null)
  useEffect(() => {
    target.current?.focus({ preventScroll: true })
    target.current?.scrollIntoView?.({ block: 'center' })
  }, [step])
  return (
    <span ref={target} tabIndex={-1}>
      <Tag>
        <Mono>{step}</Mono>
      </Tag>
    </span>
  )
}

function RunDetail({ access }: { access: RunAccess }) {
  const { env, id, execute: canExec } = access
  const prod = productionConfirmMeta(access.current, env)
  const confirm = useConfirm()
  const [params] = useSearchParams()
  const keys = params.getAll('step')
  const act = useRun(access)
  const { query, choice, result, busy, locked } = act
  const named = query.data?.run
  usePageCrumbs([named && { label: named.spec?.name || named.id }])
  const [modal, setModal] = useState<{
    action: 'cancel' | 'retry' | 'resume'
    label: string
  } | null>(null)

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
  const stepCols: Column<FlowStepRow>[] = [
    {
      key: 'k',
      title: D.stepCols.key,
      width: 112,
      render: (_, r) => (r.key === requested ? <LocatedStep step={r.key} /> : <Mono>{r.key}</Mono>),
    },
    {
      key: 'kind',
      title: D.stepCols.kind,
      width: 112,
      render: (_, r) => <Tag>{labelOf(W.stepKinds, r.kind, 'release.stepKind')}</Tag>,
    },
    {
      key: 'st',
      title: D.stepCols.state,
      width: 92,
      render: (_, r) => <Status domain="workflowStep" value={r.state} />,
    },
    {
      key: 'ref',
      title: D.stepCols.ref,
      width: 128,
      render: (_, r) => {
        if (r.releaseId) {
          const shown = middleEllipsis(r.releaseId, 8, 4)
          const link = (
            <Link to={envHref(env, `release/releases/${enc(r.releaseId)}`)}>
              <Mono>{shown}</Mono>
            </Link>
          )
          return shown !== r.releaseId ? <Tooltip content={r.releaseId}>{link}</Tooltip> : link
        }
        if (r.changeId) {
          const shown = middleEllipsis(r.changeId, 8, 4)
          const link = (
            <Link to={envHref(env, `release/changes/${enc(r.changeId)}`)}>
              <Mono>{shown}</Mono>
            </Link>
          )
          return shown !== r.changeId ? <Tooltip content={r.changeId}>{link}</Tooltip> : link
        }
        return msg.common.empty
      },
    },
    {
      key: 'reason',
      title: D.stepCols.reason,
      dataIndex: 'reason',
      ellipsis: true,
      render: (v) => (v ? String(v) : msg.common.empty),
    },
  ]

  if (canExec && steps.some((row) => waiting(data, row.key))) {
    stepCols.push({
      key: 'actions',
      width: 112,
      title: L.action,
      render: (_, row) =>
        waiting(data, row.key) ? (
          <div className="flex items-center gap-2">
            {(['approve', 'reject'] as const).map((action) => (
              <Button
                variant={action === 'reject' ? 'link-destructive' : 'link'}
                key={action}
                disabled={locked}
                onClick={() =>
                  act.choose({
                    action,
                    key: row.key,
                    revision: run.revision,
                    since: lastEvent(data, row.key),
                  })
                }
              >
                {L[action]}
              </Button>
            ))}
          </div>
        ) : (
          msg.common.empty
        ),
    })
  }

  return (
    <>
      <SplitPanel
        side={
          <ObjectSummary
            name={run.spec?.name || run.id}
            meta={<StatusBadge domain="workflowRun" value={run.state} />}
            facts={[
              { label: W.runCols.id, value: <CopyText value={run.id} /> },
              { label: D.facts.revision, value: <Mono>v{run.revision}</Mono> },
              { label: D.facts.owner, value: <Person name={formatActorName(run.owner)} /> },
              { label: D.facts.createdAt, value: <Time value={run.createdAt} /> },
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
                <>
                  <Button
                    variant="outline"
                    disabled={locked}
                    onClick={() => setModal({ action: 'retry', label: D.retry })}
                  >
                    {D.retry}
                  </Button>
                  <Button
                    disabled={locked}
                    onClick={() => setModal({ action: 'resume', label: D.resume })}
                  >
                    {D.resume}
                  </Button>
                </>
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
              <DataTable<FlowStepRow>
                variant="inset"
                noFoot
                columns={stepCols}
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
        title={modal?.label ?? ''}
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
