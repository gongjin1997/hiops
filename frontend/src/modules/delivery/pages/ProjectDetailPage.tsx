import { manifestInvalidations } from '@/domain/Manifests/requests'
import { projectReadOnly } from '@/lib/overview/projectStage'
// 交付工程步骤工作台（页面设计「工程详情」，分阶段流程模式）：左栏对象面板 + 后端驱动步骤树；右栏当前步骤操作与上一步/下一步导航。
import { useEffect, useMemo, useState } from 'react'
import { hueOf } from '@/lib/kind'
import { useNavigate, useParams, useSearchParams } from '@/lib/router'
import { useQuery, useQueryClient } from '@tanstack/react-query'

import type { ActionRequest } from '@/api/schema'
import { msg } from '@/i18n'
import { formatTarget } from '@/lib/format'
import { statusOf } from '@/lib/status'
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
import { ProjectExecutionDialog, type ExecutionChoice } from '../sections/ProjectExecutionDialog'
import { errorText } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { openStream } from '@/lib/request/stream'
import { deliveryKeys, executeProjectAction, useProject } from '../api'
import { useProjectAction } from '../projectActions'
import { useProjectScope, selectionMatches } from '../projectScope'
import L from '../planMessages.json'
import { DependencyNotice } from '../sections/ServiceScope'
import { ProductName } from '../sections/ProductName'
import { ProjectStepBody } from '../sections/ProjectStepBody'
import { StepActionSlot } from '../sections/StepActions'
import {
  deployRule,
  executionPlan,
  failuresListed,
  projectSteps,
  planRows,
  projectAllows,
  projectPrechecks,
  tierKey,
  tierLabel,
  tierSteps,
} from '../util'
import s from '../delivery.module.css'
import {
  Button,
  ConfirmProvider,
  CopyText,
  Digits,
  ErrorState,
  Notice,
  ObjectSummary,
  PageLoading,
  Panel,
  PanelReason,
  Person,
  SplitPanel,
  StatusBadge,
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
  if (nav.isFetching) return <PageLoading split />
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

  // 明确浏览某一步时保留链接。生成计划或执行后重新跟随服务端的当前步骤。
  function followProject() {
    if (step) navigate(envHref(env, `delivery/projects/${enc(id)}`), { replace: true })
  }
  const canWrite = perms.has('delivery.project:write')
  const canExec = perms.has('delivery.project:execute')

  const query = useProject(env, id, item)
  const project = query.data
  const scope = useProjectScope(env, id, project?.updatedAt, item)
  usePageCrumbs([project && { label: project.name }])
  const qc = useQueryClient()
  const [choice, setChoice] = useState<ExecutionChoice | 'expired' | null>(null)
  const [slot, setSlot] = useState<HTMLElement | null>(null)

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
    (payload: string | (ActionRequest & { action: string })) => {
      if (typeof payload === 'string') return executeProjectAction(env, id, payload)
      const { action, ...body } = payload
      return executeProjectAction(env, id, action, body)
    },
    {
      invalidate: [
        deliveryKeys.projects(env),
        deliveryKeys.prechecks(env, id),
        ...manifestInvalidations(env),
      ],
      errorToast: false,
      onSuccess: () => setChoice(null),
    },
  )

  const [search] = useSearchParams()
  const planned = useMemo(() => (project ? planRows(project) : []), [project])
  const tree = useMemo(() => {
    const deploying = tierSteps(planned, false)
    const checking = tierSteps(planned, true)
    const checkStep = project?.scenario === 'dialingTest' ? 'execute' : 'verify'
    const tiersOf = (key: string) =>
      key === 'deploy_run' ? deploying : key === checkStep ? checking : []
    const shown = step ?? project?.currentStep
    const href = (key: string, tier?: string) => {
      const query = new URLSearchParams(tier && { tier })
      // 在同一步里换层时，保留蜂窝视图和隐藏的状态
      for (const name of ['view', 'hide']) {
        const value = key === shown && search.get(name)
        if (value) query.set(name, value)
      }
      const suffix = query.toString()
      return envHref(env, `delivery/projects/${enc(id)}/${enc(key)}${suffix ? `?${suffix}` : ''}`)
    }
    return { ...projectSteps(project?.stepTree ?? [], href, tiersOf), tiersOf }
  }, [project?.stepTree, project?.scenario, project?.currentStep, planned, search, step, env, id])
  const requested = step === 'precheck' && search.has('precheckId')
  const version = requested ? search.get('versionId') : undefined
  const activeNode =
    tree.destinations.get(step ?? '') ??
    tree.destinations.get(project?.currentStep ?? '') ??
    tree.destinations.get(tree.leaves[0] ?? '')
  const activeKey = activeNode?.key ?? ''
  const tier = tree.tiersOf(activeKey).find((t) => t.tier === search.get('tier'))?.tier
  const neighbors = tree.neighbors(activeKey)
  const checks = useMemo(() => (project ? projectPrechecks(project) : null), [project])
  // 目录中移除的服务只作提示，不参加范围比较。
  const rows = useMemo(() => planned.filter((row) => !row.missingService), [planned])
  const outsideSelection =
    !!project?.selectedServices?.length &&
    !!project.planDigest &&
    ['deploy', 'upgrade', 'scaleOut'].includes(project.scenario) &&
    !selectionMatches(project.selectedServices, [...new Set(rows.map((r) => r.serviceName))])
  const canRun =
    !project?.needsReplan &&
    !scope.blocked &&
    !outsideSelection &&
    canExec &&
    !!project &&
    !checks?.missing.length &&
    !executionPlan(project).manualOnly
  const dispatchAction = !canRun
    ? null
    : projectAllows(project, 'retry')
      ? 'retry'
      : projectAllows(project, 'start') && ['precheck', 'execute', 'deploy_run'].includes(activeKey)
        ? 'start'
        : null
  const requestedExecution = choice === 'expired' ? null : choice
  const changed =
    !!requestedExecution &&
    (requestedExecution.revision !== project?.executionRevision ||
      requestedExecution.confirmEnvironment !== prod.confirmEnvironment)
  const permitted = !!dispatchAction && requestedExecution?.action === dispatchAction
  const active = !changed && permitted ? requestedExecution : null
  useEffect(() => {
    if (changed) setChoice('expired')
    else if (requestedExecution && !permitted) setChoice(null)
  }, [changed, requestedExecution, permitted])

  if (query.isLoading) {
    return <PageLoading split />
  }
  if (query.error || !project || !checks) {
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  }

  const readOnly = projectReadOnly(project)
  const nextLabel = tree.destinations.get(neighbors.next ?? '')?.label
  const { missing } = checks
  function openExecution(action: ExecutionChoice['action']) {
    act.reset()
    setChoice({
      action,
      revision: project?.executionRevision,
      confirmEnvironment: prod.confirmEnvironment,
    })
  }
  const formError =
    act.isError && typeof act.variables !== 'string' && (!prod.isProd || !active)
      ? errorText(act.error)
      : undefined
  const planEditable = canWrite && projectAllows(project, 'plan') && !project.planFrozen
  const replan = !planEditable && canExec && canWrite && projectAllows(project, 'replan')
  const planning = activeKey === 'site_plan_params' || activeKey === 'scene_confirm'
  const showPlan =
    planEditable &&
    (planning ||
      project.needsReplan ||
      outsideSelection ||
      (activeKey === 'precheck' && !rows.length))
  const dialing = project.scenario === 'dialingTest'
  const canVerify =
    canExec && projectAllows(project, 'verify') && activeKey === (dialing ? 'execute' : 'verify')
  const startCheck = () => {
    const request = { action: 'verify', expectedExecutionRevision: project.executionRevision }
    if (!dialing || project.planFrozen || !prod.isProd) {
      act.mutate(request)
      return
    }
    void confirm({
      title: DT.verifyTitle(project.name),
      content: DT.verifyBody,
      okText: DT.actions.verify,
      ...prod.confirmProps,
      onOk: () => act.mutateAsync({ ...request, confirmEnvironment: prod.confirmEnvironment }),
    })
  }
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
      {/* 步骤自己的提交动作送到这里：主按钮始终在最右 */}
      <span ref={setSlot} className="contents" />
      {(showPlan || replan) && (
        <Button
          variant={replan || scope.draft || dispatchAction ? 'outline' : 'default'}
          loading={scope.generating}
          disabled={scope.blocked || act.isPending || (replan && !project.updatedAt)}
          onClick={() => {
            if (replan) {
              void confirm({
                title: DT.replanTitle(project.name),
                content: DT.replanBody,
                okText: DT.actions.replan,
                warning: true,
                onOk: () => scope.plan(followProject, true),
              })
            } else {
              scope.plan(followProject)
            }
          }}
        >
          {replan ? DT.actions.replan : DT.actions.plan}
        </Button>
      )}
      {canVerify && (
        <Button
          variant={dispatchAction ? 'outline' : 'default'}
          loading={act.isPending}
          onClick={startCheck}
        >
          {DT.actions.verify}
        </Button>
      )}
      {dispatchAction && (
        <Button loading={act.isPending} onClick={() => openExecution(dispatchAction)}>
          {DT.actions[dispatchAction]}
        </Button>
      )}
    </div>
  )

  return (
    <>
      <SplitPanel
        phoneSideLabel={[
          DT.stepsLabel,
          tier && tierLabel(tier),
          statusOf('project', project.status).label,
        ]
          .filter(Boolean)
          .join(msg.common.titleSep)}
        side={
          <>
            <ObjectSummary
              name={project.name}
              meta={
                <div className="flex flex-wrap items-center gap-2">
                  <Tag hue={hueOf('action', project.scenario)}>
                    {D.scenario[project.scenario] ?? project.scenarioLabel}
                  </Tag>
                  <StatusBadge domain="project" value={project.status} />
                </div>
              }
              facts={[
                {
                  label: DT.facts.product,
                  value: <ProductName name={project.productName} code={project.product} />,
                },
                ...(project.targetVersion
                  ? [
                      {
                        label: DT.facts.version,
                        value: <Digits>{project.targetVersion}</Digits>,
                      },
                    ]
                  : []),
                ...(project.selectedServices?.length
                  ? [{ label: DT.facts.scope, value: DT.facts.selected(project.selectedServices) }]
                  : []),
                ...(project.paramSnapshotId
                  ? [{ label: DT.facts.paramSnapshot, value: <Tag>{DT.paramSnapshotFrozen}</Tag> }]
                  : []),
                ...(project.planDigest
                  ? [{ label: DT.facts.planDigest, value: <CopyText value={project.planDigest} /> }]
                  : []),
                { label: DT.facts.creator, value: <Person name={project.createdBy} /> },
                { label: DT.facts.createdAt, value: <Time value={project.createdAt} /> },
              ]}
            />
            <div className={s.scroll}>
              <StepTree
                items={tree.items}
                active={tierKey(activeKey, tier)}
                label={DT.stepsLabel}
              />
            </div>
          </>
        }
      >
        {/* 一个视图一个主按钮（DESIGN.md「步骤树」）：工程级的“重试未完成项”“开始执行”优先，其次是步骤自己的提交动作；上一步、下一步是导航，用默认按钮。
            工程已结束的只读状态、这一步还没满足的门控写在卡片脚左侧，不在内容顶部再叠提示条 */}
        <Panel
          variant="plain"
          title={
            <>
              {activeNode?.label ?? project.name}
              {tier && (
                <>
                  {msg.common.titleSep}
                  <span className="inline-block">{tierLabel(tier)}</span>
                </>
              )}
            </>
          }
          subtitle={
            (activeKey === 'deploy_run' && !readOnly && deployRule(project, rows, tier)) ||
            activeNode?.description
          }
          extra={primaryActions}
          status={
            readOnly ? (
              DT.readOnlyNote
            ) : activeNode?.gateReason && !activeNode.gateSatisfied ? (
              // 内容顶部已经列出失败的项和原因，这里只说怎样才能往下走
              <PanelReason
                reason={
                  failuresListed(project, activeNode) && nextLabel
                    ? DT.failedGate(nextLabel)
                    : activeNode.gateReason
                }
              />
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
            {choice === 'expired' && !act.isPending && !formError && (
              <Notice type="warning">{DT.executionChanged}</Notice>
            )}
            {formError && !active && <Notice type="error">{formError}</Notice>}
            {!readOnly && missing.length > 0 && (
              <Notice type="error">
                {D.precheck.missingVersion(
                  missing.map((it) =>
                    msg.common.withNote(it.serviceName, formatTarget(it, it.serviceName)),
                  ),
                )}
              </Notice>
            )}
            {requested &&
              (projectReadOnly(project) ||
                activeKey !== 'precheck' ||
                !checks?.targets.some((target) => target.versionId === version)) && (
                <Notice type="warning">{D.precheck.wrongRun}</Notice>
              )}
            {item !== undefined && activeKey !== 'deploy_run' && (
              <Notice type="warning">{D.run.itemGone}</Notice>
            )}
            {!planning && scope.draft !== null && (
              <Notice type={scope.error ? 'error' : 'warning'}>
                {scope.saving ? L.checking : L.returnToScene}
              </Notice>
            )}
            {(outsideSelection || project.needsReplan) && !readOnly && (
              <Notice type="error">{L.planChanged}</Notice>
            )}
            {!planning && project.outsideDependencies?.length ? (
              <DependencyNotice checks={project.outsideDependencies} help={planEditable} />
            ) : null}
            <StepActionSlot value={slot}>
              <ProjectStepBody
                scope={scope}
                env={env}
                project={project}
                stepKey={activeKey}
                tier={tier}
                prechecks={checks}
                requestedItem={activeKey === 'deploy_run' ? item : undefined}
                canWrite={canWrite}
                canExec={canExec}
                primaryFree={!dispatchAction && !showPlan}
              />
            </StepActionSlot>
          </div>
        </Panel>
      </SplitPanel>
      {active && (
        <ConfirmProvider>
          <ProjectExecutionDialog
            project={project}
            choice={active}
            prod={prod}
            error={formError}
            submitting={act.isPending}
            onExecute={(payload) =>
              prod.isProd
                ? act.mutateAsync(payload, { onSuccess: followProject })
                : act.mutate(payload, { onSuccess: followProject })
            }
            onClose={() => {
              setChoice(null)
              act.reset()
            }}
          />
        </ConfirmProvider>
      )}
    </>
  )
}
