import { useState } from 'react'
import { skipToken, useQuery, useQueryClient } from '@tanstack/react-query'
import { useLocation } from '@/lib/router'

import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { envKeys, type Environment } from '@/lib/env'
import { appsKeys, type RegisteredScriptOption } from '../api'
import { fieldError, type Config, type Issue } from '../stepInputs'
import { applyParams, issues, options, readParams, selection, type Row } from './model'
import L from './messages.json'
import M from '../stepMessages.json'
import s from './parameters.module.css'
import { Button, FormDrawer, Hint, Input, Notice, Select, Textarea } from '@/kit'

type List = { items: RegisteredScriptOption[] }
type Props = {
  env: string
  config: Config
  errors: Issue[]
  locked: boolean
  update: (next: Config) => void
}
const grants = (env: string, nav?: Navigation) =>
  nav?.environmentId === env &&
  Array.isArray(nav.permissions) &&
  nav.permissions.includes('deploy.template:write') &&
  nav.permissions.includes('ops.record:read')

export function ScriptParameters({ env, config, errors, locked, update }: Props) {
  const location = useLocation()
  const client = useQueryClient()
  const nav = useQuery<Navigation>({ queryKey: authKeys.navigation(env), queryFn: skipToken })
  const envs = useQuery<Environment[]>({ queryKey: envKeys.list, queryFn: skipToken })
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken })
  // ScriptSource 和模板页已经通过 useRegisteredScripts 请求列表，不读取脚本详情。
  const scripts = useQuery<List>({ queryKey: appsKeys.scripts(env), queryFn: skipToken })
  const apps = envs.data?.filter((e) => e.id === env)
  const app = apps?.length === 1 ? apps[0].appId : undefined
  const actor = me.data?.user
  const allowed =
    !locked && !nav.error && !envs.error && !me.error && actor?.id && app && grants(env, nav.data)
  const source =
    allowed &&
    !scripts.error &&
    !scripts.isFetching &&
    selection(env, app, config, scripts.data?.items)
  const rows = readParams(config)
  if (!rows) return <Notice type="warning">{L.format}</Notice>
  const names = source ? source.names : []
  const status = !allowed
    ? L.denied
    : !config.scriptId
      ? L.chooseScript
      : !source
        ? L.unavailable
        : !names.length
          ? L.none
          : undefined
  const invalid = !!source && rows.some((row) => !names.includes(row.key))
  const current = () => {
    const state = client.getQueryState<List>(appsKeys.scripts(env))
    return (
      state?.data === scripts.data &&
      !state?.error &&
      state?.fetchStatus === 'idle' &&
      grants(env, client.getQueryData<Navigation>(authKeys.navigation(env))) &&
      client.getQueryData(authKeys.me) === me.data &&
      client.getQueryData(envKeys.list) === envs.data
    )
  }
  return (
    <div className="flex flex-col gap-2">
      {rows.map((row, index) => {
        const path = 'params[' + index + ']'
        const error = fieldError(errors, path, path + '.key', path + '.value', 'params.' + row.key)
        return (
          <div className="flex flex-col gap-1" key={index} data-field={path}>
            <div className={s.row}>
              <Input readOnly aria-label={L.name + ' ' + (index + 1)} value={row.key} />
              <Textarea
                readOnly
                autoResize={{ minRows: 1, maxRows: 4 }}
                aria-label={L.value + ' ' + (index + 1)}
                value={row.value}
              />
            </div>
            {error && (
              <div role="alert" className="text-13 text-destructive">
                {error}
              </div>
            )}
          </div>
        )
      })}
      {invalid && <Notice type="warning">{M.rules}</Notice>}
      {!locked && status && <Hint>{status}</Hint>}
      {source && (!!names.length || !!rows.length) && (
        <Editor
          key={JSON.stringify([
            location.key,
            env,
            app,
            actor.id,
            actor.subjectType,
            config.scriptId,
            source,
            scripts.dataUpdatedAt,
          ])}
          config={config}
          rows={rows}
          names={names}
          current={current}
          update={update}
        />
      )}
    </div>
  )
}

function Editor({
  config,
  rows,
  names,
  current,
  update,
}: {
  config: Config
  rows: Row[]
  names: string[]
  current: () => boolean
  update: (next: Config) => void
}) {
  const [draft, setDraft] = useState<{ initial: Config; rows: Row[]; dirty: boolean }>()
  const close = () => setDraft(undefined)
  const list = draft?.rows ?? []
  const problems = issues(list, names)
  const remaining = options(names, list, -1)
  const change = (next: Row[]) => setDraft({ initial: config, rows: next, dirty: true })
  const apply = () => {
    if (!draft || draft.initial !== config || !current()) return
    const next = applyParams(config, list, names)
    if (next) {
      update(next)
      close()
    }
  }
  return (
    <div className="flex flex-wrap items-center gap-2">
      <Button
        variant="outline"
        size="sm"
        onClick={() => {
          if (current()) setDraft({ initial: config, rows, dirty: false })
        }}
      >
        {L.choose}
      </Button>
      {draft?.initial === config && (
        <FormDrawer
          open
          dirty={draft.dirty}
          title={L.choose}
          submitText={L.apply}
          onSubmit={apply}
          onClose={close}
        >
          <div className="flex flex-col gap-3">
            <Hint>{L.hint}</Hint>
            {list.length > 64 && <Notice type="error">{L.maximum}</Notice>}
            {list.map((row, index) => {
              const available = options(names, list, index)
              const patch = (values: Partial<Row>) =>
                change(list.map((item, i) => (i === index ? { ...item, ...values } : item)))
              const error = problems[index]
              return (
                <div className={s.row} key={index}>
                  <div className="flex flex-col gap-1">
                    <Select
                      aria-label={L.name + ' ' + (index + 1)}
                      placeholder={L.placeholder}
                      value={row.key || undefined}
                      aria-invalid={!!error.name}
                      searchable
                      options={available.map((value) => ({ value, label: value }))}
                      onChange={(key) => {
                        if (available.includes(key)) patch({ key })
                      }}
                    />
                    {error.name && (
                      <div role="alert" className="text-13 text-destructive">
                        {error.name}
                      </div>
                    )}
                  </div>
                  <div className="flex flex-col gap-1">
                    <Textarea
                      aria-label={L.value + ' ' + (index + 1)}
                      placeholder={L.value}
                      value={row.value}
                      aria-invalid={!!error.value}
                      autoResize={{ minRows: 1, maxRows: 4 }}
                      onChange={(e) => patch({ value: e.target.value })}
                    />
                    {error.value && (
                      <div role="alert" className="text-13 text-destructive">
                        {error.value}
                      </div>
                    )}
                  </div>
                  <Button
                    variant="outline"
                    aria-label={L.remove + ' ' + (index + 1)}
                    onClick={() => change(list.filter((_, i) => i !== index))}
                  >
                    {L.remove}
                  </Button>
                </div>
              )
            })}
            <div className="flex flex-wrap items-center gap-2">
              <Button
                variant="outline"
                disabled={!remaining.length || list.length >= 64 || list.some((r) => !r.key)}
                onClick={() => change([...list, { key: '', value: '' }])}
              >
                {L.add}
              </Button>
              {!remaining.length && <Hint>{names.length ? L.used : L.none}</Hint>}
            </div>
          </div>
        </FormDrawer>
      )}
    </div>
  )
}
