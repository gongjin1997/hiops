import { type ReactNode, useEffect, useLayoutEffect, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'

import { Search } from 'lucide-react'
import { msg } from '@/i18n'
import type { OpsScript } from '../api'
import { currentScript, type ScriptScope, type useRegistry } from '@/domain/Scripts/registry'
import { Button, type Column, DataTable, FormDrawer, Hint, Input, LOADED, Notice } from '@/kit'

import { readPage, type DetailLabels, type DetailPage } from './page'

const C = msg.common
type Script = { id: string; name: string }
export type ScriptDetail<S extends Script, T extends object> = {
  path: 'node-status' | 'template-references'
  permission: 'node.agent:read' | 'deploy.template:read'
  labels: DetailLabels
  columns: Column<T>[]
  rowKey: (row: T) => string
  select: (row: OpsScript, env: string) => S | undefined
  parse: (raw: unknown, s: S, history: string[]) => DetailPage<T>
  heading: (s: S) => ReactNode
}

export function useScriptDetail<S extends Script, T extends object>(
  scope: ScriptScope,
  enabled: boolean,
  registry: ReturnType<typeof useRegistry>,
  detail: ScriptDetail<S, T>,
) {
  const { env } = scope
  const client = useQueryClient()
  type Selected = S & { stamp: string }
  const [selected, setSelected] = useState<Selected>()
  const choose = (row: OpsScript) => {
    const s = enabled && detail.select(row, env)
    if (!s) return
    const stamp = JSON.stringify([
      scope,
      s,
      row.status,
      row.revision,
      row.sha256,
      row.digestMismatch,
      row.updatedAt,
      row.approvedAt,
    ])
    return { ...s, stamp }
  }
  const active = (script: Selected) => {
    const row = currentScript(client, scope, script.id, detail.permission)
    return !!row && choose(row)?.stamp === script.stamp
  }
  const valid = selected && active(selected)
  useLayoutEffect(() => {
    if (selected && !valid) setSelected(undefined)
  }, [selected, valid])
  const close = () => setSelected(undefined)
  return {
    action(row: OpsScript) {
      const s = choose(row)
      if (!s) return false
      return {
        key: detail.path,
        label: detail.labels.action,
        onClick: () => {
          if (active(s)) setSelected(s)
        },
      }
    },
    drawer: selected && valid && (
      <Details
        key={selected.stamp}
        env={env}
        detail={detail}
        script={selected}
        allowed={() => active(selected)}
        close={close}
        reload={() => {
          close()
          void registry.refetch()
        }}
      />
    ),
  }
}

function Details<S extends Script, T extends object>({
  env,
  detail,
  script,
  allowed,
  close,
  reload,
}: {
  env: string
  detail: ScriptDetail<S, T>
  script: S & { stamp: string }
  allowed: () => boolean
  close: () => void
  reload: () => void
}) {
  const { labels: L, columns, rowKey } = detail
  const [term, setTerm] = useState('')
  const [history, setHistory] = useState<string[]>([])
  const [q, setQ] = useState('')
  const [composing, setComposing] = useState(false)
  // 输入一变就退出原查询。等输入法选词完成，再按回车或停输提交检索。
  const pending = composing || term.trim() !== q
  useEffect(() => {
    if (composing || !pending) return
    const timer = window.setTimeout(() => setQ(term.trim()), 300)
    return () => window.clearTimeout(timer)
  }, [term, composing, pending])
  const query = useQuery({
    queryKey: [env, 'ops', detail.path, script.stamp, pending ? null : q, history.at(-1)],
    enabled: !pending,
    queryFn: async ({ signal }) => {
      const raw = await readPage(env, script.id, detail.path, q, history, signal, allowed, L)
      return detail.parse(raw, script, history)
    },
    retry: false,
    gcTime: 0,
    staleTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  })
  const error = query.isPaused ? L.failed : query.error?.message
  const page = query.isSuccess && query.fetchStatus === 'idle' ? query.data : undefined
  const next = page?.nextCursor
  function retry() {
    if (error === L.changed) reload()
    else if (error === L.cursor && history.length) setHistory([])
    else void query.refetch()
  }

  return (
    <FormDrawer
      open
      readOnly
      title={L.title}
      onClose={close}
      onSubmit={close}
      extraFooter={
        page &&
        (!!history.length || next) && (
          <div className="flex flex-wrap items-center gap-2">
            <Button
              variant="outline"
              disabled={!history.length}
              onClick={() => setHistory(history.slice(0, -1))}
            >
              {C.prevPage}
            </Button>
            <Hint>{C.pageOf(history.length + 1)}</Hint>
            <Button
              variant="outline"
              disabled={!next}
              onClick={() => next && setHistory([...history, next])}
            >
              {C.nextPage}
            </Button>
          </div>
        )
      }
    >
      <div className="flex flex-col gap-3">
        {detail.heading(script)}
        <Notice>{L.hint}</Notice>
        <div className="flex items-center gap-2">
          <Input
            leading={<Search aria-hidden />}
            aria-label={L.search}
            placeholder={L.search}
            clearable
            value={term}
            disabled={error === L.denied || error === L.changed}
            onCompositionStart={() => setComposing(true)}
            onCompositionEnd={() => setComposing(false)}
            onEnter={(event) => {
              if (!composing && !event.nativeEvent.isComposing) setQ(term.trim())
            }}
            onChange={(event) => {
              const value = event.target.value
              setTerm(value)
              setHistory([])
              if (!value) setQ('')
            }}
          />
          {!error && (
            <Button variant="outline" disabled={pending || query.isFetching} onClick={retry}>
              {C.refresh}
            </Button>
          )}
        </div>
        {pending || query.isFetching ? (
          <Hint>{C.loading}</Hint>
        ) : error ? (
          <Notice
            type="error"
            action={
              error !== L.denied &&
              error !== L.query && (
                <Button variant="outline" size="sm" onClick={retry}>
                  {error === L.changed ? L.reload : error === L.cursor ? L.restart : C.retry}
                </Button>
              )
            }
          >
            <span>{error}</span>
          </Notice>
        ) : (
          <DataTable<T>
            variant="inset"
            noFoot
            ariaLabel={L.title}
            rowKey={rowKey}
            columns={columns}
            data={page?.items}
            query={LOADED}
            empty={{ title: q ? L.noMatch : L.empty }}
          />
        )}
      </div>
    </FormDrawer>
  )
}
