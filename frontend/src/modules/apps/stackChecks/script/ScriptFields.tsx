import { useLayoutEffect, useRef, useState } from 'react'

import { msg } from '@/i18n'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { numeric, type Draft } from '../model'
import type { Access } from './access'
import {
  argumentsFor,
  catalog,
  compatible,
  encode,
  problem,
  sensitive,
  valueError,
  type Argument,
  type Script,
} from './model'
import L from './messages.json'
import {
  Button,
  Field,
  FormDrawer,
  Hint,
  Input,
  Notice,
  Select,
  Textarea,
  useConfirm,
  useDraftChanges,
} from '@/kit'

type Config = Draft['config']
type Props = {
  config: Config
  access?: Access
  locked: boolean
  stale: boolean
  update: (next: Config) => void
}
type State = { scripts: Script[]; excluded: boolean; failed?: boolean }
const locator = (c: Config) => (c.scriptId ? L.id : c.scriptName ? L.name : L.digest)

export function ScriptFields({ config: c, access, locked, stale, update }: Props) {
  const [state, setState] = useState<State | 'loading'>()
  const [opened, setOpened] = useState<{ session: object; config: Config }>()
  const request = useRef<AbortController | undefined>(undefined)
  const enabled = !locked && access
  const session = enabled ? enabled.session : undefined
  useLayoutEffect(
    () => () => {
      request.current?.abort()
    },
    [session, c],
  )
  const close = () => {
    request.current?.abort()
    setState(undefined)
    setOpened(undefined)
  }
  const open = async () => {
    if (!enabled || !enabled.valid()) return
    request.current?.abort()
    const controller = new AbortController()
    request.current = controller
    const { signal } = controller
    setOpened({ session: enabled.session, config: c })
    setState('loading')
    try {
      const result = await api.get<{ items: unknown[] }>(envApi(enabled.env, '/ops/scripts'), {
        signal,
        expectedStatus: 200,
        get skipAuthRedirect() {
          return signal.aborted || !enabled.valid()
        },
      })
      if (signal.aborted) return
      if (!enabled.valid() || !Array.isArray(result?.items)) throw new Error(L.failed)
      const scripts = catalog(result.items, enabled.env, enabled.app)
      setState({ scripts, excluded: scripts.length < result.items.length })
    } catch {
      if (!signal.aborted) setState({ scripts: [], excluded: false, failed: true })
    }
  }
  const binding = String(c.scriptId || c.scriptName || c.scriptDigest || '')
  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center gap-2">
        {enabled && (
          <Button variant="outline" onClick={() => void open()}>
            {L.title}
          </Button>
        )}
        {binding && (
          <Hint>
            {locator(c)} · {binding}
          </Hint>
        )}
        {binding && (
          <Hint>
            {L.count} {Object.keys(c.scriptArgs ?? {}).length} · {L.exit}{' '}
            {String(c.expectExitCode ?? 0)}
          </Hint>
        )}
      </div>
      {stale ? (
        <Notice type="warning">{L.stale}</Notice>
      ) : !locked && !access ? (
        <Hint>{L.denied}</Hint>
      ) : problem(c) ? (
        <Hint>{problem(c)}</Hint>
      ) : (
        !c.scriptId && <Hint>{L.legacy}</Hint>
      )}
      {enabled &&
        opened?.session === session &&
        opened?.config === c &&
        state &&
        (state === 'loading' || !state.scripts.length ? (
          <FormDrawer open readOnly title={L.title} onClose={close} onSubmit={close}>
            {state === 'loading' ? (
              <Hint>{msg.common.loading}</Hint>
            ) : (
              <Notice type="warning">
                {state.failed ? L.failed : state.excluded ? L.empty + L.skipped : L.empty}
              </Notice>
            )}
          </FormDrawer>
        ) : (
          <Editor
            config={c}
            list={state}
            close={close}
            apply={(next) => {
              if (request.current && !request.current.signal.aborted && enabled.valid()) {
                update(next)
                close()
              }
            }}
          />
        ))}
    </div>
  )
}

