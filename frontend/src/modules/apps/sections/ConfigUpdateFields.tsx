// “更新配置”步骤：每行选一个普通配置项、写新值，或者整段引用一个模板参数。配置项是否还在、值能不能用由服务端核对。
import type { TemplateParam } from '@/api/schema'
import { Plus, Trash2 } from 'lucide-react'
import { msg } from '@/i18n'
import { plainItemPage } from '@/lib/query/config'
import { fieldError, scalarParams, type Config, type Issue } from '../stepInputs'
import M from '../stepMessages.json'
import { Button, Hint, IconButton, Notice, RemoteSelect, Select, Textarea } from '@/kit'

interface Row {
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
        return (
          <div
            key={i}
            role="group"
            aria-label={name}
            data-field={at}
            className="grid grid-cols-[minmax(0,2fr)_minmax(0,3fr)_auto] items-start gap-2"
          >
            <div className="flex flex-col gap-1" data-field={at + '.itemId'}>
              <RemoteSelect
                aria-label={`${name} ${M.configItem}`}
                aria-invalid={!!itemError}
                placeholder={M.configItem}
                queryKey={[env, 'config', 'center', 'plain']}
                fetchPage={(q, cursor, signal) => plainItemPage(env, q, cursor, signal)}
                itemDisabled={(item) =>
                  rows.some((other, n) => n !== i && other.itemId === item.id)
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
        <div>
          <Button
            variant="outline"
            size="sm"
            onClick={() => change([...rows, { itemId: '', key: '', value: '' }])}
          >
            <Plus />
            {M.addRow}
          </Button>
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
