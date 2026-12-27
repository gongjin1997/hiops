import type { ManifestPreviewObject } from '@/api/schema'
import { isApiError } from '@/lib/request/errors'
import { InvalidSource, type Target, type Version } from './catalog'
import L from './messages.json'

export type Output = {
  objects: ManifestPreviewObject[]
  digest: string
  unmatched: boolean
  other: number
}
export type Problem = {
  message?: string
  fields?: Record<string, string>
  missing?: { name: string; line: number; column: number }[]
}
const label = (value: unknown): value is string =>
  typeof value === 'string' && /^[a-zA-Z0-9][a-zA-Z0-9._-]*$/.test(value)
const image = (value: unknown): value is string =>
  typeof value === 'string' &&
  /^[a-zA-Z0-9][a-zA-Z0-9._:/-]*(?:@sha256:[a-fA-F0-9]{64})?$/.test(value) &&
  !value.includes('://')

export function output(raw: unknown, target: Target, version: Version): Output {
  const result = raw as Record<string, unknown> | null
  if (
    !result ||
    typeof result.renderDigest !== 'string' ||
    !/^[a-f0-9]{64}$/i.test(result.renderDigest) ||
    !Array.isArray(result.objects) ||
    !Array.isArray(result.warnings) ||
    (result.envId !== undefined && result.envId !== target.env) ||
    (result.serviceName !== undefined && result.serviceName !== target.service) ||
    (result.revisionId !== undefined && result.revisionId !== target.revisionId) ||
    (result.versionId !== undefined && result.versionId !== version.id)
  )
    throw new InvalidSource(L.invalid)

  const objects = result.objects.map((item) => {
    if (
      !item ||
      !label(item.kind) ||
      !label(item.name) ||
      (item.namespace !== '' && !label(item.namespace)) ||
      !Array.isArray(item.images) ||
      !item.images.every(image) ||
      (item.replicas !== undefined && (!Number.isSafeInteger(item.replicas) || item.replicas < 0))
    ) {
      throw new InvalidSource(L.invalid)
    }
    return {
      kind: item.kind,
      name: item.name,
      namespace: item.namespace,
      replicas: item.replicas,
      images: item.images,
    }
  })
  const unmatched = result.warnings.filter((w) => w?.code === 'IMAGE_ARTIFACT_UNMATCHED').length
  return {
    objects,
    digest: result.renderDigest,
    unmatched: unmatched > 0,
    other: result.warnings.length - unmatched,
  }
}

export function problem(error: unknown): Problem {
  if (error instanceof InvalidSource) return { message: error.message }
  if (isApiError(error)) {
    if (error.status === 403) return { message: L.denied }
    if (error.status === 404) return { message: L.unavailable }
    if (error.status === 422) {
      const fields = new Set(error.fieldErrors.map((f) => f.field))
      const rows = error.details.missingParameters
      const missing = Array.isArray(rows)
        ? rows.flatMap((m) =>
            typeof m?.name === 'string' &&
            /^[A-Za-z_][A-Za-z0-9_]*$/.test(m.name) &&
            Number.isSafeInteger(m.line) &&
            m.line > 0 &&
            Number.isSafeInteger(m.column) &&
            m.column > 0
              ? [{ name: m.name, line: m.line, column: m.column }]
              : [],
          )
        : []
      const hints: Record<string, string> = {}
      if (fields.has('namespace')) hints.namespace = L.namespace
      if (fields.has('versionId')) hints.versionId = L.version
      if (fields.has('paramsRef') || missing.length)
        hints.paramsRef = missing.length ? L.missing : L.parameters
      const message = fields.has('cluster')
        ? L.cluster
        : fields.has('service') || fields.has('revisionId') || !Object.keys(hints).length
          ? L.revision
          : undefined
      return { message, fields: hints, missing }
    }
  }
  return { message: L.failed }
}
