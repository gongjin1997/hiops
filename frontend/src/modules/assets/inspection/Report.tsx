// 巡检结果：一行统计，点一项只看它；下面是每台主机的结论和怎么办。
import { useState, type ReactNode } from 'react'
import { msg } from '@/i18n'
import {
  type Column,
  DataTable,
  Digits,
  LOADED,
  Panel,
  RowActions,
  StatRow,
  StatTile,
  Status,
  StatusDot,
  Switch,
  Time,
  TIME_WIDTH,
} from '@/kit'
import { saveCsv } from '@/lib/download'
import { formatTime } from '@/lib/format'
import { labelOf } from '@/lib/status'
import { groupOf, GROUPS, tip, type Group } from './results'
import type { Row, Run } from './useInspection'

const I = msg.assets.nodes.inspection
const C = I.cols
const tones = { ok: 'success', offline: 'error', access: 'warning', file: 'error' } as const
const PAGE = 20

export const exportRun = ({ rows }: Run) =>
  saveCsv(
    I.exportFile,
    [C.name, C.address, C.status, C.file, C.tip, C.at],
    rows.map((r) => [
      r.host.hostName,
      r.host.address,
      labelOf(msg.status.inspection, r.outcome),
      r.file && labelOf(msg.status.inspectionFile, r.file),
      tip(r),
      r.at && formatTime(r.at),
    ]),
  )

export function Report({
  run,
  recheck,
  actions,
  notice,
}: {
  run: Run
  recheck: (id: string) => void
  actions: ReactNode
  notice: ReactNode
}) {
  const [show, setShow] = useState<Group | 'bad' | undefined>('bad')
  const [q, setQ] = useState('')
  const [page, setPage] = useState({ page: 1, size: PAGE })
  const filter = (next: typeof show) => {
    setShow(next)
    setPage({ ...page, page: 1 })
  }
  const text = q.trim().toLowerCase()
  const matched = run.rows.filter(
    (r) =>
      (!show || (show === 'bad' ? groupOf(r) !== 'ok' : groupOf(r) === show)) &&
      `${r.host.hostName} ${r.host.address}`.toLowerCase().includes(text),
  )
  const last = Math.max(1, Math.ceil(matched.length / page.size))
  const current = Math.min(page.page, last)

  const columns: Column<Row>[] = [
    {
      key: 'name',
      title: C.name,
      ellipsis: true,
      render: (_, r) => <span className="font-semibold">{r.host.hostName}</span>,
    },
    {
      key: 'address',
      title: C.address,
      width: 136,
      render: (_, r) => <Digits>{r.host.address}</Digits>,
    },
    {
      key: 'status',
      title: C.status,
      width: 128,
      render: (_, r) => <Status domain="inspection" value={r.outcome} />,
    },
    ...(run.file
      ? [
          {
            key: 'file',
            title: C.file,
            width: 116,
            render: (_: unknown, r: Row) =>
              r.file && <Status domain="inspectionFile" value={r.file} />,
          },
        ]
      : []),
    { key: 'tip', title: C.tip, ellipsis: true, render: (_, r) => tip(r) },
    {
      key: 'at',
      title: C.at,
      width: TIME_WIDTH,
      showFrom: 1440,
      render: (_, r) => <Time value={r.at} />,
    },
    {
      key: 'ops',
      title: C.actions,
      width: 72,
      render: (_, r) => (
        <RowActions
          actions={[
            {
              key: 'recheck',
              label: I.recheck,
              disabled: run.busy,
              disabledReason: I.running,
              onClick: () => recheck(r.host.id),
            },
          ]}
        />
      ),
    },
  ]
  return (
    <>
      <StatRow>
        {GROUPS.map((key) => (
          <StatTile
            key={key}
            pressed={show === key}
            onClick={() => filter(show === key ? undefined : key)}
            label={<StatusDot tone={tones[key]}>{I.groups[key]}</StatusDot>}
            value={run.rows.filter((r) => groupOf(r) === key).length}
            unit={msg.assets.hosts.unit}
          />
        ))}
      </StatRow>
      <Panel padding="none">
        <DataTable
          variant="bare"
          ariaLabel={I.title}
          toolbar={{
            search: {
              value: q,
              placeholder: I.search,
              onChange: (v) => {
                setQ(v)
                setPage({ ...page, page: 1 })
              },
            },
            filtered: !!show || !!q,
            onReset: () => {
              setQ('')
              filter(undefined)
            },
            children: (
              <label className="flex items-center gap-2 text-13 text-muted-foreground">
                {I.onlyBad}
                <Switch
                  size="sm"
                  checked={show === 'bad'}
                  onChange={(on) => filter(on ? 'bad' : undefined)}
                />
              </label>
            ),
            actions,
          }}
          notice={notice}
          columns={columns}
          rowKey={(r) => r.host.id}
          query={LOADED}
          data={matched.slice((current - 1) * page.size, current * page.size)}
          total={matched.length}
          page={current}
          pageSize={page.size}
          onPageChange={(next, size) => setPage({ page: next, size })}
          empty={{ title: show === 'bad' && !q ? I.noProblems : I.noMatch }}
        />
      </Panel>
    </>
  )
}
