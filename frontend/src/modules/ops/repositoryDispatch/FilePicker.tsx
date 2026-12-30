import { Search } from 'lucide-react'
import { useLayoutEffect, useState } from 'react'

import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { DistributionFile } from '@/api/schema'
import { msg } from '@/i18n'
import { formatBytes } from '@/lib/format'
import { candidates, currentScope } from './repository'
import L from './messages.json'
import { Button, FormDrawer, Hint, Input, Notice, OptionCards } from '@/kit'

const C = msg.common

export function FileSummary({ file }: { file: DistributionFile }) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-1 [overflow-wrap:anywhere]">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <strong>{file.name}</strong>
        <Hint>{formatBytes(file.sizeBytes)}</Hint>
      </div>
      <Hint>
        {[[file.software, file.version].filter(Boolean).join(' '), L.id + C.colon + file.id]
          .filter(Boolean)
          .join(C.titleSep)}
      </Hint>
      <span className="font-mono text-xs text-muted-foreground">
        {L.digest}
        {C.colon}
        {file.sha256}
      </span>
    </div>
  )
}

export function FilePicker({
  env,
  scope,
  close,
  apply,
  denied,
}: {
  env: string
  scope: string
  close: () => void
  apply: (file: DistributionFile) => void
  denied: () => void
}) {
  const client = useQueryClient()
  const [term, setTerm] = useState('')
  const [history, setHistory] = useState<string[]>([])
  const [picked, setPicked] = useState<DistributionFile>()
  const q = term.trim()
  const cursor = history.at(-1) ?? ''
  const list = useQuery({
    queryKey: [env, 'ops', 'dispatch-repository', scope, q, cursor],
    queryFn: ({ signal }) => candidates(client, env, scope, q, cursor, signal),
    gcTime: 0,
    staleTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  })
  const next = list.data?.nextCursor
  const error = next && history.includes(next) ? L.cursor : list.error?.message
  const files = error || list.isFetching ? [] : (list.data?.items ?? [])
  const selected = files.find((item) => item.id === picked?.id && item.sha256 === picked.sha256)
  const go = (cursors: string[]) => {
    setPicked(undefined)
    setHistory(cursors)
  }
  useLayoutEffect(() => {
    if (error === L.denied) denied()
  }, [error, denied])
  const confirm = () => {
    if (selected && currentScope(client, env) === scope) apply(selected)
  }
  return (
    <FormDrawer
      open
      dirty={false}
      title={L.title}
      onClose={close}
      onSubmit={confirm}
      submitText={L.apply}
      submitDisabled={!selected}
    >
      <div className="flex flex-col gap-3">
        <Hint>{L.hint}</Hint>
        <Input
          aria-label={L.search}
          placeholder={L.search}
          leading={<Search aria-hidden />}
          clearable
          value={term}
          onChange={(e) => {
            setTerm(e.target.value)
            go([])
          }}
        />
        {list.isFetching ? (
          <Hint>{C.loading}</Hint>
        ) : error ? (
          <Notice
            type="error"
            action={
              error !== L.query &&
              error !== L.denied && (
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => (error === L.cursor && cursor ? go([]) : void list.refetch())}
                >
                  {error === L.cursor && cursor ? L.restart : C.retry}
                </Button>
              )
            }
          >
            <span>{error}</span>
          </Notice>
        ) : !files.length ? (
          <Notice>{q ? L.noMatch : L.empty}</Notice>
        ) : (
          <div key={JSON.stringify([q, cursor])} className="max-h-[52vh] overflow-y-auto">
            <OptionCards
              columns={1}
              label={L.title}
              value={selected?.id}
              onChange={(id) => {
                const file = files.find((f) => f.id === id)
                if (file) setPicked(file)
              }}
              options={files.map((file) => ({
                value: file.id,
                title: <FileSummary file={file} />,
              }))}
            />
          </div>
        )}
        {!error && (cursor || next) && (
          <div className="flex flex-wrap items-center justify-between gap-2" aria-live="polite">
            <Button
              variant="outline"
              size="sm"
              disabled={!cursor || list.isFetching}
              onClick={() => go(history.slice(0, -1))}
            >
              {C.prevPage}
            </Button>
            <Hint>{C.pageOf(history.length + 1)}</Hint>
            <Button
              variant="outline"
              size="sm"
              disabled={!next || list.isFetching}
              onClick={() => next && go([...history, next])}
            >
              {C.nextPage}
            </Button>
          </div>
        )}
      </div>
    </FormDrawer>
  )
}
