import { useLayoutEffect, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { envKeys, type Environment } from '@/lib/env'
import { statusOf } from '@/lib/status'
import { opsKeys, type OpsScript } from '../api'
import type { useRegistry } from '../scriptParams/registry'
import { loadNodes, registration, type RecordRow, type Registration } from './records'
import L from './messages.json'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  FormDrawer,
  Hint,
  Input,
  LOADED,
  Notice,
  StatusDot,
  Time,
  TIME_WIDTH,
} from '@/kit'

const C = msg.common
const columns: Column<RecordRow>[] = [
  {
    key: 'node',
    title: L.node,
    render: (_, r) => (
      <div className="flex flex-col gap-1">
        <strong>{r.nodeName}</strong>
        <Hint>{r.nodeId}</Hint>
      </div>
    ),
  },
  {
    key: 'state',
    title: L.state,
    width: 144,
    render: (_, r) => (
      <StatusDot tone={statusOf('scriptNodeSync', r.state).tone}>{L[r.state]}</StatusDot>
    ),
  },
  { key: 'revision', title: L.package, width: 112, render: (_, r) => r.syncedRevision ?? C.empty },
  { key: 'time', title: L.time, width: TIME_WIDTH, render: (_, r) => <Time value={r.syncedAt} /> },
]

type Scope = { env: string; app: string; actor: string; subject?: string }

export function useNodeStatus(
  scope: Scope,
  enabled: boolean,
  registry: ReturnType<typeof useRegistry>,
) {
  const { env, app, actor, subject } = scope
  const client = useQueryClient()
  const [selected, setSelected] = useState<Registration & { context: string }>()
  const context = JSON.stringify(scope)
  const active = (script: Registration) => {
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
    const me = client.getQueryState<Me>(authKeys.me)
    const envs = client.getQueryState<Environment[]>(envKeys.list)
    const source = client.getQueryState<OpsScript[]>([
      ...opsKeys.scripts(env),
      'registry',
      app,
      actor,
    ])
    const row = source?.data?.find((s) => s.id === script.id)
    const current = row && registration(row, env, app)
    return (
      enabled &&
      !nav?.error &&
      nav?.data?.environmentId === env &&
      nav.data.permissions.includes('ops.record:read') &&
      nav.data.permissions.includes('node.agent:read') &&
      !me?.error &&
      me?.data?.user?.id === actor &&
      me.data.user.subjectType === subject &&
      !envs?.error &&
      envs?.data?.find((e) => e.id === env)?.appId === app &&
      !source?.error &&
      current?.revision === script.revision &&
      current.sha256 === script.sha256 &&
      current.name === script.name &&
      current.approvedAt === script.approvedAt
    )
  }
  const valid = selected?.context === context && active(selected)
  useLayoutEffect(() => {
    if (selected && !valid) setSelected(undefined)
  }, [selected, valid])
  const close = () => setSelected(undefined)
  return {
    action(row: OpsScript) {
      const script = enabled && registration(row, env, app)
      return script
        ? {
            key: 'nodeStatus',
            label: L.action,
            onClick: () => {
              if (active(script)) setSelected({ ...script, context })
            },
          }
        : false
    },
    drawer: selected && valid && (
      <NodeStatus
        key={selected.id}
        env={env}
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

function NodeStatus({
  env,
  script,
  allowed,
  close,
  reload,
}: {
  env: string
  script: Registration & { context: string }
  allowed: () => boolean
  close: () => void
  reload: () => void
}) {
  const [term, setTerm] = useState('')
  const [history, setHistory] = useState<string[]>([])
  const q = term.trim()
  const query = useQuery({
    queryKey: [
      env,
      'ops',
      'script-node-status',
      script.context,
      script.id,
      script.sha256,
      script.revision,
      script.approvedAt,
      q,
      history.at(-1),
    ],
    queryFn: ({ signal }) => loadNodes(env, script, q, history, signal, allowed),
    retry: false,
    gcTime: 0,
    staleTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  })
  const error = query.error?.message
  const items = !error && !query.isFetching ? query.data?.items : undefined
  const next = items && query.data?.nextCursor
  const retry = () => {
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
        items &&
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
        <div className="flex flex-wrap items-center justify-between gap-2">
          <strong>{script.name}</strong>
          <Hint>
            {L.revision}
            {C.colon}
            {script.revision}
          </Hint>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Hint>{msg.ops.scripts.cols.digest}</Hint>
          <CopyText value={script.sha256} />
        </div>
        <Notice>{L.hint}</Notice>
        <div className="flex items-center gap-2">
          <Input
            aria-label={L.search}
            placeholder={L.search}
            clearable
            value={term}
            disabled={error === L.changed || error === L.denied}
            onChange={(event) => {
              setTerm(event.target.value)
              setHistory([])
            }}
          />
          {!error && (
            <Button variant="outline" disabled={query.isFetching} onClick={retry}>
              {C.refresh}
            </Button>
          )}
        </div>
        {query.isFetching ? (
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
          <DataTable<RecordRow>
            variant="inset"
            noFoot
            ariaLabel={L.title}
            rowKey={(r) => r.nodeId}
            columns={columns}
            data={items}
            query={LOADED}
            empty={{ title: q ? L.noMatch : L.empty }}
          />
        )}
      </div>
    </FormDrawer>
  )
}
