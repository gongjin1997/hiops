import { validSegment } from '@/lib/request/identifiers'
import type { CatalogArtifact as SoftwareArtifact, SoftwareArchiveReceipt } from '@/api/schema'
import { utf8Bytes } from '@/lib/utf8'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'

export const packageLimit = 128 * 1024 * 1024
export function acceptable(file: File, maxBytes = packageLimit) {
  const name = file.name
  return validSegment(name) && utf8Bytes(name) <= 255 && file.size > 0 && file.size <= maxBytes
}

export function matches(expected: SoftwareArtifact, actual?: SoftwareArtifact) {
  return (
    !!actual &&
    actual.id === expected.id &&
    actual.name === expected.name &&
    actual.filename === expected.filename &&
    actual.version === expected.version &&
    actual.sha256 === expected.sha256 &&
    actual.size === expected.size
  )
}
export const uploadSoftwarePackage = (
  env: string,
  name: string,
  version: string,
  file: File,
  signal: AbortSignal,
) => {
  const fd = new FormData()
  fd.append('name', name)
  fd.append('version', version)
  fd.append('file', file)
  return api.post<SoftwareArtifact>(envApi(env, '/artifacts'), fd, { signal, expectedStatus: 201 })
}

export const uploadSoftwareArchive = (env: string, id: string, file: File, signal: AbortSignal) =>
  api.put<SoftwareArchiveReceipt>(
    envApi(env, `/artifacts/${enc(id)}/archive`),
    file.slice(0, file.size, 'application/octet-stream'),
    { signal },
  )
