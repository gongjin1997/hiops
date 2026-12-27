// 区域规则重新归类预览与确认弹窗（页面设计「主机资产」业务拓扑 › 区域规则）。
import { useEffect, useState } from 'react'
import { msg } from '@/i18n'
import { errorText, useAction } from '@/lib/query/action'
import { assetKeys, reclassify, type ReclassifyItem, type ReclassifyReport } from '../api'
import { type Column, DataTable, FormModal, Hint, KindName, Notice } from '@/kit'

const R = msg.assets.topology.rules

export function ReclassifyModal({
  env,
  open,
  onClose,
}: {
  env: string
  open: boolean
  onClose: () => void
}) {
  const [report, setReport] = useState<ReclassifyReport | null>(null)

  const preview = useAction(() => reclassify(env, false), {
    errorToast: false,
    onSuccess: (res) => setReport(res),
  })

  const apply = useAction(() => reclassify(env, true), {
    invalidate: [assetKeys.all(env)],
    success: (res) => R.applied(res.updatedHosts),
    errorToast: false,
    onSuccess: onClose,
  })

  useEffect(() => {
    if (!open) return
    setReport(null)
    preview.mutate()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, env])

  const changedItems = (report?.items ?? []).filter((it) => it.willChange)

  // 只写会变的几项；服务端给的是编号，名称在 names 里
  const places = (row: ReclassifyItem, side: 'before' | 'after') => (
    <span className="flex flex-col gap-1 whitespace-normal py-1">
      {Object.entries(R.fields).map(([key, { label, kind }]) => {
        const id = String(row[side]?.[key] ?? '')
        if (id === String(row[side === 'before' ? 'after' : 'before']?.[key] ?? '')) return null
        return (
          <KindName key={key} kind={kind} label={label} title={label}>
            {String(report?.names?.[id] ?? id) || <Hint>{R.blank}</Hint>}
          </KindName>
        )
      })}
    </span>
  )

  const cols: Column<ReclassifyItem>[] = [
    {
      key: 'host',
      title: R.previewCols.host,
      render: (_, r) => <span className="font-semibold">{r.hostName}</span>,
    },
    {
      key: 'rule',
      title: R.previewCols.rule,
      width: 148,
      render: (_, r) => r.matchedRuleName || msg.common.empty,
    },
    {
      key: 'before',
      title: R.previewCols.before,
      width: 168,
      render: (_, r) => places(r, 'before'),
    },
    { key: 'after', title: R.previewCols.after, width: 168, render: (_, r) => places(r, 'after') },
  ]

  return (
    <FormModal
      open={open}
      width={800}
      title={R.previewTitle}
      submitText={R.apply}
      readOnly={changedItems.length === 0}
      submitting={apply.isPending}
      onClose={onClose}
      onSubmit={() => apply.mutate()}
    >
      <div className="flex flex-col gap-4">
        {!!preview.error && <Notice type="error">{errorText(preview.error)}</Notice>}
        {!!apply.error && <Notice type="error">{errorText(apply.error)}</Notice>}
        {report && (
          <Notice type="info">
            {R.previewIntro(report.totalHosts, report.matchedHosts, changedItems.length)}
          </Notice>
        )}
        <DataTable<ReclassifyItem>
          variant="inset"
          noFoot
          density="compact"
          rowKey={(r) => r.hostId}
          columns={cols}
          data={changedItems}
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
