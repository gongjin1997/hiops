import { useLayoutEffect, useRef, useState } from 'react'

import { Button, type Column, DataTable, Hint, LOADED, Mono, Notice, StatusDot } from '@/kit'
import type { SaltBinding, SaltFileRule } from '../api'
import { downloadCsv } from '../util'
import { formatTime } from '@/lib/format'
import { advice, fileLabel, status, tone, type Row } from '../inspection/results'
import { failure, invalidates } from '../inspection/requests'
import { inspect } from './requests'
import type { Access } from './access'
import L from '../inspection/messages.json'
import M from './messages.json'

export function Checks({
  access,
  selected,
  rule,
  jobId,
  label,
  onBlocked,
}: {
  access: Access
  selected: SaltBinding[]
  rule?: SaltFileRule
  jobId?: string
  label: string
  onBlocked?: () => void
}) {
  const [rows, show] = useState<Row[]>([])
  const [busy, pending] = useState(false)
  const [error, fail] = useState<string>()
  const [blocked, block] = useState(false)
  const request = useRef<AbortController | null>(null)
  const { env, current } = access
  useLayoutEffect(() => () => request.current?.abort(), [])

  const run = async (assetId?: string) => {
    if (!current() || request.current || blocked || !selected.length) return
    const controller = new AbortController()
    request.current = controller
    const active = () => current() && !controller.signal.aborted
    const targets = assetId ? selected.filter((b) => b.assetId === assetId) : selected
    fail(undefined)
    pending(true)
    show((prev) => (assetId ? prev.filter((r) => r.id !== assetId) : []))
    try {
      const result = await inspect(
        { env, current: active, signal: controller.signal },
        targets,
        rule,
      )
      if (active()) show((prev) => [...prev, ...result])
    } catch (e) {
      if (active()) {
        if (invalidates(e)) {
          block(true)
          onBlocked?.()
        }
        show([])
        fail(failure(e))
      }
    } finally {
      if (active()) pending(false)
      request.current = null
    }
  }

  const exportCsv = () => {
    if (!current() || request.current || blocked || !rows.length || rows.length !== selected.length)
      return
    downloadCsv(
      M.exportName,
      [
        M.id,
        L.asset,
        L.host,
        L.address,
        M.master,
        L.minion,
        M.rule,
        M.location,
        M.approvedHash,
        L.status,
        L.file,
        L.tip,
        L.checkedAt,
      ],
      rows.map((r) => [
        jobId,
        r.id,
        r.name,
        r.address,
        r.master?.key,
        r.master?.minion,
        rule?.ruleVersion,
        rule?.destination,
        rule?.sha256,
        status(r),
        rule ? fileLabel(r) : undefined,
        advice(r),
        formatTime(r.checkedAt!),
      ]),
    )
  }
  const columns: Column<Row>[] = [
    { key: 'name', title: L.host, render: (_, r) => <span title={r.id}>{r.name}</span> },
    { key: 'minion', title: L.minion, render: (_, r) => <Mono>{r.master?.minion}</Mono> },
    {
      key: 'reply',
      title: L.status,
      render: (_, r) => <StatusDot tone={tone(r)}>{status(r)}</StatusDot>,
    },
    ...(rule ? [{ key: 'file', title: L.file, render: (_: unknown, r: Row) => fileLabel(r) }] : []),
    { key: 'tip', title: L.tip, render: (_, r) => <span title={advice(r)}>{advice(r)}</span> },
    {
      key: 'ops',
      title: L.action,
      width: 76,
      render: (_, r) => (
        <Button variant="link" disabled={busy} onClick={() => void run(r.id)}>
          {M.recheck}
        </Button>
      ),
    },
  ]
  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-2">
        <Button
          variant="outline"
          loading={busy}
          disabled={!selected.length || selected.length > 32 || blocked}
          onClick={() => void run()}
        >
          {label}
        </Button>
        {rows.length > 0 && !busy && (
          <Button variant="outline" onClick={exportCsv}>
            {M.export}
          </Button>
        )}
        {rule && <Hint>{M.checkHelp}</Hint>}
      </div>
      {error && <Notice type="error">{error}</Notice>}
      {rows.some((r) => r.file === 'unchecked') && <Notice type="warning">{L.noFileResult}</Notice>}
      {!!rows.length && (
        <DataTable
          variant="inset"
          noFoot
          data={rows}
          query={LOADED}
          columns={columns}
          ariaLabel={M.runCheck}
          rowKey={(r) => r.id}
          empty={{ title: L.noReply }}
        />
      )}
    </div>
  )
}
