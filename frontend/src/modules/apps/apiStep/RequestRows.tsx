import type { TemplateParam } from '@/api/schema'
import { useRef, type ReactNode } from 'react'

import { cn } from '@/lib/utils'
import { Plus, Trash2 } from 'lucide-react'
import { msg } from '@/i18n'
import { useElementWidth } from '@/lib/compat/useElementWidth'
import { fieldError, type Issue } from '../stepInputs'
import { managedHeader } from './rules'
import { bodyTypes, references, type BodyRow, type Pair, type RequestData } from './input'
import L from './messages.json'
import s from './editor.module.css'
import { Button, Hint, Input, NumberInput, SectionTitle, Select, Switch, useConfirm } from '@/kit'

export type Options = ReturnType<typeof references>
export function InsertRef({
  name,
  options,
  append,
}: {
  name: string
  options: Options
  append: (value: string) => void
}) {
  if (!options.length) return null
  return (
    <Select<string>
      size="sm"
      className="w-full"
      aria-label={name + ' ' + L.insert}
      placeholder={L.insert}
      searchable
      value={undefined}
      options={options}
      onSelect={(value) => append(String(value))}
    />
  )
}

function Cell({ path, issues, children }: { path: string; issues: Issue[]; children: ReactNode }) {
  const error = fieldError(issues, path)
  return (
    <div data-field={path} className="min-w-0 [overflow-wrap:anywhere]">
      {children}
      {error && (
        <div className="text-13 text-destructive" role="alert">
          {error}
        </div>
      )}
    </div>
  )
}

type Block = 'bodyFields' | 'receiveParams' | 'header' | 'successTexts'
type Props = {
  block: Block
  data: RequestData
  params: TemplateParam[]
  issues: Issue[]
  patch: (next: Partial<RequestData>) => void
}
const titles = {
  bodyFields: L.fields,
  receiveParams: L.receiveParams,
  header: L.header,
  successTexts: L.successTexts,
}
const types = Object.entries(bodyTypes).map(([value, label]) => ({ value, label }))

