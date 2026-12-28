// 重新归类：先列出按区域规则会改哪几台、从哪到哪，看过再应用。
import { useEffect, useState } from 'react'
import type { ReclassifyItem, ReclassifyReport } from '@/api/schema'
import { msg } from '@/i18n'
import { type Column, DataTable, FormModal, Hint, KindName, Notice } from '@/kit'
import { errorText, useAction } from '@/lib/query/action'
import { assetKeys, reclassify } from '../api'

const R = msg.assets.topology.rules
const P = msg.assets.places
const parts = [
  { key: 'region', label: P.region, kind: 'region' },
  { key: 'securityZone', label: P.zone, kind: 'zone' },
  { key: 'topologyNode', label: P.node, kind: 'module' },
] as const

/** 只写会变的几项。 */
const places = (row: ReclassifyItem, side: 'before' | 'after') => (
  <span className="flex flex-col gap-1 whitespace-normal py-1">
    {parts
      .filter(({ key }) => row.before[key] !== row.after[key])
      .map(({ key, kind, label }) => (
        <KindName key={key} kind={kind} label={label} title={label}>
          {row[side][key] || <Hint>{R.blank}</Hint>}
        </KindName>
      ))}
  </span>
)

const columns: Column<ReclassifyItem>[] = [
  {
    key: 'host',
    title: R.previewCols.host,
    render: (_, r) => <span className="font-semibold">{r.hostName}</span>,
  },
  { key: 'rule', title: R.previewCols.rule, width: 148, render: (_, r) => r.ruleName },
  {
    key: 'before',
    title: R.previewCols.before,
    width: 168,
    render: (_, r) => places(r, 'before'),
  },
  { key: 'after', title: R.previewCols.after, width: 168, render: (_, r) => places(r, 'after') },
]

export function ReclassifyModal({ env, onClose }: { env: string; onClose: () => void }) {
  const [report, setReport] = useState<ReclassifyReport>()
  const preview = useAction(() => reclassify(env, 'preview'), {
    errorToast: false,
    onSuccess: setReport,
  })
  const apply = useAction(() => reclassify(env, 'apply'), {
    invalidate: [assetKeys.all(env)],
    success: (res) => R.applied(res.items.length),
    errorToast: false,
    onSuccess: onClose,
  })
  useEffect(() => {
    preview.mutate()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [env])

  const items = report?.items ?? []
  return (
    <FormModal
      open
      width={800}
      title={R.reclassify}
      submitText={R.apply}
      readOnly={!items.length}
      submitting={apply.isPending}
      onClose={onClose}
      onSubmit={() => apply.mutate()}
      error={apply.error ? errorText(apply.error) : undefined}
    >
      <div className="flex flex-col gap-4">
        {report && (
          <Notice type="info">
            {R.previewIntro(report.totalHosts, report.matchedHosts, items.length)}
          </Notice>
        )}
        <DataTable<ReclassifyItem>
          variant="inset"
          noFoot
          density="compact"
          rowKey={(r) => r.hostId}
          columns={columns}
          data={items}
          query={{
            isLoading: preview.isPending,
            isFetching: preview.isPending,
            error: preview.error,
            refetch: () => preview.mutate(),
          }}
          empty={{ title: R.previewEmpty }}
        />
      </div>
    </FormModal>
  )
}
