// 部署堆栈详情（页面设计「部署堆栈」，执行详情模式）：左栏对象面板与步骤列表，右栏执行目标与日志、堆栈运维（状态检查与运维命令）、可见参数。
import type { Target } from '@/api/schema'
import { useQueryClient } from '@tanstack/react-query'
import { configChangeKeys } from '@/lib/query/config'
import { projectLink } from '@/domain/Project/projectEntry'
import { useEffect, useMemo, useState } from 'react'
import { Link, useParams } from '@/lib/router'

import { msg } from '@/i18n'
import { usePageCrumbs } from '@/lib/page/meta'
import { LogViewer } from '@/domain/Log/LogViewer'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { formatTarget, middleEllipsis } from '@/lib/format'
import { isRunning } from '@/lib/executions/state'
import { retryLabel, useStackActions } from './useStackActions'
import { labelOf, statusOf } from '@/lib/status'
import G from '../groupText.json'
import { StackOperations } from '../stackOps/StackOperations'
import { Bindings } from '../versions/Bindings'
import { redeployHref } from '../versions/requests'
import L from '../versions/messages.json'
import { useStack, useStackLogs } from '../api'
import { eventsToLogLines, hasTargetReadback, readTargetReadback } from '../util'
import { GroupDiagram } from '../sections/GroupDiagram'
import { executionGraph } from '../groupGraph'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  Digits,
  EmptyState,
  ErrorState,
  FailureNotice,
  Hint,
  LOADED,
  Loading,
  LongValue,
  Mono,
  Notice,
  ObjectSummary,
  PageLoading,
  Panel,
  PathText,
  Person,
  ReasonModal,
  rowExpansion,
  SectionTitle,
  SideList,
  SplitPanel,
  Status,
  StatusBadge,
  Time,
  toldFailures,
} from '@/kit'

const S = msg.apps.stacks
const D = S.detailPage
type Stack = NonNullable<ReturnType<typeof useStack>['data']>
type Step = NonNullable<NonNullable<Stack['run']>['steps']>[number]

/** 打开详情时先看哪一步 */
function stepInFocus(steps: Step[]) {
  for (const tone of ['error', 'warning', 'processing'] as const) {
    const found = steps.find((st) => statusOf('execution', st.status).tone === tone)
    if (found) return found
  }
  return steps[0]
}

/** 失败的目标：写清哪一步、哪台机器、什么原因 */
const failedTargets = (steps: Step[]) =>
  steps.flatMap((st) =>
    (st.targets ?? [])
      .filter((t) => statusOf('execution', t.status).tone === 'error')
      .map((t) => ({
        id: t.id,
        name: `${st.name} · ${formatTarget(t)}`,
        reason: t.errorReason || t.errorMessage,
      })),
  )

