import type { FieldError } from '@/api/schema'

// 平台错误只读取 ErrorEnvelope.error（DESIGN.md「数据层」）。
export type ErrorKind =
  | 'unauthenticated'
  | 'forbidden'
  | 'notFound'
  | 'conflict'
  | 'validation'
  | 'rateLimited'
  | 'server'
  | 'network'

export type { FieldError } from '@/api/schema'

export class ApiError extends Error {
  readonly status: number
  readonly code: string
  readonly details: Record<string, unknown>

  constructor(status: number, message: string, code = '', details: Record<string, unknown> = {}) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.details = details
  }

  get kind(): ErrorKind {
    const s = this.status
    if (s === 0) return 'network'
    if (s === 401) return 'unauthenticated'
    if (s === 403) return 'forbidden'
    if (s === 404) return 'notFound'
    if (s === 409 || s === 412 || s === 428) return 'conflict'
    if (s === 400 || s === 422) return 'validation'
    if (s === 429 || s === 423) return 'rateLimited'
    return 'server'
  }

  /** 字段级错误：details.field + message，或 details.fields 数组。 */
  get fieldErrors(): FieldError[] {
    const d = this.details
    const out: FieldError[] = []
    if (typeof d.field === 'string') out.push({ field: d.field, message: this.message })
    if (Array.isArray(d.fields)) {
      for (const f of d.fields) {
        if (f && typeof f === 'object' && typeof (f as FieldError).field === 'string') {
          out.push({
            field: (f as FieldError).field,
            message: String((f as FieldError).message ?? this.message),
          })
        }
      }
    }
    return out
  }
}

function record(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === 'object' && !Array.isArray(value)
}

export function parseErrorBody(status: number, body: unknown, fallback: string): ApiError {
  const e = record(body) ? body.error : undefined
  if (!record(e)) return new ApiError(status, fallback)
  return new ApiError(
    status,
    typeof e.message === 'string' && e.message ? e.message : fallback,
    typeof e.code === 'string' ? e.code : '',
    record(e.details) ? e.details : {},
  )
}

export const isApiError = (e: unknown): e is ApiError => e instanceof ApiError

export function validRequestId(value: unknown): value is string {
  return (
    typeof value === 'string' &&
    /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/.test(value) &&
    !/^(?:hiops_(?:pat|sa)_|eyJ[^.]*\.)/i.test(value)
  )
}

export function errorRequestId(error: unknown): string {
  const id = isApiError(error) ? error.details.requestId : undefined
  return validRequestId(id) ? id : ''
}

export type FieldNameMapper =
  | Record<string, string | (string | number)[]>
  | ((field: string) => string | (string | number)[] | undefined)

export interface ApplyFormFieldErrorsOptions {
  /** 可选字段名映射：把服务端字段路径（如 "new"、"config.issuer"）映射到表单 Form.Item name。 */
  fieldMap?: FieldNameMapper
}

function parseFieldPath(path: string): (string | number)[] {
  const segments: (string | number)[] = []
  for (const part of path.split('.')) {
    const m = /^([^[\]]+)\[(\d+)\]$/.exec(part)
    if (m) {
      segments.push(m[1], Number(m[2]))
    } else if (part) {
      segments.push(part)
    }
  }
  return segments
}

function resolveFieldPath(rawField: string, fieldMap?: FieldNameMapper): (string | number)[] {
  if (typeof fieldMap === 'function') {
    const mapped = fieldMap(rawField)
    if (Array.isArray(mapped)) return mapped
    if (typeof mapped === 'string' && mapped) return parseFieldPath(mapped)
  } else if (fieldMap && Object.prototype.hasOwnProperty.call(fieldMap, rawField)) {
    const mapped = fieldMap[rawField]
    if (Array.isArray(mapped)) return mapped
    if (typeof mapped === 'string' && mapped) return parseFieldPath(mapped)
  }
  return parseFieldPath(rawField)
}

/** 把服务端 422/400 details.fields 映射到表单字段错误；返回命中数量、字段路径列表与兜底文案（G05）。 */
export function applyFormFieldErrors(
  setFields: (fields: Array<{ name: (string | number)[]; errors: string[] }>) => void,
  err: unknown,
  options?: ApplyFormFieldErrorsOptions,
): {
  applied: number
  fallbackMessage: string
  firstField?: (string | number)[]
  fields: (string | number)[][]
} {
  if (!isApiError(err)) {
    return { applied: 0, fallbackMessage: err instanceof Error ? err.message : '', fields: [] }
  }
  const fields = err.fieldErrors.filter((f) => f.field)
  if (fields.length === 0) {
    return { applied: 0, fallbackMessage: err.message, fields: [] }
  }
  const byKey = new Map<string, { name: (string | number)[]; errors: string[] }>()
  for (const f of fields) {
    const segments = resolveFieldPath(f.field, options?.fieldMap)
    if (segments.length === 0) continue
    const key = segments.map((seg) => `${typeof seg}:${String(seg)}`).join('\u0000')
    const existing = byKey.get(key)
    if (existing) {
      if (!existing.errors.includes(f.message)) existing.errors.push(f.message)
    } else {
      byKey.set(key, { name: segments, errors: [f.message] })
    }
  }
  const mapped = Array.from(byKey.values())
  if (mapped.length > 0) {
    setFields(mapped)
  }
  return {
    applied: mapped.length,
    fallbackMessage: err.message,
    firstField: mapped[0]?.name,
    fields: mapped.map((m) => m.name),
  }
}
