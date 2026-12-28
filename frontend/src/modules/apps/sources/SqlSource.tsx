import type {
  ProductVersionCandidate,
  SQLFileCandidates,
  VersionFileCandidate,
  VersionFileCandidates,
} from '@/api/schema'
import { useState } from 'react'

import { CodeEditor } from '@/domain/Code/Code'
import { VersionChoice } from '@/domain/VersionChoice/VersionChoice'
import { msg } from '@/i18n'
import { envApi } from '@/lib/env'
import { formatBytes } from '@/lib/format'
import { errorText, useAction } from '@/lib/query/action'
import { api, enc } from '@/lib/request/client'
import { fieldError, replaceSql, text } from '../stepInputs'
import type { SourceProps } from './props'
import L from './messages.json'
import { Field, Hint, Notice, RadioGroup, RemoteSelect, useConfirm } from '@/kit'

const kinds = ['sqlFile', 'kittingFile', 'sqlContent'] as const
type Kind = (typeof kinds)[number]

const kindOf = (config: SourceProps['config']): Kind =>
  config.kittingFile ? 'kittingFile' : 'sqlContent' in config ? 'sqlContent' : 'sqlFile'

/** SQL 步骤的来源：本环境的文件、产品版本里的齐套文件、直接编写，三选一。 */
export function SqlSource(props: SourceProps) {
  const { fields, config, issues, readOnly, update } = props
  const [kind, setKind] = useState(() => kindOf(config))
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
    setKind(next)
    update(replaceSql(config, next, ''))
  }
  const field = fields.find((f) => f.key === kind)
  const error = fieldError(issues, ...kinds, ...(kind === 'sqlContent' ? ['forceExecute'] : []))
  return (
    <div className="flex flex-col gap-3" data-field="file-source">
      <RadioGroup
        aria-label={L.sqlKind}
        disabled={readOnly}
        value={kind}
        options={kinds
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
      ) : kind === 'sqlFile' ? (
        <EnvironmentFile {...props} value={value} error={error} />
      ) : (
        <KitFile {...props} value={value} error={error} />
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

function KitFile({ env, config, readOnly, update, value, error }: FileProps) {
  const [version, setVersion] = useState<ProductVersionCandidate>()
  const pick = useAction(
    (file: VersionFileCandidate) =>
      api.get(envApi(env, '/deploy/sql-files/kitting-check'), {
        query: { versionId: version?.id, relPath: file.relPath, sha256: file.sha256 },
      }),
    {
      errorToast: false,
      onSuccess: (_, file) => update(replaceSql(config, 'kittingFile', file.relPath)),
    },
  )
  return (
    <>
      {!readOnly && (
        <Field label={L.kitVersion}>
          <VersionChoice env={env} value={version?.id} onChange={setVersion} />
        </Field>
      )}
      <Field
        label={L.kittingFile}
        required
        error={pick.error ? errorText(pick.error) : error}
        help={L.kitHint}
      >
        <RemoteSelect<VersionFileCandidate>
          key={version?.id}
          aria-label={L.kittingFile}
          aria-invalid={!!(pick.error || error)}
          placeholder={L.kitSearch}
          clearable={false}
          disabled={readOnly || !version}
          loading={pick.isPending}
          queryKey={[env, 'product-version-files', version?.id]}
          fetchPage={(q, cursor, signal) =>
            api.get<VersionFileCandidates>(
              envApi(env, `/product-versions/${enc(version?.id ?? '')}/files`),
              { query: { q, limit: 20, cursor }, signal },
            )
          }
          itemLabel={(file) => file.relPath}
          itemDisabled={(file) => (/\.sql$/i.test(file.relPath) ? undefined : L.kitOnlySql)}
          emptyHint={L.kitEmpty}
          value={value || undefined}
          onChange={(_, file) => {
            if (file) pick.mutate(file)
          }}
        />
      </Field>
    </>
  )
}
