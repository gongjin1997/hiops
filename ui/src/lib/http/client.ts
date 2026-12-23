import { appConfig } from '@/config/app'
import { fetchTransport, type Transport } from './transport'
import {
  ApiError,
  type BlobResult,
  type ErrorBody,
  type HttpMethod,
  type RequestOptions,
} from './types'

interface HttpHooks {
  /** 第几次登录。登录过期只算发请求时的那一次 */
  getEpoch: () => number
  /** 登录过期时回调（清理登录态、跳登录页） */
  onUnauthorized: () => void
}

let transport: Transport = fetchTransport
let hooks: HttpHooks = { getEpoch: () => 0, onUnauthorized: () => {} }

/** 替换传输层（测试用） */
export function setTransport(t: Transport) {
  transport = t
}

/** 由 auth 模块接上登录过期的处理 */
export function configureHttp(h: Partial<HttpHooks>) {
  hooks = { ...hooks, ...h }
}

export function serializeQuery(params?: object) {
  const query: Record<string, string | string[]> = {}
  const parts: string[] = []
  if (!params) return { query, qs: '' }
  for (const [key, raw] of Object.entries(params)) {
    const values = Array.isArray(raw) ? raw : [raw]
    const strs: string[] = []
    for (const v of values) {
      if (v === undefined || v === null || v === '') continue
      const s = v instanceof Date ? v.toISOString() : String(v)
      strs.push(s)
      parts.push(`${encodeURIComponent(key)}=${encodeURIComponent(s)}`)
    }
    if (strs.length) query[key] = Array.isArray(raw) ? strs : strs[0]
  }
  return { query, qs: parts.join('&') }
}

function isAbsolute(url: string) {
  return /^https?:\/\//i.test(url)
}

function joinUrl(base: string, path: string) {
  if (isAbsolute(path)) return path
  return `${base.replace(/\/+$/, '')}/${path.replace(/^\/+/, '')}`
}

const statusText: Record<number, string> = {
  400: '请求参数有误',
  401: '登录已失效，请重新登录',
  403: '没有权限执行这个操作',
  404: '请求的资源不存在',
  408: '请求超时',
  409: '数据已被修改，请刷新后重试',
  413: '上传的内容太大',
  422: '提交的数据校验未通过',
  429: '操作太频繁，请稍后再试',
  500: '服务器内部错误',
  502: '网关错误',
  503: '服务暂时不可用',
  504: '网关超时',
}

function filenameFrom(disposition?: string) {
  if (!disposition) return undefined
  const star = /filename\*=(?:UTF-8'')?([^;]+)/i.exec(disposition)
  if (star) return decodeURIComponent(star[1].replace(/"/g, ''))
  const plain = /filename="?([^";]+)"?/i.exec(disposition)
  return plain?.[1]
}

export async function request<T = unknown>(
  method: HttpMethod,
  path: string,
  opts: RequestOptions = {},
): Promise<T> {
  const { query, qs } = serializeQuery(opts.params)
  const url = joinUrl(appConfig.apiBase, path) + (qs ? `?${qs}` : '')
  const cleanPath = isAbsolute(path) ? path : `/${path.replace(/^\/+/, '')}`

  // 登录凭据在 cookie 里，浏览器自己带。X-Hiops 证明请求是本站页面发的，别的网站带不上
  const headers: Record<string, string> = {
    Accept: 'application/json',
    'X-Hiops': '1',
    ...opts.headers,
  }
  const epoch = hooks.getEpoch()

  // 超时 + 外部取消信号合并（不依赖 AbortSignal.timeout / any）
  const controller = new AbortController()
  let timedOut = false
  const limit = opts.timeout ?? appConfig.requestTimeout
  const timer =
    limit > 0
      ? setTimeout(() => {
          timedOut = true
          controller.abort()
        }, limit)
      : undefined
  const onAbort = () => controller.abort()
  if (opts.signal) {
    if (opts.signal.aborted) controller.abort()
    else opts.signal.addEventListener('abort', onAbort)
  }

  let res
  try {
    res = await transport({
      method,
      url,
      path: cleanPath,
      query,
      headers,
      body: opts.body,
      signal: controller.signal,
      responseType: opts.responseType ?? 'json',
      onUploadProgress: opts.onUploadProgress,
    })
  } catch (e) {
    if (timedOut) throw new ApiError('请求超时，请稍后重试', { status: 408, silent: opts.silent })
    if (opts.signal?.aborted) throw e
    throw new ApiError('连不上平台，检查网络后重试', { status: 0, silent: opts.silent })
  } finally {
    clearTimeout(timer)
    opts.signal?.removeEventListener('abort', onAbort)
  }

  if (res.status < 200 || res.status >= 300) {
    // 出错时平台返回 { error, field, code }。不是 JSON 的多半是前面的代理返回的错误页
    const body = (res.data && typeof res.data === 'object' ? res.data : {}) as ErrorBody
    if (res.status === 401 && !opts.anonymous && epoch === hooks.getEpoch()) hooks.onUnauthorized()
    throw new ApiError(body.error || statusText[res.status] || `请求失败（${res.status}）`, {
      status: res.status,
      code: body.code,
      field: body.field,
      silent: opts.silent || (res.status === 401 && !opts.anonymous),
    })
  }
  if (opts.responseType === 'blob')
    return {
      blob: res.data as Blob,
      filename: filenameFrom(res.headers['content-disposition']),
    } as T
  return res.data as T
}

/** 常用方法的简写 */
export const http = {
  get: <T>(path: string, params?: RequestOptions['params'], opts?: RequestOptions) =>
    request<T>('GET', path, { ...opts, params }),
  post: <T>(path: string, body?: unknown, opts?: RequestOptions) =>
    request<T>('POST', path, { ...opts, body }),
  put: <T>(path: string, body?: unknown, opts?: RequestOptions) =>
    request<T>('PUT', path, { ...opts, body }),
  patch: <T>(path: string, body?: unknown, opts?: RequestOptions) =>
    request<T>('PATCH', path, { ...opts, body }),
  delete: <T>(path: string, opts?: RequestOptions) => request<T>('DELETE', path, opts),
  /** 上传一个文件，文件本身就是请求体；不限时，要进度就传 onUploadProgress */
  upload: <T>(path: string, file: File | Blob, opts?: RequestOptions) =>
    request<T>('POST', path, { timeout: 0, ...opts, body: file }),
  /** 下载文件，返回 blob 和服务端给出的文件名 */
  download: (path: string, params?: RequestOptions['params'], opts?: RequestOptions) =>
    request<BlobResult>('GET', path, { ...opts, params, responseType: 'blob' }),
}
