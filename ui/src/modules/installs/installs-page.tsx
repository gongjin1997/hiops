import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import type { ColumnDef } from '@tanstack/react-table'
import { Download, Plus } from 'lucide-react'
import { useMemo } from 'react'
import { FacetedFilter } from '@/components/common/faceted-filter'
import { Can } from '@/components/common/misc'
import { Page } from '@/components/common/page'
import { SearchInput } from '@/components/common/search-input'
import { EmptyState, NoResults } from '@/components/common/states'
import { linkClass, nameClass } from '@/components/common/value'
import { DataTable, useLocalPagination } from '@/components/data-table'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'
import { useListParams } from '@/hooks/use-list-params'
import { useTime } from '@/lib/time'
import { useEnv } from '@/stores/env'
import type { InstallRow } from '@/types/api'
import { packageKinds } from '@/types/dict'
import { installApi, installsQuery } from './api'
import { Guide } from './guide'
import type { InstallSearch } from './routes'
import { InstallState, settled, stateGroups } from './state'

/** 安装部署：这个环境里装了什么、好不好、从哪里打开。还什么都没装时显示三步引导 */
export function InstallsPage() {
  const env = useEnv()
  const time = useTime()
  const { search, setSearch, resetSearch } = useListParams<InstallSearch>()
  const removed = !!search.removed
  const query = useQuery(installsQuery(env, removed))

  const word = (search.keyword ?? '').toLowerCase()
  const wanted = stateGroups.filter((g) => search.state?.includes(g.value)).flatMap((g) => g.has)
  const shown = query.data?.filter(
    (r) =>
      (!search.kind?.length || search.kind.includes(r.kind)) &&
      (removed || !wanted.length || wanted.includes(r.status)) &&
      [r.name, r.title, r.package, ...r.hosts].some((v) => v.toLowerCase().includes(word)),
  )
  const { rows, pagination } = useLocalPagination(shown)
  const columns = useMemo<ColumnDef<InstallRow>[]>(
    () => [
      {
        accessorKey: 'name',
        header: '名称',
        meta: { alwaysVisible: true },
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
      { id: 'kind', header: '类型', cell: ({ row }) => packageKinds.label(row.original.kind) },
      {
        id: 'status',
        header: '状态',
        cell: ({ row: { original: r } }) => (
          <span className="flex items-center gap-2">
            <InstallState status={r.status} action={r.action} />
            {settled(r.status) &&
              (r.outdated ? (
                <Badge tone="warning" title="它用到的安装改过，点进去更新">
                  设置旧了
                </Badge>
              ) : (
                r.latest && (
                  <Badge tone="info" title={`可以升级到 ${r.latest}`}>
                    有新版本
                  </Badge>
                )
              ))}
          </span>
        ),
      },
      {
        id: 'hosts',
        header: '机器',
        cell: ({ row: { original: r } }) => (
          <span title={r.hosts.join('、')}>
            {r.hosts.length > 1 ? `${r.hosts[0]} 等 ${r.hosts.length} 台` : r.hosts[0]}
          </span>
        ),
      },
      {
        id: 'address',
        header: '访问地址',
        cell: ({ row: { original: r } }) =>
          r.address ? (
            <a
              className={`${linkClass} block max-w-[320px] truncate`}
              href={r.address}
              target="_blank"
              rel="noreferrer"
            >
              {r.address}
            </a>
          ) : (
            '-'
          ),
      },
      {
        id: 'at',
        header: removed ? '删除时间' : '最近改动',
        cell: ({ row: { original: r } }) => time(r.removedAt ?? r.updatedAt),
      },
    ],
    [removed, time],
  )
  if (query.data && !query.data.length && !removed) return <Guide />
  return (
    <Page title="安装部署" fill="screen">
      <DataTable
        fill
        tableId="installs"
        columns={columns}
        data={rows}
        pagination={pagination}
        getRowId={(r) => r.id}
        loading={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        toolbar={
          <>
            <SearchInput
              value={search.keyword}
              placeholder="搜名称、软件、机器"
              onSearch={(keyword) => setSearch({ keyword })}
            />
            <FacetedFilter
              title="类型"
              options={packageKinds.options}
              value={search.kind}
              onChange={(kind) => setSearch({ kind })}
            />
            {!removed && (
              <FacetedFilter
                title="状态"
                options={stateGroups}
                value={search.state}
                onChange={(state) => setSearch({ state })}
              />
            )}
            <label className="flex items-center gap-2 pl-1 text-sm">
              <Switch
                size="sm"
                checked={removed}
                onCheckedChange={(on) => setSearch({ removed: on || undefined })}
              />
              看已卸载的
            </label>
          </>
        }
        actions={
          <>
            <Button variant="outline" asChild>
              <a href={installApi.exportUrl(env)}>
                <Download />
                导出交付清单
              </a>
            </Button>
            <Can perm="operate">
              <Button asChild>
                <Link to="/installs/new">
                  <Plus />
                  安装软件
                </Link>
              </Button>
            </Can>
          </>
        }
        empty={
          query.data?.length ? (
            <NoResults
              onReset={() => (removed ? setSearch({ keyword: '', kind: [] }) : resetSearch())}
            />
          ) : (
            <EmptyState title="没有卸载过东西" />
          )
        }
      />
    </Page>
  )
}
