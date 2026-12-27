// 交付工程步骤工作台右侧内容（页面设计「工程详情」）：按当前步骤键渲染场景确认、脚本核对、现场规划、部署前检查、分层部署、服务调测和验收报告。
import { useEffect, useId, useMemo, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import type { SignoffRequest } from '@/api/schema'
import { useAction } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { Link, useNavigate, useSearchParams } from '@/lib/router'

import { msg } from '@/i18n'
import { HexGrid, HexLegend, hexSizeFor, hexStates, type HexGroup } from '@/domain/Hex/HexGrid'
import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { outsideDependencies, type ProjectScope } from '../projectScope'
import L from '../planMessages.json'
import { useProjectAction } from '../projectActions'
import {
  acceptanceSignoffItems,
  AcceptanceReportExportButton,
  AcceptanceReportSnapshot,
} from './AcceptanceReportSnapshot'
import { BindingHosts } from './BindingHosts'
import { VersionScripts } from './VersionScripts'
import { planItemExpansion } from './PlanItemDetails'
import { VersionPrecheck } from './VersionPrecheck'
import { enc } from '@/lib/request/client'
import {
  deliveryKeys,
  executeProjectAction,
  registerVersionArtifacts,
  signoffAcceptanceReport,
  useAcceptanceReport,
  useLiveInventory,
  useRemovalEligibility,
  useProductVersion,
  useDynamicGroupOptions,
  useSitePlan,
  type DeliveryProject,
  type PlanItem,
} from '../api'
import {
  acceptanceVersion,
  awaitingManualRemoval,
  findDownstreamServices,
  findStepNode,
  projectAllows,
  projectPrechecks,
  projectReadOnly,
  planProgress,
  planRows,
  tierOrder,
  verifyPassRate,
  type PlanRow,
} from '../util'
import s from '../delivery.module.css'
import {
  Button,
  Checkbox,
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  Duration,
  EmptyState,
  ErrorState,
  errorContent,
  Form,
  FormDrawer,
  FormModal,
  Hint,
  Input,
  LOADED,
  Mono,
  Notice,
  Person,
  ReasonModal,
  RowActions,
  SearchInput,
  SectionTitle,
  SegmentBar,
  Segmented,
  Status,
  StatusDot,
  Tag,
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
  requestedItem?: string
  canWrite: boolean
  canExec: boolean
  canRegisterScript: boolean
  /** 卡片头没有工程级主按钮（重试失败项、开始执行）时，步骤自己的提交动作用主按钮；一个视图只有一个主按钮 */
  primaryFree?: boolean
}

export function ProjectStepBody({
  scope,
  env,
  project,
  stepKey,
  requestedItem,
  canWrite,
  canExec,
  canRegisterScript,
  primaryFree = true,
}: StepBodyProps) {
  const writable = !projectReadOnly(project)
  const main = primaryFree ? 'primary' : 'default'
  if (stepKey === 'scene_confirm') {
    return (
      <SceneConfirmStep
        scope={scope}
        env={env}
        project={project}
        canWrite={canWrite && projectAllows(project, 'plan')}
        main={main}
      />
    )
  }
  if (stepKey === 'version_scripts') {
    return (
      <VersionScriptsStep
        env={env}
        project={project}
        canRegister={canRegisterScript && writable}
        canWrite={canWrite && writable}
        main={main}
      />
    )
  }
  if (stepKey === 'site_plan_params') {
    return <SitePlanVerifyStep env={env} project={project} />
  }
  if (stepKey === 'precheck' || stepKey === 'prepare') {
    return (
      <PrecheckStep
        scope={scope}
        env={env}
        project={project}
        canWrite={canWrite}
        canExec={canExec}
      />
    )
  }
  if (stepKey === 'verify') {
    return <VerifyStep env={env} project={project} canExec={canExec} main={main} />
  }
  if (stepKey === 'accept') {
    return <AcceptStep env={env} project={project} canExec={canExec} main={main} />
  }
  return (
    <DeployRunStep
      checking={stepKey === 'execute' && project.scenario === 'dialingTest'}
      env={env}
      project={project}
      canExec={canExec}
      requestedItem={requestedItem}
    />
  )
}

// ───────────── 1. 场景确认 ─────────────

type MainType = 'primary' | 'default'

function SceneConfirmStep({
  env,
  project,
  canWrite,
  scope,
  main,
}: Pick<StepBodyProps, 'env' | 'project' | 'canWrite' | 'scope'> & { main: MainType }) {
  const rollback = project.scenario === 'rollback'
  const version = useProductVersion(
    rollback && project.targetVersion ? undefined : project.targetVersionId || undefined,
  )
  const inventory = useLiveInventory(
    env,
    project.product,
    '',
    rollback && !projectReadOnly(project),
  )
  const [search, setSearch] = useState('')
  const groupId = useId()
  const allNames = useMemo(
    () => (version.data?.services ?? []).map((sv) => sv.name),
    [version.data],
  )
  const saved = project.selectedServices
  const selected = scope.draft ?? (saved?.length ? saved : allNames)
  const editable = canWrite && !project.readOnly && !project.planFrozen
  const hasAll = allNames.length > 0 && allNames.every((name) => selected.includes(name))
  const missing = outsideDependencies(
    (version.data?.services ?? [])
      .filter((sv) => selected.includes(sv.name))
      .map((sv) => ({ serviceName: sv.name, dependsOn: sv.dependsOn })),
  )

  const grouped = useMemo(() => {
    const kw = search.trim().toLowerCase()
    const map = new Map<string, string[]>()
    for (const sv of version.data?.services ?? []) {
      if (kw && !sv.name.toLowerCase().includes(kw)) continue
      const tier = sv.tier || 'M2'
      const arr = map.get(tier) ?? []
      arr.push(sv.name)
      map.set(tier, arr)
    }
    return [...map.entries()].sort((a, b) => tierOrder(a[0]) - tierOrder(b[0]))
  }, [version.data, search])

  const toggle = (name: string) => {
    const set = new Set(selected)
    if (set.has(name)) set.delete(name)
    else set.add(name)
    scope.select([...set])
  }

  if (rollback && projectReadOnly(project)) {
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
            render: (_, r) => <Mono>{r.fromVersion || msg.common.empty}</Mono>,
          },
          {
            key: 'to',
            title: D.scene.rollbackCols.target,
            width: 104,
            render: (_, r) => <Mono>{r.targetVersion || msg.common.empty}</Mono>,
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
  if (rollback) {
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
        <Notice type="info">{D.scene.rollbackIntro}</Notice>
        <DataTable
          variant="inset"
          columns={[
            { key: 'svc', title: D.scene.rollbackCols.service, dataIndex: 'serviceName' },
            {
              key: 'tgt',
              title: D.run.cols.target,
              render: (_, r) => <OneLine mono value={r.targetKey} />,
            },
            {
              key: 'cur',
              title: D.scene.rollbackCols.current,
              width: 104,
              render: (_, r) => <Mono>{r.version}</Mono>,
            },
            {
              key: 'to',
              title: D.scene.rollbackCols.target,
              width: 104,
              render: (_, r) => <Mono>{r.rollbackTo}</Mono>,
            },
          ]}
          data={rows}
          rowKey={instanceKey}
          query={inventory}
          empty={{ title: D.scene.rollbackNone }}
        />
        {canWrite && !project.readOnly && (
          <div className="flex flex-wrap items-center justify-end gap-2">
            <Button
              variant={main ? 'default' : 'outline'}
              loading={scope.generating}
              disabled={scope.blocked}
              onClick={scope.plan}
            >
              {D.detail.actions.plan}
            </Button>
          </div>
        )}
      </div>
    )
  }

  return (
    <div className="flex flex-col gap-4">
      <Notice type="info">
        {D.scene.intro}
        {!saved?.length && scope.draft === null && <div>{L.defaultScope}</div>}
      </Notice>
      {scope.notice && (
        <Notice
          type={scope.error ? 'error' : 'info'}
          action={
            editable &&
            !scope.busy && (
              <Button variant="outline" size="sm" onClick={() => scope.select(null)}>
                {L.restore}
              </Button>
            )
          }
        >
          {scope.notice}
        </Notice>
      )}
      {missing.length > 0 && !projectReadOnly(project) && (
        <Notice type="warning" title={L.missingDraft}>
          {missing.map(({ name, deps }) => (
            <div key={name}>
              {name} {L.requires} {deps.join(msg.common.listSep)}
            </div>
          ))}
        </Notice>
      )}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <SearchInput value={search} onChange={setSearch} placeholder={D.scene.search} />
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-13 text-muted-foreground">
            {D.scene.selected(selected.length, allNames.length)}
          </span>
          {editable && allNames.length > 0 && (
            <Button
              variant="outline"
              disabled={scope.busy}
              onClick={() => scope.select(hasAll ? [] : allNames)}
            >
              {hasAll ? L.clearAll : D.scene.selectAll}
            </Button>
          )}
        </div>
      </div>

      {/* 层级是分组，不在卡片里再套一层框（D39）：组名和说明一行，下面是勾选项 */}
      {grouped.length === 0 ? (
        <EmptyState title={D.scene.noServices} />
      ) : (
        grouped.map(([tier, names]) => (
          <div
            key={tier}
            role="group"
            aria-labelledby={`${groupId}-${tier}`}
            className="flex flex-col gap-2"
          >
            <div id={`${groupId}-${tier}`}>
              <span className="font-medium">{tier}</span>{' '}
              <Hint>{D.scene.tierDesc[tier] ?? ''}</Hint>
            </div>
            <div className="grid grid-cols-[repeat(auto-fill,minmax(14rem,1fr))] gap-2">
              {names.map((name) => (
                <Checkbox
                  key={name}
                  disabled={!editable || scope.busy}
                  checked={selected.includes(name)}
                  onChange={() => toggle(name)}
                >
                  {name}
                </Checkbox>
              ))}
            </div>
          </div>
        ))
      )}

      {canWrite && !project.readOnly && (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="text-13 text-muted-foreground">
            {selected.length > 0 && D.scene.consequence(selected.length)}
          </span>
          <div className="flex flex-wrap items-center gap-2">
            {editable && allNames.length > 0 && (
              <Button
                variant="outline"
                loading={scope.saving}
                disabled={!selected.length || scope.busy}
                onClick={() => scope.persist(selected)}
              >
                {D.scene.save}
              </Button>
            )}
            <Button
              variant={main ? 'default' : 'outline'}
              loading={scope.generating}
              disabled={scope.blocked}
              onClick={scope.plan}
            >
              {D.detail.actions.plan}
            </Button>
          </div>
        </div>
      )}
    </div>
  )
}

// ───────────── 2. 版本脚本与制品核对 ─────────────

function VersionScriptsStep({
  env,
  project,
  canRegister,
  canWrite,
  main,
}: {
  env: string
  project: DeliveryProject
  main: MainType
  canRegister: boolean
  canWrite: boolean
}) {
  const perms = usePermissions(env)
  const versionId = project.targetVersionId
  const regArtifacts = useProjectAction(
    env,
    project.id,
    () => registerVersionArtifacts(env, versionId),
    {
      invalidate: [deliveryKeys.versionScripts(env, versionId)],
      success: D.scripts.registeredArtifacts,
    },
  )

  return (
    <VersionScripts
      env={env}
      versionId={versionId}
      projectId={project.id}
      canRegister={canRegister}
      primary={main === 'primary'}
      artifacts={
        canWrite &&
        canRegister &&
        !!versionId &&
        perms.has('ops.software:write') && (
          <Button
            variant="outline"
            loading={regArtifacts.isPending}
            onClick={() => regArtifacts.mutate()}
          >
            {D.scripts.registerArtifacts}
          </Button>
        )
      }
    />
  )
}

// ───────────── 3. 现场规划与参数核对 ─────────────

function SitePlanVerifyStep({ env, project }: { env: string; project: DeliveryProject }) {
  const plan = useSitePlan(
    env,
    project.product,
    project.targetVersionId,
    !!project.product || !!project.targetVersionId,
  )
  const groups = useDynamicGroupOptions(env)
  const errors = plan.data?.validationErrors ?? []

  return (
    <div className="flex flex-col gap-4">
      {/* 问题清单写在提示条里，不另起一个框 */}
      <Notice
        type={errors.length > 0 ? 'warning' : 'success'}
        title={errors.length > 0 ? D.sitePlan.errors : undefined}
        action={<Link to={envHref(env, 'delivery/params')}>{D.sitePlan.openParams}</Link>}
      >
        {errors.length > 0 ? errors.map((e, i) => <div key={i}>{e}</div>) : D.sitePlan.allGood}
      </Notice>
      <DataTable
        variant="inset"
        columns={[
          { key: 'svc', title: D.sitePlan.cols.service, dataIndex: 'serviceName' },
          {
            key: 'env',
            title: D.sitePlan.cols.target,
            width: 120,
            render: (_, r) =>
              r.targetEnvironment ? <Tag>{r.targetEnvironment}</Tag> : msg.common.empty,
          },
          {
            key: 'hosts',
            title: D.sitePlan.cols.hosts,
            render: (_, r) => (
              <BindingHosts
                binding={r}
                groupName={(id) => groups.data?.find((g) => g.id === id)?.name}
              />
            ),
          },
          {
            key: 'rep',
            title: D.sitePlan.cols.replicas,
            width: 96,
            align: 'right',
            dataIndex: 'replicas',
          },
          {
            key: 'port',
            title: D.sitePlan.cols.port,
            width: 96,
            align: 'right',
            render: (_, r) => (r.port ? <Mono>{String(r.port)}</Mono> : msg.common.empty),
          },
        ]}
        data={plan.data?.bindings ?? []}
        rowKey={(r) => r.id || r.serviceName}
        query={plan}
        empty={{ title: D.sitePlan.noBinding }}
      />
    </div>
  )
}

// ───────────── 4. 部署前检查与计划预览 ─────────────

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

function checkResult(item: PlanItem) {
  // 跳过项和已下线实例由后端直接置 passed，没有实际调测。
  if (item.action === 'skip' || item.action === 'remove') return msg.common.empty
  return <Status domain="check" value={item.checkStatus} />
}

/** 单元格单行（DESIGN.md「表格」）：放不下省略，悬停看全文。 */
function OneLine({ value, mono }: { value?: string; mono?: boolean }) {
  if (!value) return <>{msg.common.empty}</>
  return <span title={value}>{mono ? <Mono>{value}</Mono> : value}</span>
}

// 步骤内容里的结果表没有列设置：默认列要在 1280 宽的右栏（约 700）里放得下，其余信息放进展开行或详情
const targetColumn: Column<PlanRow> = {
  key: 'tgt',
  title: D.run.cols.target,
  width: 136,
  render: (_, r) => <OneLine mono value={r.target} />,
}

// 服务和目标合在一列：目标用辅助色跟在服务名后面（DESIGN.md「表格」），给“说明”留出宽度
const planColumns: Column<PlanRow>[] = [
  {
    key: 'svc',
    title: D.run.cols.serviceTarget,
    label: D.run.cols.serviceTarget,
    render: (_, r) => (
      <span title={r.target ? `${r.serviceName} ${r.target}` : r.serviceName}>
        {r.serviceName}
        {r.target && (
          <>
            {' '}
            <Hint>{r.target}</Hint>
          </>
        )}
      </span>
    ),
  },
  {
    key: 'planAction',
    title: D.run.cols.action,
    width: 64,
    render: (_, r) => <Tag>{r.actionLabel}</Tag>,
  },
  {
    key: 'ex',
    title: D.run.cols.exec,
    width: 104,
    render: (_, r) => <StatusDot tone={r.tone}>{r.label}</StatusDot>,
  },
]

/** 版本变化“1.0.0 → 1.1.0”；首次安装只写目标版本。 */
const versionChange = (r: PlanRow) =>
  r.fromVersion && r.targetVersion && r.fromVersion !== r.targetVersion
    ? D.precheck.versionChange(r.fromVersion, r.targetVersion)
    : r.targetVersion || r.fromVersion || ''

// 下线项的版本和脚本始终和主机一起保留：来源和说明连成一行，悬停看全文
// D-11：有计划问题、还没跳过的行。
const openIssue = (r: PlanRow) =>
  !!r.planIssue && r.executionStatus !== 'skipped' && r.action !== 'skip' && !r.waived
const remarkText = (r: PlanRow) => [r.source, r.remark].filter(Boolean).join(msg.common.titleSep)
const planNote: Column<PlanRow> = {
  key: 'remark',
  title: D.run.cols.remark,
  render: (_, r) => <OneLine value={remarkText(r)} />,
}

function PrecheckStep({
  env,
  project,
  canWrite,
  canExec,
  scope,
}: Pick<StepBodyProps, 'env' | 'project' | 'canWrite' | 'canExec' | 'scope'>) {
  const readOnly = projectReadOnly(project)
  // 现场检查与单项豁免属于 site 接口，工程尚未具备 start 时也需要能做检查。
  const canCheck =
    !scope.blocked &&
    canExec &&
    ['plan', 'replan', 'start', 'retry'].some((action) => projectAllows(project, action))
  const { targets, missing } = projectPrechecks(project)
  // latest 只能说明上次的检查情况。有效期和输入变化由工程门控判定，不在浏览器里计算。
  const gate =
    findStepNode(project.stepTree ?? [], 'precheck') ??
    findStepNode(project.stepTree ?? [], 'prepare')
  const rows = useMemo(() => planRows(project), [project])
  const unchanged = rows.filter((r) => r.status === 'unchanged').length
  const skipped = rows.filter((r) => r.status === 'skipped').length

  const intro = canCheck && !missing.length && targets.length > 0
  const defaultScope =
    !readOnly &&
    !project.selectedServices?.length &&
    scope.draft === null &&
    project.scenario !== 'rollback'
  // 分批策略按服务给出：放进计划行的展开内容，不在表格上方另排一片文字
  const policies = useMemo(
    () => new Map((project.rolloutPolicies ?? []).map((rp) => [rp.serviceName, rp.summary])),
    [project.rolloutPolicies],
  )
  const expansion = useMemo(
    () =>
      planItemExpansion((row) => {
        const policy = policies.get(row.serviceName)
        return [
          {
            label: L.dependency,
            value: [...new Set(row.dependsOn)].join(msg.common.listSep) || msg.common.empty,
          },
          {
            label: D.precheck.planCols.diff,
            value: (row.diffCategories ?? []).join(msg.common.listSep) || msg.common.empty,
          },
          {
            label: D.precheck.planCols.script,
            value: row.scriptName ? <Mono>{row.scriptName}</Mono> : msg.common.empty,
          },
          ...(policy ? [{ label: D.precheck.rollout, value: policy }] : []),
        ]
      }),
    [policies],
  )

  return (
    <div className="flex flex-col gap-4">
      {(intro || defaultScope) && (
        <Notice type="info">
          {intro && D.precheck.intro}
          {intro && defaultScope && <br />}
          {defaultScope && L.defaultScope}
        </Notice>
      )}
      <SectionTitle
        extra={
          canWrite && projectAllows(project, 'plan') ? (
            <Button
              variant="outline"
              size="sm"
              loading={scope.generating}
              disabled={scope.blocked}
              onClick={scope.plan}
            >
              {D.detail.actions.plan}
            </Button>
          ) : undefined
        }
      >
        {D.precheck.planPreview}
      </SectionTitle>
      {project.planDigest && (
        <DescriptionList
          columns={4}
          items={[
            { label: D.precheck.digest, value: <CopyText value={project.planDigest} /> },
            {
              label: D.precheck.executable,
              value:
                project.summary?.executableItems ??
                rows.filter((r) => r.action !== 'skip' && r.action !== 'check').length,
            },
            { label: D.run.action.skip, value: unchanged },
            { label: D.run.exec.skipped, value: skipped },
          ]}
        />
      )}
      <PlanWarnings project={project} />
      {rows.some(openIssue) && (
        <Notice type="error">{D.precheck.planIssueNotice(rows.filter(openIssue).length)}</Notice>
      )}
      {(project.reinstallItems ?? []).length > 0 && (
        <Notice type="warning">
          {D.detail.reinstallNotice(
            (project.reinstallItems ?? []).length,
            project.reinstallItems ?? [],
          )}
        </Notice>
      )}
      <DataTable<PlanRow>
        variant="inset"
        expansion={expansion}
        columns={[
          // 顺序列放得下列头两个字；状态列在这张表里收窄 8，总宽仍在右栏里放得下
          { key: 'seq', title: D.precheck.planCols.seq, width: 56, dataIndex: 'seq' },
          planColumns[0],
          planColumns[1],
          {
            key: 'ver',
            title: D.precheck.planCols.version,
            width: 136,
            render: (_, r) => <OneLine mono value={versionChange(r)} />,
          },
          { ...planColumns[2], width: 96 },
          // 计划预览要看得到每一项会执行哪个脚本：没有其他说明时写“执行脚本 …”
          {
            ...planNote,
            title: D.precheck.planCols.reason,
            render: (_, r) =>
              openIssue(r) ? (
                <span className="text-destructive">
                  <OneLine value={D.precheck.planIssue(r.planIssue ?? '')} />
                </span>
              ) : (
                <OneLine
                  value={remarkText(r) || (r.scriptName ? D.precheck.scriptNote(r.scriptName) : '')}
                />
              ),
          },
        ]}
        data={rows}
        rowKey={(r) => r.id}
        query={LOADED}
        empty={{
          title: D.precheck.planEmpty,
          description: readOnly ? undefined : D.precheck.planEmptyDesc,
        }}
      />

      {!readOnly &&
        project.scenario === 'rollback' &&
        !missing.length &&
        !targets.length &&
        rows.length > 0 && <Notice type="info">{D.precheck.noTargets}</Notice>}
      {!readOnly &&
        targets.map((target, index) => (
          <VersionPrecheck
            key={target.versionId}
            env={env}
            projectId={project.id}
            versionId={target.versionId}
            label={D.precheck.versionResults(target.version, index + 1, targets.length)}
            blocked={
              !!gate?.gateReason &&
              !gate.gateSatisfied &&
              (targets.length === 1 ||
                gate.gateReason.includes(msg.common.withNote('', target.versionId)))
            }
            canExec={canCheck && !missing.length}
          />
        ))}
      {!readOnly && targets.length > 0 && <Hint>{D.precheck.notCheckedNote}</Hint>}
    </div>
  )
}

// ───────────── 5. 分层服务部署 ─────────────

function DeployRunStep({
  env,
  project,
  canExec,
  requestedItem,
  checking,
}: Pick<StepBodyProps, 'env' | 'project' | 'canExec' | 'requestedItem'> & { checking: boolean }) {
  const [, setParams] = useSearchParams()
  const marker = useId()
  const navigate = useNavigate()
  const [tier, setTier] = useState('ALL')
  const [view, setView] = useState<'table' | 'hex'>('table')
  const [hidden, setHidden] = useState<string[]>([])
  type ItemAction =
    'skip' | 'waive' | 'confirm-removed' | 'reconcile' | 'confirm-succeeded' | 'abandon-item'
  const [requested, setReasonModal] = useState<{ action: ItemAction; item: PlanItem } | null>(null)
  const [attemptsItem, setAttemptsItem] = useState<PlanItem | null>(null)

  const act = useProjectAction(
    env,
    project.id,
    ({ action, planItemId, text }: { action: string; planItemId?: string; text?: string }) =>
      executeProjectAction(env, project.id, action, { planItemId, reason: text }),
    {
      onSuccess: () => setReasonModal(null),
    },
  )

  const items = useMemo(() => planRows(project), [project])
  const filtered = useMemo(
    () => (tier === 'ALL' ? items : items.filter((i) => i.tier === tier)),
    [items, tier],
  )
  const checks = useCheckView(checking ? filtered : noChecks)
  const progress = useMemo(() => planProgress(filtered), [filtered])
  const manualOnly = awaitingManualRemoval(project)
  const manual = (r: PlanItem) =>
    r.action === 'remove' &&
    r.targetKind === 'host' &&
    !r.scriptName &&
    !r.waived &&
    r.executionStatus === 'pending_manual_confirm' &&
    r.envId === env &&
    r.projectId === project.id
  const row =
    requestedItem && canExec && !projectReadOnly(project) && project.envId === env
      ? items.find((r) => r.id === requestedItem && manual(r))
      : undefined
  const eligibility = useRemovalEligibility(env, project.id, row)
  const selected =
    eligibility.data && !eligibility.error && !eligibility.isFetching ? row : undefined
  const visible = selected && view === 'table' && (tier === 'ALL' || selected.tier === tier)
  useEffect(() => {
    if (!visible) return
    const target = document.getElementById(marker)
    target?.focus({ preventScroll: true })
    target?.scrollIntoView?.({ block: 'center', inline: 'nearest' })
  }, [visible, marker, requestedItem])
  const canAct = (item: PlanItem, action: ItemAction) => {
    if (
      !canExec ||
      projectReadOnly(project) ||
      item.waived ||
      item.envId !== env ||
      item.projectId !== project.id
    )
      return false
    switch (action) {
      case 'skip':
        return (
          projectAllows(project, action) &&
          item.action !== 'skip' &&
          ['pending', 'failed', 'cancelled', 'canceled'].includes(item.executionStatus)
        )
      case 'waive':
        return (
          projectAllows(project, action) &&
          (item.executionStatus === 'failed' || item.checkStatus === 'failed')
        )
      // 下线确认与核对状态是计划项命令，工程级 allowedActions 不枚举它们。
      case 'confirm-removed':
        return manual(item) && (requestedItem !== item.id || !!selected)
      default:
        return (
          item.executionStatus === 'unconfirmed' || item.executionStatus === 'manual_intervention'
        )
    }
  }
  // 事件刷新可能改变权限、计划或处理状态，提交理由前复核当前行。
  const reasonModal =
    requested &&
    items.some((item) => item.id === requested.item.id && canAct(item, requested.action))
      ? requested
      : null

  const hexGroups = useMemo<HexGroup[]>(() => {
    const map = new Map<string, HexGroup>()
    for (const it of filtered) {
      const k = it.tier || 'M2'
      const g = map.get(k) ?? { key: k, name: D.run.tier(k), items: [] }
      g.items.push({
        id: it.id,
        state: it.hexState,
        name: it.target ? msg.common.withNote(it.serviceName, it.target) : it.serviceName,
        why: [it.source, it.remark].filter(Boolean).join(msg.common.titleSep),
      })
      map.set(k, g)
    }
    return [...map.values()].sort((a, b) => tierOrder(a.key) - tierOrder(b.key))
  }, [filtered])

  const runCounts = Object.fromEntries(progress.map((p) => [p.state, p.count]))
  const runLabels = {
    ok: D.run.legend.ok,
    run: D.run.legend.run,
    err: D.run.legend.fail,
    wait: D.run.legend.pending,
    skip: D.run.exec.skipped,
    ...Object.fromEntries(progress.map((p) => [p.state, p.label])),
  }
  const toggle = (state: string) =>
    setHidden((prev) => (prev.includes(state) ? prev.filter((x) => x !== state) : [...prev, state]))
  // 顺序、模板和摘要在展开内容里；调测结果和耗时也放进去，表格只留放得下的列（说明一直可见：下线来源和跳过理由不能藏起来）
  const expansion = useMemo(
    () =>
      planItemExpansion((row) => [
        { label: D.run.cols.check, value: checkResult(row) },
        {
          label: D.run.cols.duration,
          value: <Duration seconds={row.durationMs ? Math.round(row.durationMs / 1000) : null} />,
        },
      ]),
    [],
  )

  return (
    <div className="flex flex-col gap-4">
      {requestedItem !== undefined && (
        <Notice
          type={selected || eligibility.isLoading ? 'info' : 'warning'}
          action={<Link to={envHref(env, 'home')}>{D.run.backHome}</Link>}
        >
          {!canExec
            ? D.run.itemDenied
            : eligibility.error
              ? D.run.itemCheckError
              : eligibility.isLoading
                ? msg.common.loading
                : selected
                  ? D.run.located(selected.serviceName, selected.targetKey)
                  : D.run.itemGone}
          {eligibility.error && (
            <Button variant="outline" size="sm" onClick={() => void eligibility.refetch()}>
              {msg.common.retry}
            </Button>
          )}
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
      {!manualOnly && !projectReadOnly(project) && tier !== 'ALL' && D.run.intro[tier] && (
        <Notice type="info">{D.run.intro[tier]}</Notice>
      )}
      <PlanWarnings project={project} />
      <DescriptionList
        columns={4}
        items={[
          checking
            ? {
                label: D.verify.passRate,
                value: verifyPassRate(project.summary) ?? msg.common.empty,
              }
            : {
                label: D.run.facts.mode,
                value: manualOnly
                  ? D.run.exec.pending_manual_confirm
                  : tier === 'M3'
                    ? D.run.mode.parallel
                    : D.run.mode.serial,
              },
          { label: D.run.facts.digest, value: <CopyText value={project.planDigest} /> },
          { label: D.run.facts.items, value: filtered.length },
          {
            label: D.run.facts.attempts,
            value: filtered.reduce((a, i) => a + (i.attemptCount ?? 0), 0),
          },
        ]}
      />
      {!checking && progress.length > 0 && (
        <SegmentBar parts={progress} legend={view === 'table'} />
      )}

      <div className="flex flex-wrap items-center justify-between gap-2">
        <Segmented
          size="sm"
          value={tier}
          onChange={(v) => setTier(String(v))}
          options={[
            { value: 'ALL', label: D.run.allTiers },
            { value: 'M1', label: 'M1' },
            { value: 'M2', label: 'M2' },
            { value: 'M3', label: 'M3' },
          ]}
        />
        {checking ? (
          checks.switcher
        ) : (
          <Segmented
            size="sm"
            value={view}
            onChange={(v) => setView(v as 'table' | 'hex')}
            options={[
              { value: 'table', label: D.precheck.viewTable },
              { value: 'hex', label: D.precheck.viewHex },
            ]}
          />
        )}
      </div>

      {checking && checks.drawer}
      {checking && checks.grid ? (
        checks.grid
      ) : !checking && view === 'hex' ? (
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
          expansion={checking ? undefined : expansion}
          columns={[
            ...(checking
              ? [
                  { key: 'svc', title: D.run.cols.service, dataIndex: 'serviceName' as const },
                  targetColumn,
                ]
              : planColumns),
            ...(checking
              ? [
                  {
                    key: 'ck',
                    title: D.run.cols.check,
                    width: 96,
                    render: (_: unknown, r: PlanRow) => checkResult(r),
                  },
                ]
              : []),
            planNote,
            {
              key: 'ops',
              title: D.run.cols.actions,
              width: checking ? 96 : 136,
              render: (_, r) => (
                <RowActions
                  max={checking ? 1 : 2}
                  actions={[
                    checking && {
                      key: 'check',
                      label: D.verify.details,
                      onClick: () => checks.open(r.id),
                    },
                    r.executionId
                      ? {
                          key: 'log',
                          label: D.run.log,
                          onClick: () =>
                            navigate(envHref(env, `ops/runs/${enc(r.executionId ?? '')}`)),
                        }
                      : false,
                    (r.attempts?.length ?? 0) > 0
                      ? {
                          key: 'attempts',
                          label: D.detail.attemptsAction,
                          onClick: () => setAttemptsItem(r),
                        }
                      : false,
                    canAct(r, 'reconcile')
                      ? {
                          key: 'reconcile',
                          label: D.detail.actions.reconcile,
                          onClick: () => setReasonModal({ action: 'reconcile', item: r }),
                        }
                      : false,
                    canAct(r, 'confirm-succeeded')
                      ? {
                          key: 'confirmSucceeded',
                          label: D.detail.actions['confirm-succeeded'],
                          onClick: () => setReasonModal({ action: 'confirm-succeeded', item: r }),
                        }
                      : false,
                    canAct(r, 'abandon-item')
                      ? {
                          key: 'abandonItem',
                          label: D.detail.actions['abandon-item'],
                          danger: true,
                          onClick: () => setReasonModal({ action: 'abandon-item', item: r }),
                        }
                      : false,
                    canAct(r, 'confirm-removed')
                      ? {
                          key: 'confirmRemoved',
                          label: D.detail.actions['confirm-removed'],
                          onClick: () => setReasonModal({ action: 'confirm-removed', item: r }),
                        }
                      : false,
                    canAct(r, 'skip')
                      ? {
                          key: 'skip',
                          label: D.detail.actions.skip,
                          onClick: () => setReasonModal({ action: 'skip', item: r }),
                        }
                      : false,
                    canAct(r, 'waive')
                      ? {
                          key: 'waive',
                          label: D.detail.actions.waive,
                          onClick: () => setReasonModal({ action: 'waive', item: r }),
                        }
                      : false,
                  ]}
                />
              ),
            },
          ]}
          {...(checking ? checks.table : { data: filtered })}
          rowKey={(r) => r.id}
          rowClassName={(r) => (r.id === selected?.id ? s.locatedItem : '')}
          onRow={(r) =>
            r.id === selected?.id ? { id: marker, tabIndex: -1, 'aria-current': true } : {}
          }
          query={LOADED}
          empty={{ title: D.run.empty, description: D.run.emptyDesc }}
        />
      )}

      <ReasonModal
        open={reasonModal !== null}
        title={
          reasonModal
            ? reasonModal.action === 'skip'
              ? D.detail.skipTitle(reasonModal.item.serviceName)
              : reasonModal.action === 'confirm-removed'
                ? D.detail.confirmRemovedTitle(
                    reasonModal.item.serviceName,
                    reasonModal.item.targetKey,
                  )
                : reasonModal.action === 'reconcile'
                  ? D.detail.reconcileTitle(
                      reasonModal.item.serviceName,
                      reasonModal.item.targetKey,
                    )
                  : reasonModal.action === 'confirm-succeeded'
                    ? D.detail.confirmSucceededTitle(
                        reasonModal.item.serviceName,
                        reasonModal.item.targetKey,
                      )
                    : reasonModal.action === 'abandon-item'
                      ? D.detail.abandonItemTitle(
                          reasonModal.item.serviceName,
                          reasonModal.item.targetKey,
                        )
                      : D.detail.waiveTitle(reasonModal.item.serviceName)
            : ''
        }
        optional
        submitText={reasonModal ? D.detail.actions[reasonModal.action] : msg.common.ok}
        danger={reasonModal?.action === 'abandon-item'}
        submitting={act.isPending}
        onClose={() => setReasonModal(null)}
        onSubmit={(text) =>
          reasonModal &&
          !act.isPending &&
          act.mutate({ action: reasonModal.action, planItemId: reasonModal.item.id, text })
        }
      >
        {reasonModal?.action === 'skip' &&
          (() => {
            const downstream = findDownstreamServices(items, reasonModal.item.serviceName)
            return (
              <div className="flex flex-col gap-2">
                <p>{D.detail.skipBody}</p>
                {downstream.length > 0 && (
                  <Notice type="warning">{D.detail.skipDownstreamWarn(downstream)}</Notice>
                )}
              </div>
            )
          })()}
        {reasonModal?.action === 'waive' && <p>{D.detail.waiveBody}</p>}
        {reasonModal?.action === 'confirm-removed' && <p>{D.detail.confirmRemovedBody}</p>}
        {reasonModal?.action === 'reconcile' && <p>{D.detail.reconcileBody}</p>}
        {reasonModal?.action === 'confirm-succeeded' && <p>{D.detail.confirmSucceededBody}</p>}
        {reasonModal?.action === 'abandon-item' && <p>{D.detail.abandonItemBody}</p>}
      </ReasonModal>

      <FormDrawer
        open={attemptsItem !== null}
        title={
          attemptsItem
            ? D.detail.attemptsTitle(attemptsItem.serviceName, attemptsItem.targetKey)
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
              ellipsis: true,
              render: (_, a) => a.message || msg.common.empty,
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

// ───────────── 6. 服务调测 ─────────────

const noChecks: PlanRow[] = []
const checkLabels = {
  ok: D.precheck.status.passed,
  warn: D.precheck.status.warning,
  err: D.precheck.status.failed,
  idle: D.precheck.status.pending,
}

function checkState(row: PlanRow) {
  // 跳过、下线及豁免都不能凭内核的占位 passed 推断本次检查通过。
  if (row.action === 'skip' || row.action === 'remove' || row.waived) return 'idle'
  switch (row.checkStatus) {
    case 'passed':
      return 'ok'
    case 'warning':
      return 'warn'
    case 'failed':
      return 'err'
    default:
      return 'idle'
  }
}

function CheckDetail({ item, close }: { item?: PlanRow; close: () => void }) {
  const value = item?.checkDetails
  const checks: unknown[] =
    value && typeof value === 'object' && 'checks' in value && Array.isArray(value.checks)
      ? value.checks
      : []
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
              { label: D.run.cols.target, value: <Mono>{item.target}</Mono> },
              { label: D.run.cols.check, value: checkResult(item) },
              { label: D.run.cols.remark, value: item.remark || msg.common.empty },
            ]}
          />
          {item.action !== 'skip' &&
            item.action !== 'remove' &&
            checks.map((c, index) => {
              if (
                !c ||
                typeof c !== 'object' ||
                !('name' in c) ||
                typeof c.name !== 'string' ||
                !('passed' in c) ||
                typeof c.passed !== 'boolean'
              )
                return null
              const ms =
                'latencyMs' in c &&
                typeof c.latencyMs === 'number' &&
                Number.isFinite(c.latencyMs) &&
                c.latencyMs >= 0
                  ? c.latencyMs
                  : null
              return (
                <DescriptionList
                  key={index}
                  columns={1}
                  items={[
                    { label: D.precheck.cols.category, value: c.name },
                    {
                      label: D.precheck.cols.status,
                      value: c.passed ? checkLabels.ok : checkLabels.err,
                    },
                    {
                      label: D.run.cols.duration,
                      value: ms === null ? msg.common.empty : `${ms} ms`,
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
function useCheckView(items: PlanRow[]) {
  const [params, setParams] = useSearchParams()
  const [marked, setMarked] = useState<Set<string>>(new Set())
  const [detail, open] = useState('')
  const [pager, setPager] = useState({ page: 1, pageSize: 20 })
  const page = Math.min(pager.page, Math.max(1, Math.ceil(items.length / pager.pageSize)))
  const visible = items.slice((page - 1) * pager.pageSize, page * pager.pageSize)
  const selected = useMemo(
    () => new Set(items.filter((it) => marked.has(it.id)).map((it) => it.id)),
    [items, marked],
  )
  const current = items.find((it) => it.id === detail)
  const hex = items.length >= 20 && params.get('view') === 'hex'
  const hidden = (params.get('hide') ?? '').split(',').filter(Boolean)
  function change(key: string, value: string) {
    const next = new URLSearchParams(params)
    if (key === 'view' && !value && selected.size) {
      setPager({
        ...pager,
        page: Math.floor(items.findIndex((it) => selected.has(it.id)) / pager.pageSize) + 1,
      })
    }
    if (value) next.set(key, value)
    else next.delete(key)
    setParams(next, { replace: true })
  }

  const { groups, counts } = useMemo(() => {
    const map = new Map<string, HexGroup>()
    const counts: Record<string, number> = {}
    for (const row of items) {
      const state = checkState(row)
      const key = row.serviceName
      const group = map.get(key) ?? { key, name: key, items: [] }
      counts[state] = (counts[state] ?? 0) + 1
      const why =
        row.action === 'skip' || row.action === 'remove'
          ? row.actionLabel
          : D.run.check[row.checkStatus]
      group.items.push({ id: row.id, state, name: row.target || row.serviceName, why })
      map.set(key, group)
    }
    return { groups: [...map.values()], counts }
  }, [items])

  const switcher = items.length >= 20 && (
    <Segmented
      size="sm"
      value={hex ? 'hex' : 'table'}
      onChange={(v) => change('view', v === 'hex' ? 'hex' : '')}
      options={[
        { value: 'table', label: D.precheck.viewTable },
        { value: 'hex', label: D.precheck.viewHex },
      ]}
    />
  )
  const table = {
    data: visible,
    total: items.length,
    page,
    pageSize: pager.pageSize,
    onPageChange: (page: number, pageSize: number) => setPager({ page, pageSize }),
    selection: {
      selected: [...selected],
      actions: [],
      onChange: (keys: React.Key[]) => setMarked(new Set(keys.map(String))),
    },
  }
  const grid = hex && (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <HexLegend
          mode="check"
          counts={counts}
          labels={checkLabels}
          hidden={hidden}
          onToggle={(st) =>
            change(
              'hide',
              (hidden.includes(st) ? hidden.filter((x) => x !== st) : [...hidden, st]).join(','),
            )
          }
        />
        {!!selected.size && (
          <Button variant="outline" size="sm" onClick={() => setMarked(new Set())}>
            {msg.common.clearSelection} ({selected.size})
          </Button>
        )}
      </div>
      <HexGrid
        mode="check"
        groups={groups}
        hidden={hidden}
        labels={checkLabels}
        selected={selected}
        onSelect={setMarked}
        onOpen={(it) => open(it.id)}
        ariaLabel={D.verify.details}
        size={hexSizeFor(items.length)}
        unit={msg.common.defaultUnit}
        hint={msg.common.hexHint}
      />
      <span className="text-13 text-muted-foreground">
        {msg.common.total(String(items.length))}
      </span>
    </div>
  )
  return {
    grid,
    table,
    switcher,
    open,
    drawer: <CheckDetail item={current} close={() => open('')} />,
  }
}

function VerifyStep({
  env,
  project,
  canExec,
  main,
}: {
  env: string
  project: DeliveryProject
  canExec: boolean
  main: MainType
}) {
  const verify = useProjectAction(
    env,
    project.id,
    () => executeProjectAction(env, project.id, 'verify'),
    {
      success: D.detail.actionDone.verify,
    },
  )

  const items = useMemo(() => planRows(project), [project])
  const checks = useCheckView(items)
  const rate = verifyPassRate(project.summary) ?? msg.common.empty

  return (
    <div className="flex flex-col gap-4">
      <Notice
        type="info"
        action={<Link to={envHref(env, 'delivery/service-catalog')}>{D.run.configureChecks}</Link>}
      >
        {D.verify.intro}
      </Notice>

      <DescriptionList
        columns={4}
        items={[
          { label: D.verify.passRate, value: rate },
          {
            label: D.accept.summary.checksPassed,
            value: String(project.summary?.checksPassed ?? 0),
          },
          {
            label: D.accept.summary.checksFailed,
            value: String(project.summary?.checksFailed ?? 0),
          },
          {
            label: D.accept.summary.checksUnconfigured,
            value: String(project.summary?.checksUnconfigured ?? 0),
          },
        ]}
      />

      <SectionTitle
        extra={
          (checks.switcher || (canExec && projectAllows(project, 'verify'))) && (
            <div className="flex items-center gap-2">
              {checks.switcher}
              {canExec && projectAllows(project, 'verify') && (
                <Button
                  variant={main ? 'default' : 'outline'}
                  size="sm"
                  loading={verify.isPending}
                  onClick={() => verify.mutate()}
                >
                  {D.detail.actions.verify}
                </Button>
              )}
            </div>
          )
        }
      >
        {D.verify.details}
      </SectionTitle>
      {checks.drawer}
      {checks.grid || (
        <DataTable<PlanRow>
          variant="inset"
          columns={[
            { key: 'svc', title: D.run.cols.service, dataIndex: 'serviceName' },
            targetColumn,
            { key: 'ck', title: D.run.cols.check, width: 104, render: (_, r) => checkResult(r) },
            {
              key: 'err',
              title: D.run.cols.remark,
              render: (_, r) => <OneLine value={r.remark} />,
            },
            {
              key: 'ops',
              title: D.run.cols.actions,
              width: 72,
              render: (_, r) => (
                <RowActions
                  actions={[
                    { key: 'detail', label: msg.common.detail, onClick: () => checks.open(r.id) },
                  ]}
                />
              ),
            },
          ]}
          {...checks.table}
          rowKey={(r) => r.id}
          query={LOADED}
          empty={{ title: D.run.empty }}
        />
      )}
    </div>
  )
}

// ───────────── 7. 验收报告与签收 ─────────────

function AcceptStep({
  env,
  project,
  canExec,
  main,
}: {
  env: string
  project: DeliveryProject
  canExec: boolean
  main: MainType
}) {
  const confirm = useConfirm()
  const [signOpen, setSignOpen] = useState(false)
  const report = useAcceptanceReport(
    env,
    project.id,
    project.status === 'accepted' || !!project.acceptanceReportId,
  )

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
  const canAccept = !!sum?.canAccept && canExec && projectAllows(project, 'accept')
  // 报告签收是验收后独立的接口，只补充签收信息，不再更改已封存的工程。
  const canSign =
    canExec &&
    project.status === 'accepted' &&
    !!report.data &&
    !report.error &&
    (!project.acceptanceReportId || report.data.id === project.acceptanceReportId) &&
    !report.data.signedBy &&
    !report.data.signedAt

  return (
    <div className="flex flex-col gap-4">
      {/* 这一步做什么已经写在卡片头；提示条只在还不能验收时说明差什么 */}
      {sum?.acceptBlocker && !projectReadOnly(project) && (
        <Notice type="warning">{D.accept.blocker(sum.acceptBlocker)}</Notice>
      )}

      {/* 汇总数和其他步骤一样用描述列表，不画成一排小框（D39） */}
      {sum && (
        <DescriptionList
          columns={awaitingManualRemoval(project) ? 4 : 5}
          items={[
            { label: D.accept.summary.total, value: sum.totalItems },
            { label: D.accept.summary.succeeded, value: sum.succeededItems },
            !awaitingManualRemoval(project) && {
              label: D.accept.summary.failed,
              value: sum.failedItems,
            },
            { label: D.accept.summary.waived, value: sum.waivedItems },
            { label: D.accept.summary.checksPassed, value: sum.checksPassed },
          ]}
        />
      )}

      {canAccept && (
        <div className="flex flex-wrap items-center justify-end gap-2">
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
        </div>
      )}

      {report.error && <ErrorState error={report.error} onRetry={() => void report.refetch()} />}
      {/* 验收报告是一个分节（标题加描述列表），不另画框；三种导出收进一个下拉 */}
      {report.data && (
        <>
          <SectionTitle
            extra={
              <div className="flex flex-wrap items-center gap-3">
                <Link
                  to={envHref(env, 'delivery/ledger')}
                  className="underline decoration-foreground/30 underline-offset-4 hover:decoration-foreground"
                >
                  {D.accept.openLedger}
                </Link>
                <Link
                  to={envHref(env, 'delivery/service-catalog')}
                  className="underline decoration-foreground/30 underline-offset-4 hover:decoration-foreground"
                >
                  {D.accept.openCatalog}
                </Link>
                <AcceptanceReportExportButton env={env} projectId={project.id} />
                {canSign && (
                  <Button
                    variant={main ? 'default' : 'outline'}
                    size="sm"
                    onClick={() => setSignOpen(true)}
                  >
                    {D.accept.signoff}
                  </Button>
                )}
              </div>
            }
          >
            {D.accept.report}
          </SectionTitle>
          <DescriptionList
            items={[
              {
                label: D.accept.reportVersion,
                value: <Mono>{acceptanceVersion(report.data)}</Mono>,
                span: 'all',
              },
              report.data.manifestDigest
                ? {
                    label: D.accept.manifestDigest,
                    value: <CopyText value={report.data.manifestDigest} />,
                  }
                : false,
              report.data.planDigest
                ? { label: D.accept.planDigest, value: <CopyText value={report.data.planDigest} /> }
                : false,
              {
                label: D.accept.reportDigest,
                value: <CopyText value={report.data.reportDigest} />,
              },
              { label: D.accept.acceptedBy, value: <Person name={report.data.acceptedBy} /> },
              { label: D.accept.acceptedAt, value: <Time value={report.data.acceptedAt} /> },
              ...acceptanceSignoffItems(report.data),
            ]}
          />
          <AcceptanceReportSnapshot env={env} report={report.data} showWaivers={false} />
        </>
      )}

      {(project.waivers ?? []).length > 0 && (
        <>
          <SectionTitle>{D.accept.waivers}</SectionTitle>
          <DataTable
            variant="inset"
            columns={[
              { key: 'step', title: D.accept.waiverCols.step, dataIndex: 'stepKey', width: 112 },
              {
                key: 'item',
                title: D.accept.waiverCols.item,
                render: (_, r) => <CopyText value={r.planItemId} head={5} tail={3} />,
                width: 120,
              },
              { key: 'reason', title: D.accept.waiverCols.reason, dataIndex: 'reason' },
              {
                key: 'actor',
                title: D.accept.waiverCols.actor,
                width: 104,
                render: (_, r) => <Person name={r.actorName || r.actorId} />,
              },
              {
                key: 'at',
                title: D.accept.waiverCols.at,
                width: TIME_WIDTH,
                render: (_, r) => <Time value={r.createdAt} />,
              },
            ]}
            data={project.waivers ?? []}
            rowKey={(r) => r.id}
            query={LOADED}
            empty={{ title: msg.common.empty }}
          />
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
