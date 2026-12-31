import { msg } from '@/i18n'
import type { PlanRow } from '../util'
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
const identity = (row: PlanRow) =>
  [row.seq, row.serviceName, row.target].filter(Boolean).join(' · ')

// 只取当前计划行的快照。历史计划不能用当前模板、产品版本或总计划摘要补值。
function PlanItemDetails({ row, extra = [] }: { row: PlanRow; extra?: DescItem[] }) {
  const template = valueOf(row.templateVersion)
  const artifact = valueOf(row.artifactDigest)
  const render = valueOf(row.renderDigest)
  const container = row.targetKind === 'container' || row.deployMode === 'container'
  const nonContainer = !container && ['host', 'database', 'external'].includes(row.targetKind)
  const usesTemplate =
    !!valueOf(row.templateRef) || !['container', 'release', 'none'].includes(row.deployMode)

  return (
    <div role="group" aria-label={M.detail + ' · ' + identity(row)}>
      <DescriptionList
        items={[
          {
            label: M.sequence,
            value: (
              <Digits>
                {row.seq} · {row.tier}
              </Digits>
            ),
          },
          { label: M.template, value: template ? <Mono>{template}</Mono> : missing(usesTemplate) },
          {
            label: msg.delivery.precheck.planCols.artifact,
            value: artifact ? <CopyText value={artifact} /> : missing(),
          },
          {
            label: M.renderDigest,
            value: nonContainer ? missing(false) : render ? <CopyText value={render} /> : missing(),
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