export function StackDetailPage() {
  const env = useRequiredEnvId()
  const { id } = useParams<{ id: string }>()
  const perms = usePermissions(env)

  const canExec = perms.has('deploy.stack:execute')

  const [choice, setTab] = useState('execution')
  const [selectedStepId, setSelectedStepId] = useState('')

  const stackQuery = useStack(env, id)
  const stack = stackQuery.data
  const client = useQueryClient()
  const changes =
    !stackQuery.error && stack?.id === id && stack?.run?.id === stack?.executionRunId
      ? stack?.configChanges
      : undefined
  const changed = changes?.changed
  useEffect(() => {
    if (changed)
      for (const queryKey of configChangeKeys(env)) void client.invalidateQueries({ queryKey })
  }, [client, env, id, stack?.executionRunId, changed])
  usePageCrumbs([stack && { label: stack.name }])
  const running = isRunning(stack?.status)
  const paramEntries = useMemo(
    () => Object.entries(stack?.parameters ?? {}).map(([key, value]) => ({ key, value })),
    [stack?.parameters],
  )
  const tabs = [
    { key: 'execution', label: D.tabs.execution },
    ...(!stack?.runGroupId ? [{ key: 'ops', label: D.tabs.ops }] : []),
    ...(paramEntries.length
      ? [{ key: 'params', label: D.tabs.params, count: paramEntries.length }]
      : []),
  ]
  const tab = tabs.find((item) => item.key === choice)?.key ?? 'execution'
  const logsQuery = useStackLogs(env, !stackQuery.error && tab === 'execution' ? stack : undefined)

  const act = useStackActions(env, canExec && !stackQuery.error && stack ? [stack] : undefined)
  const [request, setRequest] = useState<{
    action: 'confirm-succeeded' | 'abandon'
    stack: typeof stack
  } | null>(null)

  const steps = useMemo(() => stack?.run?.steps ?? [], [stack?.run?.steps])
  const runDiagram = useMemo(
    () => (stack?.runGroupId ? executionGraph(steps, stack.members) : []),
    [stack?.runGroupId, stack?.members, steps],
  )
  // 没选过步骤时先打开要处理的：失败的，其次待核对的，再次正在执行的
  const activeStep = steps.find((st) => st.id === selectedStepId) ?? stepInFocus(steps)
  const failures = useMemo(() => failedTargets(steps), [steps])
  const told = useMemo(() => toldFailures(failures), [failures])
  const logLines = useMemo(
    () => eventsToLogLines(logsQuery.data?.events ?? [], steps),
    [logsQuery.data, steps],
  )
  const settle = canExec && request?.stack === stack ? request?.action : undefined
  if (stackQuery.isLoading) {
    return <PageLoading split />
  }
  if (stackQuery.error || !stack) {
    return <ErrorState error={stackQuery.error} onRetry={() => void stackQuery.refetch()} />
  }

  const again =
    canExec &&
    perms.has('deploy.template:read') &&
    ['succeeded', 'succeeded_with_warnings', 'failed', 'cancelled'].includes(stack.status) &&
    redeployHref(env, stack)

  const formatTargetSummary = (target: Target): string => {
    const rb = readTargetReadback(target, activeStep?.executorType)
    if (target.errorMessage) {
      const prefix =
        rb.httpStatus !== undefined
          ? D.targetReadback.httpStatus(rb.httpStatus)
          : rb.exitCode !== undefined
            ? D.targetReadback.exitCode(rb.exitCode)
            : ''
      // 顶部写过原因的不再写一遍，完整的输出在展开行和日志里
      const reason = told.has(target.id) ? '' : target.errorReason || target.errorMessage
      return [prefix, reason].filter(Boolean).join(msg.common.titleSep)
    }
    return [
      rb.sha256 ? D.targetReadback.digestShort(middleEllipsis(rb.sha256, 12, 6)) : '',
      rb.filePath ?? '',
      rb.httpStatus !== undefined ? D.targetReadback.httpStatus(rb.httpStatus) : '',
      rb.exitCode !== undefined ? D.targetReadback.exitCode(rb.exitCode) : '',
    ]
      .filter(Boolean)
      .join(' · ')
  }

  // 说明只有一句时顶部或表格里已经写全，多行的才要展开看
  const hasDetail = (t: Target) =>
    hasTargetReadback(readTargetReadback(t, activeStep?.executorType)) ||
    !!t.errorMessage?.includes('\n')
  const showTargetReadback = (activeStep?.targets ?? []).some(hasDetail)

  const targetExpansion = showTargetReadback
    ? rowExpansion<Target>({
        show: D.targetReadback.showDetail,
        hide: D.targetReadback.hideDetail,
        name: formatTarget,
        can: hasDetail,
        render: (r) => {
          const rb = readTargetReadback(r, activeStep?.executorType)
          const items = [
            ...(rb.filePath
              ? [{ label: D.targetReadback.filePathLabel, value: <PathText value={rb.filePath} /> }]
              : []),
            ...(rb.sha256
              ? [
                  {
                    label: D.targetReadback.digestLabel,
                    value: <CopyText value={rb.sha256} />,
                  },
                ]
              : []),
            ...(rb.httpStatus !== undefined
              ? [
                  {
                    label: D.targetReadback.httpStatusLabel,
                    value: <Digits>{rb.httpStatus}</Digits>,
                  },
                ]
              : []),
            ...(rb.exitCode !== undefined
              ? [{ label: D.targetReadback.exitCodeLabel, value: <Digits>{rb.exitCode}</Digits> }]
              : []),
            ...(r.errorMessage
              ? [
                  {
                    label: D.targetCols.message,
                    value: <LongValue text={r.errorMessage} />,
                    span: 'all' as const,
                  },
                ]
              : []),
          ]
          return (
            <div role="group" aria-label={`${D.targetReadback.detailTitle} · ${formatTarget(r)}`}>
              <DescriptionList columns={2} items={items} />
            </div>
          )
        },
      })
    : undefined

  const targetCols: Column<Target>[] = [
    {
      key: 'tgt',
      title: D.targetCols.target,
      width: 148,
      ellipsis: true,
      render: (_, r) => <span title={r.targetKey}>{formatTarget(r)}</span>,
    },
    {
      key: 'kind',
      title: D.targetCols.kind,
      width: 84,
      render: (_, r) => labelOf(msg.common.targetKinds, r.targetKind, 'apps.targetKind'),
    },
    {
      key: 'st',
      title: D.targetCols.status,
      width: 124,
      render: (_, r) => <Status domain="execution" value={r.status} />,
    },
    {
      key: 'att',
      title: D.targetCols.attempts,
      width: 76,
      align: 'right',
      render: (_, r) => `${r.attemptCount}/${r.maxAttempts}`,
    },
    {
      key: 'msg',
      optional: true,
      title: D.targetCols.message,
      ellipsis: true,
      render: (_, r) => {
        const text = formatTargetSummary(r)
        return text ? <span title={text}>{text}</span> : msg.common.empty
      },
    },
  ]

  return (
    <SplitPanel
      side={
        <>
          <ObjectSummary
            name={stack.name}
            meta={<StatusBadge domain="execution" value={stack.status} />}
            facts={[
              ...(!stack.runGroupId
                ? [{ label: L.version, value: <Bindings env={env} stack={stack} /> }]
                : []),
              { label: D.facts.service, value: stack.serviceName || msg.common.empty },
              {
                label: D.facts.creator,
                value: <Person name={stack.createdBy} />,
              },
              { label: D.facts.createdAt, value: <Time value={stack.createdAt} /> },
              { label: D.facts.runId, value: <CopyText value={stack.executionRunId} /> },
            ]}
          />
          <SideList
            label={D.stepsTitle}
            selected={activeStep?.id}
            onSelect={setSelectedStepId}
            groups={[
              {
                label: D.stepsTitle,
                items: steps.map((st) => ({
                  key: st.id,
                  label: st.name,
                  hint: <Status domain="execution" value={st.status} />,
                })),
              },
            ]}
          />
        </>
      }
    >
      <Panel
        variant="plain"
        title={D.runTitle}
        extra={
          <div className="flex flex-wrap items-center gap-2">
            {again && (
              <Button variant="outline" asChild>
                <Link to={again}>
                  {stack.foundationState ? msg.apps.sections.software : S.deployAgain}
                </Link>
              </Button>
            )}
            {stack.status === 'succeeded' && projectLink(env, perms, { label: D.deliver })}
            {canExec && stack.canReconcile && (
              <Button
                variant="outline"
                loading={act.isPending}
                onClick={() => act.mutate({ id: stack.id, action: 'reconcile' })}
              >
                {S.reconcile}
              </Button>
            )}
            {canExec && stack.canConfirm && (
              <Button
                variant="outline"
                loading={act.isPending}
                onClick={() => setRequest({ stack, action: 'confirm-succeeded' })}
              >
                {S.confirmSucceeded}
              </Button>
            )}
            {canExec && stack.canAbandon && (
              <Button
                variant="destructive-outline"
                loading={act.isPending}
                onClick={() => setRequest({ stack, action: 'abandon' })}
              >
                {S.confirmFailed}
              </Button>
            )}
            {canExec && stack.canRetry && (
              <Button loading={act.isPending} onClick={() => act.retry(stack)}>
                {retryLabel(stack)}
              </Button>
            )}
            {canExec && running && (
              <Button
                variant="destructive-outline"
                loading={act.isPending}
                onClick={() => act.cancel(stack)}
              >
                {S.cancel}
              </Button>
            )}
          </div>
        }
        tabs={{
          active: tab,
          onChange: setTab,
          items: tabs,
        }}
      >
        {tab === 'execution' && (
          <div className="flex flex-col gap-4">
            {changes && (
              <Notice
                type="info"
                title={D.configSummary(changes.count, changes.changed)}
                action={
                  !perms.error && perms.has('config.item:read') ? (
                    <Link to={envHref(env, 'config/items')}>{D.viewConfig}</Link>
                  ) : undefined
                }
              >
                {!!changes.parameterNames?.length && D.configNames(changes.parameterNames)}
              </Notice>
            )}
            {stack.runGroupId && (
              <>
                <SectionTitle>{L.members}</SectionTitle>
                <Bindings env={env} stack={stack} />
              </>
            )}
            <FailureNotice
              message={stack.run?.errorMessage}
              items={failures}
              onSelect={(id) =>
                setSelectedStepId(
                  steps.find((st) => st.targets?.some((t) => t.id === id))?.id ?? '',
                )
              }
            />
            {!!runDiagram.length && (
              <GroupDiagram
                columns={runDiagram}
                live
                selected={activeStep?.id}
                onSelect={(_, stepId) => setSelectedStepId(stepId)}
              />
            )}
            {activeStep && (
              <>
                {/* 选中的是哪一步写在它自己的内容上面，标签页属于整个堆栈 */}
                <SectionTitle
                  extra={
                    activeStep.executorType && (
                      <Hint>{labelOf(G.types, activeStep.executorType, 'apps.stepType')}</Hint>
                    )
                  }
                >
                  {activeStep.name}
                </SectionTitle>
                <DataTable<Target>
                  variant="inset"
                  columns={targetCols}
                  expansion={targetExpansion}
                  data={activeStep.targets ?? []}
                  rowKey={(r) => r.id}
                  query={LOADED}
                  empty={{ title: msg.common.empty }}
                />
              </>
            )}
            <SectionTitle>{D.logsTitle}</SectionTitle>
            {logsQuery.error ? (
              <ErrorState
                compact
                error={logsQuery.error}
                onRetry={() => void logsQuery.refetch()}
              />
            ) : logsQuery.isLoading ? (
              <Loading />
            ) : logLines.length === 0 ? (
              <EmptyState compact title={D.noLogs} />
            ) : (
              <LogViewer
                lines={logLines}
                running={running}
                bordered
                filename={`stack-${stack.id}.log`}
                ariaLabel={D.logsTitle}
              />
            )}
          </div>
        )}
        {tab === 'ops' && !stack.runGroupId && <StackOperations env={env} stack={stack} />}
        {tab === 'params' && (
          <DataTable
            variant="inset"
            columns={[
              { key: 'k', title: D.paramCols.key, render: (_, r) => <Mono>{r.key}</Mono> },
              { key: 'v', title: D.paramCols.value, render: (_, r) => <Mono>{r.value}</Mono> },
            ]}
            empty={{ title: D.noParams }}
            data={paramEntries}
            rowKey={(r) => r.key}
            query={LOADED}
          />
        )}
      </Panel>
      <ReasonModal
        open={!!settle}
        optional
        danger={settle === 'abandon'}
        title={
          settle === 'abandon'
            ? S.confirmFailedTitle(stack.name)
            : S.confirmSucceededTitle(stack.name)
        }
        submitText={settle === 'abandon' ? S.confirmFailed : S.confirmSucceeded}
        submitting={act.isPending}
        onClose={() => setRequest(null)}
        onSubmit={(rationale) =>
          settle &&
          act
            .mutateAsync({ id: stack.id, action: settle, body: rationale ? { rationale } : {} })
            .then(() => setRequest(null))
        }
      >
        <p>{settle === 'abandon' ? S.confirmFailedBody : S.confirmSucceededBody}</p>
      </ReasonModal>
    </SplitPanel>
  )
}
