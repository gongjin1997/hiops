import { platformLabel } from '@/domain/RepositoryFiles/platform'
import type { DistributionFile, SoftwareFileCandidates } from '@/api/schema'

import { filePage, filePageSize } from '@/domain/RepositoryFiles/candidates'
import { msg } from '@/i18n'
import { envApi } from '@/lib/env'
import { formatBytes } from '@/lib/format'
import { api } from '@/lib/request/client'
import { fieldError, repositoryDigest, repositoryId, text } from '../stepInputs'
import type { SourceProps } from './props'
import L from './messages.json'
import { Field, RemoteSelect } from '@/kit'

export function repositoryOptions(env: string) {
  return {
    placeholder: L.fileSearch,
    queryKey: [env, 'apps', 'software-files'],
    fetchPage: async (q: string, cursor: string, signal: AbortSignal) => {
      const data = await api.get<SoftwareFileCandidates>(
        envApi(env, '/deploy/software-files/candidates'),
        { query: { q, limit: filePageSize, cursor }, signal },
      )
      const page = filePage(data, cursor)
      if (!page) throw new Error(msg.common.select.failed)
      return {
        ...page,
        items: page.items.map((file) => ({
          ...file,
          description: [
            file.software,
            file.version,
            file.platform && platformLabel(file.platform),
            formatBytes(file.sizeBytes),
            file.id,
            file.sha256,
          ]
            .filter(Boolean)
            .join(msg.common.titleSep),
        })),
      }
    },
    emptyHint: L.fileEmpty,
  }
}

/** 文件分发的来源：软件仓库里的一个文件，步骤里只存编号和摘要。 */
export function RepositoryFile({ env, config, issues, readOnly, update }: SourceProps) {
  const id = text(config[repositoryId])
  const digest = text(config[repositoryDigest])
  const error = fieldError(issues, 'file-source')
  return (
    <Field
      label={L.file}
      required
      data-field="file-source"
      error={error}
      help={digest ? L.sha + ' ' + digest : L.fileHint}
    >
      <RemoteSelect<DistributionFile & { description: string }>
        aria-label={L.file}
        aria-invalid={!!error}
        {...repositoryOptions(env)}
        clearable={false}
        disabled={readOnly}
        value={id || undefined}
        onChange={(_, file) => {
          if (file) update({ ...config, [repositoryId]: file.id, [repositoryDigest]: file.sha256 })
        }}
      />
    </Field>
  )
}
