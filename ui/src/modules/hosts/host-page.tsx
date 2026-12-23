import { useQuery } from '@tanstack/react-query'
import { Link, useNavigate, useParams } from '@tanstack/react-router'
import type { ColumnDef } from '@tanstack/react-table'
import { useMemo, useState } from 'react'
import { Page } from '@/components/common/page'
import { EmptyState, QueryBoundary } from '@/components/common/states'
import { linkClass, nameClass } from '@/components/common/value'
import { DescriptionList } from '@/components/common/description-list'
import { DataTable, RowActions } from '@/components/data-table'
import { CardTitle, Panel } from '@/components/ui/card'
import { Progress } from '@/components/ui/misc'
import { duration, size, useTime } from '@/lib/time'
import { InstallState } from '@/modules/installs/state'
import { runTitle } from '@/modules/runs/names'
import { RunState } from '@/modules/runs/state'
import type { HostDetail, HostRun, InstallRow } from '@/types/api'
import { hostQuery } from './api'
import { EditHost, useRemoveHost } from './host-actions'
import { HostState } from './host-state'

/** 主机详情：左边是装在上面的软件和在上面做过的事，右边是机器情况 */
export function HostPage() {
  const { id } = useParams({ strict: false }) as { id: string }
  const query = useQuery(hostQuery(id))
  const name = query.data?.name
  return (
    <Page title={name ?? '主机'} crumb={name} fill="screen">
      <QueryBoundary query={query}>{(h) => <Detail key={id} h={h} />}</QueryBoundary>
    </Page>
  )
}

function Detail({ h }: { h: HostDetail }) {
  return (
    <div className="grid min-h-0 gap-5 lg:grid-cols-[minmax(0,1fr)_300px] 2xl:grid-cols-[minmax(0,1fr)_380px]">
      <div className="flex min-h-0 flex-col gap-5">
        <Software rows={h.software} />
        <Runs rows={h.runs} />
      </div>
      <Machine h={h} />
    </div>
  )
}

function Software({ rows }: { rows: InstallRow[] }) {
  const time = useTime()
  const columns = useMemo<ColumnDef<InstallRow>[]>(
    () => [
      {
        accessorKey: 'name',
        header: '名称',
        cell: ({ row: { original: r } }) => (
          <Link className={nameClass} to="/installs/$id" params={{ id: r.id }} title={r.name}>
            {r.name}
          </Link>
        ),
      },
      {
        id: 'software',
        header: '软件',
        cell: ({ row: { original: r } }) => `${r.title} ${r.version || r.target}`,
      },
      {
        id: 'status',
        header: '状态',
        cell: ({ row: { original: r } }) => <InstallState status={r.status} action={r.action} />,
      },
      {
        id: 'at',
        header: '最近改动',
        cell: ({ row: { original: r } }) => time(r.updatedAt),
      },
    ],
    [time],
  )
  return (
    <DataTable
      className="shrink-0"
      hideViewOptions
      columns={columns}
      data={rows}
      getRowId={(r) => r.id}
      toolbar={<CardTitle>装在上面的软件</CardTitle>}
      empty={<EmptyState size="sm" title="还没有装东西" />}
    />
  )
}

function Runs({ rows }: { rows: HostRun[] }) {
  const time = useTime()
  const columns = useMemo<ColumnDef<HostRun>[]>(
    () => [
      { id: 'at', header: '时间', cell: ({ row }) => time(row.original.createdAt) },
      {
        id: 'what',
        header: '做了什么',
        cell: ({ row: { original: r } }) => (
          <Link
            className={`${linkClass} block max-w-[360px] truncate`}
            to="/installs/$id"
            params={{ id: r.installId }}
            search={{ run: r.id }}
          >
            {r.name} {runTitle(r)}
          </Link>
        ),
      },
      { id: 'status', header: '结果', cell: ({ row }) => <RunState value={row.original.status} /> },
      {
        id: 'took',
        header: '用时',
        cell: ({ row: { original: r } }) =>
          r.finishedAt ? duration(r.finishedAt - r.createdAt) : '-',
      },
      { id: 'user', header: '谁做的', cell: ({ row }) => row.original.createdBy },
    ],
    [time],
  )
  return (
    <DataTable
      fill
      className="min-h-0 flex-1"
      hideViewOptions
      columns={columns}
      data={rows}
      getRowId={(r) => r.id}
      toolbar={<CardTitle>最近在上面做过的</CardTitle>}
      empty={<EmptyState size="sm" title="还没有在它上面做过什么" />}
    />
  )
}

function Machine({ h }: { h: HostDetail }) {
  const time = useTime()
  const navigate = useNavigate()
  const remove = useRemoveHost()
  const [editing, setEditing] = useState(false)
  const f = h.facts
  return (
    <Panel
      title="机器情况"
      className="min-h-0 lg:overflow-y-auto"
      actions={
        <RowActions
          actions={[
            { label: '修改', perm: 'operate', onClick: () => setEditing(true) },
            {
              label: '删除',
              perm: 'operate',
              danger: true,
              onClick: async () => {
                if (await remove(h)) await navigate({ to: '/hosts' })
              },
            },
          ]}
        />
      }
    >
      <DescriptionList
        cols={1}
        layout="horizontal"
        items={[
          { label: '状态', value: <HostState host={h} /> },
          { label: 'IP', value: h.ip },
          { label: '其他 IP', value: (f.ips ?? []).filter((ip) => ip !== h.ip).join('、') },
          { label: '系统', value: f.os },
          { label: '内核', value: `${f.kernel} · ${f.arch}` },
          { label: '配置', value: `${f.cpu} 核 · 内存 ${size(f.memory)}` },
          ...(f.disks ?? []).map((d, i) => ({
            label: i ? '' : '磁盘',
            value: (
              <div className="space-y-1.5">
                <div className="flex flex-wrap justify-between gap-x-3">
                  <span className="break-all">{d.path}</span>
                  <span className="text-13 tabular-nums text-muted-foreground">
                    剩 {size(d.free)}，共 {size(d.total)}
                  </span>
                </div>
                <Progress
                  value={d.total - d.free}
                  max={d.total}
                  tone={d.free / d.total < 0.1 ? 'danger' : 'neutral'}
                />
              </div>
            ),
          })),
          {
            label: '执行用户',
            value: f.root ? 'root' : '不是 root，装软件时可能没权限',
          },
          { label: '接入时间', value: time(h.createdAt) },
        ]}
      />
      {editing && <EditHost host={h} onClose={() => setEditing(false)} />}
    </Panel>
  )
}
