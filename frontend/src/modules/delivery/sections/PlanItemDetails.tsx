import { msg } from '@/i18n'
import { formatTarget } from '@/lib/format'
import type { PlanItem } from '../api'
import { tierLabel, type PlanRow } from '../util'
import M from './planItemMessages.json'
import L from '../planMessages.json'
import { resourceSummary } from '../specFields'
import {
  CopyText,
  type DescItem,
  DescriptionList,
  Digits,
  type Expansion,
  Mono,
  rowExpansion,
} from '@/kit'

const valueOf = (v?: string) => (typeof v === 'string' ? v.trim() : '')
const missing = (applicable = true) => (
  <span className="text-muted-foreground">{applicable ? M.unknown : M.notApplicable}</span>
)
type Snapshot = PlanItem & { target?: string }
const identity = (row: Snapshot) =>
  [row.seq, row.serviceName, row.target ?? formatTarget(row, row.serviceName)]
    .filter(Boolean)
    .join(' · ')

// 只取当前计划行的快照。历史计划不能用当前模板、产品版本或总计划摘要补值。
export function PlanItemDetails({ row, extra = [] }: { row: Snapshot; extra?: DescItem[] }) {
  const template = valueOf(row.templateVersion)
  const artifact = valueOf(row.artifactDigest)
  const render = valueOf(row.renderDigest)
  const container = row.targetKind === 'container'
  const ref = valueOf(row.templateRef)

  return (
    <div role="group" aria-label={M.detail + ' · ' + identity(row)}>
      <DescriptionList
        items={[
          {
            label: M.sequence,
            value: (
              <Digits>
                {row.seq} · {tierLabel(row.tier)}
              </Digits>
            ),
          },
          row.paramSnapshotId
            ? {
                label: msg.delivery.detail.facts.paramSnapshot,
                value: <CopyText value={row.paramSnapshotId} />,
              }
            : false,
          ref ? { label: M.templateRef, value: <Mono>{ref}</Mono> } : false,
          { label: M.template, value: template ? <Mono>{template}</Mono> : missing(!!ref) },
          {
            label: msg.delivery.precheck.planCols.artifact,
            value: artifact ? <CopyText value={artifact} /> : missing(),
          },
          {
            label: M.renderDigest,
            value: !container ? missing(false) : render ? <CopyText value={render} /> : missing(),
          },
          { label: L.productVersion, value: row.toVersion || missing() },
          { label: L.snapshotReplicas, value: row.replicas || missing() },
          { label: L.snapshot, value: resourceSummary(row.spec) || missing() },
          { label: L.total, value: resourceSummary(row.spec, row.replicas) || missing() },
          ...extra,
        ]}
      />
      {container && render && artifact === render && (
        <p className="text-13 text-muted-foreground">{M.sameRender}</p>
      )}
    </div>
  )
}

/** 计划行的展开内容：快照里的序号、模板和摘要；extra 补充表格里放不下的列（依赖、差异、脚本、说明）。 */
export const planItemExpansion = (extra?: (row: PlanRow) => DescItem[]): Expansion<PlanRow> =>
  rowExpansion<PlanRow>({
    show: M.show,
    hide: M.hide,
    name: identity,
    render: (row) => <PlanItemDetails row={row} extra={extra?.(row)} />,
  })
