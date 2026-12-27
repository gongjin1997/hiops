// 交付工程步骤工作台（页面设计「工程详情」，分阶段流程模式）：左栏对象面板 + 后端驱动步骤树；右栏当前步骤操作与上一步/下一步导航。
import { useEffect, useMemo, useState } from 'react'
import { useNavigate, useParams, useSearchParams } from '@/lib/router'
import { useQuery, useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { usePageCrumbs } from '@/lib/page/meta'
import { StepTree } from '@/domain/StepTree/StepTree'
import { authApi, authKeys, usePermissions } from '@/lib/auth'
import {
  envApi,
  envHref,
  productionConfirmMeta,
  useCurrentEnvironment,
  useRequiredEnvId,
} from '@/lib/env'
import { formatDuration } from '@/lib/format'
import { errorText } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { openStream } from '@/lib/request/stream'
import { deliveryKeys, executeProjectAction, useProject } from '../api'
import { useProjectAction } from '../projectActions'
import { useProjectScope, outsideDependencies, selectionMatches } from '../projectScope'
import L from '../planMessages.json'
import { ProjectStepBody } from '../sections/ProjectStepBody'
import {
  awaitingManualRemoval,
  findStepNode,
  flattenStepTree,
  leafStepKeys,
  neighborSteps,
  planRows,
  projectAllows,
  projectPrechecks,
  projectReadOnly,
  retryConfirmMessage,
} from '../util'
import s from '../delivery.module.css'
import {
  Button,
  Checkbox,
  ConfirmProvider,
  ErrorState,
  Form,
  FormModal,
  Loading,
  Mono,
  Notice,
  NumberInput,
  ObjectSummary,
  PageLoading,
  Panel,
  PaneSection,
  Person,
  SplitPanel,
  Status,
  StatusDot,
  Tag,
  Time,
  useConfirm,
} from '@/kit'

const D = msg.delivery
const DT = D.detail

export function ProjectDetailPage() {
  const env = useRequiredEnvId()
  const { id = '', step } = useParams<{ id: string; step?: string }>()
  const [params] = useSearchParams()
  const ids = params.getAll('item')
  const item = step === 'deploy_run' && ids.length ? (ids.length === 1 ? ids[0] : '') : undefined
  // 路由切换时连同二次确认一起卸载，避免旧弹窗向另一个工程提交。
  return (
    <ConfirmProvider key={JSON.stringify([env, id, item])}>
      {item !== undefined ? (
        <RemovalEntry env={env} id={id} item={item} />
      ) : (
        <ProjectWorkspace env={env} id={id} step={step} />
      )}
    </ConfirmProvider>
  )
}

function RemovalEntry({ env, id, item }: { env: string; id: string; item: string }) {
  const nav = useQuery({
    queryKey: authKeys.navigation(env),
    queryFn: () => authApi.navigation(env),
    refetchOnMount: 'always',
  })
  if (nav.isFetching) return <PageLoading />
  if (nav.error) return <ErrorState error={nav.error} onRetry={() => void nav.refetch()} />
  if (nav.data?.environmentId !== env || !nav.data.permissions.includes('delivery.project:read')) {
    return <Notice type="warning">{D.run.itemGone}</Notice>
  }
  return <ProjectWorkspace env={env} id={id} step="deploy_run" item={item} />
}

function ProjectWorkspace({
  env,
  id,
  step,
  item,
}: {
  env: string
  id: string
  step?: string
  item?: string
}) {
  const { env: envObj } = useCurrentEnvironment()
  const prod = productionConfirmMeta(envObj, env)
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const confirm = useConfirm()

  const canWrite = perms.has('delivery.project:write')
  const canExec = perms.has('delivery.project:execute')
  const canRegisterScript = perms.has('ops.script:write')

  const scope = useProjectScope(env, id)
  const query = useProject(env, id, item)
  const project = query.data
  usePageCrumbs([project && { label: project.name }])
  const qc = useQueryClient()
  const [startOpen, setStartOpen] = useState(false)
  const [startTimeoutSec, setStartTimeoutSec] = useState<number>(3600)
  const [startBatchSize, setStartBatchSize] = useState<number | undefined>(undefined)
  const [startMaxConc, setStartMaxConc] = useState<number | undefined>(undefined)
  const [startFailTol, setStartFailTol] = useState<number | undefined>(undefined)
  const [retryOpen, setRetryOpen] = useState(false)
  const [retryUseLatest, setRetryUseLatest] = useState(false)

  const streaming =
    project?.status === 'running' ||
    project?.status === 'verifying' ||
    (project?.status === 'stopped' && (project.summary?.unconfirmedItems ?? 0) > 0)
  useEffect(() => {
    if (!id || !streaming) return
    let timer: ReturnType<typeof setTimeout> | null = null
    const scheduleRefresh = () => {
      if (timer) return
      timer = setTimeout(() => {
        timer = null
        void qc.invalidateQueries({ queryKey: deliveryKeys.project(env, id) })
      }, 150)
    }
    const close = openStream(envApi(env, `/delivery/projects/${enc(id)}/events`), {
      events: [
        'item.updated',
        'item.removed_confirmed',
        'execution.terminal',
        'execution.started',
        'execution.retried',
        'verify.started',
        'verify.completed',
        'project.stopped',
        'project.accepted',
        'project.abandoned',
      ],
      onEvent: scheduleRefresh,
    })
    return () => {
      if (timer) clearTimeout(timer)
      close()
    }
  }, [env, id, streaming, qc])

  const act = useProjectAction(
    env,
    id,
    (
      payload:
        | string
        | {
            action: string
            useLatestParams?: boolean
            confirmEnvironment?: string
            overallTimeoutSeconds?: number
            batchSize?: number
            maxConcurrency?: number
            failureTolerancePercent?: number
          },
    ) =>
      typeof payload === 'string'
        ? executeProjectAction(env, id, payload)
        : executeProjectAction(env, id, payload.action, {
            useLatestParams: payload.useLatestParams,
            confirmEnvironment: payload.confirmEnvironment,
            overallTimeoutSeconds: payload.overallTimeoutSeconds,
            batchSize: payload.batchSize,
            maxConcurrency: payload.maxConcurrency,
            failureTolerancePercent: payload.failureTolerancePercent,
          }),
    {
      invalidate: [deliveryKeys.projects(env), deliveryKeys.prechecks(env, id)],
      errorToast: false,
      onSuccess: () => {
        setStartOpen(false)
        setStartBatchSize(undefined)
        setStartMaxConc(undefined)
        setStartFailTol(undefined)
        setRetryOpen(false)
        setRetryUseLatest(false)
      },
    },
  )

  const treeNodes = useMemo(() => project?.stepTree ?? [], [project?.stepTree])
  const leaves = useMemo(() => leafStepKeys(treeNodes), [treeNodes])
  const [search] = useSearchParams()
  const requested = step === 'precheck' && search.has('precheckId')
  const version = requested ? search.get('versionId') : undefined
  const activeKey = useMemo(() => {
    if (step && findStepNode(treeNodes, step)) return step
    if (requested && findStepNode(treeNodes, 'prepare')) return 'prepare'
    if (project?.currentStep && findStepNode(treeNodes, project.currentStep))
      return project.currentStep
    return leaves[0] ?? 'scene_confirm'
  }, [step, requested, treeNodes, project?.currentStep, leaves])

  const activeNode = useMemo(() => findStepNode(treeNodes, activeKey), [treeNodes, activeKey])
  const neighbors = useMemo(() => neighborSteps(treeNodes, activeKey), [treeNodes, activeKey])
  const treeItems = useMemo(
    () => flattenStepTree(treeNodes, (k) => envHref(env, `delivery/projects/${enc(id)}/${enc(k)}`)),
    [treeNodes, env, id],
  )
  const checks = useMemo(() => (project ? projectPrechecks(project) : null), [project])
  // 服务目录已移除的提示行不是前置服务。多个目标只算同一服务一次。
  const rows = useMemo(
    () =>
      project
        ? planRows(project).filter(
            (row) =>
              !(
                row.action === 'skip' &&
                row.targetKind === 'external' &&
                row.targetKey === 'service:' + row.serviceName
              ),
          )
        : [],
    [project],
  )
  const dependencies = useMemo(() => outsideDependencies(rows), [rows])
  const outsideSelection =
    !!project?.selectedServices?.length &&
    !!project.planDigest &&
    ['deploy', 'upgrade', 'scaleOut'].includes(project.scenario) &&
    !selectionMatches(project.selectedServices, [...new Set(rows.map((r) => r.serviceName))])
  const canRun =
    !scope.blocked &&
    !outsideSelection &&
    !dependencies.length &&
    canExec &&
    !!project &&
    !checks?.missing.length &&
    !awaitingManualRemoval(project)
  const canStart = canRun && projectAllows(project, 'start')
  const canRetry = canRun && projectAllows(project, 'retry')
  useEffect(() => {
    if (!canStart) setStartOpen(false)
    if (!canRetry) setRetryOpen(false)
  }, [canStart, canRetry])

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
  if (query.error || !project || !checks) {
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  }

  const readOnly = projectReadOnly(project)
  const { missing } = checks
  const retryBody = retryConfirmMessage(project)
  const formError =
    !prod.isProd &&
    act.isError &&
    typeof act.variables !== 'string' &&
    (act.variables.action === 'start' ? startOpen || !canStart : retryOpen || !canRetry)
      ? errorText(act.error)
      : undefined
  const primaryActions = (
    <div className="flex flex-wrap items-center gap-2">
      {canExec && projectAllows(project, 'stop') && (
        <Button
          variant="destructive-outline"
          loading={act.isPending}
          onClick={() =>
            void confirm({
              title: DT.stopTitle(project.name),
              content: DT.stopBody,
              okText: DT.actions.stop,
              danger: true,
              onOk: () => act.mutateAsync('stop'),
            })
          }
        >
          {DT.actions.stop}
        </Button>
      )}
      {canExec && canWrite && projectAllows(project, 'replan') && (
        <Button
          variant="outline"
          loading={act.isPending}
          disabled={scope.blocked}
          onClick={() =>
            void confirm({
              title: DT.replanTitle(project.name),
              content: DT.replanBody,
              okText: DT.actions.replan,
              warning: true,
              onOk: () => act.mutateAsync('replan'),
            })
          }
        >
          {DT.actions.replan}
        </Button>
      )}
      {canRetry && (
        <Button
          loading={act.isPending}
          onClick={() => {
            act.reset()
            setRetryUseLatest(false)
            setRetryOpen(true)
          }}
        >
          {DT.actions.retry}
        </Button>
      )}
      {canStart && (
        <Button
          variant={canRetry ? 'outline' : 'default'}
          loading={act.isPending}
          onClick={() => {
            act.reset()
            setStartTimeoutSec(project.suggestedTimeoutSeconds ?? 3600)
            setStartBatchSize(undefined)
            setStartMaxConc(undefined)
            setStartFailTol(undefined)
            setStartOpen(true)
          }}
        >
          {DT.actions.start}
        </Button>
      )}
    </div>
  )

  return (
    <>
      <SplitPanel
        side={
          <>
            <ObjectSummary
              name={project.name}
              meta={
                <div className="flex flex-wrap items-center gap-2">
                  <Tag>{D.scenario[project.scenario] ?? project.scenarioLabel}</Tag>
                  <Status domain="project" value={project.status} />
                </div>
              }
              facts={[
                { label: DT.facts.product, value: project.product },
                {
                  label: DT.facts.version,
                  value: project.targetVersion ? (
                    <Mono>{project.targetVersion}</Mono>
                  ) : (
                    msg.common.empty
                  ),
                },
                ...(project.paramSnapshotId
                  ? [{ label: DT.facts.paramSnapshot, value: <Tag>{DT.paramSnapshotFrozen}</Tag> }]
                  : []),
                { label: DT.facts.creator, value: <Person name={project.createdBy} /> },
                { label: DT.facts.createdAt, value: <Time value={project.createdAt} /> },
              ]}
            />
            <div className={s.scroll}>
              <StepTree items={treeItems} active={activeKey} label={DT.stepsLabel} />
            </div>
          </>
        }
      >
        {/* 一个视图一个主按钮（DESIGN.md「步骤树」）：工程级的“重试失败项”“开始执行”优先，其次是步骤自己的提交动作；上一步、下一步是导航，用默认按钮。
            工程已结束的只读状态、这一步还没满足的门控写在卡片脚左侧，不在内容顶部再叠提示条 */}
        <Panel
          variant="plain"
          title={activeNode?.label ?? project.name}
          subtitle={activeNode?.description}
          extra={primaryActions}
          status={
            readOnly ? (
              DT.readOnlyNote
            ) : activeNode?.gateReason && !activeNode.gateSatisfied ? (
              <StatusDot tone="warning">
                <span title={activeNode.gateReason}>{activeNode.gateReason}</span>
              </StatusDot>
            ) : undefined
          }
          footer={
            <>
              <Button
                variant="outline"
                disabled={!neighbors.prev}
                onClick={() =>
                  neighbors.prev &&
                  navigate(
                    envHref(env, `delivery/projects/${enc(project.id)}/${enc(neighbors.prev)}`),
                  )
                }
              >
                {DT.prev}
              </Button>
              <Button
                variant="outline"
                disabled={!neighbors.next}
                onClick={() =>
                  neighbors.next &&
                  navigate(
                    envHref(env, `delivery/projects/${enc(project.id)}/${enc(neighbors.next)}`),
                  )
                }
              >
                {DT.next}
              </Button>
            </>
          }
        >
          <div className="flex flex-col gap-4">
            {formError && !(startOpen && canStart) && !(retryOpen && canRetry) && (
              <Notice type="error">{formError}</Notice>
            )}
            {!readOnly && missing.length > 0 && (
              <Notice type="error">
                {D.precheck.missingVersion(
                  missing.map((it) => msg.common.withNote(it.serviceName, it.targetKey)),
                )}
              </Notice>
            )}
            {requested &&
              (projectReadOnly(project) ||
                !['precheck', 'prepare'].includes(activeKey) ||
                !checks?.targets.some((target) => target.versionId === version)) && (
                <Notice type="warning">{D.precheck.wrongRun}</Notice>
              )}
            {item !== undefined && activeKey !== 'deploy_run' && (
              <Notice type="warning">{D.run.itemGone}</Notice>
            )}
            {activeKey !== 'scene_confirm' && scope.draft !== null && (
              <Notice type={scope.error ? 'error' : 'warning'}>
                {scope.saving ? L.checking : L.returnToScene}
              </Notice>
            )}
            {outsideSelection && !readOnly && <Notice type="error">{L.planChanged}</Notice>}
            {dependencies.length > 0 && (
              <Notice type="error" title={L.missingTitle}>
                {dependencies.map(({ name, deps }) => (
                  <div key={name}>
                    {name} {L.requires} {deps.join(msg.common.listSep)}
                  </div>
                ))}
                {!readOnly && <div>{L.missingHelp}</div>}
              </Notice>
            )}
            <ProjectStepBody
              scope={scope}
              env={env}
              project={project}
              stepKey={activeKey}
              requestedItem={activeKey === 'deploy_run' ? item : undefined}
              canWrite={canWrite}
              canExec={canExec}
              canRegisterScript={canRegisterScript}
              primaryFree={!canRetry && !canStart}
            />
          </div>
        </Panel>
      </SplitPanel>
      <FormModal
        open={startOpen && canStart}
        title={DT.startTitle(project.name)}
        submitText={DT.actions.start}
        submitting={act.isPending}
        error={formError}
        onClose={() => {
          setStartOpen(false)
          act.reset()
        }}
        onSubmit={() => {
          if (!canStart || act.isPending) return
          const suggested = project.suggestedTimeoutSeconds ?? 3600
          const chosen =
            Number.isFinite(startTimeoutSec) && startTimeoutSec >= 60
              ? Math.round(startTimeoutSec)
              : suggested
          const payload = {
            action: 'start',
            overallTimeoutSeconds: chosen,
            batchSize: startBatchSize,
            maxConcurrency: startMaxConc,
            failureTolerancePercent: startFailTol,
            confirmEnvironment: prod.confirmEnvironment,
          }
          if (prod.isProd) {
            void confirm({
              title: DT.startTitle(project.name),
              content: DT.startBody(
                project.summary?.executableItems ?? project.planItems?.length ?? 0,
              ),
              okText: DT.actions.start,
              ...prod.confirmProps,
              onOk: () => act.mutateAsync(payload),
            })
            return
          }
          act.mutate(payload)
        }}
      >
        <div className="flex flex-col gap-3">
          <p>{DT.startBody(project.summary?.executableItems ?? project.planItems?.length ?? 0)}</p>
          {(project.reinstallItems ?? []).length > 0 && (
            <Notice type="warning">
              {DT.reinstallNotice(
                (project.reinstallItems ?? []).length,
                project.reinstallItems ?? [],
              )}
            </Notice>
          )}
          <Form>
            <Form.Item
              label={DT.overallTimeoutLabel}
              extra={DT.overallTimeoutHelp(
                project.suggestedTimeoutSeconds ?? 3600,
                formatDuration(project.suggestedTimeoutSeconds ?? 3600),
              )}
            >
              <NumberInput
                min={60}
                max={86400}
                step={300}
                value={startTimeoutSec}
                onChange={(v) =>
                  setStartTimeoutSec(
                    typeof v === 'number' ? v : (project.suggestedTimeoutSeconds ?? 3600),
                  )
                }
              />
            </Form.Item>
            <Form.Item label={DT.batchSizeLabel}>
              <NumberInput
                min={1}
                max={1000}
                value={startBatchSize}
                onChange={(v) => setStartBatchSize(typeof v === 'number' ? v : undefined)}
              />
            </Form.Item>
            <Form.Item label={DT.maxConcurrencyLabel}>
              <NumberInput
                min={1}
                max={1000}
                value={startMaxConc}
                onChange={(v) => setStartMaxConc(typeof v === 'number' ? v : undefined)}
              />
            </Form.Item>
            <Form.Item label={DT.failureToleranceLabel}>
              <NumberInput
                min={0}
                max={100}
                value={startFailTol}
                onChange={(v) => setStartFailTol(typeof v === 'number' ? v : undefined)}
              />
            </Form.Item>
          </Form>
        </div>
      </FormModal>
      <FormModal
        open={retryOpen && canRetry}
        title={DT.retryTitle}
        submitText={DT.actions.retry}
        submitting={act.isPending}
        error={formError}
        onClose={() => {
          act.reset()
          setRetryOpen(false)
          setRetryUseLatest(false)
        }}
        onSubmit={() => {
          if (!canRetry || act.isPending) return
          if (prod.isProd) {
            void confirm({
              title: DT.retryTitle,
              content: retryBody,
              okText: DT.actions.retry,
              ...prod.confirmProps,
              onOk: () =>
                act.mutateAsync({
                  action: 'retry',
                  useLatestParams: retryUseLatest,
                  confirmEnvironment: prod.confirmEnvironment,
                }),
            })
            return
          }
          act.mutate({ action: 'retry', useLatestParams: retryUseLatest })
        }}
      >
        <div className="flex flex-col gap-3">
          <p>{retryBody}</p>
          <Checkbox checked={retryUseLatest} onChange={(next) => setRetryUseLatest(next)}>
            {DT.retryUseLatestParams}
          </Checkbox>
          <span className="text-13 text-muted-foreground">{DT.retryUseLatestParamsHelp}</span>
        </div>
      </FormModal>
    </>
  )
}
