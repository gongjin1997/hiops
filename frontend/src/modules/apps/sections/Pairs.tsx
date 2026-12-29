import { useState } from 'react'

import { Trash2 } from 'lucide-react'
import { msg } from '@/i18n'
import { text } from '../stepInputs'
import M from '../stepMessages.json'
import s from '../apps.module.css'
import { Button, FormModal, IconButton, Input } from '@/kit'

export type Pair = { key: string; value: string }
type ErrorOf = (...paths: string[]) => string | undefined

export function PairRows({
  rows,
  label,
  path,
  readOnly,
  errorOf,
  update,
}: {
  rows: Pair[]
  label: string
  path: string
  readOnly?: boolean
  errorOf: ErrorOf
  update?: (rows: Pair[]) => void
}) {
  return (
    <div className="flex flex-col gap-2">
      {rows.map((row, i) => (
        <div className={s.inputRow} key={i}>
          {(['key', 'value'] as const).map((k) => {
            const cell = `${path}[${i}].${k}`
            const error = errorOf(cell, path + '.' + row.key)
            return (
              <div className="flex flex-col gap-1" key={k} data-field={cell}>
                <Input
                  readOnly={readOnly}
                  aria-label={label + ' ' + (i + 1) + ' ' + M[k]}
                  placeholder={M[k]}
                  value={text(row[k])}
                  aria-invalid={!!error}
                  onChange={(e) =>
                    update?.(
                      rows.map((item, j) => (i === j ? { ...item, [k]: e.target.value } : item)),
                    )
                  }
                />
                {error && (
                  <span role="alert" className="text-13 text-destructive">
                    {error}
                  </span>
                )}
              </div>
            )
          })}
          {!readOnly && (
            <IconButton
              danger
              label={msg.common.remove + label + ' ' + (i + 1)}
              icon={<Trash2 />}
              onClick={() => update?.(rows.filter((_, j) => i !== j))}
            />
          )}
        </div>
      ))}
      {!readOnly && (
        <div className="flex flex-wrap items-center gap-2">
          <Button
            variant="outline"
            size="sm"
            onClick={() => update?.([...rows, { key: '', value: '' }])}
          >
            {M.addRow}
          </Button>
        </div>
      )}
    </div>
  )
}

/** 键值表。编辑时放在弹窗里，键不重复才能写回，免得后一行盖掉前一行。 */
export function Pairs({
  label,
  path,
  value,
  readOnly,
  errorOf,
  update,
}: {
  label: string
  path: string
  value: unknown
  readOnly?: boolean
  errorOf: ErrorOf
  update: (value: Record<string, string>) => void
}) {
  const [draft, setDraft] = useState<Pair[]>()
  const rows = Object.entries(value ?? {}).map(([key, v]) => ({ key, value: text(v) }))
  const invalid =
    draft &&
    (draft.some((r) => !r.key.trim()) || new Set(draft.map((r) => r.key)).size !== draft.length)
  return (
    <div className="flex flex-col gap-2">
      {!!rows.length && (
        <PairRows rows={rows} label={label} path={path} errorOf={errorOf} readOnly />
      )}
      {!readOnly && (
        <div className="flex flex-wrap items-center gap-2">
          <Button variant="outline" size="sm" onClick={() => setDraft(rows)}>
            {M.editParams}
          </Button>
        </div>
      )}
      {draft && !readOnly && (
        <FormModal
          open
          title={label}
          submitText={msg.common.save}
          onClose={() => setDraft(undefined)}
          error={invalid ? M.keyDuplicate : undefined}
          onSubmit={() => {
            if (invalid) return
            update(Object.fromEntries(draft.map((r) => [r.key, r.value])))
            setDraft(undefined)
          }}
        >
          <PairRows rows={draft} label={label} path={path} errorOf={errorOf} update={setDraft} />
        </FormModal>
      )}
    </div>
  )
}
