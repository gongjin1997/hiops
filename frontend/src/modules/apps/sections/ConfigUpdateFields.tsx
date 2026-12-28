import type { TemplateParam } from '@/api/schema'
import { useState } from 'react'

import { Plus, Trash2 } from 'lucide-react'
import { msg } from '@/i18n'
import type { TemplateStep } from '../api'
import { fieldError, type Config, type Issue } from '../stepInputs'
import {
  chooseTarget,
  sameTarget,
  typeName,
  updateRows,
  type ConfigRow,
  type ConfigState,
  type Item,
} from '../configUpdates'
import { ConfigTarget } from './ConfigTarget'
import { ConfigValue } from './ConfigValue'
import M from '../configMessages.json'
import { Button, Field, Hint, Notice, NumberInput, useConfirm } from '@/kit'

type Props = {
  env: string
  step: TemplateStep
  state: ConfigState
  params: TemplateParam[]
  readOnly?: boolean
  issues: Issue[]
  update: (config: Config) => void
}
const C = msg.common

export function ConfigUpdateFields({ env, step, state, params, readOnly, issues, update }: Props) {
  const [editing, setEditing] = useState<number>()
  const confirm = useConfirm()
  const rows = updateRows(step)
  if (!rows) return <Notice type="warning">{M.malformed}</Notice>
  const error = fieldError(issues, 'configs')
  const writable = state.enabled && !readOnly
  const blocked = !writable || state.busy || state.failed
  const choose = (item: Item) => {
    if (editing === undefined || blocked) return
    const next = [...rows]
    const row = chooseTarget(item, rows[editing])
    if (row !== rows[editing]) {
      next[editing] = row
      update({ configs: next })
    }
    if (rows[editing]?.pid === item.id) state.retry()
    setEditing(undefined)
  }
  const remove = async (i: number) => {
    if (
      blocked ||
      !(await confirm({ title: M.remove, content: M.atomic, danger: true, okText: C.remove }))
    )
      return
    update({ configs: rows.filter((_, n) => i !== n) })
  }
  const last = new Map(rows.map((row, i) => [row.pid, i]))
  const repeated = new Set(rows.filter((r, i) => last.get(r.pid) !== i).map((r) => r.pid))
  return (
    <div className="flex flex-col gap-3" data-field="configs">
      <Notice>
        {M.atomic} {M.policy}
      </Notice>
      {!writable ? (
        <Hint>{readOnly ? M.protected : M.forbidden}</Hint>
      ) : (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <Button
            variant="outline"
            size="sm"
            disabled={blocked || rows.length >= 200}
            onClick={() => setEditing(rows.length)}
          >
            <Plus />
            {M.add}
          </Button>
          {!!rows.length && (
            <Button variant="outline" size="sm" loading={state.busy} onClick={state.retry}>
              {M.check}
            </Button>
          )}
        </div>
      )}
      {!!error && <Notice type="error">{error}</Notice>}
      {state.failed && <Hint>{M.retryCheck}</Hint>}
      {rows.length >= 200 && <Hint>{M.limit}</Hint>}
      {writable && (
        <Hint>
          {M.valuesHint} {M.pin}
        </Hint>
      )}
      {rows.map((row, i) => {
        const number = M.row + ' ' + (i + 1)
        const path = 'configs[' + i + ']'
        const target = state.matches?.get(row.pid)
        const verified = target && sameTarget(row, target)
        const rowError = (key: string) => fieldError(issues, path + '.' + key)
        const identityError = fieldError(
          issues,
          path,
          ...['pid', 'key', 'name', 'type'].map((k) => path + '.' + k),
        )
        const patch = (change: Partial<ConfigRow>) => {
          const value = { ...row, ...change }
          if (value.revision === undefined) delete value.revision
          update({ configs: rows.map((old, n) => (i === n ? value : old)) })
        }
        return (
          <div
            key={i + ':' + row.pid}
            className="flex min-w-0 flex-col gap-3 rounded-md border p-3 [overflow-wrap:anywhere]"
            role="group"
            aria-label={number}
            data-field={path}
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <strong>{number}</strong>
              {writable && (
                <div className="flex flex-wrap items-center gap-2">
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={blocked}
                    onClick={() => setEditing(i)}
                  >
                    {M.change}
                  </Button>
                  <Button
                    variant="ghost"
                    size="icon-xs"
                    className="text-destructive hover:text-destructive"
                    disabled={blocked}
                    aria-label={C.remove + number}
                    onClick={() => void remove(i)}
                  >
                    <Trash2 />
                  </Button>
                </div>
              )}
            </div>
            <div className="grid grid-cols-[repeat(2,minmax(0,1fr))] gap-3">
              <div data-field={path + '.confId'}>
                <Field label={M.label} error={rowError('confId')}>
                  <span>{verified ? target.labelName : M.unconfirmed}</span>
                </Field>
              </div>
              <div data-field={path + '.pid'}>
                <Field label={M.item} error={identityError}>
                  <span>{row.name}</span>
                  <Hint>
                    {row.key} · {typeName(row.type)}
                  </Hint>
                </Field>
              </div>
            </div>
            {repeated.has(row.pid) && (
              <Notice type="warning">
                {M.duplicate} {last.get(row.pid)! + 1} {M.last}
              </Notice>
            )}
            {writable && !state.busy && !state.failed && !verified && (
              <Notice type="warning">{M.unverified}</Notice>
            )}
            <div className="grid grid-cols-[minmax(0,1fr)_minmax(7rem,30%)] grid-cols-[repeat(2,minmax(0,1fr))] gap-3">
              <div data-field={path + '.value'}>
                <Field label={M.value} required error={rowError('value')}>
                  {!blocked && verified ? (
                    <ConfigValue
                      env={env}
                      row={row}
                      label={number + ' ' + M.value}
                      params={params}
                      change={(value) => patch({ value })}
                    />
                  ) : (
                    <Hint>{state.busy ? M.busy : M.protected}</Hint>
                  )}
                </Field>
              </div>
              <div data-field={path + '.revision'}>
                <Field label={M.revision} error={rowError('revision')}>
                  <NumberInput
                    aria-label={number + ' ' + M.revision}
                    disabled={blocked || !verified}
                    min={0}
                    precision={0}
                    max={Number.MAX_SAFE_INTEGER}
                    value={row.revision ?? null}
                    onChange={(revision) => patch({ revision: revision ?? undefined })}
                  />
                </Field>
              </div>
            </div>
          </div>
        )
      })}
      {editing !== undefined && !blocked && (
        <ConfigTarget
          env={env}
          scope={JSON.stringify([state.context, step.key, editing, rows[editing]?.pid])}
          old={rows[editing]}
          onChoose={choose}
          deny={state.deny}
          close={() => setEditing(undefined)}
        />
      )}
    </div>
  )
}
