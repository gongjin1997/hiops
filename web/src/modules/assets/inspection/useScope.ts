import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { candidates, failure, invalidates, rules, type Context } from './requests'
import { channels, type Target } from './scope'
import L from './messages.json'

export type Access = { env: string; allowed: () => boolean }
type Options = {
  hosts?: Target[]
  options: ReturnType<typeof channels>
  error?: string
  loading?: string
}
type Rules = { items?: Awaited<ReturnType<typeof rules>>; error?: string; loading?: boolean }

// 范围与规则的读取互斥。换条件即废弃上一次读取，不复用其他范围的游标或规则。
export function useScope({ env, allowed }: Access) {
  const active = useRef<AbortController | null>(null)
  const [scope, setScope] = useState<Options>({ options: [], loading: L.loading })
  const [files, setFiles] = useState<Rules>({})
  useLayoutEffect(() => () => active.current?.abort(), [])

  const begin = useCallback((): Context => {
    active.current?.abort()
    const controller = new AbortController()
    active.current = controller
    const signal = controller.signal
    return { env, signal, current: () => !signal.aborted && allowed() }
  }, [env, allowed])

  const load = useCallback(
    async (channel = '') => {
      const ctx = begin()
      const options = (prev: Options) => (channel ? prev.options : [])
      setFiles({})
      setScope((prev) => ({ loading: L.loading, options: options(prev) }))
      try {
        const hosts = await candidates(ctx, channel, (n, total) => {
          if (ctx.current())
            setScope((prev) => ({
              options: prev.options,
              loading: [L.loadTargets, n, '/', total].join(' '),
            }))
        })
        if (ctx.current())
          setScope((prev) => ({
            hosts,
            options: channel ? prev.options : channels(hosts).filter((o) => o.value !== 'salt:'),
          }))
      } catch (e) {
        if (ctx.current()) setScope({ options: [], error: failure(e) })
      }
    },
    [begin],
  )

  useEffect(() => {
    let closed = false
    void Promise.resolve().then(() => {
      if (!closed && allowed()) void load()
    })
    return () => {
      closed = true
    }
  }, [allowed, load])

  function resetFiles() {
    if (files.loading) active.current?.abort()
    setFiles({})
  }

  async function loadFiles(id: string) {
    const ctx = begin()
    setFiles({ loading: true })
    try {
      const items = await rules(ctx, id)
      if (ctx.current()) setFiles({ items })
    } catch (e) {
      if (!ctx.current()) return
      if (invalidates(e)) {
        setFiles({})
        setScope({ options: [], error: failure(e) })
      } else setFiles({ error: failure(e) })
    }
  }
  return { ...scope, files, resetFiles, loadFiles, load }
}
