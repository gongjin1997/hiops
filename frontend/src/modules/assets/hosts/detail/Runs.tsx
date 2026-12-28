// 执行记录：真正在这台主机上执行过的作业、部署和发布。服务端按执行目标反查，不按名称猜。
import type { ExecutionRecordView } from '@/api/schema'
import { msg } from '@/i18n'
import {
  type Column,
  DataTable,
  ForbiddenState,
  Hint,
  NameLink,
  Status,
  Tag,
  Time,
  TIME_WIDTH,
} from '@/kit'
import { usePermissions } from '@/lib/auth'
import { executionHref } from '@/lib/executions/links'
import { formatActorName } from '@/lib/format'
import { hueOf } from '@/lib/kind'
import { labelOf } from '@/lib/status'
import { type Host, useHostRuns } from '../../api'

const R = msg.assets.hostDetail.runs

export function Runs({ env, host }: { env: string; host: Host }) {
  const perms = usePermissions(env)
  const canRead = perms.has('ops.record:read')
  const runs = useHostRuns(env, host.id, canRead)
  if (!canRead) return <ForbiddenState />
  const columns: Column<ExecutionRecordView>[] = [
    {
      key: 'name',
      title: R.cols.name,
      ellipsis: true,
      render: (_, r) => {
        const to = executionHref(env, r, (p) => perms.has(p))
        return to ? (
          <NameLink to={to}>{r.name}</NameLink>
        ) : (
          <span className="font-medium">{r.name}</span>
        )
      },
    },
    {
      key: 'type',
      title: R.cols.type,
      width: 124,
      render: (_, r) => (
        <Tag hue={hueOf('execution', r.type)}>
          {r.typeLabel || labelOf(msg.ops.execType, r.type, 'ops.execType')}
        </Tag>
      ),
    },
    {
      key: 'status',
      title: R.cols.status,
      width: 112,
      render: (_, r) => <Status domain="execution" value={r.status} />,
    },
    {
      key: 'actor',
      title: R.cols.actor,
      width: 112,
      ellipsis: true,
      render: (_, r) => formatActorName(r.actor) || msg.common.empty,
    },
    {
      key: 'time',
      title: R.cols.time,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.startedAt} />,
    },
  ]
  return (
    <DataTable<ExecutionRecordView>
      variant="bare"
      rowKey={(r) => r.detailPath || r.id}
      columns={columns}
      data={runs.data ?? []}
      query={runs}
      footExtra={<Hint>{R.note}</Hint>}
      empty={{ title: R.empty }}
    />
  )
}
