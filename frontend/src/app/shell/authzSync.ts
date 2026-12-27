// 权限与导航变化同步（DESIGN.md「权限在界面上的表现」）：
// 1. 监听服务端响应头 X-HiOPS-Perm-Version 变化（按主体与本人可见范围计算）与 403/环境 404；
// 2. 标签页回切（focus/visibilitychange）、打开搜索或环境切换器、同会话跨标签广播，以及可见态静默探针；
// 3. 用单调序号丢弃乱序/过期探针响应；版本未变时不触发查询失效，避免打断合法页面输入或造成周期性卸载。
import { useCallback, useEffect, useRef } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import {
  AUTHZ_SYNC_CHANNEL,
  getLastPermVersion,
  probeAuthzVersion,
  setAuthzSignalHandler,
  type AuthzSignal,
  type AuthzSyncMessage,
} from '@/lib/request/client'

const PROBE_INTERVAL_MS = 2500
const PROBE_MIN_GAP_MS = 300
const INVALIDATE_COALESCE_MS = 200
const DENIED_COOLDOWN_MS = 1500

export function useAuthzSync(enabled: boolean): { checkAuthz: (force?: boolean) => void } {
  const qc = useQueryClient()
  const seenVersion = useRef<string>(getLastPermVersion())
  const lastCheckAt = useRef(0)
  const lastInvalidateAt = useRef(0)
  const probeSeq = useRef(0)
  const deniedAt = useRef<Map<string, number>>(new Map())
  const inFlight = useRef<AbortController | null>(null)
  const channelRef = useRef<BroadcastChannel | null>(null)

  const invalidateAuthz = useCallback(
    (broadcast: boolean) => {
      const now = Date.now()
      if (now - lastInvalidateAt.current < INVALIDATE_COALESCE_MS) return
      lastInvalidateAt.current = now
      probeSeq.current += 1
      inFlight.current?.abort()
      inFlight.current = null
      void qc.invalidateQueries({ queryKey: authKeys.me })
      void qc.invalidateQueries({ queryKey: envKeys.list })
      void qc.invalidateQueries({ queryKey: ['auth', 'navigation'] })
      if (broadcast && channelRef.current) {
        try {
          const payload: AuthzSyncMessage = {
            type: 'authz-changed',
            version: seenVersion.current || undefined,
          }
          channelRef.current.postMessage(payload)
        } catch {
          // 忽略跨标签广播失败
        }
      }
    },
    [qc],
  )

  const handleSignal = useCallback(
    (sig: AuthzSignal) => {
      if (!enabled) return
      if (sig.kind === 'version') {
        if (!seenVersion.current) {
          seenVersion.current = sig.version
          return
        }
        if (sig.version !== seenVersion.current) {
          seenVersion.current = sig.version
          invalidateAuthz(true)
        }
        return
      }
      const key = `${sig.status}:${sig.path}`
      const now = Date.now()
      const prev = deniedAt.current.get(key) ?? 0
      if (now - prev < DENIED_COOLDOWN_MS) return
      deniedAt.current.set(key, now)
      if (deniedAt.current.size > 32) deniedAt.current.clear()
      invalidateAuthz(true)
    },
    [enabled, invalidateAuthz],
  )

  const checkAuthz = useCallback(
    (force = false) => {
      if (!enabled) return
      if (!force) {
        if (inFlight.current) return
        const now = Date.now()
        if (now - lastCheckAt.current < PROBE_MIN_GAP_MS) return
        lastCheckAt.current = now
      } else {
        inFlight.current?.abort()
        inFlight.current = null
        lastCheckAt.current = Date.now()
      }
      const seq = ++probeSeq.current
      const ac = new AbortController()
      inFlight.current = ac
      void probeAuthzVersion(ac.signal).then((res) => {
        if (inFlight.current === ac) inFlight.current = null
        // 丢弃过期或被更新探针替代的迟到响应
        if (!res || ac.signal.aborted || seq !== probeSeq.current) return
        if (res.version) handleSignal({ kind: 'version', version: res.version })
      })
    },
    [enabled, handleSignal],
  )

  useEffect(() => {
    if (!enabled) {
      seenVersion.current = ''
      return
    }
    if (!seenVersion.current) {
      const existing = getLastPermVersion()
      if (existing) seenVersion.current = existing
    }
    setAuthzSignalHandler(handleSignal)

    let channel: BroadcastChannel | null = null
    if (typeof BroadcastChannel !== 'undefined') {
      try {
        channel = new BroadcastChannel(AUTHZ_SYNC_CHANNEL)
        channel.onmessage = (ev: MessageEvent<AuthzSyncMessage>) => {
          if (ev.data?.type === 'session-ended') {
            checkAuthz(true)
            return
          }
          if (ev.data?.type !== 'authz-changed') return
          if (ev.data.version) seenVersion.current = ev.data.version
          invalidateAuthz(false)
        }
      } catch {
        channel = null
      }
    }
    channelRef.current = channel

    const onFocus = () => checkAuthz()
    const onVisibility = () => {
      if (document.visibilityState === 'visible') checkAuthz()
    }
    window.addEventListener('focus', onFocus)
    document.addEventListener('visibilitychange', onVisibility)

    // 仅在收到过服务端权限版本头且页面可见时做静默版本核对；版本未变不会触发缓存失效。
    const timer = window.setInterval(() => {
      if (document.visibilityState === 'visible' && seenVersion.current) {
        checkAuthz()
      }
    }, PROBE_INTERVAL_MS)

    return () => {
      setAuthzSignalHandler(null)
      window.removeEventListener('focus', onFocus)
      document.removeEventListener('visibilitychange', onVisibility)
      window.clearInterval(timer)
      probeSeq.current += 1
      inFlight.current?.abort()
      inFlight.current = null
      channelRef.current = null
      try {
        channel?.close()
      } catch {
        // 忽略关闭异常
      }
    }
  }, [enabled, handleSignal, invalidateAuthz, checkAuthz])

  return { checkAuthz }
}
