import type { HttpMethod } from './types'

/** 传输层：平时用 fetch，测试里换成假的。业务代码不直接接触这一层。 */
export interface TransportRequest {
  method: HttpMethod
  /** 完整 URL，含查询字符串 */
  url: string
  /** 去掉 apiBase 之后的路径，例如 /hosts/1 */
  path: string
  query: Record<string, string | string[]>
  headers: Record<string, string>
  body?: unknown
  signal: AbortSignal
  responseType: 'json' | 'blob' | 'text'
  onUploadProgress?: (percent: number) => void
}

export interface TransportResponse {
  status: number
  headers: Record<string, string>
  data: unknown
}

export type Transport = (req: TransportRequest) => Promise<TransportResponse>

/** 需要上传进度时用 XHR 发送，其它情况都走 fetch */
function xhrTransport(req: TransportRequest): Promise<TransportResponse> {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest()
    xhr.open(req.method, req.url)
    for (const [k, v] of Object.entries(req.headers)) xhr.setRequestHeader(k, v)
    xhr.responseType = req.responseType === 'blob' ? 'blob' : 'text'
    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable) req.onUploadProgress?.((e.loaded / e.total) * 100)
    }
    xhr.onload = () => {
      const headers: Record<string, string> = {}
      for (const line of xhr
        .getAllResponseHeaders()
        .trim()
        .split(/[\r\n]+/)) {
        const i = line.indexOf(':')
        if (i > 0) headers[line.slice(0, i).trim().toLowerCase()] = line.slice(i + 1).trim()
      }
      let data: unknown = xhr.response
      if (
        req.responseType !== 'blob' &&
        (headers['content-type'] || '').includes('application/json')
      ) {
        try {
          data = JSON.parse(xhr.responseText)
        } catch {
          data = null
        }
      }
      resolve({ status: xhr.status, headers, data })
    }
    xhr.onerror = () => reject(new TypeError('Network error'))
    xhr.onabort = () => reject(new DOMException('Aborted', 'AbortError'))
    req.signal.addEventListener('abort', () => xhr.abort())
    xhr.send(req.body as XMLHttpRequestBodyInit)
  })
}

export const fetchTransport: Transport = async (req) => {
  if (req.onUploadProgress && isRawBody(req.body) && typeof XMLHttpRequest !== 'undefined')
    return xhrTransport(req)
  const init: RequestInit = {
    method: req.method,
    headers: { ...req.headers },
    signal: req.signal,
    credentials: 'same-origin',
  }
  if (req.body !== undefined && req.method !== 'GET') {
    if (isRawBody(req.body)) {
      init.body = req.body as BodyInit
    } else {
      init.body = JSON.stringify(req.body)
      ;(init.headers as Record<string, string>)['Content-Type'] = 'application/json'
    }
  }

  const res = await fetch(req.url, init)
  const headers: Record<string, string> = {}
  res.headers.forEach((v, k) => (headers[k.toLowerCase()] = v))

  let data: unknown
  const type = headers['content-type'] || ''
  if (req.responseType === 'blob' && res.ok) data = await res.blob()
  else if (req.responseType === 'text') data = await res.text()
  else if (type.includes('application/json')) data = await res.json().catch(() => null)
  else data = await res.text().catch(() => '')

  return { status: res.status, headers, data }
}

export function isRawBody(body: unknown) {
  return (
    (typeof FormData !== 'undefined' && body instanceof FormData) ||
    (typeof Blob !== 'undefined' && body instanceof Blob) ||
    (typeof URLSearchParams !== 'undefined' && body instanceof URLSearchParams) ||
    typeof body === 'string' ||
    body instanceof ArrayBuffer
  )
}
