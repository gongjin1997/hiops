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

type Attachment = { id: string; name: string; sha256: string; sizeBytes: number }
type Page = { items: Attachment[]; nextCursor?: string }

function valid(item: Attachment) {
  return (
    typeof item?.id === 'string' &&
    !!item.id &&
    item.id === item.id.trim() &&
    !item.id.includes('\0') &&
    typeof item.name === 'string' &&
    !!item.name.trim() &&
    typeof item.sha256 === 'string' &&
    /^[a-f\d]{64}$/.test(item.sha256) &&
    Number.isSafeInteger(item.sizeBytes) &&
    item.sizeBytes >= 0 &&
    item.sizeBytes <= 32 * 1024 * 1024
  )
}

async function read(env: string, q: string, cursor: string, signal: AbortSignal): Promise<Page> {
  const page = await api.get<Page>(envApi(env, '/deploy/template-attachments/candidates'), {
    signal,
    query: { q, limit: 20, cursor },
  })
  if (
    !Array.isArray(page?.items) ||
    !page.items.every(valid) ||
    (page.nextCursor !== undefined && typeof page.nextCursor !== 'string')
  )
    throw new Error(L.bad)
  return {
    items: page.items.map(({ id, name, sha256, sizeBytes }) => ({ id, name, sha256, sizeBytes })),
    nextCursor: page.nextCursor,
  }
}

type Props = { env: string; scope: string; value: string; select: (id: string) => void }

export function AttachmentPicker({ env, scope, value, select }: Props) {
  const [q, setQ] = useState('')
  const files = useInfiniteQuery({
    queryKey: [env, 'apps', 'template-attachments', scope, q],
    queryFn: ({ pageParam, signal }) => read(env, q, pageParam, signal),
    initialPageParam: '',
    retry: false,
    gcTime: 0,
    refetchOnWindowFocus: false,
    getNextPageParam: (page, _, _last, cursors) =>
      page.nextCursor && !cursors.includes(page.nextCursor) ? page.nextCursor : undefined,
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
          select('')
          setQ(e.target.value)
        }}
      />
      <PickList
        label={L.list}
        loading={files.isLoading}
        busy={files.isFetching}
        error={
          files.isError
            ? status === 403
              ? L.denied
              : status === 404
                ? L.missing
                : L.bad
            : undefined
        }
        onRetry={status !== 403 && status !== 404 ? () => void files.refetch() : undefined}
        empty={q ? L.noMatch : L.empty}
        items={[...items.values()].map((file) => ({
          key: file.id,
          title: file.name,
          meta: [
            <>
              {L.id}
              {msg.common.colon}
              {file.id}
            </>,
            `${formatNumber(file.sizeBytes)} ${M.bytes}`,
            file.sha256,
          ],
        }))}
        selected={value || undefined}
        onPick={select}
        onMore={
          files.hasNextPage
            ? () => {
                select('')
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
