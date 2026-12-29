import { afterEach, expect, it, vi } from 'vitest'
import { openStream } from '../stream'

class Source extends EventTarget {
  static opened: Source[] = []
  close = vi.fn()
  onopen?: () => void
  onerror?: () => void
  constructor(readonly url: string) {
    super()
    Source.opened.push(this)
  }
  send(id: string) {
    this.dispatchEvent(new MessageEvent('progress', { lastEventId: id, data: '{"value":1}' }))
  }
}

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  Source.opened = []
})

it('页面再次可见时只传最后收到的序号，关闭的连接不能改变进度', () => {
  vi.stubGlobal('EventSource', Source)
  const state = vi.spyOn(document, 'visibilityState', 'get')
  const visible = (v: DocumentVisibilityState) => {
    state.mockReturnValue(v)
    document.dispatchEvent(new Event('visibilitychange'))
  }
  visible('hidden')
  const onEvent = vi.fn(),
    onError = vi.fn(),
    onOpen = vi.fn()
  const close = openStream('/events', {
    query: { stream: 1, after: '2' },
    events: ['progress'],
    onEvent,
    onError,
    onOpen,
  })
  try {
    expect(Source.opened).toHaveLength(0)
    visible('visible')
    const first = Source.opened[0]
    const id = '9007199254740993'
    first.send(id)
    visible('hidden')
    expect(first.close).toHaveBeenCalledTimes(1)
    visible('visible')
    visible('visible')
    expect(Source.opened).toHaveLength(2)
    const second = Source.opened[1]
    const params = new URL(second.url, location.href).searchParams
    expect([...params.entries()].sort()).toEqual([
      ['after', id],
      ['stream', '1'],
    ])
    first.send('3')
    first.onopen?.()
    first.onerror?.()
    expect(onEvent).toHaveBeenCalledTimes(1)
    expect(onEvent).toHaveBeenCalledWith({ type: 'progress', id, data: { value: 1 } })
    expect(onOpen).not.toHaveBeenCalled()
    expect(onError).not.toHaveBeenCalled()
    second.onopen?.()
    second.onerror?.()
    expect(onOpen).toHaveBeenCalledTimes(1)
    expect(onError).toHaveBeenCalledTimes(1)
    close()
    second.send('4')
    visible('hidden')
    visible('visible')
    expect(onEvent).toHaveBeenCalledTimes(1)
    expect(Source.opened).toHaveLength(2)
    expect(second.close).toHaveBeenCalledTimes(1)
  } finally {
    close()
  }
})
