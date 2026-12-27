// 统一的错误模型（DESIGN.md「数据层」）。服务端的错误信封是 {"error":{"code","message","details"}}；
// 少数旧路径把 error 写成字符串（如登录时 {"error":"…","mfaRequired":true}），这里一并兼容。

export type ErrorKind =
  | 'unauthenticated'
  | 'forbidden'
  | 'notFound'
  | 'conflict'
  | 'validation'
  | 'rateLimited'
  | 'server'
  | 'network'

export interface FieldError {
  field: string
  message: string
}

export class ApiError extends Error {
  readonly status: number
  readonly code: string
  readonly details: Record<string, unknown>
  readonly body: Record<string, unknown>

  constructor(
    status: number,
    message: string,
    code = '',
    details: Record<string, unknown> = {},
    body: Record<string, unknown> = {},
  ) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.details = details
    this.body = body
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

/** 从响应体解析错误。body 可能为空或不是 JSON。 */
export function parseErrorBody(status: number, body: unknown, fallback: string): ApiError {
  if (body && typeof body === 'object') {
    const b = body as Record<string, unknown>
    const e = b.error
    if (e && typeof e === 'object') {
      const eo = e as Record<string, unknown>
      return new ApiError(
        status,
        typeof eo.message === 'string' && eo.message ? eo.message : fallback,
        typeof eo.code === 'string' ? eo.code : '',
        eo.details && typeof eo.details === 'object' ? (eo.details as Record<string, unknown>) : {},
        b,
      )
    }
    if (typeof e === 'string' && e) return new ApiError(status, e, '', {}, b)
    if (typeof b.message === 'string' && b.message)
      return new ApiError(status, b.message, '', {}, b)
  }
  return new ApiError(status, fallback)
}

export const isApiError = (e: unknown): e is ApiError => e instanceof ApiError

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
