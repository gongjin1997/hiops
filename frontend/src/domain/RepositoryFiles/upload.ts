import { samePlatform } from './platform'
import { validSegment } from '@/lib/request/identifiers'
import type { CatalogArtifact as SoftwareArtifact, SoftwareArchiveReceipt } from '@/api/schema'
import { utf8Bytes } from '@/lib/utf8'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'

export function acceptable(file: File) {
  const name = file.name
  return validSegment(name) && utf8Bytes(name) <= 255 && file.size > 0
}

export function matches(expected: SoftwareArtifact, actual?: SoftwareArtifact) {
  return (
    !!actual &&
    actual.id === expected.id &&
    actual.name === expected.name &&
    actual.filename === expected.filename &&
    actual.version === expected.version &&
    samePlatform(actual.platform, expected.platform) &&
    actual.sha256 === expected.sha256 &&
    actual.size === expected.size
  )
}
export const registerPackage = (
  env: string,
  name: string,
  version: string,
  filename: string,
  uploadId: string,
  signal: AbortSignal,
  platform?: SoftwareArtifact['platform'],
) =>
  api.post<SoftwareArtifact>(
    envApi(env, '/artifacts'),
    { name, version, filename, uploadId, platform },
    { signal, expectedStatus: 201 },
  )

export const registerArchive = (env: string, id: string, uploadId: string, signal: AbortSignal) =>
  api.post<SoftwareArchiveReceipt>(
    envApi(env, `/artifacts/${enc(id)}/archive`),
    { uploadId },
    { signal },
  )
