import { PlanPreview, OneLine, checkResult, planColumns, planNote, remarkText } from './PlanPreview'
import { projectReadOnly } from '@/lib/overview/projectStage'
// 交付工程步骤工作台右侧内容（页面设计「工程详情」）：按当前步骤键渲染服务范围、现场规划、部署前检查、分层部署、服务调测和验收报告。
import { useEffect, useMemo, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import type { SignoffRequest } from '@/api/schema'
import { useAction } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { Link, useNavigate, useSearchParams } from '@/lib/router'

import { serviceHref } from '@/lib/env/product'
import { planServices, usePlanLog } from '../planLinks'
import { msg } from '@/i18n'
import { formatMs, formatTarget } from '@/lib/format'
import { CheckGrid } from './CheckGrid'
import { HexGrid, HexLegend, hexSizeFor, hexStates, type HexGroup } from '@/domain/Hex/HexGrid'
import { envHref } from '@/lib/env'
import { enc } from '@/lib/request/client'
import { useResultPage } from './ResultView'
import { ViewSwitch } from '@/domain/Hex/ViewSwitch'
import { ServiceScope } from './ServiceScope'
import { type ProjectScope } from '../projectScope'
import L from '../planMessages.json'
import { usePlanItemActions } from './PlanItemActions'
import { useProjectAction } from '../projectActions'
import { AcceptanceItems, AcceptanceReportView, WaiverTable } from './AcceptanceReportSnapshot'
import { ProjectPlanning } from './PlanWorkspace'
import { planItemExpansion } from './PlanItemDetails'
import { StepActions } from './StepActions'
import { VersionPrecheck } from './VersionPrecheck'
import {
  deliveryKeys,
  executeProjectAction,
  signoffAcceptanceReport,
  useAcceptanceReport,
  useLiveInventory,
  useProductVersion,
  type DeliveryProject,
  type PlanItem,
} from '../api'
import {
  executionPlan,
  projectAllows,
  type projectPrechecks,
  checkEntries,
  checkState,
  checkSummary,
  planProgress,
  planRows,
  groupByTier,
  tierLabel,
  verifyPassRate,
  type PlanRow,
} from '../util'
import { planDuration } from '../planDuration'
import s from '../delivery.module.css'
import {
  Button,
  type Column,
  DataTable,
  DescriptionList,
  Digits,
  Duration,
  ErrorState,
  errorContent,
  FailureNotice,
  Figures,
  type Figure,
  LongValue,
  TextLink,
  toldFailures,
  Form,
  FormDrawer,
  FormModal,
  Hint,
  Input,
  LOADED,
  Notice,
  Loading,
  type RowActionDef,
  RowActions,
  SegmentBar,
  Status,
  StatusDot,
  Textarea,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

const D = msg.delivery

interface StepBodyProps {
  scope: ProjectScope
  env: string
  project: DeliveryProject
  stepKey: string
  /** 左栏步骤树里选中的层；不传就是全部 */
  tier?: string
  prechecks: ReturnType<typeof projectPrechecks>
  requestedItem?: string
  canWrite: boolean
  canExec: boolean
  /** 卡片头没有工程级主按钮（重试未完成项、开始执行）时，步骤自己的提交动作用主按钮；一个视图只有一个主按钮 */
  primaryFree?: boolean
}

export function ProjectStepBody({
  scope,
  env,
  project,
  stepKey,
  tier,
  prechecks,
  requestedItem,
  canWrite,
  canExec,
  primaryFree: main = true,
}: StepBodyProps) {
  if (stepKey === 'site_plan_params') {
    return (
      <ProjectPlanning
        key={project.id}
        env={env}
        project={project}
        scope={scope}
        canWrite={canWrite}
      />
    )
  }
  if (stepKey === 'scene_confirm') {
    return project.scenario === 'rollback' ? (
      <RollbackScope env={env} project={project} />
    ) : (
      <ServiceScope env={env} project={project} scope={scope} canWrite={canWrite} />
    )
  }
  if (stepKey === 'precheck') {
    return (
      <PrecheckStep
        prechecks={prechecks}
        scope={scope}
        env={env}
        project={project}
        canExec={canExec}
        canWrite={canWrite}
      />
    )
  }
  if (stepKey === 'verify' || (stepKey === 'execute' && project.scenario === 'dialingTest')) {
    return <VerifyStep env={env} project={project} canExec={canExec} tier={tier} />
  }
  if (stepKey === 'accept') {
    return <AcceptStep env={env} project={project} canExec={canExec} main={main} />
  }
  return (
    <DeployRunStep
      env={env}
      project={project}
      canExec={canExec}
      requestedItem={requestedItem}
      tier={tier}
    />
  )
}

function RollbackScope({ env, project }: Pick<StepBodyProps, 'env' | 'project'>) {
  const version = useProductVersion(
    project.targetVersion ? undefined : project.targetVersionId || undefined,
  )
  const inventory = useLiveInventory(env, project.product, !projectReadOnly(project))
  if (projectReadOnly(project)) {
    return (
      <DataTable
        variant="inset"
        columns={[
          { key: 'svc', title: D.scene.rollbackCols.service, dataIndex: 'serviceName' },
          targetColumn,
          {
            key: 'cur',
            title: D.precheck.planCols.from,
            width: 104,
            render: (_, r) => <Digits>{r.fromVersion || msg.common.empty}</Digits>,
          },
          {
            key: 'to',
            title: D.scene.rollbackCols.target,
            width: 104,
            render: (_, r) => <Digits>{r.targetVersion || msg.common.empty}</Digits>,
          },
          planNote,
        ]}
        data={planRows(project)}
        rowKey={(r) => r.id}
        query={LOADED}
        empty={{ title: D.precheck.planEmpty }}
      />
    )
  }
  // 工程可指定跨版本回滚。默认回滚已生成计划时按服务和目标匹配，避免混版主机相互借用版本。
  const instanceKey = (it: Pick<PlanItem, 'serviceName' | 'targetKey'>) =>
    JSON.stringify([it.serviceName, it.targetKey])
  const planned = new Map(
    planRows(project)
      .filter((it) => it.action === 'rollback' && it.toVersion)
      .map((it) => [instanceKey(it), it.toVersion]),
  )
  const explicit = project.targetVersion || (project.targetVersionId && version.data?.version)
  const rows = (inventory.data ?? [])
    .map((it) => ({
      ...it,
      rollbackTo:
        explicit ||
        planned.get(instanceKey(it)) ||
        (project.targetVersionId ? msg.common.empty : it.previousVersion),
    }))
    .filter((it) => it.rollbackTo)
  return (
    <div className="flex flex-col gap-4">
      <Hint>{D.scene.rollbackIntro}</Hint>
      <DataTable
        variant="inset"
        columns={[
          { key: 'svc', title: D.scene.rollbackCols.service, dataIndex: 'serviceName' },
          {
            key: 'tgt',
            title: D.run.cols.target,
            render: (_, r) => <OneLine value={formatTarget(r, r.serviceName)} />,
          },
          {
            key: 'cur',
            title: D.scene.rollbackCols.current,
            width: 104,
            render: (_, r) => <Digits>{r.version}</Digits>,
          },
          {
            key: 'to',
            title: D.scene.rollbackCols.target,
            width: 104,
            render: (_, r) => <Digits>{r.rollbackTo}</Digits>,
          },
        ]}
        data={rows}
        rowKey={instanceKey}
        query={inventory}
        empty={{ title: D.scene.rollbackNone }}
      />
    </div>
  )
}

// ───────────── 部署前检查与计划预览 ─────────────

// 同类的提示合成一条（DESIGN.md「提示与反馈」）：几条警告列在同一个警告提示条里，不一条叠一条
function PlanWarnings({ project }: { project: DeliveryProject }) {
  const databases = [...new Set(project.skippedRollbackDatabases)]
  const warnings = [...new Set(project.warnings)]
  return (
    <>
      {databases.length > 0 && (
        <Notice type="error">{D.precheck.rollbackSkippedDBs(databases)}</Notice>
      )}
      {warnings.length > 0 && (
        <Notice type="warning">
          {warnings.length === 1 ? warnings[0] : warnings.map((w) => <div key={w}>{w}</div>)}
        </Notice>
      )}
    </>
  )
}

// 只把实际通过的检查计入通过率。调测与验收按同一份工程汇总展示。
function checkFacts(summary: DeliveryProject['summary']): (Figure | false)[] {
  const labels = D.accept.summary
  const failed = summary?.checksFailed ?? 0
  const pending = summary?.checksPending ?? 0
  const unconfigured = summary?.checksUnconfigured ?? 0
  const waived = summary?.checksWaived ?? 0
  // 不变的项本来就不用调测，只写有人选择跳过的
  const skipped = (summary?.checksSkipped ?? 0) - (summary?.skippedItems ?? 0)
  return [
    { label: labels.checksPassed, value: summary?.checksPassed ?? 0 },
    failed > 0 && { label: labels.checksFailed, value: failed, tone: 'error' },
    unconfigured > 0 && {
      label: labels.checksUnconfigured,
      value: unconfigured,
      tone: 'warning',
    },
    pending > 0 && { label: labels.checksPending, value: pending },
    skipped > 0 && { label: labels.checksSkipped, value: skipped },
    waived > 0 && { label: labels.checksWaived, value: waived },
  ]
}

// 调测和部署、预检用同一种进度条：一个计划项算一份，各部分加起来就是计划项总数。
function checkParts(summary: Partial<ReturnType<typeof checkSummary>> | undefined) {
  const labels = D.verify.legend
  return [
    { label: labels.passed, count: summary?.checksPassed, tone: 'success' as const },
    { label: labels.failed, count: summary?.checksFailed, tone: 'error' as const },
    { label: labels.unconfigured, count: summary?.checksUnconfigured, tone: 'warning' as const },
    { label: labels.pending, count: summary?.checksPending, tone: 'neutral' as const },
    { label: labels.skipped, count: summary?.checksSkipped, tone: 'neutral' as const },
    { label: labels.waived, count: summary?.checksWaived, tone: 'neutral' as const },
  ].flatMap((part) => (part.count ? [{ ...part, count: part.count }] : []))
}

// 步骤内容里的结果表没有列设置：默认列要在 1280 宽的右栏（约 700）里放得下，其余信息放进展开行或详情
function durationColumn(checking: boolean, status: string): Column<PlanRow> {
  return {
    key: 'duration',
    title: D.run.cols.duration,
    align: 'right',
    width: 116,
    render: (_, row) => <Duration {...planDuration(row, checking, status)} />,
  }
}

const targetColumn: Column<PlanRow> = {
  key: 'tgt',
  title: D.run.cols.target,
  width: 136,
  render: (_, r) => <OneLine value={r.target} />,
}

function PrecheckStep({
  prechecks: { targets, missing },
  env,
  project,
  canExec,
  canWrite,
  scope,
}: Pick<StepBodyProps, 'env' | 'project' | 'canExec' | 'canWrite' | 'scope' | 'prechecks'>) {
  const readOnly = projectReadOnly(project)
  // 现场检查与单项豁免属于 site 接口，工程尚未具备 start 时也需要能做检查。
  const canCheck =
    !scope.blocked &&
    !project.needsReplan &&
    !!project.planItems?.length &&
    canExec &&
    ['plan', 'replan', 'start', 'retry'].some((action) => projectAllows(project, action))
  const rows = useMemo(() => planRows(project), [project])
  // 新生成的计划接着就检查，不用再点一次“执行检查”
  const ready = canCheck && !missing.length && targets.length > 0
  const { plans, takeCheck } = scope
  const [auto, setAuto] = useState(0)
  useEffect(() => {
    if (ready && plans && takeCheck(plans)) setAuto(plans)
  }, [ready, plans, takeCheck])
  const steps = project.stepTree ?? []
  const planning =
    canWrite && !readOnly && steps.some((s) => s.key === 'site_plan_params')
      ? envHref(env, `delivery/projects/${enc(project.id)}/site_plan_params`)
      : undefined
  const defaultScope =
    !readOnly &&
    !project.selectedServices?.length &&
    scope.draft === null &&
    project.scenario !== 'rollback'
  // 检查在计划之后做，但人是为了让检查通过才来这一步的：有了计划，结果排在计划前面
  const checks = !readOnly && targets.length > 0 && (
    <>
      {targets.map((target, index) => (
        <VersionPrecheck
          key={target.versionId}
          env={env}
          projectId={project.id}
          versionId={target.versionId}
          label={D.precheck.versionResults(target.version, index + 1, targets.length)}
          blocked={project.precheckPassed?.[target.versionId] === false}
          canExec={canCheck && !missing.length}
          auto={auto}
          planning={planning}
        />
      ))}
      {rows.some((r) => r.targetKind === 'host' && r.action !== 'skip') && (
        <Hint>{D.precheck.hostScope}</Hint>
      )}
    </>
  )
  const plan = <PlanPreview env={env} project={project} rows={rows} blocked={scope.blocked} />
  return (
    <div className="flex flex-col gap-4">
      {defaultScope && <Notice type="info">{L.defaultScope}</Notice>}
      <PlanWarnings project={project} />
      {(project.reinstallItems ?? []).length > 0 && (
        <Notice type="warning">
          {D.detail.reinstallNotice(
            (project.reinstallItems ?? []).length,
            project.reinstallItems ?? [],
          )}
        </Notice>
      )}
      {!readOnly &&
        project.scenario === 'rollback' &&
        !missing.length &&
        !targets.length &&
        rows.length > 0 && <Notice type="info">{D.precheck.noTargets}</Notice>}
      {rows.length > 0 && checks}
      {plan}
      {rows.length === 0 && checks}
    </div>
  )
}

// ───────────── 分层服务部署 ─────────────

// 在左栏选中一层时，右侧的进度、汇总和明细都只算这一层；失败汇总仍然覆盖整个工程，免得漏看别的层。
function usePlanTier(items: PlanRow[], tier?: string) {
  return useMemo(() => {
    const tiers = groupByTier(items)
    const chosen = tiers.find(([key]) => key === tier)
    return { filtered: chosen?.[1] ?? items, groups: chosen ? [chosen] : tiers }
  }, [items, tier])
}

function DeployRunStep({
  env,
  project,
  canExec,
  requestedItem,
  tier,
}: Pick<StepBodyProps, 'env' | 'project' | 'canExec' | 'requestedItem' | 'tier'>) {
  const [, setParams] = useSearchParams()
  const [focused, focus] = useState<{ id: string; request: number }>()
  const logFor = usePlanLog(env)
  const navigate = useNavigate()
  const [hex, setHex] = useState(false)
  const [hidden, setHidden] = useState<string[]>([])
  const [attemptsItem, setAttemptsItem] = useState<PlanItem | null>(null)
  const [state, setState] = useState<string>()

  const items = useMemo(() => planRows(project), [project])
  const { filtered, groups } = usePlanTier(items, tier)
  const progress = useMemo(() => planProgress(filtered), [filtered])
  // 点图例只看一种状态；那种状态已经没有了就回到全部
  const only = progress.some((p) => p.state === state) ? state : undefined
  const { failures, ordered, note } = useResults(items, filtered, false)
  const rows = only ? ordered.filter((r) => r.hexState === only) : ordered
  const manualOnly = executionPlan(project).manualOnly
  const { actionFor, dialog, allowed } = usePlanItemActions(env, project, canExec, items)
  const selected = requestedItem
    ? items.find((r) => r.id === requestedItem && allowed(r, 'confirm-removed'))
    : undefined
  const table = useResultPage(
    rows,
    JSON.stringify([tier, only, focused?.request]),
    !hex ? (focused?.id ?? selected?.id) : undefined,
  )
  function locate(id: string) {
    if (!filtered.some((r) => r.id === id))
      setParams(
        (p) => {
          p.delete('tier')
          return p
        },
        { replace: true },
      )
    if (!rows.some((r) => r.id === id)) setState(undefined)
    focus((last) => ({ id, request: (last?.request ?? 0) + 1 }))
    setHex(false)
  }

  const hexGroups = useMemo<HexGroup[]>(
    () =>
      groups.map(([key, rows]) => ({
        key,
        name: D.run.tier(tierLabel(key)),
        items: rows.map((it) => ({
          id: it.id,
          state: it.hexState,
          name: it.target ? msg.common.withNote(it.serviceName, it.target) : it.serviceName,
          why: [it.source, it.remark].filter(Boolean).join(msg.common.titleSep),
        })),
      })),
    [groups],
  )

  const runCounts = Object.fromEntries(progress.map((p) => [p.state, p.count]))
  const runLabels = {
    ok: D.run.legend.ok,
    run: D.run.legend.run,
    err: D.run.legend.fail,
    wait: D.run.legend.pending,
    skip: msg.status.execution.skipped,
    ...Object.fromEntries(progress.map((p) => [p.state, p.label])),
  }
  const toggle = (state: string) =>
    setHidden((prev) => (prev.includes(state) ? prev.filter((x) => x !== state) : [...prev, state]))
  const expansion = useMemo(
    () =>
      planItemExpansion((row) => [
        { label: D.run.cols.action, value: row.actionLabel },
        { label: D.run.cols.check, value: checkResult(row) },
      ]),
    [],
  )
  // 等人核对的那几步排在日志前面，不收进“更多”
  const rowActions = (r: PlanRow): (RowActionDef | false | undefined)[] => {
    const to = logFor(r)
    return [
      actionFor(r, 'reconcile'),
      actionFor(r, 'confirm-succeeded'),
      actionFor(r, 'confirm-removed'),
      to ? { key: 'log', label: D.run.log, to } : false,
      (r.attempts?.length ?? 0) > 0
        ? {
            key: 'attempts',
            label: D.detail.attemptsAction,
            onClick: () => setAttemptsItem(r),
          }
        : false,
      actionFor(r, 'abandon-item'),
      actionFor(r, 'skip'),
      actionFor(r, 'waive'),
    ]
  }

  return (
    <div className="flex flex-col gap-4">
      {requestedItem !== undefined && (
        <Notice
          type={selected ? 'info' : 'warning'}
          action={<Link to={envHref(env, 'home')}>{D.run.backHome}</Link>}
        >
          {!canExec
            ? D.run.itemDenied
            : selected
              ? D.run.located(selected.serviceName, formatTarget(selected, selected.serviceName))
              : D.run.itemGone}
          <Button
            variant="link"
            onClick={() =>
              setParams(
                (p) => {
                  p.delete('item')
                  return p
                },
                { replace: true },
              )
            }
          >
            {D.run.clearLocation}
          </Button>
        </Notice>
      )}
      <FailureNotice
        items={failures}
        onSelect={(id) => {
          const item = items.find((r) => r.id === id)
          const to = item && logFor(item)
          if (to) navigate(to)
          else if (item?.attempts?.length) setAttemptsItem(item)
          else locate(id)
        }}
      />
      <PlanWarnings project={project} />
      {progress.length > 0 && (
        <SegmentBar
          parts={progress.map((p) => ({ ...p, key: p.state }))}
          legend={!hex}
          selected={only}
          onSelect={setState}
          extra={<ViewSwitch hex={hex} onChange={setHex} />}
        />
      )}

      {hex ? (
        <div className="flex flex-col gap-3">
          <div className="flex flex-wrap items-center gap-1">
            {!manualOnly && (
              <HexLegend
                mode="run"
                counts={runCounts}
                hidden={hidden}
                labels={runLabels}
                onToggle={toggle}
              />
            )}
            {/* 共享执行图例只有五态。额外状态使用独立的键和开关，格子按中性空心显示。 */}
            {progress
              .filter((p) => manualOnly || !hexStates('run').some(([key]) => p.state === key))
              .map((p) => (
                <Button
                  variant="ghost"
                  size="sm"
                  className={s.planFilter}
                  key={p.state}
                  aria-pressed={!hidden.includes(p.state)}
                  onClick={() => toggle(p.state)}
                >
                  <StatusDot tone={p.tone}>
                    {p.label} <b>{p.count}</b>
                  </StatusDot>
                </Button>
              ))}
          </div>
          <HexGrid
            onOpen={({ id }) => locate(id)}
            mode="run"
            groups={hexGroups}
            hidden={hidden}
            labels={runLabels}
            ariaLabel={D.run.allTiers}
            size={hexSizeFor(filtered.length)}
            unit={msg.common.defaultUnit}
          />
        </div>
      ) : (
        <DataTable<PlanRow>
          variant="inset"
          expansion={expansion}
          flexMinWidth={112}
          columns={[
            planColumns.service,
            // 右栏窄时动作写在展开行里，宽度留给服务名和失败原因
            { ...planColumns.action, showFrom: 760 },
            planColumns.execution,
            durationColumn(false, project.status),
            note,
            // 没有一行有可做的操作时不留空列
            ...(rows.some((r) => rowActions(r).some(Boolean))
              ? [
                  {
                    key: 'ops',
                    title: D.run.cols.actions,
                    width: 104,
                    render: (_: unknown, r: PlanRow) => (
                      <RowActions max={2} actions={rowActions(r)} />
                    ),
                  },
                ]
              : []),
          ]}
          {...table}
          query={LOADED}
          empty={{ title: D.run.empty, description: D.run.emptyDesc }}
        />
      )}

      {dialog}

      <FormDrawer
        open={attemptsItem !== null}
        title={
          attemptsItem
            ? D.detail.attemptsTitle(
                attemptsItem.serviceName,
                formatTarget(attemptsItem, attemptsItem.serviceName),
              )
            : ''
        }
        onClose={() => setAttemptsItem(null)}
        onSubmit={() => setAttemptsItem(null)}
        readOnly
      >
        <DataTable
          variant="inset"
          columns={[
            {
              key: 'no',
              title: D.detail.attemptCols.no,
              width: 84,
              render: (_, a) => D.detail.attemptNoLabel(a.attemptNo),
            },
            {
              key: 'st',
              title: D.detail.attemptCols.status,
              width: 112,
              render: (_, a) => <Status domain="execution" value={a.status} />,
            },
            {
              key: 'start',
              title: D.detail.attemptCols.startedAt,
              width: TIME_WIDTH,
              render: (_, a) => <Time value={a.startedAt} />,
            },
            {
              key: 'end',
              title: D.detail.attemptCols.finishedAt,
              width: TIME_WIDTH,
              render: (_, a) => <Time value={a.finishedAt} />,
            },
            {
              key: 'msg',
              title: D.detail.attemptCols.message,
              optional: true,
              ellipsis: true,
              render: (_, a) => (a.message ? <LongValue text={a.message} /> : msg.common.empty),
            },
          ]}
          data={attemptsItem?.attempts ?? []}
          rowKey={(a) => String(a.attemptNo)}
          query={LOADED}
          empty={{ title: msg.common.empty }}
        />
      </FormDrawer>
    </div>
  )
}

// ───────────── 服务调测 ─────────────

// 只显示结构化的检查名称与结论，不展示执行端的原始消息或地址。
function checkRemark(item: PlanRow) {
  if (item.action === 'skip' || item.action === 'remove') return remarkText(item)
  if (item.checkStatus === 'failed') {
    const check = checkEntries(item).find((c) => !c.passed && c.name.trim())
    return check
      ? D.verify.failedCheck(check.name.trim(), check.reason)
      : D.accept.summary.checksFailed
  }
  if (['waived', 'skipped'].includes(item.checkStatus) && item.waiveReason) return item.waiveReason
  return item.remark
}

// 失败汇总覆盖整个工程。表格保留当前分层，未在汇总中列出的原因直接换行。
function useResults(items: PlanRow[], visible: PlanRow[], checking: boolean) {
  return useMemo(() => {
    const failed = (r: PlanRow) => (checking ? checkState(r) : r.hexState) === 'err'
    const failures = items.filter(failed).map((r) => ({
      id: r.id,
      name: r.target ? `${r.serviceName} ${r.target}` : r.serviceName,
      reason: checking ? checkRemark(r) : r.remark,
    }))
    const told = toldFailures(failures)
    const note: Column<PlanRow> = {
      ...planNote,
      render: (_, r) => {
        const value = checking
          ? told.has(r.id)
            ? undefined
            : checkRemark(r)
          : told.has(r.id)
            ? r.source
            : remarkText(r)
        return failed(r) && value ? (
          <span className="block whitespace-normal py-1 text-destructive [overflow-wrap:anywhere]">
            {value}
          </span>
        ) : (
          <OneLine value={value} />
        )
      },
    }
    const ordered = failures.length
      ? [...visible].sort((a, b) => Number(failed(b)) - Number(failed(a)))
      : visible
    return { failures, ordered, note }
  }, [items, visible, checking])
}

function CheckDetail({
  item,
  close,
  env,
  versionId,
}: {
  item?: PlanRow
  env: string
  versionId: string
  close: () => void
}) {
  const checks = checkEntries(item)
  return (
    <FormDrawer
      title={D.verify.details}
      open={!!item}
      size={480}
      readOnly
      onSubmit={() => {}}
      onClose={close}
    >
      {item && (
        <div className="flex flex-col gap-4">
          <DescriptionList
            columns={1}
            items={[
              { label: D.run.cols.service, value: item.serviceName },
              { label: D.run.cols.target, value: item.target },
              { label: D.run.cols.check, value: checkResult(item) },
              { label: D.run.cols.remark, value: checkRemark(item) || msg.common.empty },
            ]}
          />
          {item.action !== 'remove' && (
            <TextLink
              to={serviceHref(env, item.toVersionId || versionId, 'checks', item.serviceName)}
            >
              {D.run.viewChecks}
            </TextLink>
          )}
          {item.action !== 'skip' &&
            item.action !== 'remove' &&
            checks.map((c, index) => {
              const ms = Number.isFinite(c.latencyMs) && c.latencyMs >= 0 ? c.latencyMs : null
              return (
                <DescriptionList
                  key={index}
                  columns={1}
                  items={[
                    { label: D.precheck.cols.category, value: c.name },
                    {
                      label: D.precheck.cols.status,
                      value: c.passed ? msg.status.check.passed : msg.status.check.failed,
                    },
                    !c.passed && !!c.reason && { label: D.run.cols.remark, value: c.reason },
                    {
                      label: D.run.cols.duration,
                      value: formatMs(ms),
                    },
                  ]}
                />
              )
            })}
        </div>
      )}
    </FormDrawer>
  )
}

// 调测场景使用 execute，其他交付场景使用 verify。只消费详情返回的本工程计划项。
function useCheckView(items: PlanRow[], tier: string | undefined, all: PlanRow[]) {
  const { failures, ordered, note } = useResults(all, items, true)
  const [params, setParams] = useSearchParams()
  const [marked, setMarked] = useState<Set<string>>(new Set())
  const [detail, open] = useState('')
  const [focused, focus] = useState<string>()
  const selected = useMemo(
    () => new Set(items.filter((it) => marked.has(it.id)).map((it) => it.id)),
    [items, marked],
  )
  const current = all.find((it) => it.id === detail)
  const canSwitch = items.length >= 20
  const hex = canSwitch && params.get('view') === 'hex'
  const hidden = (params.get('hide') ?? '').split(',').filter(Boolean)
  function change(key: string, value: string) {
    const next = new URLSearchParams(params)
    if (key === 'view') focus(value ? undefined : ordered.find((it) => selected.has(it.id))?.id)
    if (value) next.set(key, value)
    else next.delete(key)
    setParams(next, { replace: true })
  }

  const switcher = canSwitch && (
    <ViewSwitch hex={hex} onChange={(on) => change('view', on ? 'hex' : '')} />
  )
  const table = {
    ...useResultPage(ordered, tier, focused),
    selection: canSwitch
      ? {
          selected: [...selected],
          actions: [],
          onChange: (keys: React.Key[]) => setMarked(new Set(keys.map(String))),
        }
      : undefined,
  }
  const grid = hex && (
    <CheckGrid
      items={items}
      hidden={hidden}
      onHidden={(values) => change('hide', values.join(','))}
      selected={selected}
      onSelect={setMarked}
      onOpen={(it) => open(it.id)}
      ariaLabel={D.verify.details}
    />
  )
  return {
    grid,
    table,
    switcher,
    failures,
    note,
    open,
    current,
  }
}

function VerifyStep({
  env,
  project,
  canExec,
  tier,
}: Pick<StepBodyProps, 'env' | 'project' | 'canExec' | 'tier'>) {
  const dialing = project.scenario === 'dialingTest'
  const items = useMemo(() => planRows(project), [project])
  const { filtered } = usePlanTier(items, tier)
  const checks = useCheckView(filtered, tier, items)
  const { actionFor, dialog } = usePlanItemActions(env, project, canExec, items)
  const summary = tier ? checkSummary(filtered) : project.summary
  const rate = verifyPassRate(summary)

  return (
    <div className="flex flex-col gap-4">
      <FailureNotice items={checks.failures} onSelect={checks.open} />
      {dialing && <PlanWarnings project={project} />}
      {items.length > 0 && (
        <SegmentBar
          parts={checkParts(summary)}
          extra={
            <>
              {rate && <Hint>{D.verify.passRate(rate, !!summary?.checksUnconfigured)}</Hint>}
              <TextLink to={planServices(env, 'checks', project.targetVersionId, items)}>
                {D.run.viewChecks}
              </TextLink>
              {checks.switcher}
            </>
          }
        />
      )}
      {checks.switcher && <Hint>{D.verify.markHint}</Hint>}
      <CheckDetail
        env={env}
        versionId={project.targetVersionId}
        item={checks.current}
        close={() => checks.open('')}
      />
      {dialog}
      {checks.grid || (
        <DataTable<PlanRow>
          variant="inset"
          columns={[
            planColumns.service,
            planColumns.check,
            durationColumn(true, project.status),
            checks.note,
            {
              key: 'ops',
              title: D.run.cols.actions,
              width:
                canExec && (projectAllows(project, 'waive') || projectAllows(project, 'skip'))
                  ? 96
                  : 72,
              render: (_, r) => (
                <RowActions
                  actions={[
                    { key: 'detail', label: msg.common.detail, onClick: () => checks.open(r.id) },
                    r.action === 'check' && actionFor(r, 'skip'),
                    r.checkStatus === 'failed' && actionFor(r, 'waive'),
                  ]}
                />
              ),
            },
          ]}
          {...checks.table}
          query={LOADED}
          empty={{ title: D.run.empty }}
        />
      )}
    </div>
  )
}

// ───────────── 验收报告与签收 ─────────────

function AcceptStep({
  env,
  project,
  canExec,
  main,
}: {
  env: string
  project: DeliveryProject
  canExec: boolean
  main: boolean
}) {
  const confirm = useConfirm()
  const [signOpen, setSignOpen] = useState(false)
  const report = useAcceptanceReport(env, project)
  const accept = useProjectAction(
    env,
    project.id,
    () => executeProjectAction(env, project.id, 'accept'),
    {
      invalidate: [deliveryKeys.report(env, project.id), deliveryKeys.projects(env)],
      errorToast: false,
      success: D.detail.actionDone.accept,
    },
  )
  const sum = project.summary
  const manualOnly = executionPlan(project).manualOnly
  // 还没验收时先列出要验收的明细，没成功的排最前
  const pending = useMemo(() => {
    const bad = (r: PlanRow) => Number(r.hexState === 'err' || checkState(r) === 'err')
    return planRows(project).sort((a, b) => bad(b) - bad(a))
  }, [project])
  const canAccept = !!sum?.canAccept && canExec && projectAllows(project, 'accept')
  // 报告签收是验收后独立的接口，只补充签收信息，不再更改已封存的工程。
  const canSign =
    canExec &&
    project.status === 'accepted' &&
    !!report.data &&
    !report.error &&
    !report.data.signedBy &&
    !report.data.signedAt

  return (
    <div className="flex flex-col gap-4">
      {/* 这一步做什么已经写在卡片头；提示条只在还不能验收时说明差什么 */}
      {sum?.acceptBlocker && !projectReadOnly(project) && (
        <Notice type="warning">{D.accept.blocker(sum.acceptBlocker)}</Notice>
      )}

      {/* 汇总数直接排在卡片上，不画成一排小框（D39） */}
      {sum && (
        <Figures
          items={[
            { label: D.accept.summary.total, value: sum.totalItems },
            // 只做调测的工程没有部署结果，不写“成功 0”
            sum.executableItems > 0 && {
              label: D.accept.summary.succeeded,
              value: sum.succeededItems,
            },
            sum.executableItems > 0 &&
              !manualOnly && {
                label: D.accept.summary.failed,
                value: sum.failedItems,
                tone: 'error',
              },
            sum.cancelledItems > 0 && {
              label: msg.status.execution.cancelled,
              value: sum.cancelledItems,
            },
            // 不变的项没有执行，单独列出来，几个数加起来才等于计划项
            sum.skippedItems > 0 && {
              label: D.accept.summary.unchanged,
              value: sum.skippedItems,
            },
            sum.unconfirmedItems > 0 && {
              label: msg.status.execution.unconfirmed,
              value: sum.unconfirmedItems,
              tone: 'warning',
            },
            sum.executableItems > 0 && {
              label: D.accept.summary.waived,
              value: sum.waivedItems,
            },
            ...checkFacts(sum),
          ]}
        />
      )}

      {canAccept && (
        <StepActions>
          <Button
            variant={main ? 'default' : 'outline'}
            loading={accept.isPending}
            onClick={() =>
              void confirm({
                title: D.accept.acceptTitle(project.name),
                content: D.accept.acceptBody,
                okText: D.accept.accept,
                onOk: () => accept.mutateAsync(),
              })
            }
          >
            {D.accept.accept}
          </Button>
        </StepActions>
      )}
      {canSign && (
        <StepActions>
          <Button variant={main ? 'default' : 'outline'} onClick={() => setSignOpen(true)}>
            {D.accept.signoff}
          </Button>
        </StepActions>
      )}

      {report.error ? (
        <ErrorState error={report.error} onRetry={() => void report.refetch()} />
      ) : report.isLoading ? (
        <Loading rows={2} />
      ) : report.data ? (
        <AcceptanceReportView report={report.data} />
      ) : (
        <>
          {project.status !== 'accepted' && (
            <AcceptanceItems env={env} id={project.id} rows={pending} />
          )}
          <WaiverTable env={env} scenario={project.scenario} rows={project.waivers ?? []} />
        </>
      )}

      {signOpen && canSign && (
        <SignoffModal env={env} projectId={project.id} onClose={() => setSignOpen(false)} />
      )}
    </div>
  )
}

function SignoffModal({
  env,
  projectId,
  onClose,
}: {
  env: string
  projectId: string
  onClose: () => void
}) {
  const client = useQueryClient()
  const [form] = Form.useForm<SignoffRequest>()
  const submitting = useRef(false)
  const report = deliveryKeys.report(env, projectId)
  const ledgers = [deliveryKeys.envLedger(env), deliveryKeys.platformLedger()]
  const sign = useAction(
    async (values: SignoffRequest) => {
      try {
        return await signoffAcceptanceReport(env, projectId, {
          signedBy: values.signedBy.trim(),
          signoffNote: values.signoffNote?.trim() || undefined,
        })
      } catch (err) {
        // 另一位操作员可能已签收，或者写入后连接中断。先回读报告，不自动重发。
        if (!isApiError(err) || err.fieldErrors.length === 0) {
          await Promise.all(
            [report, ...ledgers].map((queryKey) => client.invalidateQueries({ queryKey })),
          )
        }
        throw err
      }
    },
    {
      form,
      errorToast: false,
      success: D.accept.signed,
      invalidate: [report, deliveryKeys.project(env, projectId), ...ledgers],
      onSuccess: onClose,
    },
  )
  return (
    <FormModal
      open
      title={D.accept.signoff}
      submitText={D.accept.signoff}
      submitting={sign.isPending}
      onClose={() => {
        if (!submitting.current) onClose()
      }}
      onSubmit={() => form.submit()}
      error={sign.error ? errorContent(sign.error) : undefined}
    >
      <Form
        form={form}
        onFinish={(values) => {
          if (submitting.current) return
          submitting.current = true
          sign.mutate(values, {
            onSettled: () => {
              submitting.current = false
            },
          })
        }}
      >
        <Form.Item
          name="signedBy"
          label={D.accept.signedBy}
          rules={[{ required: true, whitespace: true, message: D.accept.signedByRequired }]}
        >
          <Input maxLength={128} />
        </Form.Item>
        <Form.Item name="signoffNote" label={D.accept.signoffNote}>
          <Textarea rows={3} maxLength={500} />
        </Form.Item>
      </Form>
    </FormModal>
  )
}
