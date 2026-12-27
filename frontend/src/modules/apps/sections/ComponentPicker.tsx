import { useLayoutEffect, useRef, useState } from 'react'

import type { ComponentRecord } from '@/api/schema'
import { msg } from '@/i18n'
import { errorText } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { expandComponent, useComponents, type TemplateStep } from '../api'
import { stepKeyAt } from '../util'
import s from '../apps.module.css'
import {
  Button,
  EmptyState,
  ErrorState,
  FormDrawer,
  FormLock,
  Loading,
  Mono,
  Notice,
  Pagination,
  SearchInput,
} from '@/kit'

const C = msg.apps.components
const S = msg.apps.editor.steps
const pageSize = 10

type Props = { env: string; close: () => void } & (
  | { download: (row: ComponentRecord) => Promise<void> }
  | {
      steps: TemplateStep[]
      position: number
      insert: (item: ComponentRecord, steps: TemplateStep[]) => void
    }
)

export function ComponentPicker(props: Props) {
  const { env, close } = props
  const inserting = 'insert' in props
  const [q, setQ] = useState('')
  const [page, setPage] = useState(1)
  const [busy, setBusy] = useState('')
  const [error, setError] = useState('')
  const [stale, setStale] = useState(false)
  const query = useComponents(env, { q, page, pageSize, usableOnly: inserting })
  const pending = useRef<AbortController | null>(null)
  useLayoutEffect(() => () => pending.current?.abort(), [env])

  const choose = async (row: ComponentRecord) => {
    if (
      pending.current ||
      stale ||
      (inserting && (!row.insertable || row.disabled || row.readOnly))
    )
      return
    const controller = new AbortController()
    pending.current = controller
    setBusy(row.id)
    setError('')
    try {
      if ('download' in props) {
        await props.download(row)
        if (!controller.signal.aborted) close()
        return
      }
      const { steps } = await expandComponent(env, row, controller.signal)
      if (controller.signal.aborted) return
      // 整组接收本次展开分配的键，绝不取列表里的旧键作替代。
      const part = new Set<string>()
      const taken = new Set(props.steps.map(stepKeyAt))
      if (
        !steps.length ||
        steps.length !== row.stepCount ||
        !steps.every((st): st is TemplateStep => {
          const source = st.sourceComponent
          if (
            !st.key ||
            !st.type ||
            part.has(st.key) ||
            taken.has(st.key) ||
            source?.id !== row.id ||
            source.revision !== row.revision ||
            source.name !== row.name ||
            (source.code ?? '') !== (row.code ?? '') ||
            st.dependsOn?.some((k) => !part.has(k))
          )
            return false
          part.add(st.key)
          return true
        })
      ) {
        throw new Error(C.invalid)
      }
      props.insert(row, steps)
    } catch (err) {
      if (controller.signal.aborted) return
      const conflict = isApiError(err) && [404, 409].includes(err.status)
      setStale(conflict)
      setError(
        conflict
          ? C.changed
          : isApiError(err) && err.fieldErrors.length
            ? err.fieldErrors.map((f) => `${f.field} · ${f.message}`).join(msg.common.listSep)
            : errorText(err),
      )
    } finally {
      pending.current = null
      setBusy('')
    }
  }

  const reload = async () => {
    const result = await query.refetch()
    if (!result.isError) {
      setError('')
      setStale(false)
    }
  }
  return (
    <FormDrawer
      open
      readOnly
      size={480}
      title={inserting ? S.componentTitle : C.exportTitle}
      onClose={close}
      onSubmit={close}
      extraFooter={
        <Pagination
          simple
          page={page}
          pageSize={pageSize}
          sizes={null}
          total={query.data?.total ?? 0}
          disabled={!!busy}
          onChange={setPage}
        />
      }
    >
      <div className="flex flex-col gap-4">
        <FormLock locked={!!busy}>
          <SearchInput
            value={q}
            placeholder={C.search}
            width="100%"
            onChange={(value) => {
              setQ(value.trim())
              setPage(1)
              setError('')
              setStale(false)
            }}
          />
        </FormLock>
        {inserting && (
          <span className="text-13 text-muted-foreground">
            {props.position < props.steps.length ? C.after(props.position) : C.append}
            {msg.common.titleSep}
            {C.independent}
          </span>
        )}
        {error && (
          <Notice
            type="error"
            action={
              <Button
                variant="outline"
                size="sm"
                loading={query.isFetching}
                onClick={() => void reload()}
              >
                {msg.common.refresh}
              </Button>
            }
          >
            {error}
          </Notice>
        )}
        {query.isError ? (
          <ErrorState error={query.error} onRetry={() => void reload()} />
        ) : query.isPending ? (
          <Loading />
        ) : !query.data.items.length ? (
          <EmptyState
            title={q || page > 1 ? C.noMatch : inserting ? S.componentEmpty : C.empty}
            action={
              page > 1 && (
                <Button variant="outline" onClick={() => setPage(1)}>
                  {msg.common.reset}
                </Button>
              )
            }
          />
        ) : (
          query.data.items.map((item) => (
            <div key={item.id} className={s.choice}>
              <div className="flex flex-col gap-1">
                <div className="flex flex-wrap items-center gap-2">
                  <b>{item.name}</b>
                  <span className="text-13 text-muted-foreground">{C.revision(item.revision)}</span>
                </div>
                <div className="flex flex-wrap items-center gap-2">
                  <Mono>{item.code || msg.common.empty}</Mono>
                  {C.count(item.stepCount)}
                </div>
                <span className="text-13 text-muted-foreground">
                  {item.disabledReason || item.steps.map((st) => st.name || st.type).join(' → ')}
                </span>
              </div>
              <Button
                variant="outline"
                size="sm"
                loading={busy === item.id}
                disabled={
                  !!busy ||
                  stale ||
                  (inserting && (!item.insertable || item.disabled || item.readOnly))
                }
                onClick={() => void choose(item)}
              >
                {inserting ? C.insert : msg.common.export}
              </Button>
            </div>
          ))
        )}
      </div>
    </FormDrawer>
  )
}
