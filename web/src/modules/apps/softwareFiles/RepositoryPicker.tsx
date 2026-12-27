import { useState } from 'react'
import { useInfiniteQuery } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { envApi } from '@/lib/env'
import { formatNumber } from '@/lib/format'
import { api } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import M from '../stepMessages.json'
import L from './messages.json'
import { Hint, Input, PickList } from '@/kit'

export type RepositoryChoice = { id: string; sha256: string }
type Candidate = RepositoryChoice & {
  name: string
  software: string
  version: string
  sizeBytes: number
}
type Page = { items: Candidate[]; nextCursor?: string }

export function validChoice(item: RepositoryChoice | undefined): item is RepositoryChoice {
  return (
    typeof item?.id === 'string' &&
    !!item.id &&
    item.id === item.id.trim() &&
    !item.id.includes('\0') &&
    typeof item.sha256 === 'string' &&
    /^[a-f\d]{64}$/.test(item.sha256)
  )
}

async function candidates(env: string, q: string, cursor: string, signal: AbortSignal) {
  const page = await api.get<Page>(envApi(env, '/deploy/software-files/candidates'), {
    query: { q, limit: 20, cursor },
    signal,
  })
  if (
    !Array.isArray(page?.items) ||
    (page.nextCursor !== undefined && typeof page.nextCursor !== 'string')
  )
    throw new Error(L.bad)
  const items = page.items.map((item) => {
    if (
      !validChoice(item) ||
      typeof item.name !== 'string' ||
      !item.name.trim() ||
      typeof item.software !== 'string' ||
      typeof item.version !== 'string' ||
      !Number.isSafeInteger(item.sizeBytes) ||
      item.sizeBytes < 0 ||
      item.sizeBytes > 32 * 1024 * 1024
    )
      throw new Error(L.bad)
    const { id, name, software, version, sha256, sizeBytes } = item
    return { id, name, software, version, sha256, sizeBytes }
  })
  return { items, nextCursor: page.nextCursor }
}

export function RepositoryPicker({
  env,
  scope,
  chosen,
  onChange,
}: {
  env: string
  scope: string
  chosen?: RepositoryChoice
  onChange: (value?: RepositoryChoice) => void
}) {
  const [q, setQ] = useState('')
  const files = useInfiniteQuery({
    queryKey: [env, 'apps', 'software-files', scope, q],
    initialPageParam: '',
    queryFn: ({ pageParam, signal }) => candidates(env, q, pageParam, signal),
    getNextPageParam: (page, _, _cursor, seen) =>
      page.nextCursor && !seen.includes(page.nextCursor) ? page.nextCursor : undefined,
    retry: false,
    gcTime: 0,
    refetchOnWindowFocus: false,
  })
  const status = isApiError(files.error) ? files.error.status : undefined
  const items = new Map(
    files.data?.pages.flatMap((page) => page.items).map((item) => [item.id, item]),
  )
  return (
    <div className="flex flex-col gap-2">
      <Input
        aria-label={L.search}
        placeholder={L.search}
        value={q}
        clearable
        onChange={(e) => {
          onChange()
          setQ(e.target.value)
        }}
      />
      <PickList
        label={L.list}
        loading={files.isLoading}
        busy={files.isFetching}
        error={
          files.isError ? (status === 403 ? L.denied : status === 404 ? L.gone : L.bad) : undefined
        }
        onRetry={status !== 403 && status !== 404 ? () => void files.refetch() : undefined}
        empty={q ? L.noMatch : L.empty}
        items={[...items.values()].map(({ id, name, software, version, sha256, sizeBytes }) => ({
          key: id,
          title: name,
          meta: [
            [software, version].filter(Boolean).join(' '),
            <>
              {L.id}
              {msg.common.colon}
              {id}
            </>,
            `${formatNumber(sizeBytes)} ${M.bytes}`,
            <>
              {L.sha}
              {msg.common.colon}
              {sha256}
            </>,
          ],
        }))}
        selected={chosen && items.get(chosen.id)?.sha256 === chosen.sha256 ? chosen.id : undefined}
        onPick={(id) => {
          const item = items.get(id)
          if (item) onChange({ id, sha256: item.sha256 })
        }}
        onMore={
          files.hasNextPage
            ? () => {
                onChange()
                void files.fetchNextPage()
              }
            : undefined
        }
        loadingMore={files.isFetchingNextPage}
      />
      <Hint>{L.note}</Hint>
    </div>
  )
}
