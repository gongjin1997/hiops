import { useLayoutEffect, useRef, useState } from 'react'

import { bytes } from '../../apiStep/rules'
import { numeric, type Draft } from '../model'
import {
  credential,
  headerError,
  headers,
  httpErrors,
  methods,
  safeAddress,
  type Header,
} from './model'
import M from '../messages.json'
import L from './messages.json'
import s from './http.module.css'
import { Button, Field, FormDrawer, Hint, Input, Notice, Select, Textarea, useConfirm } from '@/kit'

type Config = Draft['config']
type Props = { config: Config; locked: boolean; quiet?: boolean; update: (cfg: Config) => void }
const options = methods.map((value) => ({ value, label: value }))

export function HttpFields({ config, locked, quiet, update }: Props) {
  const confirm = useConfirm()
  const [refused, setRefused] = useState(false)
  const live = useRef<Config | undefined>(undefined)
  useLayoutEffect(() => {
    live.current = locked ? undefined : config
    return () => {
      live.current = undefined
    }
  }, [config, locked])
  const method = String(config.method || 'GET')
  const body = String(config.expectBodyContains ?? '')
  // 刚添加、还没填的检查项先不报错（quiet）
  const issue = quiet ? ({} as ReturnType<typeof httpErrors>) : httpErrors(config)
  const patch = (values: Config) => {
    if (live.current !== config) return
    const next = { ...config, ...values }
    for (const key of Object.keys(values)) if (values[key] === undefined) delete next[key]
    setRefused(false)
    update(next)
  }
  const changeMethod = async (value: string) => {
    if (value === 'HEAD' && body) {
      if (await confirm({ title: L.removeBody, okText: L.confirmHead, warning: true }))
        patch({ method: value, expectBodyContains: undefined })
    } else patch({ method: value })
  }
  const range = (key: string, label: string, error?: string) => (
    <Field label={label} error={error}>
      <Input
        aria-label={label}
        inputMode="numeric"
        disabled={locked}
        value={String(config[key] ?? '')}
        onChange={(e) =>
          patch({ [key]: e.target.value === '' ? undefined : numeric(e.target.value) })
        }
      />
    </Field>
  )
  return (
    <div className="flex flex-col gap-3">
      <div className={s.target}>
        <Field label={L.method} error={issue.method}>
          <Select
            aria-label={L.method}
            disabled={locked}
            value={method}
            options={options}
            onChange={(v) => void changeMethod(v)}
          />
        </Field>
        <Field label={M.address} required error={issue.url}>
          <Input
            aria-label={M.address}
            autoComplete="off"
            disabled={locked}
            value={String(config.url ?? config.target ?? '')}
            onChange={(e) =>
              safeAddress(e.target.value) ? patch({ url: e.target.value }) : setRefused(true)
            }
          />
        </Field>
      </div>
      {refused && <Notice type="error">{L.sensitive}</Notice>}
      <div className="grid grid-cols-12 gap-x-6 gap-y-4">
        <div className="col-span-12 min-w-0 lg:col-span-6">
          {range('expectStatusMin', L.min, issue.range)}
        </div>
        <div className="col-span-12 min-w-0 lg:col-span-6">{range('expectStatusMax', L.max)}</div>
      </div>
      <Hint>{L.help}</Hint>
      {method === 'HEAD' ? (
        body ? (
          <Notice
            type="warning"
            action={
              !locked && (
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => patch({ expectBodyContains: undefined })}
                >
                  {L.clear}
                </Button>
              )
            }
          >
            {L.conflict}
          </Notice>
        ) : (
          <Hint>{L.head}</Hint>
        )
      ) : (
        <Field label={L.body} error={issue.body}>
          <Textarea
            aria-label={L.body}
            disabled={locked}
            value={body}
            autoResize={{ minRows: 1, maxRows: 6 }}
            onChange={(e) =>
              credential(e.target.value)
                ? setRefused(true)
                : patch({ expectBodyContains: e.target.value || undefined })
            }
          />
          <Hint>
            {bytes(body)} / 1024 {L.unit}
          </Hint>
        </Field>
      )}
      <Headers config={config} locked={locked} update={patch} />
    </div>
  )
}

function Headers({ config, locked, update }: Props) {
  const [draft, setDraft] = useState<{ initial: Config; rows: Header[]; dirty: boolean }>()
  const [refused, setRefused] = useState('')
  const original = headers(config)
  if (!original) return <Notice type="error">{L.blocked}</Notice>
  const close = () => {
    setDraft(undefined)
    setRefused('')
  }
  const change = (rows: Header[], dirty = true) => {
    setDraft({ initial: config, rows, dirty })
    setRefused('')
  }
  const rows = draft?.rows ?? []
  const error = refused || headerError(rows)
  const save = () => {
    if (locked || draft?.initial !== config || error) return
    update({ headers: Object.fromEntries(rows.map((row) => [row.name, row.value])) })
    close()
  }
  return (
    <div className="flex flex-wrap items-center gap-2">
      <strong>{L.headers}</strong>
      <Hint>{original.length ? original.map((h) => h.name).join(', ') : L.empty}</Hint>
      {!locked && (
        <Button variant="outline" size="sm" onClick={() => change(original, false)}>
          {L.edit}
        </Button>
      )}
      {!locked && draft?.initial === config && (
        <FormDrawer
          open
          title={L.edit}
          dirty={draft.dirty}
          onSubmit={save}
          onClose={close}
          submitText={L.apply}
          error={error}
        >
          <div className="flex flex-col gap-3">
            <Hint>{L.noAuth}</Hint>
            {rows.map((row, i) => {
              const edit = (value: Partial<Header>) => {
                const next = { ...row, ...value }
                if (headerError([next]) === L.sensitive) {
                  setRefused(L.sensitive)
                  return
                }
                change(rows.map((h, n) => (n === i ? next : h)))
              }
              return (
                <div className={s.line} key={i}>
                  <Field label={L.name} required>
                    <Input
                      aria-label={L.name + ' ' + (i + 1)}
                      autoComplete="off"
                      value={row.name}
                      onPaste={(e) => {
                        if (/[\r\n]/.test(e.clipboardData.getData('text'))) {
                          e.preventDefault()
                          setRefused(L.nameError)
                        }
                      }}
                      onChange={(e) => edit({ name: e.target.value })}
                    />
                  </Field>
                  <Field label={L.value}>
                    <Textarea
                      aria-label={L.value + ' ' + (i + 1)}
                      autoResize={{ minRows: 1, maxRows: 3 }}
                      value={row.value}
                      onChange={(e) => edit({ value: e.target.value })}
                    />
                  </Field>
                  <Button
                    variant="ghost"
                    className="text-destructive hover:text-destructive"
                    aria-label={L.remove + ' ' + (i + 1)}
                    onClick={() => change(rows.filter((_, n) => n !== i))}
                  >
                    {L.remove}
                  </Button>
                </div>
              )
            })}
            <div className="flex flex-wrap items-center gap-2">
              <Button
                variant="outline"
                disabled={rows.length >= 32}
                onClick={() => change([...rows, { name: '', value: '' }])}
              >
                {L.add}
              </Button>
              <Hint>{rows.length} / 32</Hint>
            </div>
          </div>
        </FormDrawer>
      )}
    </div>
  )
}