function Editor({
  config: c,
  list,
  close,
  apply,
}: {
  config: Config
  list: State
  close: () => void
  apply: (next: Config) => void
}) {
  const confirm = useConfirm()
  const draft = useDraftChanges()
  const initial = list.scripts.find((s) => compatible(c, s))
  const [script, setScript] = useState(initial)
  const [rows, setRows] = useState<Argument[]>(() => (initial ? argumentsFor(c, initial) : []))
  const [code, setCode] = useState(() => String(c.expectExitCode ?? 0))
  const [refused, setRefused] = useState<string>()
  const live = useRef(false)
  useLayoutEffect(() => {
    live.current = true
    return () => {
      live.current = false
    }
  }, [])
  const exit = numeric(code)
  const exitError = problem({ scriptId: true, expectExitCode: exit })
  const next = script && encode(c, script, rows, exit)
  const choose = (id: string) => {
    const selected = list.scripts.find((s) => s.id === id)
    if (!selected || selected === script) return
    draft.markDirty()
    setScript(selected)
    setRefused(undefined)
    setRows(argumentsFor(c, selected))
  }
  const submit = async () => {
    if (!script || !next || refused) return
    if (
      script !== initial &&
      (c.scriptId || c.scriptName || c.scriptDigest || c.scriptArgs || c.executeUser) &&
      !(await confirm({ title: L.replace, content: L.notice, okText: L.ok, warning: true }))
    )
      return
    if (live.current) apply(next)
  }
  const change = (key: string, value: string) => {
    if (sensitive(value)) {
      setRefused(key)
      return
    }
    draft.markDirty()
    if (refused === key) setRefused(undefined)
    setRows((prev) => prev.map((a) => (a.key === key ? { key, value } : a)))
  }
  return (
    <FormDrawer
      open
      title={L.title}
      onClose={close}
      onSubmit={() => void submit()}
      submitText={L.apply}
      readOnly={!next || !!refused}
      dirty={draft.dirty}
      cancelText={msg.common.cancel}
    >
      <div className="flex flex-col gap-4">
        {!!c.scriptId && !initial && <Notice type="warning">{L.unavailable}</Notice>}
        {!c.scriptId && !!(c.scriptName || c.scriptDigest) && <Notice>{L.legacy}</Notice>}
        <Field label={L.select} required>
          <Select
            aria-label={L.select}
            searchable
            value={script?.id}
            options={list.scripts.map((s) => ({ value: s.id, label: s.name + ' · ' + s.id }))}
            onChange={choose}
          />
        </Field>
        {list.excluded && <Hint>{L.skipped}</Hint>}
        {script && (
          <>
            <div className="grid grid-cols-12 gap-x-6 gap-y-5">
              <div className="col-span-12 min-w-0 lg:col-span-6">
                <Field label={L.kind}>{script.kind}</Field>
              </div>
              <div className="col-span-12 min-w-0 lg:col-span-6">
                <Field label={L.user}>{script.user || L.unbound}</Field>
              </div>
            </div>
            <Field label={L.hash}>
              <Hint>{script.digest}</Hint>
            </Field>
            <Hint>{L.policy}</Hint>
            <Field label={L.exit} required error={exitError}>
              <Input
                aria-label={L.exit}
                inputMode="numeric"
                value={code}
                onChange={(e) => {
                  draft.markDirty()
                  setCode(e.target.value)
                }}
              />
            </Field>
            <Hint>{rows.length ? L.hint : L.none}</Hint>
            {rows.map(({ key, value }) => (
              <div className="flex flex-col gap-1" key={key}>
                <Field
                  label={key}
                  error={
                    refused === key
                      ? L.sensitive
                      : value === undefined
                        ? undefined
                        : valueError(value)
                  }
                >
                  <Textarea
                    aria-label={L.arg + ' ' + key}
                    autoComplete="off"
                    value={value ?? ''}
                    autoResize={{ minRows: 1, maxRows: 6 }}
                    onChange={(e) => change(key, e.target.value)}
                  />
                </Field>
                {value === undefined || refused === key ? (
                  <Button
                    variant="outline"
                    size="sm"
                    aria-label={L.blank + ' ' + key}
                    onClick={() => change(key, '')}
                  >
                    {L.blank}
                  </Button>
                ) : (
                  value === '' && <Hint>{L.emptyValue}</Hint>
                )}
              </div>
            ))}
            {rows.some((a) => a.value === undefined) && <Hint>{L.missing}</Hint>}
          </>
        )}
      </div>
    </FormDrawer>
  )
}
