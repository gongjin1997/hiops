import { skipToken, useQuery } from '@tanstack/react-query'
import { authKeys, useNavigation, type Me } from '@/lib/auth'

export function useKitScope(env: string, validation?: string) {
  const nav = useNavigation(env)
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken })
  const user = me.data?.user
  if (
    nav.error ||
    me.error ||
    !Array.isArray(nav.data?.permissions) ||
    !nav.data.permissions.includes('delivery.project:read') ||
    (nav.data.environmentId !== undefined && nav.data.environmentId !== env)
  )
    return
  return JSON.stringify([env, user?.subjectType, user?.id, validation])
}
