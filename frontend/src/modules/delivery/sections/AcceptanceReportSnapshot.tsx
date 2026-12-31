// 验收报告固化快照展示与导出按钮（供交付台账抽屉与工程验收步骤共用，保证同版本字段一致回读）。
import { useMemo } from 'react'
import { ChevronDown } from 'lucide-react'
import { msg } from '@/i18n'
import { envHref } from '@/lib/env'
import { enc } from '@/lib/request/client'
import { labelOf } from '@/lib/status'
import {
  useScenarios,
  acceptanceReportUrl,
  type AcceptanceReport,
  type PlanItem,
  type StepWaiver,
} from '../api'
import { PlanAction } from './ServiceTarget'
import M from './planItemMessages.json'
import {
  ActionMenu,
  Button,
  type Column,
  CopyText,
  DataTable,
  type DescItem,
  DescriptionList,
  Digits,
  Hint,
  LOADED,
  Mono,
  NameLink,
  Person,
  rowExpansion,
  SectionTitle,
  Status,
  Time,
  TIME_WIDTH,
} from '@/kit'

const D = msg.delivery

export function acceptanceSignoffItems(report: AcceptanceReport): DescItem[] {
  const items: DescItem[] = [
    {
      label: D.accept.signedBy,
      value: report.signedBy ? <Person name={report.signedBy} /> : D.ledger.notSigned,
    },
  ]
  if (report.signedAt)
    items.push({ label: D.accept.signedAt, value: <Time value={report.signedAt} /> })
  if (report.signoffNote)
    items.push({
      label: D.accept.signoffNote,
      value: <span className="whitespace-pre-wrap">{report.signoffNote}</span>,
      span: 'all',
    })
  return items
}

export function AcceptanceReportExportButton({
  env,
  projectId,
}: {
  env: string
  projectId: string
}) {
  return (
    <ActionMenu
      items={(['pdf', 'xlsx', 'json'] as const).map((format) => ({
        key: format,
        label: { pdf: D.accept.exportPdf, xlsx: D.accept.exportXlsx, json: D.accept.exportJson }[
          format
        ],
        onClick: () =>
          window.open(acceptanceReportUrl(env, projectId, format), '_blank', 'noopener,noreferrer'),
      }))}
    >
      <Button variant="outline" size="sm">
        {D.accept.export}
        <ChevronDown aria-hidden />
      </Button>
    </ActionMenu>
  )
}

/** 步骤名称取自交付场景的定义；没有权限读场景时退回步骤标识。 */
export function StepName({ env, scenario, step }: { env: string; scenario: string; step: string }) {
  const scenarios = useScenarios(env)
  const steps = scenarios.data?.find((item) => item.code === scenario)?.steps
  for (const stage of steps ?? []) {
    const match = stage.key === step ? stage : stage.children?.find((child) => child.key === step)
    if (match) return <>{match.label}</>
  }
  return <>{step}</>
}

function itemVersion(it: PlanItem): string {
  if (it.fromVersion && it.toVersion && it.fromVersion !== it.toVersion) {
    return D.precheck.versionChange(it.fromVersion, it.toVersion)
  }
  return it.toVersion || it.fromVersion || ''
}

function itemDetail(env: string, it: PlanItem) {
  const tpl = it.templateVersion?.trim() || ''
  const tplRef = it.templateRef?.trim() || ''
  const artifact = it.artifactDigest?.trim() || ''
  const render = it.renderDigest?.trim() || ''
  const usesTemplate = !!tplRef || !['container', 'release', 'none'].includes(it.deployMode)
  const nonContainer = it.targetKind !== 'container' && it.deployMode !== 'container'
  const missing = (applicable = true) => (
    <span className="text-muted-foreground">{applicable ? M.unknown : M.notApplicable}</span>
  )
  const note = it.lastError?.trim() || it.waiveReason?.trim() || it.reason?.trim() || ''

  return (
    <DescriptionList
      columns={2}
      items={[
        {
          label: M.template,
          value: tpl ? (
            <Mono>{tplRef ? `${tpl} (${tplRef})` : tpl}</Mono>
          ) : tplRef ? (
            <Mono>{tplRef}</Mono>
          ) : (
            missing(usesTemplate)
          ),
        },
        {
          label: D.accept.executionId,
          value: it.executionId ? (
            <div className="flex flex-wrap items-center gap-2">
              <CopyText value={it.executionId} />
              <NameLink to={envHref(env, `ops/runs/${enc(it.executionId)}`)}>{D.run.log}</NameLink>
            </div>
          ) : (
            msg.common.empty
          ),
        },
        {
          label: D.precheck.planCols.artifact,
          value: artifact ? <CopyText value={artifact} /> : missing(),
        },
        {
          label: M.renderDigest,
          value: nonContainer ? missing(false) : render ? <CopyText value={render} /> : missing(),
        },
        note ? { label: D.run.cols.remark, value: note, span: 'all' } : false,
      ]}
    />
  )
}

