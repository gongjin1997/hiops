// 验收报告固化快照展示与导出按钮（供交付台账抽屉与工程验收步骤共用，保证同版本字段一致回读）。
import { useMemo } from 'react'
import { ChevronDown } from 'lucide-react'
import { msg } from '@/i18n'
import { envHref } from '@/lib/env'
import { enc } from '@/lib/request/client'
import { useScenarios, acceptanceReportUrl, type AcceptanceReport, type StepWaiver } from '../api'
import { planRows, type PlanRow, acceptanceVersion } from '../util'
import { Link } from '@/lib/router'
import { planServices, usePlanLog } from '../planLinks'
import { planItemExpansion } from './PlanItemDetails'
import { useResultPage } from './ResultView'
import { planColumns } from './PlanPreview'
import {
  ActionMenu,
  Button,
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  type DescItem,
  LOADED,
  Digits,
  NameLink,
  Person,
  SectionTitle,
  Time,
  TIME_WIDTH,
} from '@/kit'

const D = msg.delivery

function acceptanceSignoffItems(report: AcceptanceReport): DescItem[] {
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

function AcceptanceReportExportButton({ env, projectId }: { env: string; projectId: string }) {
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

function reportDetails(it: PlanRow): DescItem[] {
  const note = it.lastError?.trim() || it.waiveReason?.trim() || it.reason?.trim()
  const extra: DescItem[] = [
    {
      label: D.accept.executionId,
      value: it.executionId ? <CopyText value={it.executionId} /> : msg.common.empty,
    },
  ]
  if (note) extra.push({ label: D.run.cols.remark, value: note, span: 'all' })
  return extra
}

/** 验收过的列报告里封存的明细；还没验收时列工程现在的计划项，先看清楚要验收的是什么。 */
export function AcceptanceItems({ env, id, rows }: { env: string; id: string; rows: PlanRow[] }) {
  const logFor = usePlanLog(env)
  const table = useResultPage(rows, id)
  const expansion = useMemo(() => planItemExpansion((row) => reportDetails(row)), [])
  if (!rows.length) return null
  const columns: Column<PlanRow>[] = [
    planColumns.service,
    planColumns.action,
    { ...planColumns.version, width: 112 },
    planColumns.execution,
    planColumns.check,
    {
      key: 'log',
      optional: true,
      title: D.run.log,
      width: 64,
      render: (_, r) => {
        const to = logFor(r)
        return to ? <NameLink to={to}>{D.run.log}</NameLink> : msg.common.empty
      },
    },
  ]
  return (
    <>
      <SectionTitle>{D.accept.snapshotItems}</SectionTitle>
      <DataTable<PlanRow>
        variant="inset"
        expansion={expansion}
        columns={columns}
        {...table}
        query={LOADED}
        empty={{ title: msg.common.empty }}
      />
    </>
  )
}

export function AcceptanceReportView({
  report,
  context,
}: {
  report: AcceptanceReport
  context?: DescItem[]
}) {
  const { envId: env, projectId } = report
  const items = planRows({ id: projectId, envId: env, planItems: report.snapshot?.items })
  const waivers = report.snapshot?.waivers ?? []
  const links = (
    <div className="flex flex-wrap items-center gap-3">
      <Link
        to={envHref(
          env,
          context ? `delivery/projects/${enc(projectId)}/accept` : 'delivery/projects/ledger',
        )}
        className="underline decoration-foreground/30 underline-offset-4 hover:decoration-foreground"
      >
        {context ? D.accept.openProject : D.accept.openLedger}
      </Link>
      <Link
        to={planServices(env, 'instances', report.versionId, items)}
        className="underline decoration-foreground/30 underline-offset-4 hover:decoration-foreground"
      >
        {D.accept.openCatalog}
      </Link>
      <AcceptanceReportExportButton env={env} projectId={projectId} />
    </div>
  )
  return (
    <div className="flex flex-col gap-4">
      {context ? links : <SectionTitle extra={links}>{D.accept.report}</SectionTitle>}
      <DescriptionList
        columns={context ? 2 : undefined}
        items={[
          ...(context ?? []),
          {
            label: D.accept.reportVersion,
            value: <Digits>{acceptanceVersion(report)}</Digits>,
            span: 'all',
          },
          report.manifestDigest
            ? {
                label: D.accept.manifestDigest,
                value: <CopyText value={report.manifestDigest} />,
              }
            : false,
          report.planDigest
            ? { label: D.accept.planDigest, value: <CopyText value={report.planDigest} /> }
            : false,
          { label: D.accept.reportDigest, value: <CopyText value={report.reportDigest} /> },
          report.executor
            ? { label: D.accept.executor, value: <Person name={report.executor} /> }
            : false,
          { label: D.accept.acceptedBy, value: <Person name={report.acceptedBy} /> },
          { label: D.accept.acceptedAt, value: <Time value={report.acceptedAt} /> },
          ...acceptanceSignoffItems(report),
        ]}
      />
      <AcceptanceItems env={env} id={report.id} rows={items} />
      <WaiverTable env={env} scenario={report.scenario} rows={waivers} />
    </div>
  )
}

export function WaiverTable({
  env,
  scenario,
  rows,
}: {
  env: string
  scenario: string
  rows: StepWaiver[]
}) {
  const table = useResultPage(rows)
  const scenarios = useScenarios(env, rows.length > 0)
  if (!rows.length) return null
  const steps = scenarios.data?.find((item) => item.code === scenario)?.steps ?? []
  const labels = new Map(
    steps.flatMap((step) => [step, ...(step.children ?? [])]).map((step) => [step.key, step.label]),
  )
  const waiverCols: Column<StepWaiver>[] = [
    {
      key: 'step',
      title: D.accept.waiverCols.step,
      width: 160,
      ellipsis: true,
      render: (_, r) => labels.get(r.stepKey) || r.stepKey,
    },
    {
      key: 'item',
      title: D.accept.waiverCols.item,
      width: 108,
      render: (_, r) => (r.planItemId ? <CopyText value={r.planItemId} /> : msg.common.empty),
    },
    { key: 'reason', optional: true, title: D.accept.waiverCols.reason, dataIndex: 'reason' },
    {
      key: 'actor',
      title: D.accept.waiverCols.actor,
      width: 96,
      render: (_, r) => <Person name={r.actorName || r.actorId} />,
    },
    {
      key: 'at',
      title: D.accept.waiverCols.at,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
  ]

  return (
    <>
      <SectionTitle>{D.accept.waivers}</SectionTitle>
      <DataTable<StepWaiver>
        variant="inset"
        columns={waiverCols}
        {...table}
        query={LOADED}
        empty={{ title: msg.common.empty }}
      />
    </>
  )
}
