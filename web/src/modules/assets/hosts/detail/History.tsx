// 变更历史：谁在什么时候改了什么，逐项写明改动前后。
import { ArrowRight } from 'lucide-react'
import { msg } from '@/i18n'
import { type Column, DataTable, Hint, Time, TIME_WIDTH } from '@/kit'
import { formatAuditAction, formatAuditActor } from '@/lib/audit/format'
import { type HistoryEntry, useObjectHistory } from '../../api'

const H = msg.assets.hostDetail.history

function Changes({ entry }: { entry: HistoryEntry }) {
  const changes = Object.entries(entry.changes ?? {})
  if (!changes.length) return <>{entry.reason || msg.common.empty}</>
  return (
    <span className="flex flex-col gap-1 whitespace-normal py-1">
      {changes.map(([field, { from, to }]) => (
        <span key={field} className="flex flex-wrap items-center gap-x-1.5">
          <Hint>{field}</Hint>
          <span className={from ? 'text-muted-foreground line-through' : 'text-muted-foreground'}>
            {from || H.blank}
          </span>
          <ArrowRight aria-label={H.to} className="size-3.5 shrink-0 text-muted-foreground" />
          <span className="font-medium">{to || H.blank}</span>
        </span>
      ))}
      {entry.reason && <Hint>{entry.reason}</Hint>}
    </span>
  )
}

export function History({ env, id }: { env: string; id: string }) {
  const history = useObjectHistory(env, id)
  // 动作按审计字典翻译（与审计日志同一份），悬停看原始动作码
  const columns: Column<HistoryEntry>[] = [
    { key: 'time', title: H.cols.time, width: TIME_WIDTH, render: (_, r) => <Time value={r.at} /> },
    {
      key: 'actor',
      title: H.cols.actor,
      width: 112,
      ellipsis: true,
      render: (_, r) => r.actorDisplayName || r.actorName || formatAuditActor(r.actor || r.actorId),
    },
    {
      key: 'action',
      title: H.cols.action,
      width: 128,
      ellipsis: true,
      render: (_, r) => <span title={r.action}>{formatAuditAction(r.action)}</span>,
    },
    { key: 'changes', title: H.cols.changes, render: (_, r) => <Changes entry={r} /> },
  ]
  return (
    <DataTable<HistoryEntry>
      variant="bare"
      noFoot
      rowKey={(r) => String(r.seq)}
      columns={columns}
      data={[...(history.data ?? [])].reverse()}
      query={history}
      empty={{ title: H.empty }}
    />
  )
}
