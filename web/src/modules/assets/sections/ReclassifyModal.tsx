// 区域规则重新归类预览与确认弹窗（docs/design/页面设计.md 7.10 业务拓扑 › 区域规则）。
import { useEffect, useState } from 'react'
import { msg } from '@/i18n'
import { errorText, useAction } from '@/lib/query/action'
import { labelOf } from '@/lib/status'
import { assetKeys, reclassify, type ReclassifyItem, type ReclassifyReport } from '../api'
import { DataTable, FormModal, Notice, type Column } from '@/kit'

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
    invalidate: [assetKeys.hosts(env)],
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

  const formatMap = (m: Record<string, string>) =>
    Object.entries(m)
      .filter(([, v]) => !!v)
      .map(([k, v]) => `${labelOf(R.fields, k, 'assets.reclassifyField')}: ${v}`)
      .join(msg.common.listSep) || msg.common.empty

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
    { key: 'before', title: R.previewCols.before, render: (_, r) => formatMap(r.before) },
    { key: 'after', title: R.previewCols.after, render: (_, r) => formatMap(r.after) },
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
