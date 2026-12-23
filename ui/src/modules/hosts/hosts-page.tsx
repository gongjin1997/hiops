import { useQuery } from '@tanstack/react-query'
import { Link, useNavigate } from '@tanstack/react-router'
import type { ColumnDef } from '@tanstack/react-table'
import { Plus, Server } from 'lucide-react'
import { useMemo, useState } from 'react'
import { FacetedFilter } from '@/components/common/faceted-filter'
import { Can } from '@/components/common/misc'
import { Page } from '@/components/common/page'
import { SearchInput } from '@/components/common/search-input'
import { EmptyState, NoResults } from '@/components/common/states'
import { linkClass, nameClass } from '@/components/common/value'
import { DataTable, RowActions, useLocalPagination } from '@/components/data-table'
import { Button } from '@/components/ui/button'
import { useListParams } from '@/hooks/use-list-params'
import { usePermission } from '@/hooks/use-permission'
import { size } from '@/lib/time'
import { useEnv } from '@/stores/env'
import type { Facts, Host } from '@/types/api'
import { hostsQuery, installNames, sizeText } from './api'
import { EditHost, useRemoveHost } from './host-actions'
import { HostState } from './host-state'
import { JoinDialog } from './join-dialog'
import type { HostSearch } from './routes'

const disks = (f: Facts) =>
  (f.disks ?? []).map((d) => `${d.path} 剩 ${size(d.free)}，共 ${size(d.total)}`).join('\n')

const states = [
  { value: 'online', label: '在线' },
  { value: 'offline', label: '离线' },
]

/** 主机资产：这个环境里有哪些机器、在不在线、上面装了什么 */
export function HostsPage() {
  const query = useQuery(hostsQuery(useEnv()))
  const operator = usePermission('operate')
  const navigate = useNavigate()
  const remove = useRemoveHost()
  const [editing, setEditing] = useState<Host | null>(null)
  const { search, setSearch, resetSearch } = useListParams<HostSearch>()

  const word = (search.keyword ?? '').toLowerCase()
  const shown = query.data?.filter(
    (h) =>
      (!search.state?.length || search.state.includes(h.online ? 'online' : 'offline')) &&
      [h.name, h.ip, ...(h.facts.ips ?? []), ...h.installs.map((i) => i.name)].some((v) =>
        v.toLowerCase().includes(word),
      ),
  )
  const { rows, pagination } = useLocalPagination(shown)
  const columns = useMemo<ColumnDef<Host>[]>(
    () => [
      {
        accessorKey: 'name',
        header: '主机名',
        meta: { alwaysVisible: true },
        cell: ({ row: { original: h } }) => (
          <Link className={nameClass} to="/hosts/$id" params={{ id: h.id }} title={h.name}>
            {h.name}
          </Link>
        ),
      },
      { accessorKey: 'ip', header: 'IP' },
      { id: 'online', header: '状态', cell: ({ row }) => <HostState host={row.original} /> },
      {
        id: 'os',
        header: '系统',
        cell: ({ row: { original: h } }) => `${h.facts.os} · ${h.facts.arch}`,
      },
      {
        id: 'size',
        header: '配置',
        cell: ({ row: { original: h } }) => <span title={disks(h.facts)}>{sizeText(h.facts)}</span>,
      },
      {
        id: 'installs',
        header: '装了什么',
        cell: ({ row: { original: h } }) =>
          h.installs.length ? (
            <span className="block max-w-[420px] truncate" title={installNames(h)}>
              {h.installs.map((i, n) => (
                <span key={i.id}>
                  {n > 0 && '、'}
                  <Link className={linkClass} to="/installs/$id" params={{ id: i.id }}>
                    {i.name}
                  </Link>
                </span>
              ))}
            </span>
          ) : (
            '-'
          ),
      },
      ...(operator
        ? [
            {
              id: 'actions',
              header: '操作',
              meta: { sticky: 'right', align: 'right', alwaysVisible: true },
              cell: ({ row: { original: h } }) => (
                <RowActions
                  actions={[
                    { label: '修改', onClick: () => setEditing(h) },
                    { label: '删除', danger: true, onClick: () => void remove(h) },
                  ]}
                />
              ),
            } satisfies ColumnDef<Host>,
          ]
        : []),
    ],
    [operator, remove],
  )
  const join = (
    <Can perm="operate">
      <Button onClick={() => setSearch({ join: true })}>
        <Plus />
        接入机器
      </Button>
    </Can>
  )
  const all = query.data
  return (
    <Page title="主机资产" fill="screen">
      <DataTable
        fill
        tableId="hosts"
        columns={columns}
        data={rows}
        pagination={pagination}
        getRowId={(h) => h.id}
        loading={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        toolbar={
          <>
            <SearchInput
              value={search.keyword}
              placeholder="搜主机名、IP、装的软件"
              onSearch={(keyword) => setSearch({ keyword })}
            />
            <FacetedFilter
              title="状态"
              options={states}
              value={search.state}
              onChange={(state) => setSearch({ state })}
            />
            {!!all?.length && (
              <span className="text-13 text-muted-foreground">
                {all.filter((h) => h.online).length} 台在线，共 {all.length} 台
              </span>
            )}
          </>
        }
        actions={join}
        empty={
          all?.length ? (
            <NoResults onReset={resetSearch} />
          ) : (
            <EmptyState
              icon={<Server />}
              title="还没有接入机器"
              description="机器接进来以后，平台就能在上面装软件。机器只要能访问平台，不用开放端口。"
              action={join}
            />
          )
        }
      />
      {editing && <EditHost host={editing} onClose={() => setEditing(null)} />}
      {operator && search.join && all && (
        <JoinDialog
          hosts={all}
          onClose={() => setSearch({ join: undefined })}
          onInstall={() => void navigate({ to: '/installs' })}
        />
      )}
    </Page>
  )
}