/** 验收过的列报告里固化的明细；还没验收时传工程现在的计划项，先看清楚要验收的是什么。 */
export function AcceptanceReportSnapshot({
  env,
  report,
  showWaivers = true,
}: {
  env: string
  report: Pick<AcceptanceReport, 'scenario'> & {
    snapshot?: Pick<NonNullable<AcceptanceReport['snapshot']>, 'items' | 'waivers'>
  }
  showWaivers?: boolean
}) {
  const items = report.snapshot?.items ?? []
  const waivers = report.snapshot?.waivers ?? []

  const expansion = useMemo(
    () =>
      rowExpansion<PlanItem>({
        show: M.show,
        hide: M.hide,
        name: (r) => [r.seq, r.serviceName, r.targetKey].filter(Boolean).join(' · '),
        render: (r) => itemDetail(env, r),
      }),
    [env],
  )

  // 窄栏（720 抽屉 / 1280 详情右栏）内不产生横向溢出；模板版本、制品摘要与执行编号在展开行中完整回读
  const itemCols: Column<PlanItem>[] = [
    {
      key: 'svc',
      title: D.run.cols.serviceTarget,
      render: (_, r) => (
        <span title={r.targetKey ? `${r.serviceName} ${r.targetKey}` : r.serviceName}>
          {r.serviceName}
          {r.targetKey && (
            <>
              {' '}
              <Hint>{r.targetKey}</Hint>
            </>
          )}
        </span>
      ),
    },
    {
      key: 'act',
      title: D.run.cols.action,
      width: 64,
      render: (_, r) => (
        <PlanAction action={r.action}>
          {labelOf(D.run.action, r.action, 'delivery.action')}
        </PlanAction>
      ),
    },
    {
      key: 'ver',
      title: D.precheck.planCols.version,
      width: 112,
      render: (_, r) => {
        const ver = itemVersion(r)
        return ver ? (
          <span title={ver}>
            <Digits>{ver}</Digits>
          </span>
        ) : (
          msg.common.empty
        )
      },
    },
    {
      key: 'exec',
      phone: 'corner',
      title: D.run.cols.exec,
      width: 84,
      render: (_, r) => <Status domain="execution" value={r.executionStatus} />,
    },
    {
      key: 'chk',
      title: D.run.cols.check,
      width: 84,
      render: (_, r) =>
        r.action === 'skip' || r.action === 'remove' ? (
          msg.common.empty
        ) : (
          <Status domain="check" value={r.checkStatus} />
        ),
    },
    {
      key: 'log',
      optional: true,
      title: D.run.log,
      width: 64,
      render: (_, r) =>
        r.executionId ? (
          <NameLink to={envHref(env, `ops/runs/${enc(r.executionId)}`)}>{D.run.log}</NameLink>
        ) : (
          msg.common.empty
        ),
    },
  ]

  const waiverCols: Column<StepWaiver>[] = [
    {
      key: 'step',
      title: D.accept.waiverCols.step,
      width: 160,
      ellipsis: true,
      render: (_, r) => <StepName env={env} scenario={report.scenario} step={r.stepKey} />,
    },
    {
      key: 'item',
      title: D.accept.waiverCols.item,
      width: 108,
      render: (_, r) => (r.planItemId ? <CopyText value={r.planItemId} /> : msg.common.empty),
    },
    { key: 'reason', optional: true, title: D.accept.waiverCols.reason, dataIndex: 'reason' },
    {
      key: 'at',
      title: D.accept.waiverCols.at,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
  ]

  if (!items.length && (!showWaivers || !waivers.length)) {
    return null
  }

  return (
    <>
      {items.length > 0 && (
        <>
          <SectionTitle>{D.accept.snapshotItems}</SectionTitle>
          <DataTable<PlanItem>
            variant="inset"
            expansion={expansion}
            columns={itemCols}
            data={items}
            rowKey={(r) => r.id || `${r.seq}:${r.serviceName}:${r.targetKey}`}
            query={LOADED}
            empty={{ title: msg.common.empty }}
          />
        </>
      )}
      {showWaivers && waivers.length > 0 && (
        <>
          <SectionTitle>{D.accept.waivers}</SectionTitle>
          <DataTable<StepWaiver>
            variant="inset"
            columns={waiverCols}
            data={waivers}
            rowKey={(r) => r.id}
            query={LOADED}
            empty={{ title: msg.common.empty }}
          />
        </>
      )}
    </>
  )
}
