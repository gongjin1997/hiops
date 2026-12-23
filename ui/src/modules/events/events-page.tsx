import { useInfiniteQuery } from '@tanstack/react-query'
import type { ColumnDef } from '@tanstack/react-table'
import { useMemo } from 'react'
import { Page } from '@/components/common/page'
import { SearchInput } from '@/components/common/search-input'
import { EmptyState, NoResults } from '@/components/common/states'
import { DataTable } from '@/components/data-table'
import { Button } from '@/components/ui/button'
import { useListParams, type ListSearch } from '@/hooks/use-list-params'
import { useTime } from '@/lib/time'
import type { Event } from '@/types/api'
import { listEvents, pageSize } from './api'

/** 操作记录：谁在什么时候做了什么，新的在前 */
export function EventsPage() {
  const { search, setSearch, resetSearch } = useListParams<ListSearch>()
  const word = search.keyword ?? ''
  const time = useTime()
  const query = useInfiniteQuery({
    queryKey: ['events', word],
    initialPageParam: 0,
    queryFn: ({ pageParam, signal }) => listEvents(word, pageParam, signal),
    getNextPageParam: (last) => (last.length < pageSize ? undefined : last[last.length - 1].id),
  })
  const columns = useMemo<ColumnDef<Event>[]>(
    () => [
      { id: 'at', header: '时间', cell: ({ row }) => time(row.original.at, true) },
      { accessorKey: 'user', header: '用户' },
      { accessorKey: 'action', header: '操作' },
      { accessorKey: 'target', header: '对象' },
      {
        accessorKey: 'detail',
        header: '说明',
        cell: ({ row }) => (
          <span className="block max-w-[720px] truncate" title={row.original.detail}>
            {row.original.detail}
          </span>
        ),
      },
    ],
    [time],
  )
  return (
    <Page title="操作记录" fill="screen">
      <DataTable
        fill
        tableId="events"
        columns={columns}
        data={query.data?.pages.flat()}
        getRowId={(e) => String(e.id)}
        loading={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        onRefresh={() => void query.refetch()}
        fetching={query.isFetching && !query.isFetchingNextPage}
        toolbar={
          <SearchInput
            value={word}
            placeholder="搜用户、操作、对象"
            onSearch={(keyword) => setSearch({ keyword })}
          />
        }
        empty={word ? <NoResults onReset={resetSearch} /> : <EmptyState title="还没有记录" />}
        footer={
          query.hasNextPage && (
            <Button
              variant="ghost"
              className="w-full"
              loading={query.isFetchingNextPage}
              onClick={() => void query.fetchNextPage()}
            >
              再看更早的
            </Button>
          )
        }
      />
    </Page>
  )
}
