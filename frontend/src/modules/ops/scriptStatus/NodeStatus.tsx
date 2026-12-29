import { CopyText, type Column, Hint, StatusDot, Time, TIME_WIDTH } from '@/kit'
import { msg } from '@/i18n'
import { statusOf } from '@/lib/status'
import type { ScriptDetail } from '../scriptDetails/Details'
import { parsePage, registration, type RecordRow, type Registration } from './records'
import L from './messages.json'

const C = msg.common
const columns: Column<RecordRow>[] = [
  {
    key: 'node',
    title: L.node,
    render: (_, r) => (
      <div className="flex flex-col gap-1">
        <strong>{r.nodeName}</strong>
        <Hint>{r.nodeId}</Hint>
      </div>
    ),
  },
  {
    key: 'state',
    title: L.state,
    width: 144,
    render: (_, r) => (
      <StatusDot tone={statusOf('scriptNodeSync', r.state).tone}>{L[r.state]}</StatusDot>
    ),
  },
  { key: 'revision', title: L.package, width: 112, render: (_, r) => r.syncedRevision ?? C.empty },
  { key: 'time', title: L.time, width: TIME_WIDTH, render: (_, r) => <Time value={r.syncedAt} /> },
]

export const nodeStatus = {
  path: 'node-status',
  permission: 'node.agent:read',
  labels: L,
  columns,
  rowKey: (r) => r.nodeId,
  select: registration,
  parse: parsePage,
  heading: (script) => (
    <>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <strong>{script.name}</strong>
        <Hint>
          {L.revision}
          {C.colon}
          {script.revision}
        </Hint>
      </div>
      <div className="flex flex-wrap items-center gap-2">
        <Hint>{msg.ops.scripts.cols.digest}</Hint>
        <CopyText value={script.sha256} />
      </div>
    </>
  ),
} satisfies ScriptDetail<Registration, RecordRow>
