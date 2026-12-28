// 部署堆栈详情（页面设计「部署堆栈」，执行详情模式）：左栏对象面板与步骤列表，右栏执行目标与日志、堆栈运维（状态检查与运维命令）、执行参数。
import { useEffect, useMemo, useState } from 'react'
import { hueOf } from '@/lib/kind'
import { useParams } from '@/lib/router'

import { msg } from '@/i18n'
import { usePageCrumbs } from '@/lib/page/meta'
import { LogViewer } from '@/domain/Log/LogViewer'
import { usePermissions } from '@/lib/auth'
import { productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { formatActorName, middleEllipsis } from '@/lib/format'
import { canRetryRun, isRunning } from '@/lib/executions/state'
import { stackResolution } from '../stackResolution'
import { useAction } from '@/lib/query/action'
import { labelOf } from '@/lib/status'
import G from '../groupText.json'
import Ops from '../stackStatus/messages.json'
import { StackOperations } from '../stackStatus/StackOperations'
import { Bindings } from '../versions/Bindings'
import L from '../versions/messages.json'
import type { Target } from '@/api/schema'
import { appsKeys, executeStackAction, type StackAction, useStack, useStackLogs } from '../api'
import { eventsToLogLines, hasTargetReadback, readTargetReadback } from '../util'
import { GroupDiagram } from '../sections/GroupDiagram'
import { executionGraph } from '../groupGraph'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  EmptyState,
  ErrorState,
  LOADED,
  Loading,
  Mono,
  Notice,
  ObjectSummary,
  Panel,
  PaneSection,
  PathText,
  Person,
  ReasonModal,
  rowExpansion,
  SectionTitle,
  SideList,
  SplitPanel,
  Status,
  StatusBadge,
  StatusTag,
  Tag,
  Time,
  useConfirm,
} from '@/kit'

const S = msg.apps.stacks
const D = S.detailPage

export function StackDetailPage() {
  const env = useRequiredEnvId()
  const { env: envObj } = useCurrentEnvironment()
  const { id } = useParams<{ id: string }>()
  // 在同一应用中切换时只保留页签。每个堆栈单独持有步骤选择、确认框和进行中的操作。
  const app = envObj?.appId
  const [tab, setTab] = useState({ env, app, key: 'execution' })
  return (
    <StackDetail
      key={JSON.stringify([env, app, id])}
      env={env}
      id={id}
      selectedTab={tab.env === env && tab.app === app ? tab.key : 'execution'}
      setTab={(key) => setTab({ env, app, key })}
    />
  )
}

