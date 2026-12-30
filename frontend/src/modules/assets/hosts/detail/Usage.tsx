// 使用登记：谁在用、用来做什么，和以往的登记。登记、归还在左栏的操作里。
import { msg } from '@/i18n'
import { type Column, DataTable, Status, Time, TIME_WIDTH } from '@/kit'
import { type Host, type HostUse, useHostUses } from '../../api'

const U = msg.assets.hostDetail.usage

const columns: Column<HostUse>[] = [
  {
    key: 'state',
    title: U.state,
    width: 96,
    render: (_, r) => <Status domain="hostUse" value={r.returnedAt ? 'returned' : 'using'} />,
  },
  {
    key: 'user',
    phone: 'title',
    title: U.user,
    width: 108,
    maxWidth: 160,
    ellipsis: true,
    render: (_, r) => r.userName,
  },
  { key: 'purpose', title: U.purpose, ellipsis: true, render: (_, r) => r.purpose },
  {
    key: 'started',
    title: U.started,
    width: TIME_WIDTH,
    render: (_, r) => <Time value={r.startedAt} />,
  },
  {
    key: 'returned',
    title: U.ended,
    width: TIME_WIDTH,
    render: (_, r) => (r.returnedAt ? <Time value={r.returnedAt} /> : msg.common.empty),
  },
  {
    key: 'note',
    optional: true,
    title: U.note,
    showFrom: 960,
    ellipsis: true,
    render: (_, r) => r.returnNote || msg.common.empty,
  },
]

export function Usage({ env, host }: { env: string; host: Host }) {
  const uses = useHostUses(env, host.id)
  return (
    <DataTable<HostUse>
      variant="bare"
      flexMinWidth={132}
      rowKey={(r) => r.id}
      columns={columns}
      data={uses.data}
      query={uses}
      empty={{ title: U.empty }}
    />
  )
}
