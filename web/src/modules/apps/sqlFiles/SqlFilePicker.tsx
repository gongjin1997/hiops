import { useState } from 'react'
import { useInfiniteQuery, useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { formatNumber } from '@/lib/format'
import { isApiError } from '@/lib/request/errors'
import M from '../stepMessages.json'
import { candidates, currentSqlScope, type SqlFile } from './candidates'
import L from './messages.json'
import { Hint, Input, PickList } from '@/kit'

function failure(error: Error | null) {
  if (!isApiError(error)) return L.invalid
  switch (error.status) {
    case 400:
    case 422:
      return L.query
    case 403:
      return L.denied
    case 404:
      return L.missing
    case 409:
      return L.unavailable
    default:
      return L.failed
  }
}

export function SqlFilePicker({
  env,
  scope,
  selected,
  select,
}: {
  env: string
  scope: string
  selected?: SqlFile
  select: (file?: SqlFile) => void
}) {
  const client = useQueryClient()
  const [search, setSearch] = useState('')
  const q = search.trim()
  const files = useInfiniteQuery({
    queryKey: [env, 'apps', 'sql-files', scope, q],
    initialPageParam: '',
    retry: false,
    gcTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    queryFn: ({ pageParam, signal }) => candidates(client, env, scope, q, pageParam, signal),
    getNextPageParam: (page, _, _cursor, seen) =>
      page.nextCursor && !seen.includes(page.nextCursor) ? page.nextCursor : undefined,
  })
  const items = files.data?.pages.flatMap((page) => page.items) ?? []
  const conflict =
    new Set(items.map((item) => item.sqlFile)).size !== items.length ||
    new Set(items.map((item) => item.path)).size !== items.length
  const error = conflict ? L.invalid : files.isError ? failure(files.error) : undefined
  return (
    <div className="flex flex-col gap-2">
      <Input
        clearable
        aria-label={L.search}
        placeholder={L.search}
        value={search}
        onChange={(e) => {
          select()
          setSearch(e.target.value)
        }}
      />
      <PickList
        label={L.list}
        loading={files.isPending}
        busy={files.isFetching}
        error={error}
        onRetry={
          error === L.failed
            ? () => {
                select()
                void files.refetch()
              }
            : undefined
        }
        empty={q ? L.noMatch : L.empty}
        items={items.map((file) => ({
          key: file.sqlFile,
          title: file.path,
          meta: [
            `${formatNumber(file.sizeBytes)} ${M.bytes}`,
            <>
              {L.digest}
              {msg.common.colon}
              {file.sha256}
            </>,
          ],
        }))}
        selected={
          selected &&
          items.some((f) => f.sqlFile === selected.sqlFile && f.sha256 === selected.sha256)
            ? selected.sqlFile
            : undefined
        }
        onPick={(key) => {
          const file = items.find((f) => f.sqlFile === key)
          if (file && currentSqlScope(client, env) === scope) select(file)
        }}
        onMore={
          files.hasNextPage
            ? () => {
                select()
                void files.fetchNextPage()
              }
            : undefined
        }
        loadingMore={files.isFetchingNextPage}
      />
      <Hint>{L.hint}</Hint>
    </div>
  )
}
