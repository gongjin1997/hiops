import type { SQLFileCandidates } from '@/api/schema'
import { CodeEditor } from '@/domain/Code/Code'
import { msg } from '@/i18n'
import { envApi } from '@/lib/env'
import { formatBytes } from '@/lib/format'
import { api } from '@/lib/request/client'
import { fieldError, replaceSql, sqlSource, text } from '../stepInputs'
import type { SourceProps } from './props'
import L from './messages.json'
import { Field, Hint, Notice, RadioGroup, RemoteSelect, useConfirm } from '@/kit'

type Kind = (typeof sqlSource)[number]

export function SqlSource(props: SourceProps) {
  const { fields, config, issues, readOnly, update } = props
  const kind: Kind = 'sqlContent' in config ? 'sqlContent' : 'sqlFile'
  const confirm = useConfirm()
  const value = text(config[kind])
  const change = async (next: Kind) => {
    if (
      value &&
      !(await confirm({
        title: msg.apps.components.replaceFile,
        content: L.sqlSwitch,
        okText: msg.apps.components.replace,
        warning: true,
      }))
    )
      return
    update(replaceSql(config, next, ''))
  }
  const field = fields.find((f) => f.key === kind)
  const error = fieldError(issues, ...sqlSource, ...(kind === 'sqlContent' ? ['forceExecute'] : []))
  return (
    <div className="flex flex-col gap-3" data-field="file-source">
      <RadioGroup
        aria-label={L.sqlKind}
        disabled={readOnly}
        value={kind}
        options={sqlSource
          .filter((key) => fields.some((f) => f.key === key))
          .map((key) => ({ value: key, label: L[key] }))}
        onChange={(next) => void change(next)}
      />
      {field?.unavailableReason ? (
        <Notice type="warning">{field.unavailableReason}</Notice>
      ) : kind === 'sqlContent' ? (
        <Field label={L.sqlContent} required error={error}>
          <CodeEditor
            ariaLabel={L.sqlContent}
            language="sql"
            readOnly={readOnly}
            value={value}
            onChange={(sql) => update({ ...config, sqlContent: sql })}
          />
          <Hint>{L.count.replace('{n}', String(Array.from(value).length))}</Hint>
        </Field>
      ) : (
        <EnvironmentFile {...props} value={value} error={error} />
      )}
    </div>
  )
}

type FileProps = SourceProps & { value: string; error?: string }

function EnvironmentFile({ env, config, readOnly, update, value, error }: FileProps) {
  return (
    <Field label={L.sqlFile} required error={error}>
      <RemoteSelect
        aria-label={L.sqlFile}
        aria-invalid={!!error}
        placeholder={L.sqlSearch}
        clearable={false}
        disabled={readOnly}
        queryKey={[env, 'apps', 'sql-files']}
        fetchPage={async (q, cursor, signal) => {
          const page = await api.get<SQLFileCandidates>(
            envApi(env, '/deploy/sql-files/candidates'),
            { query: { q, limit: 20, cursor }, signal },
          )
          return {
            ...page,
            items: page.items.map((file) => ({
              id: file.sqlFile,
              name: file.path,
              description: formatBytes(file.sizeBytes) + msg.common.titleSep + file.sha256,
            })),
          }
        }}
        emptyHint={L.sqlEmpty}
        value={value || undefined}
        onChange={(file) => {
          if (file && file !== value) update(replaceSql(config, 'sqlFile', file))
        }}
      />
    </Field>
  )
}