export function RequestRows({ block, data, params, issues, patch }: Props) {
  const confirm = useConfirm()
  const box = useRef<HTMLDivElement>(null)
  const width = useElementWidth(box)
  const title = titles[block]
  const body = block === 'bodyFields'
  const single = block === 'successTexts'
  const limit = single ? 16 : body ? 128 : 64
  const rows: (Pair | BodyRow | string)[] = data[block] ?? []
  const change = (i: number, next?: Pair | BodyRow | string) => {
    const updated = [...rows]
    if (next === undefined) updated.splice(i, 1)
    else updated[i] = next
    patch({ [block]: updated.length ? updated : undefined })
  }
  const grid = single
    ? 'grid items-start gap-2 grid-cols-[minmax(0,1fr)_minmax(0,1.5fr)_auto] grid-cols-[minmax(0,1fr)_auto]'
    : body
      ? s.body
      : 'grid items-start gap-2 grid-cols-[minmax(0,1fr)_minmax(0,1.5fr)_auto]'
  const error = fieldError(issues, block, ...(body ? ['body'] : []))
  return (
    <div
      className={cn('flex flex-col gap-2', s.block)}
      data-field={block}
      ref={box}
      data-narrow={width && width <= 432 ? '' : undefined}
    >
      <SectionTitle
        extra={
          <Button
            variant="outline"
            size="sm"
            disabled={rows.length >= limit || (body && !!data.body)}
            onClick={() =>
              change(
                rows.length,
                single
                  ? ''
                  : body
                    ? { key: '', type: 'string', value: '' }
                    : { key: '', value: '' },
              )
            }
          >
            <Plus />
            {L.add + title}
          </Button>
        }
      >
        {title}
      </SectionTitle>
      {block === 'receiveParams' && !!rows.length && <Hint>{L.changedSource}</Hint>}
      {error && (
        <div role="alert" className="text-13 text-destructive">
          {error}
        </div>
      )}
      {!single && !!rows.length && (
        <div className={grid + ' ' + s.header}>
          <span>{L.key}</span>
          {body && <span>{L.type}</span>}
          <span>{L.value}</span>
          <span />
        </div>
      )}
      {rows.map((row, i) => {
        const name = title + ' ' + (i + 1)
        const path = block + '[' + i + ']'
        const rowError = fieldError(issues, path)
        const remove = (
          <Button
            variant="ghost"
            size="icon-sm"
            className="text-destructive hover:text-destructive"
            aria-label={msg.common.remove + name}
            onClick={() => change(i)}
          >
            <Trash2 />
          </Button>
        )
        if (typeof row === 'string')
          return (
            <div key={path} className={grid}>
              <Cell path={path} issues={issues}>
                <Input
                  aria-label={name}
                  autoComplete="off"
                  value={row}
                  onChange={(e) => change(i, e.target.value)}
                />
              </Cell>
              {remove}
            </div>
          )
        const keyLabel = name + ' ' + L.key
        const valueLabel = name + ' ' + L.value
        const typed = 'type' in row
        const refs = references(
          params,
          block === 'receiveParams' ? data.receiveParams?.slice(0, i) : data.receiveParams,
        )
        const edit = (value: BodyRow['value']) => {
          if (typed) change(i, { ...row, value })
          else if (typeof value === 'string') change(i, { ...row, value })
        }
        const chooseType = async (type: BodyRow['type']) => {
          if (!typed || type === row.type) return
          if (
            row.value !== '' &&
            row.value !== null &&
            !(await confirm({ title: L.typeConfirm, okText: L.confirm }))
          )
            return
          change(i, {
            key: row.key,
            type,
            value: type === 'boolean' ? false : type === 'number' ? null : '',
          })
        }
        return (
          <div key={path} role="group" aria-label={name} data-field={path}>
            <div className={grid}>
              <Cell path={path + '.key'} issues={issues}>
                <Input
                  aria-label={keyLabel}
                  placeholder={L.key}
                  autoComplete="off"
                  value={row.key}
                  onChange={(e) => change(i, { ...row, key: e.target.value })}
                />
              </Cell>
              {typed && (
                <Cell path={path + '.type'} issues={issues}>
                  <Select
                    aria-label={name + ' ' + L.type}
                    className="w-full"
                    value={row.type}
                    options={types}
                    onChange={(type) => {
                      if (type) void chooseType(type as BodyRow['type'])
                    }}
                  />
                </Cell>
              )}
              <Cell path={path + '.value'} issues={issues}>
                {typed && row.type === 'boolean' ? (
                  <Switch
                    aria-label={valueLabel}
                    checked={row.value === true}
                    onChange={edit}
                    labels={{ on: 'true', off: 'false' }}
                  />
                ) : typed && row.type === 'number' ? (
                  <NumberInput
                    aria-label={valueLabel}
                    className="w-full"
                    value={typeof row.value === 'number' ? row.value : null}
                    onChange={edit}
                  />
                ) : typed && row.type === 'ref' ? (
                  <Select
                    aria-label={valueLabel}
                    className="w-full"
                    options={refs}
                    searchable
                    value={typeof row.value === 'string' ? row.value || undefined : undefined}
                    placeholder={L.chooseRef}
                    emptyText={L.noRef}
                    onChange={(v) => edit(v ?? '')}
                  />
                ) : (
                  <div className="flex flex-col gap-1">
                    <Input
                      aria-label={valueLabel}
                      disabled={block === 'header' && managedHeader(row.key)}
                      placeholder={L.emptyText}
                      autoComplete="off"
                      value={String(row.value ?? '')}
                      onChange={(e) => edit(e.target.value)}
                    />
                    {!typed && (
                      <InsertRef
                        name={name}
                        options={refs}
                        append={(ref) => edit(row.value + ref)}
                      />
                    )}
                  </div>
                )}
              </Cell>
              {remove}
            </div>
            {rowError && (
              <div role="alert" className="text-13 text-destructive">
                {rowError}
              </div>
            )}
          </div>
        )
      })}
    </div>
  )
}
