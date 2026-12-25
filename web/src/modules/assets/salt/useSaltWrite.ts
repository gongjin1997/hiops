import { useLayoutEffect, useRef } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { authKeys, type Navigation, useNavigation } from '@/lib/auth'
import { canInspectHosts, hasNodeAccess } from '../access'

/**
 * Salt 登记的写权限。确认框、表单开着的时候权限可能被收回，
 * 所以真正提交前用 allowed() 再查一次；离开页面后也不再执行。
 */
export function useSaltWrite(env: string) {
  const nav = useNavigation(env)
  const client = useQueryClient()
  const mounted = useRef(false)
  useLayoutEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])
  return {
    canWrite: hasNodeAccess(nav.data, env, 'node.salt:write'),
    canInspect: canInspectHosts(nav.data, env),
    canReadHosts: hasNodeAccess(nav.data, env, 'cmdb.asset:read'),
    allowed(...extra: string[]) {
      const now = client.getQueryState<Navigation>(authKeys.navigation(env))
      return (
        mounted.current &&
        now?.status === 'success' &&
        hasNodeAccess(now.data, env, 'node.salt:write', ...extra)
      )
    },
  }
}