function StackDetail({
  env,
  id,
  selectedTab,
  setTab,
}: {
  env: string
  id?: string
  selectedTab: string
  setTab: (key: string) => void
}) {
  const { env: envObj } = useCurrentEnvironment()
  const prod = productionConfirmMeta(envObj, env)
  const perms = usePermissions(env)
  const confirm = useConfirm()

  const canExec = perms.has('deploy.stack:execute')

  const [selectedStepId, setSelectedStepId] = useState('')

  const stackQuery = useStack(env, id)
  const stack = stackQuery.data
  usePageCrumbs([stack && { label: stack.name }])
  const running = isRunning(stack?.status)
  const logId =
    !stackQuery.error &&
    stack?.id === id &&
    (stack?.executionRunId || stack?.run || stack?.runGroupId)
      ? id
      : undefined
  const logsQuery = useStackLogs(env, logId, stack?.executionRunId, stack?.status)

  const act = useAction(
    (
      payload:
        StackAction | { action: StackAction; confirmEnvironment?: string; rationale?: string },
    ) =>
      typeof payload === 'string'
        ? executeStackAction(env, id ?? '', payload)
        : executeStackAction(env, id ?? '', payload.action, {
            ...(payload.confirmEnvironment
              ? { confirmEnvironment: payload.confirmEnvironment }
              : {}),
            ...(payload.rationale ? { rationale: payload.rationale } : {}),
          }),
    {
      invalidate: [
        appsKeys.stack(env, id ?? ''),
        appsKeys.stackLogs(env, id ?? ''),
        appsKeys.stacks(env),
      ],
    },
  )
  const [decision, setDecision] = useState<{
    action: 'confirm-succeeded' | 'abandon'
    scope: string
  } | null>(null)

  const steps = useMemo(() => stack?.run?.steps ?? [], [stack?.run?.steps])
  const runDiagram = useMemo(
    () => (stack?.runGroupId ? executionGraph(steps, stack.members) : []),
    [stack?.runGroupId, stack?.members, steps],
  )
  const activeStep = steps.find((st) => st.id === selectedStepId) ?? steps[0]
  const logLines = useMemo(() => eventsToLogLines(logsQuery.data?.events ?? []), [logsQuery.data])
  // 有待核对或需人工处理的目标时，在堆栈页直接给出核对、确认成功、确认失败（P-08）。
  const resolution = useMemo(() => stackResolution(stack), [stack])
  const settle =
    decision &&
    !stackQuery.error &&
    canExec &&
    decision.scope === resolution.scope &&
    (decision.action === 'abandon' ? resolution.abandon : resolution.confirm)
      ? decision.action
      : null
  useEffect(() => {
    if (decision && !settle) setDecision(null)
  }, [decision, settle])
  const paramEntries = useMemo(
    () => Object.entries(stack?.parameters ?? {}).map(([key, value]) => ({ key, value })),
    [stack?.parameters],
  )

  if (stackQuery.isLoading) {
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
  if (stackQuery.error || !stack) {
    return <ErrorState error={stackQuery.error} onRetry={() => void stackQuery.refetch()} />
  }

  // 只接受普通详情已返回的原版记录。无执行记录时不读取日志，也不展示部署操作。
  const opsOnly =
    stack.id === id &&
    !stack.runGroupId &&
    stack.executionRunId === '' &&
    !stack.run &&
    stack.status === 'unknown' &&
    !!stack.templateId &&
    !!stack.templateVersion
  const tab = opsOnly
    ? 'ops'
    : stack.runGroupId && selectedTab === 'ops'
      ? 'execution'
      : selectedTab
  const formatTargetSummary = (target: Target): string => {
    const rb = readTargetReadback(target, activeStep?.executorType)
    if (target.errorMessage) {
      const prefix =
        rb.httpStatus !== undefined
          ? D.targetReadback.httpStatus(rb.httpStatus)
          : rb.exitCode !== undefined
            ? D.targetReadback.exitCode(rb.exitCode)
            : ''
      return prefix ? `${prefix} · ${target.errorMessage}` : target.errorMessage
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

  const showTargetReadback = (activeStep?.targets ?? []).some((t) =>
    hasTargetReadback(readTargetReadback(t, activeStep?.executorType)),
  )

  const targetExpansion = showTargetReadback
    ? rowExpansion<Target>({
        show: D.targetReadback.showDetail,
        hide: D.targetReadback.hideDetail,
        name: (r) => r.targetKey,
        can: (r) => hasTargetReadback(readTargetReadback(r, activeStep?.executorType)),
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
                    value: <CopyText value={rb.sha256} head={24} tail={8} />,
                  },
                ]
              : []),
            ...(rb.httpStatus !== undefined
              ? [{ label: D.targetReadback.httpStatusLabel, value: <Mono>{rb.httpStatus}</Mono> }]
              : []),
            ...(rb.exitCode !== undefined
              ? [{ label: D.targetReadback.exitCodeLabel, value: <Mono>{rb.exitCode}</Mono> }]
              : []),
            ...(r.errorMessage
              ? [{ label: D.targetCols.message, value: r.errorMessage, span: 'all' as const }]
              : []),
          ]
          return (
            <div role="group" aria-label={`${D.targetReadback.detailTitle} · ${r.targetKey}`}>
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
      render: (_, r) => (
        <span title={r.targetKey}>
          <Mono>{r.targetKey}</Mono>
        </span>
      ),
    },
    {
      key: 'kind',
      title: D.targetCols.kind,
      width: 84,
      render: (_, r) => (
        <Tag hue={hueOf('target', r.targetKind)}>
          {labelOf(D.targetKinds, r.targetKind, 'apps.targetKind')}
        </Tag>
      ),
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
            meta={
              opsOnly ? (
                <StatusTag tone="neutral">{Ops.unknown}</StatusTag>
              ) : (
                <StatusBadge domain="execution" value={stack.status} />
              )
            }
            facts={
              opsOnly
                ? [
                    {
                      label: L.version,
                      value: (
                        <Mono>
                          {stack.templateName || middleEllipsis(stack.templateId ?? '', 8, 4)} ·{' '}
                          {stack.templateVersion}
                        </Mono>
                      ),
                    },
                  ]
                : [
                    ...(!stack.runGroupId
                      ? [{ label: L.version, value: <Bindings env={env} stack={stack} /> }]
                      : []),
                    { label: D.facts.service, value: stack.serviceName || msg.common.empty },
                    {
                      label: D.facts.creator,
                      value: <Person name={formatActorName(stack.createdBy)} />,
                    },
                    { label: D.facts.createdAt, value: <Time value={stack.createdAt} /> },
                    { label: D.facts.runId, value: <CopyText value={stack.executionRunId} /> },
                  ]
            }
          />
          {opsOnly ? (
            <div className="flex h-full min-h-0 flex-col gap-3 p-4">
              <Notice>{Ops.noRun}</Notice>
            </div>
          ) : (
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
          )}
        </>
      }
    >
      <Panel
        variant="plain"
        title={activeStep?.name ?? stack.name}
        subtitle={
          activeStep?.executorType
            ? labelOf(G.types, activeStep.executorType, 'apps.stepType')
            : undefined
        }
        extra={
          <div className="flex flex-wrap items-center gap-2">
            {canExec && resolution.reconcile && (
              <>
                <Button
                  variant="outline"
                  loading={act.isPending}
                  onClick={() => act.mutate('reconcile')}
                >
                  {S.reconcile}
                </Button>
                {resolution.confirm && (
                  <Button
                    variant="outline"
                    loading={act.isPending}
                    onClick={() =>
                      setDecision({ action: 'confirm-succeeded', scope: resolution.scope })
                    }
                  >
                    {S.confirmSucceeded}
                  </Button>
                )}
                {resolution.abandon && (
                  <Button
                    variant="destructive-outline"
                    loading={act.isPending}
                    onClick={() => setDecision({ action: 'abandon', scope: resolution.scope })}
                  >
                    {S.confirmFailed}
                  </Button>
                )}
              </>
            )}
            {canExec && canRetryRun(stack.status, steps) && (
              <Button
                loading={act.isPending}
                onClick={() => {
                  if (prod.isProd) {
                    void confirm({
                      title: S.prodRetryTitle(stack.name),
                      content: S.prodRetryBody,
                      okText: S.retry,
                      ...prod.confirmProps,
                      onOk: () =>
                        act.mutateAsync({
                          action: 'retry',
                          confirmEnvironment: prod.confirmEnvironment,
                        }),
                    })
                    return
                  }
                  act.mutate('retry')
                }}
              >
                {stack.status === 'succeeded_with_warnings' ? S.retryWarned : S.retry}
              </Button>
            )}
            {canExec && running && (
              <Button
                variant="destructive-outline"
                loading={act.isPending}
                onClick={() =>
                  void confirm({
                    title: S.cancelTitle(stack.name),
                    content: S.cancelBody,
                    okText: S.cancel,
                    danger: true,
                    onOk: () => act.mutateAsync('cancel'),
                  })
                }
              >
                {S.cancel}
              </Button>
            )}
          </div>
        }
        tabs={{
          active: tab,
          onChange: setTab,
          items: opsOnly
            ? [{ key: 'ops', label: D.tabs.ops }]
            : [
                { key: 'execution', label: D.tabs.execution },
                ...(!stack.runGroupId ? [{ key: 'ops', label: D.tabs.ops }] : []),
                { key: 'params', label: D.tabs.params, count: paramEntries.length },
              ],
        }}
      >
        {tab === 'execution' && (
          <div className="flex flex-col gap-4">
            {stack.runGroupId && (
              <>
                <SectionTitle>{L.members}</SectionTitle>
                <Bindings env={env} stack={stack} />
              </>
            )}
            {stack.run?.errorMessage && <Notice type="error">{stack.run.errorMessage}</Notice>}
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
                <SectionTitle>{D.targetsTitle}</SectionTitle>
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
            {logLines.length === 0 ? (
              <EmptyState title={D.noLogs} />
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
        {tab === 'ops' && !stack.runGroupId && id && (
          <StackOperations env={env} id={id} stack={stack} />
        )}
        {tab === 'params' && (
          <DataTable
            variant="inset"
            columns={[
              { key: 'k', title: D.paramCols.key, render: (_, r) => <Mono>{r.key}</Mono> },
              { key: 'v', title: D.paramCols.value, render: (_, r) => <Mono>{r.value}</Mono> },
            ]}
            data={paramEntries}
            rowKey={(r) => r.key}
            query={LOADED}
            empty={{ title: D.noParams }}
          />
        )}
      </Panel>
      <ReasonModal
        open={settle !== null}
        optional
        danger={settle === 'abandon'}
        title={
          settle === 'abandon'
            ? S.confirmFailedTitle(stack.name)
            : S.confirmSucceededTitle(stack.name)
        }
        submitText={settle === 'abandon' ? S.confirmFailed : S.confirmSucceeded}
        submitting={act.isPending}
        onClose={() => setDecision(null)}
        onSubmit={(rationale) =>
          settle && act.mutateAsync({ action: settle, rationale }).then(() => setDecision(null))
        }
      >
        <p>{settle === 'abandon' ? S.confirmFailedBody : S.confirmSucceededBody}</p>
      </ReasonModal>
    </SplitPanel>
  )
}
