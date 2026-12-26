import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { candidates, failure } from './requests'
import type { Target } from './scope'
import L from './messages.json'

export type Access = { env: string; allowed: () => boolean }
type State = { hosts?: Target[]; error?: string; loading?: string }

/** 读出本环境能巡检的全部主机。重读会废弃上一次读取。 */
export function useScope({ env, allowed }: Access) {
  const active = useRef<AbortController | null>(null)
  const [scope, setScope] = useState<State>({ loading: L.loading })
  useLayoutEffect(() => () => active.current?.abort(), [])

  const load = useCallback(async () => {
    active.current?.abort()
    const controller = new AbortController()
    active.current = controller
    const signal = controller.signal
    const current = () => !signal.aborted && allowed()
    setScope({ loading: L.loading })
    try {
      const hosts = await candidates({ env, signal, current }, (n, total) => {
        if (current()) setScope({ loading: [L.loadTargets, n, '/', total].join(' ') })
      })
      if (current()) setScope({ hosts })
    } catch (e) {
      if (current()) setScope({ error: failure(e) })
    }
  }, [env, allowed])

  useEffect(() => {
    let closed = false
    void Promise.resolve().then(() => {
      if (!closed && allowed()) void load()
    })
    return () => {
      closed = true
    }
  }, [allowed, load])
  return { ...scope, load }
}
