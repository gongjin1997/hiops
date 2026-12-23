export type HttpMethod = 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'

/** 出错时平台返回的内容。error 就是能直接给用户看的话 */
export interface ErrorBody {
  error?: string
  /** 表单里的哪一项，例如 params.PORT */
  field?: string
  /** 要程序区分的情况，例如 exists */
  code?: string
}

export type QueryValue = string | number | boolean | Date | null | undefined
export type QueryParams = Record<string, QueryValue | QueryValue[]>

export interface RequestOptions {
  /** 查询参数，数组会序列化为重复的 key：a=1&a=2 */
  params?: QueryParams | object
  /** 请求体，普通对象按 JSON 发送，FormData / Blob 原样发送 */
  body?: unknown
  headers?: Record<string, string>
  signal?: AbortSignal
  /** 超时毫秒数，默认读 appConfig.requestTimeout，0 表示不限 */
  timeout?: number
  /** 返回格式，默认 json */
  responseType?: 'json' | 'blob' | 'text'
  /** 不弹出全局错误提示（由调用方自己处理） */
  silent?: boolean
  /** 不用登录的接口：返回 401 时不当作登录过期 */
  anonymous?: boolean
  /** 上传进度（0 到 100）；传了这个就改用 XMLHttpRequest 发送，因为 fetch 拿不到上传进度 */
  onUploadProgress?: (percent: number) => void
}

/** 下载类接口的返回 */
export interface BlobResult {
  blob: Blob
  filename?: string
}

export class ApiError extends Error {
  /** HTTP 状态码，连不上时为 0 */
  status: number
  code: string
  field: string
  silent: boolean

  constructor(
    message: string,
    opts: { status?: number; code?: string; field?: string; silent?: boolean } = {},
  ) {
    super(message)
    this.name = 'ApiError'
    this.status = opts.status ?? 0
    this.code = opts.code ?? ''
    this.field = opts.field ?? ''
    this.silent = opts.silent ?? false
  }

  get isUnauthorized() {
    return this.status === 401
  }
  get isForbidden() {
    return this.status === 403
  }
  get isNotFound() {
    return this.status === 404
  }
}

export function isApiError(e: unknown): e is ApiError {
  return e instanceof ApiError
}

/** 从任意异常里取出给用户看的文字 */
export function errorMessage(e: unknown, fallback = '操作失败，请稍后重试') {
  if (e instanceof Error && e.message) return e.message
  if (typeof e === 'string' && e) return e
  return fallback
}
