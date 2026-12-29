// 事件流（DESIGN.md「刷新与实时数据」「数据层」）：执行类对象的 …/events。
// 服务端会定期主动断开，浏览器带 Last-Event-ID 自动重连；页面不可见时断开，回来时带着最后一个事件编号
// （?after=）重新打开，不丢、不重。调用方在对象到达终态后调用返回的 close。
import { apiUrl, type Query } from './client'

export interface StreamEvent {
  type: string
  id: string
  data: unknown
}

export interface StreamOptions {
  query?: Query
  /** 需要监听的事件名；默认只收 message。 */
  events?: string[]
  onEvent: (ev: StreamEvent) => void
  /** 连接出错（浏览器会自动重连；这里只用来显示“正在重连”）。 */
  onError?: () => void
  onOpen?: () => void
}

export function openStream(path: string, opts: StreamOptions): () => void {
  let source: EventSource | null = null
  let lastId = ''
  let closed = false

  const parse = (raw: string): unknown => {
    try {
      return JSON.parse(raw)
    } catch {
      return raw
    }
  }

  const connect = () => {
    if (closed || source) return
    const query: Query = { ...opts.query }
    if (lastId) query.after = lastId
    const es = new EventSource(apiUrl(path, query), { withCredentials: false })
    source = es
    const handler = (type: string) => (e: MessageEvent) => {
      if (source !== es) return
      if (e.lastEventId) lastId = e.lastEventId
      opts.onEvent({ type, id: e.lastEventId, data: parse(String(e.data)) })
    }
    es.onmessage = handler('message')
    for (const name of opts.events ?? []) {
      if (name !== 'message') es.addEventListener(name, handler(name) as EventListener)
    }
    es.onerror = () => {
      if (source === es) opts.onError?.()
    }
    es.onopen = () => {
      if (source === es) opts.onOpen?.()
    }
  }

  const disconnect = () => {
    const prior = source
    source = null
    prior?.close()
  }

  const onVisibility = () => {
    if (document.visibilityState === 'hidden') disconnect()
    else connect()
  }

  document.addEventListener('visibilitychange', onVisibility)
  if (document.visibilityState !== 'hidden') connect()

  return () => {
    closed = true
    document.removeEventListener('visibilitychange', onVisibility)
    disconnect()
  }
}
