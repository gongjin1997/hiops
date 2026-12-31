import { useMemo } from 'react'
import { msg } from '@/i18n'
import { hueOf } from '@/lib/kind'
import { projectReadOnly } from '@/lib/overview/projectStage'
import {
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  LOADED,
  Mono,
  Notice,
  SectionTitle,
  StatusDot,
  Status,
  Tag,
} from '@/kit'
import { type DeliveryProject, type PlanItem } from '../api'
import { type PlanRow } from '../util'
import L from '../planMessages.json'
import { useServiceManifest } from './ServiceManifest'
import { planItemExpansion } from './PlanItemDetails'
import { useResultPage } from './ResultView'
import { ServiceTarget } from './ServiceTarget'
const D = msg.delivery
/** 单元格单行（DESIGN.md「表格」）：放不下省略，悬停看全文。 */
export function OneLine({ value, mono }: { value?: string; mono?: boolean }) {
  if (!value) return <>{msg.common.empty}</>
  return <span title={value}>{mono ? <Mono>{value}</Mono> : value}</span>
}

export function checkResult(item: PlanItem) {
  if (item.action === 'skip' || item.action === 'remove') return msg.common.empty
  return <Status domain="check" value={item.checkStatus} />
}

export const planColumns = {
  service: {
    key: 'svc',
    title: D.run.cols.serviceTarget,
    label: D.run.cols.serviceTarget,
    render: (_, r) => <ServiceTarget service={r.serviceName} target={r.target} />,
  },
  action: {
    key: 'planAction',
    optional: true,
    title: D.run.cols.action,
    width: 64,
    render: (_, r) => <Tag hue={hueOf('action', r.action)}>{r.actionLabel}</Tag>,
  },
  execution: {
    key: 'ex',
    phone: 'corner',
    title: D.run.cols.exec,
    width: 116,
    render: (_, r) => <StatusDot tone={r.tone}>{r.label}</StatusDot>,
  },
  check: {
    key: 'ck',
    phone: 'corner',
    title: D.run.cols.check,
    width: 116,
    render: (_, r) => checkResult(r),
  },
  version: {
    key: 'ver',
    title: D.precheck.planCols.version,
    width: 136,
    render: (_, r) => <OneLine mono value={versionChange(r)} />,
  },
} satisfies Record<string, Column<PlanRow>>

/** 版本变化“1.0.0 → 1.1.0”；首次安装只写目标版本。 */
const versionChange = (r: PlanRow) =>
  r.fromVersion && r.targetVersion && r.fromVersion !== r.targetVersion
    ? D.precheck.versionChange(r.fromVersion, r.targetVersion)
    : r.targetVersion || r.fromVersion || ''

// D-11：有计划问题、还没跳过的行。
const openIssue = (r: PlanRow) =>
  !!r.planIssue && r.executionStatus !== 'skipped' && r.action !== 'skip' && !r.waived
export const remarkText = (r: PlanRow) =>
  [r.source, r.remark].filter(Boolean).join(msg.common.titleSep)
export const planNote: Column<PlanRow> = {
  key: 'remark',
  optional: true,
  title: D.run.cols.remark,
  render: (_, r) => <OneLine value={remarkText(r)} />,
}

const rolloutKey = (row: Pick<PlanRow, 'serviceName' | 'action' | 'toVersionId'>) =>
  JSON.stringify([row.serviceName, row.action, row.toVersionId])

export function PlanPreview({
  env,
  project,
  rows,
  blocked = false,
}: {
  env: string
  project: DeliveryProject
  rows: PlanRow[]
  blocked?: boolean
}) {
  const table = useResultPage(rows, project.planDigest)
  const readOnly = projectReadOnly(project) || project.planFrozen
  const manifest = useServiceManifest({
    env,
    product: project.product,
    projectId: project.id,
    rows: readOnly ? undefined : table.data,
    target: (r: PlanRow) =>
      !readOnly && r.targetKind === 'container' && r.action !== 'remove' && r.action !== 'skip'
        ? { service: r.serviceName, version: r.toVersionId }
        : undefined,
    readOnly: blocked,
  })
  const unchanged = rows.filter((r) => r.status === 'unchanged').length
  const skipped = rows.filter((r) => r.status === 'skipped').length
  const issues = rows.filter(openIssue)
  // 分批策略与执行步骤共用服务、动作和版本编号。同名服务可以回滚到不同版本。
  const policies = useMemo(
    () => new Map((project.rolloutPolicies ?? []).map((rp) => [rolloutKey(rp), rp])),
    [project.rolloutPolicies],
  )
  const expansion = useMemo(
    () =>
      planItemExpansion((row) => {
        const policy = policies.get(rolloutKey(row))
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
          ...(policy?.steps?.length
            ? [{ label: D.precheck.templateSteps, value: policy.steps.join(msg.common.listSep) }]
            : []),
          ...(policy ? [{ label: D.precheck.rollout, value: policy.summary }] : []),
        ]
      }),
    [policies],
  )

  return (
    <>
      {issues.length > 0 && (
        <Notice type="error">{D.precheck.planIssueNotice(issues.length)}</Notice>
      )}
      <SectionTitle>{readOnly ? L.frozenPlan : D.precheck.planPreview}</SectionTitle>
      {project.planDigest && (
        <DescriptionList
          columns={4}
          items={[
            {
              label: D.precheck.digest,
              value: <CopyText value={project.planDigest} head={8} tail={4} />,
            },
            {
              label: D.precheck.executable,
              value:
                project.summary?.executableItems ??
                rows.filter((r) => r.action !== 'skip' && r.action !== 'check').length,
            },
            { label: D.run.action.skip, value: unchanged },
            { label: msg.status.execution.skipped, value: skipped },
          ]}
        />
      )}
      <DataTable<PlanRow>
        variant="inset"
        expansion={expansion}
        columns={[
          // 行按执行顺序排，序号在展开行里。
          planColumns.service,
          planColumns.action,
          planColumns.version,
          // 还没执行时状态都是“未开始”，宽度让给说明
          ...(rows.some((r) => r.status !== 'pending') ? [planColumns.execution] : []),
          // 计划预览要看得到每一项会执行哪个脚本：没有其他说明时写“执行脚本 …”
          {
            ...planNote,
            title: D.precheck.planCols.reason,
            render: (_, r) => (
              <div className="flex min-w-0 items-center gap-2">
                {manifest.button(r)}
                {openIssue(r) ? (
                  <span className="min-w-0 text-destructive">
                    <OneLine value={D.precheck.planIssue(r.planIssue ?? '')} />
                  </span>
                ) : (
                  <OneLine
                    value={
                      remarkText(r) || (r.scriptName ? D.precheck.scriptNote(r.scriptName) : '')
                    }
                  />
                )}
              </div>
            ),
          },
        ]}
        {...table}
        query={LOADED}
        empty={{
          title: D.precheck.planEmpty,
          description: readOnly ? undefined : D.precheck.planEmptyDesc,
        }}
      />
      {manifest.dialog}
    </>
  )
}
