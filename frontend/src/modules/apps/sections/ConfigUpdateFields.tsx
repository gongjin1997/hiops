// 已有配置按编号改值。环境登记只保存参数名，执行时由服务端解析并核对同名配置。
import type { TemplateParam } from '@/api/schema'
import { Plus, Trash2 } from 'lucide-react'
import { msg } from '@/i18n'
import { plainItemPage } from '@/lib/query/config'
import { fieldError, scalarParams, type Config, type Issue } from '../stepInputs'
import M from '../stepMessages.json'
import { Button, Hint, IconButton, Notice, RemoteSelect, Select, Textarea } from '@/kit'

type Row =
  | { parameter: string }
  | {
      itemId: string
      key: string
      value: string
    }

export function ConfigUpdateFields({
  env,
  config,
  params,
  readOnly,
  issues,
  update,
}: {
  env: string
  config: Config
  params: TemplateParam[]
  readOnly?: boolean
  issues: Issue[]
  update: (config: Config) => void
}) {
  const rows = (config.configs ?? []) as Row[]
  if (
    !Array.isArray(rows) ||
    rows.some(
      (row) =>
        !row ||
        typeof row !== 'object' ||
        Array.isArray(row) ||
        Object.values(row).some((value) => typeof value !== 'string'),
    )
  )
    return <Notice type="error">{M.invalidRows}</Notice>
  const change = (configs: Row[]) => update({ configs })
  const refs = scalarParams(params).map((p) => ({ value: p.key, label: p.label || p.key }))
  const error = fieldError(issues, 'configs')
  return (
    <div className="flex flex-col gap-3" data-field="configs">
      <Hint>{M.configHint}</Hint>
      {error && <Notice type="error">{error}</Notice>}
      {rows.map((row, i) => {
        const at = `configs[${i}]`
        const name = `${M.configRow} ${i + 1}`
        const itemError = fieldError(issues, at, at + '.itemId')
        const valueError = fieldError(issues, at + '.value')
        const patch = (next: Partial<Row>) =>
          change(rows.map((old, n) => (n === i ? { ...old, ...next } : old)))
        const paramError = fieldError(issues, at, at + '.parameter')
        return (
          <div
            key={i}
            role="group"
            aria-label={name}
            data-field={at}
            className="grid grid-cols-[minmax(0,2fr)_minmax(0,3fr)_auto] items-start gap-2"
          >
            {'parameter' in row ? (
              <div className="col-span-2 flex flex-col gap-1" data-field={at + '.parameter'}>
                <Select
                  searchable
                  aria-label={`${name} ${M.registerParameter}`}
                  aria-invalid={!!paramError}
                  placeholder={M.registerParameter}
                  disabled={readOnly}
                  value={row.parameter || undefined}
                  onChange={(parameter) => patch({ parameter })}
                  options={refs.map(({ value, label }) => ({
                    value,
                    label: value === label ? value : msg.common.withNote(label, value),
                    disabled: rows.some(
                      (other, n) => n !== i && 'parameter' in other && other.parameter === value,
                    ),
                  }))}
                />
                <Hint>{M.registerHint}</Hint>
                <RowError text={paramError} />
              </div>
            ) : (
              <>
                <div className="flex flex-col gap-1" data-field={at + '.itemId'}>
                  <RemoteSelect
                    aria-label={`${name} ${M.configItem}`}
                    aria-invalid={!!itemError}
                    placeholder={M.configItem}
                    queryKey={[env, 'config', 'center', 'plain']}
                    fetchPage={(q, cursor, signal) => plainItemPage(env, q, cursor, signal)}
                    itemDisabled={(item) =>
                      rows.some(
                        (other, n) => n !== i && 'itemId' in other && other.itemId === item.id,
                      )
                        ? M.configChosen
                        : undefined
                    }
                    emptyHint={M.configEmpty}
                    labels={row.itemId ? { [row.itemId]: row.key } : undefined}
                    clearable={false}
                    disabled={readOnly}
                    value={row.itemId || undefined}
                    onChange={(itemId, item) => item && patch({ itemId, key: item.name })}
                  />
                  <RowError text={itemError} />
                </div>
                <div className="flex flex-col gap-1" data-field={at + '.value'}>
                  <Textarea
                    aria-label={`${name} ${M.configValue}`}
                    aria-invalid={!!valueError}
                    placeholder={M.configValue}
                    autoResize={{ minRows: 1, maxRows: 6 }}
                    spellCheck={false}
                    disabled={readOnly}
                    value={row.value}
                    onChange={(e) => patch({ value: e.target.value })}
                  />
                  <RowError text={valueError} />
                  {!readOnly && refs.length > 0 && (
                    <Select
                      size="sm"
                      searchable
                      aria-label={`${name} ${M.configRef}`}
                      placeholder={M.configRef}
                      value={null}
                      options={refs}
                      onSelect={(key) => patch({ value: '${' + key + '}' })}
                    />
                  )}
                </div>
              </>
            )}
            {!readOnly && (
              <IconButton
                danger
                label={msg.common.remove + name}
                icon={<Trash2 />}
                onClick={() => change(rows.filter((_, n) => n !== i))}
              />
            )}
          </div>
        )
      })}
      {!readOnly && (
        <div className="flex flex-wrap items-center gap-2">
          <Button
            variant="outline"
            size="sm"
            onClick={() => change([...rows, { itemId: '', key: '', value: '' }])}
          >
            <Plus />
            {M.addRow}
          </Button>
          {refs.length ? (
            <Button
              variant="outline"
              size="sm"
              onClick={() => change([...rows, { parameter: '' }])}
            >
              <Plus />
              {M.registerParameter}
            </Button>
          ) : (
            <Hint>{M.registerEmpty}</Hint>
          )}
        </div>
      )}
    </div>
  )
}

function RowError({ text }: { text?: string }) {
  return text ? (
    <span role="alert" className="text-13 text-destructive">
      {text}
    </span>
  ) : null
}
