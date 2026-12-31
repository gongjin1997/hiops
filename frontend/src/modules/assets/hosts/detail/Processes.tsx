// 进程：登记在这台主机上的进程，和 hiops-agent 最近一次看到的情况。
import { msg } from '@/i18n'
import { type Column, DataTable, KindName, Mono, Status, Time, TIME_WIDTH } from '@/kit'
import { useLastPage, useListState } from '@/lib/list'
import { type Host, type ProcessDef, type ProcessHost, useProcesses } from '../../api'

const P = msg.assets.hostDetail.processes

export function Processes({ env, host }: { env: string; host: Host }) {
  const list = useListState()
  const processes = useProcesses(env, {
    'filter[hostId]': host.id,
    page: list.page,
    pageSize: list.pageSize,
  })
  useLastPage(list, processes.data?.total)
  const rows = processes.data?.items.flatMap((p) => {
    const here = p.hosts?.find((h) => h.id === host.id)
    return here ? [{ ...p, here }] : []
  })
  const columns: Column<ProcessDef & { here: ProcessHost }>[] = [
    {
      key: 'name',
      title: P.cols.name,
      ellipsis: true,
      render: (_, r) => (
        <KindName kind="process" strong>
          {r.name}
        </KindName>
      ),
    },
    {
      key: 'state',
      title: P.cols.state,
      width: 104,
      render: (_, r) => <Status domain="process" value={r.here.state} />,
    },
    {
      key: 'process',
      title: P.cols.process,
      width: 148,
      ellipsis: true,
      render: (_, r) => <Mono>{r.processName || msg.common.empty}</Mono>,
    },
    {
      key: 'port',
      optional: true,
      title: P.cols.port,
      width: 80,
      render: (_, r) => r.port || msg.common.empty,
    },
    {
      key: 'dir',
      title: P.cols.dir,
      showFrom: 900,
      ellipsis: true,
      render: (_, r) => <Mono>{r.workDir || msg.common.empty}</Mono>,
    },
    {
      key: 'seen',
      title: P.cols.seen,
      width: TIME_WIDTH,
      render: (_, r) => (r.here.observedAt ? <Time value={r.here.observedAt} /> : msg.common.empty),
    },
  ]
  return (
    <DataTable
      variant="bare"
      total={processes.data?.total}
      page={list.page}
      pageSize={list.pageSize}
      onPageChange={list.setPage}
      rowKey={(r) => r.id}
      columns={columns}
      data={rows}
      query={processes}
      empty={{ title: P.empty, description: P.emptyDesc }}
    />
  )
}
