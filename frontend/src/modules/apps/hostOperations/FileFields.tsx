import type { StepInputField, TemplateParam } from '@/api/schema'
import { useRef } from 'react'
import { changed, fieldError, text, type Config, type Issue } from '../stepInputs'
import { firstRow, object } from './declarations'
import { cellIssue, pathField, variable, variables } from './files'
import M from './messages.json'
import { ActionMenu, Button, Field, Hint, Input, Notice } from '@/kit'

type CellProps = {
  type: string
  params: TemplateParam[]
  issues: Issue[]
  locked?: boolean
  index: number
  field: StepInputField
  row: Config
  update: (row: Config) => void
}

function Cell({ type, params, issues, locked, index, field, row, update }: CellProps) {
  const ref = useRef<HTMLInputElement>(null)
  const key = field.key
  const value = text(row[key])
  const label = M[key as keyof typeof M]
  const path = 'fileParams[' + index + '].' + key
  const error =
    fieldError(issues, path) ||
    (row[key] !== undefined && cellIssue(type, key, row[key], field.required, params))
  const write = (v: string) =>
    update(key === 'newStr' ? { ...row, newStr: v } : changed(row, key, v))
  const choices = !locked && pathField(key) ? variables(params) : []
  function insert(name: string) {
    const input = ref.current
    if (!input || locked) return
    const start = input.selectionStart ?? value.length
    const token = variable(name)
    write(value.slice(0, start) + token + value.slice(input.selectionEnd ?? start))
    requestAnimationFrame(() => {
      input.focus()
      input.setSelectionRange(start + token.length, start + token.length)
    })
  }
  return (
    <div data-field={path}>
      <Field label={label} required={field.required && key !== 'newStr'} error={error}>
        <div className="flex items-center gap-2">
          <div className="flex min-h-0 flex-1 flex-col gap-4">
            <Input
              ref={ref}
              aria-label={label + ' ' + (index + 1)}
              disabled={locked}
              aria-invalid={!!error}
              placeholder={key === 'owner' ? M.ownerHint : key === 'mode' ? '0640' : undefined}
              value={value}
              onChange={(e) => write(e.target.value)}
            />
          </div>
          {choices.length > 0 && (
            <ActionMenu
              label={M.insert}
              items={choices.map((p) => ({
                key: p.key,
                label: (p.label || p.key) + ' · ' + variable(p.key),
                onClick: () => insert(p.key),
              }))}
            >
              <Button variant="outline" size="sm">
                {M.insert}
              </Button>
            </ActionMenu>
          )}
        </div>
        {key === 'newStr' && <Hint>{M.empty}</Hint>}
      </Field>
    </div>
  )
}

export function FileFields({
  type,
  value,
  fields,
  update,
  ...rest
}: Pick<CellProps, 'params' | 'issues' | 'locked'> & {
  type: string
  value: unknown
  fields: StepInputField[]
  update: (rows: Config[]) => void
}) {
  if (!Array.isArray(value) || !value.every(object))
    return <Notice type="warning">{M.shape}</Notice>
  const rows: Config[] = value
  return (
    <div className="flex flex-col gap-3" data-field="fileParams">
      <Hint>{M.hint}</Hint>
      {type === 'updatePermissions' && <Hint>{M.pair}</Hint>}
      {fieldError(rest.issues, 'fileParams') && (
        <Notice type="error">{fieldError(rest.issues, 'fileParams')}</Notice>
      )}
      {rows.map((row, index) => (
        <div className="flex flex-col gap-2" key={index} data-field={'fileParams[' + index + ']'}>
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-medium">
              {M.row}
              {index + 1}/ {rows.length}
            </span>
            {!rest.locked && rows.length > 1 && (
              <Button
                variant="destructive-outline"
                size="sm"
                aria-label={M.remove + ' ' + (index + 1)}
                onClick={() => update(rows.filter((_, i) => i !== index))}
              >
                {M.remove}
              </Button>
            )}
          </div>
          {fields.map((f) => (
            <Cell
              {...rest}
              key={f.key}
              type={type}
              field={f}
              row={row}
              index={index}
              update={(next) => update(rows.map((item, i) => (i === index ? next : item)))}
            />
          ))}
        </div>
      ))}
      {!rest.locked && (
        <div className="flex flex-wrap items-center gap-2">
          <Button
            variant="outline"
            disabled={rows.length >= 100}
            onClick={() => update([...rows, firstRow(type)])}
          >
            {M.add}
          </Button>
        </div>
      )}
    </div>
  )
}
