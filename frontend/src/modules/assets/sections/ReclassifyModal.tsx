// 区域规则重新归类预览与确认弹窗（页面设计「主机资产」业务拓扑 › 区域规则）。
import { useEffect } from 'react'
import { msg } from '@/i18n'
import { errorText, useAction } from '@/lib/query/action'
import { assetKeys, reclassify, type ReclassifyItem } from '../api'
import { Button, type Column, DataTable, FormModal, Hint, KindName, Notice } from '@/kit'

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
  if (!open) return null
  return <Review key={env} env={env} onClose={onClose} />
}

function Review({ env, onClose }: { env: string; onClose: () => void }) {
  const preview = useAction(() => reclassify(env), { errorToast: false })
  const report = preview.data
  const apply = useAction((previewId: string) => reclassify(env, previewId), {
    invalidate: [assetKeys.all(env)],
    success: (res) => R.applied(res.updatedHosts),
    errorToast: false,
    onSuccess: onClose,
  })

  const load = preview.mutate
  useEffect(() => load(), [load])
  const changedItems = report?.items ?? []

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
      open
      width={800}
      title={R.previewTitle}
      submitText={R.apply}
      readOnly={!report?.previewId || !changedItems.length || !!apply.error}
      submitting={apply.isPending}
      onClose={onClose}
      onSubmit={() => {
        if (report?.previewId && !apply.error) apply.mutate(report.previewId)
      }}
    >
      <div className="flex flex-col gap-4">
        {!!preview.error && <Notice type="error">{errorText(preview.error)}</Notice>}
        {!!apply.error && (
          <Notice type="error">
            {errorText(apply.error)}
            <Button
              variant="outline"
              size="sm"
              onClick={() => {
                apply.reset()
                load()
              }}
            >
              {R.previewAgain}
            </Button>
          </Notice>
        )}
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
            refetch: () => load(),
          }}
          empty={{ title: R.previewEmpty }}
        />
      </div>
    </FormModal>
  )
}
