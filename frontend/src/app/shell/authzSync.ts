// 权限与导航变化同步（DESIGN.md「权限在界面上的表现」）：
// 1. 监听服务端响应头 X-HiOPS-Perm-Version 变化（按主体与本人可见范围计算）与 403/环境 404；
// 2. 标签页回切（focus/visibilitychange）、打开搜索或环境切换器、同会话跨标签广播，以及可见态静默探针；
// 3. 取消过期探针，合并短时间内的连续刷新；版本未变时不触发查询失效，避免打断合法页面输入或造成周期性卸载。
import { useCallback, useEffect, useRef } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import {
  AUTHZ_SYNC_CHANNEL,
  getLastPermVersion,
  probeAuthzVersion,
  setAuthzSignalHandler,
  type AuthzSyncMessage,
} from '@/lib/request/client'

const PROBE_INTERVAL_MS = 2500
const PROBE_MIN_GAP_MS = 300
const INVALIDATE_COALESCE_MS = 200
const DENIED_COOLDOWN_MS = 1500

export function useAuthzSync(enabled: boolean) {
  const qc = useQueryClient()
  const probe = useRef<(() => void) | null>(null)
  const checkAuthz = useCallback(() => probe.current?.(), [])
  useEffect(() => {
    if (!enabled) return
    let version = getLastPermVersion()
    let lastCheck = -Infinity
    let lastRefresh = -Infinity
    let inFlight: AbortController | undefined
    let pending: number | undefined
    let notify = false
    let channel: BroadcastChannel | undefined
    const deniedAt = new Map<string, number>()

    function refresh() {
      pending = undefined
      lastRefresh = Date.now()
      void qc.invalidateQueries({ queryKey: authKeys.me })
      void qc.invalidateQueries({ queryKey: envKeys.list })
      void qc.invalidateQueries({ queryKey: ['auth', 'navigation'] })
      if (notify && channel) {
        try {
          channel.postMessage({
            type: 'authz-changed',
            version: version || undefined,
          } satisfies AuthzSyncMessage)
        } catch {
          /* 跨标签通知失败不影响当前页面刷新。 */
        }
      }
      notify = false
    }

    // 第一条变化立即处理。合并期间的最后一次变化仍需刷新，即使此后版本不再改变。
    function invalidate(broadcast: boolean) {
      inFlight?.abort()
      inFlight = undefined
      notify ||= broadcast
      if (pending !== undefined) return
      const delay = lastRefresh + INVALIDATE_COALESCE_MS - Date.now()
      if (delay > 0) pending = window.setTimeout(refresh, delay)
      else refresh()
    }

    setAuthzSignalHandler((sig) => {
      if (sig.kind === 'version') {
        if (sig.version === version) return
        const known = !!version
        version = sig.version
        if (known) invalidate(true)
        return
      }
      const key = String(sig.status) + ':' + sig.path
      const now = Date.now()
      if (now - (deniedAt.get(key) ?? -Infinity) < DENIED_COOLDOWN_MS) return
      if (deniedAt.size >= 32) deniedAt.clear()
      deniedAt.set(key, now)
      invalidate(true)
    })

    function check(force = false) {
      const now = Date.now()
      if (!force && (inFlight || now - lastCheck < PROBE_MIN_GAP_MS)) return
      inFlight?.abort()
      lastCheck = now
      const controller = new AbortController()
      inFlight = controller
      void probeAuthzVersion(controller.signal).finally(() => {
        if (inFlight === controller) inFlight = undefined
      })
    }
    probe.current = check
    if (typeof BroadcastChannel !== 'undefined') {
      try {
        channel = new BroadcastChannel(AUTHZ_SYNC_CHANNEL)
        channel.onmessage = ({ data }: MessageEvent<AuthzSyncMessage>) => {
          if (data?.type === 'session-ended') check(true)
          if (data?.type !== 'authz-changed') return
          if (data.version) version = data.version
          invalidate(false)
        }
      } catch {
        /* 不支持跨标签广播时保留焦点和定时检查。 */
      }
    }
    const onVisible = () => {
      if (document.visibilityState === 'visible') check()
    }
    window.addEventListener('focus', checkAuthz)
    document.addEventListener('visibilitychange', onVisible)
    const timer = window.setInterval(() => {
      if (version) onVisible()
    }, PROBE_INTERVAL_MS)
    return () => {
      setAuthzSignalHandler(null)
      probe.current = null
      window.removeEventListener('focus', checkAuthz)
      document.removeEventListener('visibilitychange', onVisible)
      window.clearInterval(timer)
      window.clearTimeout(pending)
      inFlight?.abort()
      channel?.close()
    }
  }, [enabled, qc, checkAuthz])
  return { checkAuthz }
}
