import { useEffect, useLayoutEffect, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'

import { Search } from 'lucide-react'
import { msg } from '@/i18n'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { envKeys, type Environment } from '@/lib/env'
import { opsKeys, type OpsScript } from '../api'
import type { useRegistry } from '../scriptParams/registry'
import { loadReferences, rowKey, selection, type Reference } from './references'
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
  Tag,
} from '@/kit'

const C = msg.common
const columns: Column<Reference>[] = [
  {
    key: 'template',
    title: L.template,
    render: (_, r) => (
      <div className="flex flex-col gap-1">
        <strong>{r.templateName || C.empty}</strong>
        <Hint>{r.templateId}</Hint>
      </div>
    ),
  },
  { key: 'version', title: L.version, width: 116, dataIndex: 'templateVersion' },
  {
    key: 'kinds',
    title: L.kinds,
    width: 320,
    render: (_, r) => (
      <div className="flex flex-wrap items-center gap-1">
        {r.kinds.map((k) => (
          <Tag key={k}>{L[k]}</Tag>
        ))}
      </div>
    ),
  },
]

type Scope = { env: string; app: string; actor: string; subject?: string }
type Selected = NonNullable<ReturnType<typeof selection>> & { context: string }

export function useTemplateReferences(
  scope: Scope,
  enabled: boolean,
  registry: ReturnType<typeof useRegistry>,
) {
  const { env, app, actor, subject } = scope
  const client = useQueryClient()
  const [selected, setSelected] = useState<Selected>()
  const context = JSON.stringify(scope)

  function active(script: Selected) {
    if (!enabled || script.context !== context) return false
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
    return (
      !nav?.error &&
      nav?.data?.environmentId === env &&
      nav.data.permissions.includes('ops.record:read') &&
      nav.data.permissions.includes('deploy.template:read') &&
      !me?.error &&
      me?.data?.user?.id === actor &&
      me.data.user.subjectType === subject &&
      !envs?.error &&
      envs?.data?.find((e) => e.id === env)?.appId === app &&
      !source?.error &&
      !!row &&
      selection(row, env, app)?.stamp === script.stamp
    )
  }

  const valid = selected && active(selected)
  useLayoutEffect(() => {
    if (selected && !valid) setSelected(undefined)
  }, [selected, valid])
  const close = () => setSelected(undefined)
  return {
    action(row: OpsScript) {
      const script = enabled && selection(row, env, app)
      if (!script) return false
      return {
        key: 'references',
        label: L.action,
        onClick: () => {
          const next = { ...script, context }
          if (active(next)) setSelected(next)
        },
      }
    },
    drawer: selected && valid && (
      <TemplateReferences
        key={selected.stamp}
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

function TemplateReferences({
  env,
  script,
  allowed,
  close,
  reload,
}: {
  env: string
  script: Selected
  allowed: () => boolean
  close: () => void
  reload: () => void
}) {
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
    queryKey: [
      env,
      'ops',
      'script-template-references',
      script.context,
      script.stamp,
      pending ? null : q,
      history.at(-1),
    ],
    enabled: !pending,
    queryFn: ({ signal }) => loadReferences(env, script.id, q, history, signal, allowed),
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
        <div className="flex flex-wrap items-center justify-between gap-2">
          <strong>{script.name}</strong>
          <div className="flex flex-wrap items-center gap-1">
            <Hint>{L.scriptId}</Hint>
            <CopyText value={script.id} />
          </div>
        </div>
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
          <DataTable<Reference>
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
